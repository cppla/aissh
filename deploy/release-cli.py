#!/usr/bin/env python3
"""Build reproducible CLI release archives with Python 3.9+ and the Go toolchain."""

import argparse
import gzip
import hashlib
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile


ROOT = Path(__file__).resolve().parents[1]
TARGETS = {
    "linux-amd64": ("linux", "amd64"),
    "linux-arm64": ("linux", "arm64"),
    "linux-armv7": ("linux", "arm"),
    "macos-amd64": ("darwin", "amd64"),
    "macos-arm64": ("darwin", "arm64"),
}
DOCS = (ROOT / "docs/en/INSTALL.md", ROOT / "LICENSE")


def build(binary, goos, goarch):
    env = os.environ.copy()
    # Ignore local Go preferences, workspace overrides and CPU-specific tuning.
    env.update(GOENV="off", GOWORK="off", GOFLAGS="", GOEXPERIMENT="",
               CGO_ENABLED="0", GOOS=goos, GOARCH=goarch,
               GOAMD64="v1", GOARM64="v8.0", GOARM="7")
    subprocess.run(
        ["go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false",
         "-ldflags=-s -w", "-o", str(binary), "."],
        cwd=ROOT, env=env, check=True,
    )


def package(directory, name, binary):
    path = directory / (name + ".tar.gz")
    # Do not inherit source file metadata, user names or the gzip filename.
    with path.open("wb") as raw, gzip.GzipFile(
        filename="", fileobj=raw, mode="wb", mtime=0, compresslevel=6
    ) as gz, tarfile.open(fileobj=gz, mode="w|", format=tarfile.USTAR_FORMAT) as archive:
        root = tarfile.TarInfo(name)
        root.type = tarfile.DIRTYPE
        root.mode = 0o755
        archive.addfile(root)
        for source in (*DOCS, binary):
            info = tarfile.TarInfo(name + "/" + source.name)
            info.mode = 0o755 if source == binary else 0o644
            info.size = source.stat().st_size
            with source.open("rb") as f:
                archive.addfile(info, f)
    path.chmod(0o644)
    return path


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version", help="release tag matching doctor.go, e.g. v2.0.1")
    parser.add_argument("output", type=Path, help="new or empty output directory")
    args = parser.parse_args()
    source = (ROOT / "doctor.go").read_text(encoding="utf-8")
    versions = re.findall(r'^const releaseVersion = "([0-9]+\.[0-9]+\.[0-9]+)"$', source, re.M)
    if len(versions) != 1 or args.version != "v" + versions[0]:
        parser.error("version must match v<releaseVersion> in doctor.go")
    # GitHub accepts tags that Go silently skips for an unversioned module.
    major = args.version.split(".", 1)[0]
    module = subprocess.check_output(
        ["go", "list", "-m", "-f", "{{.Path}}"], cwd=ROOT, text=True,
        env={**os.environ, "GOWORK": "off", "GOFLAGS": ""},
    ).strip()
    if major not in ("v0", "v1") and not module.endswith("/" + major):
        parser.error(f"module path {module} must end in /{major} to publish {args.version}")
    for doc in DOCS:
        if not doc.is_file() or not doc.stat().st_size:
            parser.error(f"missing or empty {doc.relative_to(ROOT)}")

    output = args.output.absolute()
    if output.is_symlink() or (output.exists() and (not output.is_dir() or any(output.iterdir()))):
        parser.error("output must be a new or empty directory")
    output.parent.mkdir(parents=True, exist_ok=True)
    # Stage on the same filesystem. A failed build never publishes a partial set.
    with tempfile.TemporaryDirectory(prefix=".aissh-release-", dir=output.parent) as tmp:
        binary = Path(tmp) / "aissh"
        release = Path(tmp) / "dist"
        release.mkdir()
        release.chmod(0o755)
        checksums = []
        for target in sorted(TARGETS):
            name = "aissh-cli-" + target
            print(f"Building {name}", flush=True)
            build(binary, *TARGETS[target])
            path = package(release, name, binary)
            checksums.append(f"{hashlib.sha256(path.read_bytes()).hexdigest()}  {path.name}\n")
        manifest = release / "SHA256SUMS"
        manifest.write_bytes("".join(checksums).encode("ascii"))
        manifest.chmod(0o644)
        release.replace(output)


if __name__ == "__main__":
    try:
        main()
    except (OSError, subprocess.CalledProcessError) as exc:
        raise SystemExit(f"release-cli: {exc}") from None
