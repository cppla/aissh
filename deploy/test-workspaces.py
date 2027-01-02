#!/usr/bin/env python3
"""Disposable, live Docker integration test. Run from the repository root."""
import http.cookiejar
import json
import os
import secrets
import subprocess
import time
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
PROJECT = "aisshtest" + secrets.token_hex(6)
ENV = dict(os.environ, COMPOSE_PROJECT_NAME=PROJECT, AISSH_PORT="0", AISSH_IMAGE="",
           AISSH_ORIGIN="", AISSH_TRUST_PROXY="0")
CLIENT = urllib.request.build_opener(
    urllib.request.ProxyHandler({}),
    urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()),
)
PASSWORD = secrets.token_urlsafe(24)


def docker(*args):
    return subprocess.check_output(["docker", *args], cwd=ROOT, env=ENV, text=True).strip()


def compose(*args):
    return docker("compose", "-p", PROJECT, "-f", "compose.yaml", *args)


def api(path, data=None, *, token=None, method=None, expected=200):
    headers = {"Origin": origin, "Content-Type": "application/json"}
    if token:
        headers["Authorization"] = "Bearer " + token
    payload = None if data is None else json.dumps(data).encode()
    request = urllib.request.Request(origin + "/api/" + path, payload, headers, method=method)
    try:
        with CLIENT.open(request, timeout=45) as response:
            assert response.status == expected, (path, response.status, expected)
            return json.load(response)
    except urllib.error.HTTPError as err:
        if err.code != expected:
            raise RuntimeError((path, err.code, err.read().decode())) from err


def login(first=False):
    global origin
    address = compose("port", "aissh", "8080")
    assert address.startswith("127.0.0.1:")
    origin = "http://" + address
    data = {"password": PASSWORD}
    if first:
        assert api("session")["setup"]
        data["setup"] = compose("exec", "-T", "aissh", "aissh", "setup-code")
    api("login", data)


def command(target, script, token=None):
    job = api("tasks", {"target": target, "command": script}, token=token)
    for _ in range(150):
        event = api("tasks/" + str(job["id"]), token=token)
        if event["state"] not in ("queued", "running"):
            assert event["state"] == "success", (target, event["state"], event.get("message"))
            return event.get("output", "").strip()
        time.sleep(0.1)
    raise TimeoutError("SSH task did not finish")


def check_terminal(address, *certificate, output_only=False):
    # Optional for Docker hosts without a Go toolchain. The test client
    # requires a loopback fixture and never uses a saved login profile.
    program = os.environ.get("AISSH_TEST_PTY")
    if program:
        options = ["-output-only"] if output_only else []
        subprocess.run([program, *options, address, *certificate], input=PASSWORD, text=True,
                       check=True, timeout=35)


def remove(space):
    api("workspaces/" + space["id"], {"confirm": space["name"]}, method="DELETE")


def check_tools():
    # Run via SSH as the actual workspace user, including the single-container
    # filesystem and syscall policies. A binary on PATH alone can be unusable.
    assert command("cloud", r"""set -euo pipefail
. /etc/os-release
test "$ID:$VERSION_ID" = debian:13
test "$(id -u)" -ne 0
test ! -w /usr/bin
test ! -S /var/run/docker.sock
if command -v sudo >/dev/null || command -v sftp >/dev/null; then exit 1; fi
test ! -e /usr/lib/openssh/sftp-server
test ! -e /usr/lib/sftp-server
for tool in bash vim nano tree file less rsync zip unzip tar xz bzip2 ping dig curl wget nc \
    ssh scp top free ps df ip git python3 pip pip3 jq rg awk sed grep openssl; do
    command -v "$tool" >/dev/null
done
work=$(mktemp -d "$HOME/tools.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
cd "$work"
echo '{"state":"old"}' > test.json
vim -Nu NONE -i NONE -n -es test.json -c 'syntax on' -c 'if !exists("g:syntax_on") | cquit | endif' \
    -c '%s/old/ready/' -c 'wq'
test "$(jq -r .state test.json)" = ready
rg -q ready test.json
tree -fi . | grep -Fx './test.json' >/dev/null
test "$(less -FX test.json | sed -n 1p | awk -F '"' '{print $4}')" = ready
file -b test.json >/dev/null
rsync test.json copy.json
zip -q test.zip copy.json
unzip -p test.zip copy.json | cmp - test.json
tar -cJf test.tar.xz test.json
tar -xJOf test.tar.xz test.json | cmp - test.json
bzip2 -c test.json | bzip2 -dc | cmp - test.json
git init -q
openssl version >/dev/null
pip --version >/dev/null
python3 -m venv .venv
source .venv/bin/activate
python -m pip --version | grep -Fq "$work/.venv/"
echo ok""") == "ok"
    print("CloudShell tools, Vim syntax and edits, archives and Python venv passed.", flush=True)


def test():
    assert set(compose("config", "--images").splitlines()) == {PROJECT + "-aissh"}
    compose("up", "-d", "--wait", "--build")
    login(first=True)
    check_terminal(compose("port", "aissh", "8080"))
    assert command("cloud", "pwd && id -u") == "/home/shell\n1000"
    check_tools()
    assert command("cloud", "ping -c1 -W2 127.0.0.1 >/dev/null && echo ok") == "ok"
    image = docker("image", "inspect", "--format", "{{.Id}}", PROJECT + "-aissh")
    for service, role, user in (("aissh", "serve", "10001:10001"), ("cloud", "cloud", "0:0"),
                                ("manager", "manager", "0:10001")):
        container = json.loads(docker("inspect", compose("ps", "-q", service)))[0]
        assert container["Image"] == image
        assert container["Config"]["Entrypoint"] == ["/usr/local/bin/aissh"]
        assert container["Config"]["Cmd"] == [role] and container["Config"]["User"] == user
        assert container["HostConfig"]["ReadonlyRootfs"] and not container["HostConfig"]["Privileged"]
        mounts = [m["Destination"] for m in container["Mounts"] if m["Type"] == "bind"]
        assert mounts == (["/var/run/docker.sock"] if service == "manager" else [])
    manager = json.loads(docker("inspect", compose("ps", "-q", "manager")))[0]
    assert manager["HostConfig"]["NetworkMode"] == "none"
    assert not manager["NetworkSettings"]["Ports"]
    print("One image, three service roles and restricted mounts passed.", flush=True)
    a = api("workspaces", {"name": "Dev", "mode": "persistent"})
    b = api("workspaces", {"name": "Test", "mode": "temporary", "ttlMinutes": 1,
                           "memory": 256, "cpu": 0.5, "network": True})
    assert a["fingerprint"] != b["fingerprint"]
    for space in (a, b):
        container = json.loads(docker("inspect", PROJECT + "-" + space["id"]))[0]
        assert container["Image"] == image and container["Config"]["Cmd"] == ["cloud"]
        limits = container["HostConfig"]
        assert limits["ReadonlyRootfs"] and not limits["Privileged"]
        assert not limits["PortBindings"] and not container["NetworkSettings"]["Ports"]
        assert not any(m["Type"] == "bind" for m in container["Mounts"])
        assert limits["Memory"] == space["workspace"]["memory"] * 1048576
        assert limits["NanoCpus"] == space["workspace"]["cpu"] * 1e9
        assert (limits["NetworkMode"] == "none") != space["workspace"]["network"]
        assert command(space["id"], "id -u") == "1000"
        assert command(space["id"], "cat /proc/cpuinfo >/dev/null && top -bn1 | grep -c COMMAND") == "1"
    command(a["id"], "echo persistent > ~/proof")
    assert command(b["id"], "test ! -e ~/proof && echo separate") == "separate"
    path = "workspaces/" + a["id"]
    for op in ("restart", "rebuild", "stop", "start"):
        updated = api(path + "/" + op, {})
        assert updated["fingerprint"] == a["fingerprint"]
        if op == "stop":
            api("tasks", {"target": a["id"], "command": "pwd"}, expected=409)
        else:
            assert command(a["id"], "cat ~/proof") == "persistent"
    print("Workspace isolation, permissions and lifecycle passed.", flush=True)
    token = api("tokens", {"name": "AI", "days": 1, "hosts": [b["id"]]})["token"]
    assert [h["id"] for h in api("hosts", token=token)] == [b["id"]]
    api("workspaces", token=token, expected=403)
    api("tasks", {"target": a["id"], "command": "pwd"}, token=token, expected=403)
    pending = api("tasks", {"target": b["id"], "command": "pwd"}, token=token)
    api("workspaces/" + b["id"] + "/stop", {}, expected=409)
    print("Checking expiration while the Web service is offline…", flush=True)
    compose("stop", "aissh")
    scope = "label=io.aissh.workspace=" + b["id"]
    for _ in range(95):
        if not docker("volume", "ls", "-q", "--filter", scope):
            break
        time.sleep(1)
    for resource in ("container", "volume", "network"):
        assert not docker(resource, "ls", "-q", "--filter", scope, *(["-a"] if resource == "container" else []))
    compose("up", "-d", "--no-build", "--wait")
    login()
    assert api("tasks/" + str(pending["id"]))["state"] == "rejected"
    api("hosts", token=token, expected=401)
    history = api("events?kind=workspace&target=" + b["id"])
    assert any(v["owner"] == "system" and v["state"] == "success" for v in history)
    assert command(a["id"], "cat ~/proof") == "persistent"
    remove(a)
    assert not api("workspaces")["items"]
    print("AI grants, offline expiry, data retention and audit passed.")


def cleanup():
    # Only the randomly generated test project and resources bearing its
    # exact ownership label are in scope, even on partial startup.
    compose("stop")
    scope = "label=io.aissh.project=" + PROJECT
    for kind, flags in (("container", ["-a"]), ("network", []), ("volume", [])):
        ids = docker(kind, "ls", "-q", *flags, "--filter", scope).split()
        if ids:
            docker(kind, "rm", *(["-f"] if kind == "container" else []), *ids)
    compose("down", "--volumes")
    tag = PROJECT + "-aissh"
    if docker("image", "ls", "-q", tag):
        docker("image", "rm", tag)


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("Run this test with assertions enabled.")
    try:
        test()
    finally:
        cleanup()
