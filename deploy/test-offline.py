#!/usr/bin/env python3
"""Exercise packaging and offline startup without Docker or a network."""
import re
import shutil
import subprocess
import tarfile
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

DOCKER = r"""#!/bin/sh
set -eu
echo "$*" >> "$LOG"
case "$*" in
  'version --format {{.Server.Arch}}') echo x86_64 ;;
  'version --format {{.Server.APIVersion}}') echo "${API:-1.45}" ;;
  'buildx build '*)
    [ "$3" = --platform ] && [ "$5" = --tag ] && [ "$7" = --output ] || exit 1
    if [ "${EMPTY_EXPORT:-0}" = 0 ]; then echo "$6" > "${8#type=docker,dest=}"; fi
    exit "${BUILD_STATUS:-0}" ;;
  'compose -p aisshcheck -f '*)
    test -s "$5" ;;
  'compose up --help')
    echo '  --wait-timeout int'
    echo '  --pull string'
    if [ "${OLD_COMPOSE:-0}" = 0 ]; then echo '  --wait   Wait for services'; fi ;;
  'compose -f compose.yaml config --images')
    awk -F'"' '/^x-aissh-image:/ { print $2; print $2; print $2 }' compose.yaml ;;
  'image load -i images.tar') test -s images.tar ;;
  'compose -f compose.yaml up --no-build --pull never -d --wait') exit "${UP_STATUS:-0}" ;;
  'compose -f compose.yaml port aissh 8080') echo "${ADDRESS-127.0.0.1:18022}" ;;
  'compose -f compose.yaml exec -T aissh printenv AISSH_ORIGIN') echo "${ORIGIN:-}" ;;
  'compose -f compose.yaml exec -T aissh test -e /data/setup-code') exit "${INITIALIZED:-0}" ;;
  *) echo "Unexpected: $*" >&2; exit 1 ;;
esac
"""


class Offline(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        (self.root / ".env").write_text("AISSH_PORT=18022\n")
        for pattern in ("compose.yaml", "LICENSE", "deploy/*.sh", "deploy/OFFLINE.md", "web/vendor/*.LICENSE"):
            for source in ROOT.glob(pattern):
                target = self.root / source.relative_to(ROOT)
                target.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy(source, target)
        docker = self.root / "docker"
        docker.write_text(DOCKER)
        docker.chmod(0o755)
        self.log = self.root / "calls"
        self.env = dict(PATH=f"{self.root}:/usr/bin:/bin", HOME=str(self.root), LOG=str(self.log), CDPATH=str(self.root),
                        LC_ALL="C", COMPOSE_FILE="old-compose.yaml")

    def script(self, path, *args, ok=True, **env):
        self.log.write_text("")
        result = subprocess.run(["sh", path, *args], cwd=self.root, env=dict(self.env, **env),
                                capture_output=True, encoding="utf-8", timeout=10)
        self.assertEqual(result.returncode == 0, ok, result.stderr)
        return result.stdout

    def test_pack(self):
        tags = set()
        for args, arch, platform in [((), "amd64", "amd64"), (("amd64",), "amd64", "amd64"),
                                     (("arm64",), "arm64", "arm64"), (("armv7",), "armv7", "arm/v7")]:
            self.assertEqual(self.script("deploy/pack.sh", *args), f"dist/aissh-linux-{arch}.tar.gz\n")
            with tarfile.open(self.root / f"dist/aissh-linux-{arch}.tar.gz") as bundle:
                image = bundle.extractfile("aissh/images.tar").read().decode().strip()
                config = bundle.extractfile("aissh/compose.yaml").read().decode()
                self.assertTrue(config.startswith(f'x-aissh-image: &aissh-image "{image}"'))
                self.assertEqual(config.count("image: *aissh-image"), 3)
                self.assertIn("AISSH_IMAGE: *aissh-image", config)
                self.assertNotIn("build:", config)
                self.assertIn("aissh/start.sh", bundle.getnames())
                self.assertNotIn("aissh/.env", bundle.getnames())
            self.assertIn(f"--platform linux/{platform} --tag {image} ", self.log.read_text())
            self.assertNotIn(image, tags)
            tags.add(image)
        archive = self.root / "dist/aissh-linux-amd64.tar.gz"
        previous = archive.read_bytes()
        for failure in (dict(BUILD_STATUS="1"), dict(EMPTY_EXPORT="1")):
            self.script("deploy/pack.sh", "amd64", ok=False, **failure)
            self.assertEqual(previous, archive.read_bytes())
        self.assertEqual(len(list(archive.parent.iterdir())), 3)

    def unpack(self, directory):
        self.script("deploy/pack.sh")
        target = self.root / directory
        target.mkdir()
        with tarfile.open(self.root / "dist/aissh-linux-amd64.tar.gz") as bundle:
            for name in ("start.sh", "images.tar", "compose.yaml"):
                (target / name).write_bytes(bundle.extractfile("aissh/" + name).read())
        return target

    def test_mixed_bundles(self):
        target = self.unpack("aissh")
        newer = self.unpack("new")
        for name in ("compose.yaml", "images.tar", "start.sh"):
            with self.subTest(replaced=name):
                original = (target / name).read_bytes()
                shutil.copy(newer / name, target / name)
                self.script("aissh/start.sh", ok=False)
                self.assertNotIn("image load", self.log.read_text())
                self.assertNotIn("up --no-build", self.log.read_text())
                (target / name).write_bytes(original)

    @unittest.skipUnless(shutil.which("ssh-keygen", path="/usr/bin:/bin"), "requires OpenSSH")
    def test_interrupted_cloud_identity(self):
        # Run only the key helper on a disposable identity. Never start sshd
        # or access the container's absolute volume paths.
        entry = (self.root / "deploy/cloud-entry.sh").read_text(encoding="utf-8")
        helper = re.search(r"^ensure_key\(\) \{.*?^\}$", entry, re.MULTILINE | re.DOTALL)
        self.assertIsNotNone(helper)
        (self.root / "init.sh").write_text("set -eu\numask 077\n" + helper[0] + "\nensure_key ./id\n",
                                           encoding="utf-8")
        key, pub = self.root / "id", self.root / "id.pub"
        self.script("init.sh")
        private, public = key.read_bytes(), pub.read_bytes().split()[:2]
        for empty in (False, True):
            pub.unlink()
            if empty:
                pub.touch()
            self.script("init.sh")
            self.assertTrue(key.read_bytes() == private)
            self.assertEqual(pub.read_bytes().split()[:2], public)
        key.unlink()
        self.script("init.sh", ok=False)
        self.assertFalse(key.exists())

    def test_start_and_upgrade(self):
        target = self.unpack("aissh")
        start = "aissh/start.sh"
        out = self.script(start)
        self.assertIn("http://127.0.0.1:18022/", out)
        self.assertIn("docker compose -f compose.yaml exec aissh aissh setup-code", out)
        calls = self.log.read_text()
        self.assertLess(calls.index("config --images"), calls.index("image load"))
        self.assertLess(calls.index("image load"), calls.index("up --no-build"))
        out = self.script(start, ORIGIN="https://ssh.example.com", INITIALIZED="1")
        self.assertIn("https://ssh.example.com", out)
        self.assertNotIn("127.0.0.1", out)
        self.assertNotIn("setup-code", out)
        self.script(start, ok=False, OLD_COMPOSE="1")
        self.assertNotIn("image load", self.log.read_text())
        for api in ("1.44", "1.9", "invalid", "1.x"):
            self.script(start, ok=False, API=api)
            self.assertNotIn("image load", self.log.read_text())
        for failure in (dict(UP_STATUS="1"), dict(ADDRESS="")):
            self.assertNotIn("已启动", self.script(start, ok=False, **failure))
        (target / "images.tar").unlink()
        self.script(start, ok=False)
        self.assertNotIn("up --no-build", self.log.read_text())


if __name__ == "__main__":
    unittest.main()
