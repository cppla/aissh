#!/usr/bin/env python3
"""Live single-container test. Only the randomly named fixtures are removed."""
import http.cookiejar
import importlib.util
import io
import json
import os
import secrets
import ssl
import subprocess
import tarfile
import tempfile
import time
import urllib.request
from pathlib import Path

# Share the existing API client without booting a Compose project.
spec = importlib.util.spec_from_file_location("workspace_tests", Path(__file__).with_name("test-workspaces.py"))
t = importlib.util.module_from_spec(spec)
spec.loader.exec_module(t)
api, command, docker = t.api, t.command, t.docker
NAME = "aisshsolo" + secrets.token_hex(6)
SSH = NAME + "-target"
FIXTURE = NAME + "-fixture"
IMAGE = os.environ.get("AISSH_TEST_IMAGE") or NAME + ":test"
ORIGIN = "https://127.0.0.1:8443"


class DirectTLS(urllib.request.HTTPSHandler):
    """Use Docker's random loopback mapping, preserving the public Host."""
    def https_open(self, req):
        req.add_unredirected_header("Host", req.host)
        req.host = self.address
        return super().https_open(req)


def fixtures(tmp):
    if not os.environ.get("AISSH_TEST_IMAGE"):
        docker("build", "-t", IMAGE, ".")
    docker("network", "create", NAME)
    docker("volume", "create", FIXTURE)
    # Use a disposable location in the daemon's Linux filesystem, including
    # on Docker Desktop. The AiSSH container itself gets two bind mounts.
    base = docker("volume", "inspect", "-f", "{{.Mountpoint}}", FIXTURE)
    (tmp / "test.cnf").write_text("""[req]
distinguished_name=dn
x509_extensions=v3
prompt=no
[dn]
CN=localhost
[v3]
subjectAltName=DNS:localhost,IP:127.0.0.1
basicConstraints=CA:TRUE
keyUsage=critical,keyCertSign,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
""")
    subprocess.run(["openssl", "req", "-x509", "-nodes", "-newkey", "rsa:2048", "-days", "2",
                    "-config", "test.cnf", "-keyout", "server.key", "-out", "server.pem"],
                   cwd=tmp, check=True, capture_output=True)
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w") as tar:
        for path in tmp.glob("server.*"):
            tar.add(path, arcname=path.name)
    subprocess.run(["docker", "run", "--rm", "-i", "--network", "none", "-v", FIXTURE + ":/site",
                    "--entrypoint", "sh", IMAGE, "-ec", "mkdir /site/config /site/admin /site/ssl; cd /site/ssl; "
                    "tar xf -; chown 0:0 server.*; chmod 600 server.key; chmod 644 server.pem"],
                   input=buf.getvalue(), check=True)
    docker("run", "-d", "--name", SSH, "--network", NAME, "--network-alias", "target",
           "--security-opt=no-new-privileges:true", IMAGE, "cloud")
    return base


def start(base, tmp, first=False):
    docker("run", "-d", "--name", NAME, "--hostname", "aissh", "--network", NAME,
           "--read-only", "--tmpfs", "/run:rw,noexec,nosuid,nodev,mode=755,size=128m",
           "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,mode=1777,size=32m",
           "--security-opt=no-new-privileges:true", "-p", "127.0.0.1::8443", "-e",
           "AISSH_ORIGIN=" + ORIGIN, "-e", "TZ=Asia/Shanghai", "-v", base + "/config:/config",
           "-v", base + "/ssl:/ssl:ro", IMAGE)
    state = json.loads(docker("inspect", NAME))[0]
    assert not state["HostConfig"]["Privileged"] and state["HostConfig"]["ReadonlyRootfs"]
    mounts = {m["Destination"]: m for m in state["Mounts"] if m["Type"] != "tmpfs"}
    assert set(mounts) == {"/config", "/ssl"} and not mounts["/ssl"]["RW"]
    assert all(m["Type"] == "bind" for m in mounts.values())
    session = connect(tmp, "8443", ORIGIN)
    assert session["standalone"] and session["setup"] == first and not session["loggedIn"]
    assert not session["usernameRequired"]
    api("hosts", expected=401)
    login = {"password": t.PASSWORD}
    if first:
        login["setup"] = docker("exec", NAME, "aissh", "setup-code")
    api("login", login)
    assert api("workspaces")["standalone"]


def https_client(tmp, container_port, *handlers):
    tls = DirectTLS(context=ssl.create_default_context(cafile=str(tmp / "server.pem")))
    tls.address = docker("port", NAME, container_port)
    assert tls.address.startswith("127.0.0.1:")
    return urllib.request.build_opener(urllib.request.ProxyHandler({}), tls, *handlers)


def connect(tmp, container_port, origin):
    t.origin = origin
    cookies = urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar())
    t.CLIENT = https_client(tmp, container_port, cookies)
    for _ in range(60):
        try:
            return api("session")
        except (ConnectionError, urllib.error.URLError):
            time.sleep(.2)
    raise RuntimeError("HTTPS did not become ready")


def check_admin(base, tmp):
    origin = "https://127.0.0.1:8444"
    initial, changed = secrets.token_urlsafe(22), secrets.token_urlsafe(22)
    for first in (True, False):
        # Reproduce both first-boot crash points in the disposable mount.
        # Before commit, only staging data exists. After commit, the home
        # still needs its final rename and the original identity must survive.
        docker("run", "--rm", "--network", "none", "-v", FIXTURE + ":/site",
               "--entrypoint", "sh", IMAGE, "-ec", "cd /site/admin; " + (
                   "mkdir -p private/.creating-cloud workspaces/.creating-cloud; "
                   "echo partial > private/.creating-cloud/host" if first else
                   "mv workspaces/cloud workspaces/.creating-cloud"))
        # Docker receives the value via its environment, not the command line.
        subprocess.run(["docker", "run", "-d", "--name", NAME, "--hostname", "aissh",
                        "--read-only", "--tmpfs", "/run:rw,noexec,nosuid,nodev,size=128m,mode=755",
                        "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=32m,mode=1777",
                        "--security-opt=no-new-privileges:true", "-p", "127.0.0.1::80",
                        "-e", "USER=root", "-e", "PASSWORD", "-e", "AISSH_ORIGIN=" + origin,
                        "-v", base + "/admin:/config", "-v", base + "/ssl:/ssl:ro", IMAGE],
                       env=dict(os.environ, PASSWORD=initial), check=True, stdout=subprocess.DEVNULL)
        session = connect(tmp, "80", origin)
        assert session["usernameRequired"] and not session["setup"] and "username" not in session
        docker("exec", NAME, "test", "!", "-e", "/config/data/setup-code")
        password = initial if first else changed
        api("login", {"password": password}, expected=401)
        api("login", {"username": "admin", "password": password}, expected=401)
        if not first:
            api("login", {"username": "root", "password": initial}, expected=401)
        api("login", {"username": "root", "password": password})
        assert api("session")["username"] == "root"
        fingerprint = next(h["fingerprint"] for h in api("hosts") if h["id"] == "cloud")
        if first:
            original = fingerprint
        else:
            assert fingerprint == original
        docker("exec", NAME, "sh", "-ec", "test ! -e /config/private/.creating-cloud; "
               "test ! -e /config/workspaces/.creating-cloud; test -s /config/workspaces/cloud/.bashrc")
        assert command("cloud", 'test -z "${PASSWORD+x}" && echo "$USER-$(id -u)"') == "ws0-20000"
        if first:
            api("password", {"current": initial, "password": changed})
            api("hosts", expected=401)
        logs = subprocess.check_output(["docker", "logs", NAME], text=True, stderr=subprocess.STDOUT)
        assert initial not in logs and changed not in logs
        stop()
    log = docker("run", "--rm", "--network", "none", "-v", FIXTURE + ":/site:ro",
                 "--entrypoint", "sh", IMAGE, "-ec", "cat /site/admin/logs/audit-*.jsonl")
    assert initial not in log and changed not in log
    events = [json.loads(line) for line in log.splitlines()]
    assert sum(e["source"] == "Docker" for e in events) == 1
    assert any(e["kind"] == "task" and e["actor"] == "root" for e in events)
    print("HTTPS on 80, Docker account, shell isolation, password change and recreation passed.", flush=True)


def stop():
    docker("stop", "-t", "15", NAME)
    docker("rm", NAME)


def rejected(options, reason):
    p = subprocess.run(["docker", "run", "--rm", "--name", NAME + "-invalid",
                        "--network", "none", *options, IMAGE], text=True, timeout=12,
                       stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    assert p.returncode != 0 and reason in p.stdout, reason


def client(token, *args):
    # The test credentials exist only inside this isolated fixture. Keep
    # them off docker's command line, logs and the project filesystem.
    cmd = ["docker", "exec", "-i", "--user", "10001:10001",
           "-e", "AISSH_URL=" + ORIGIN, "-e", "SSL_CERT_FILE=/ssl/server.pem", NAME,
           "sh", "-ec", 'read -r AISSH_TOKEN; export AISSH_TOKEN; exec aissh "$@"', "client", *args]
    return subprocess.check_output(cmd, input=token + "\n", text=True, timeout=20)


def check_mcp(tmp, token, target):
    # Reuse the fixture certificate and port mapping without the admin cookie jar.
    opener = https_client(tmp, "8443")
    protocol = "2025-06-18"
    headers = {"Origin": ORIGIN, "Authorization": "Bearer " + token,
               "Content-Type": "application/json", "Accept": "application/json, text/event-stream"}
    seq = 0

    def request(method, params):
        nonlocal seq
        rpc = dict(jsonrpc="2.0", method=method, params=params)
        if method != "notifications/initialized":
            seq += 1
            rpc["id"] = seq
        req = urllib.request.Request(ORIGIN + "/mcp", json.dumps(rpc).encode(), headers)
        with opener.open(req, timeout=15) as response:
            assert "Mcp-Session-Id" not in response.headers and "Set-Cookie" not in response.headers
            if "id" not in rpc:
                assert response.status == 202 and not response.read(), method
                return
            assert response.status == 200 and response.headers.get_content_type() == "application/json", method
            reply = json.load(response)
        assert reply.get("jsonrpc") == "2.0" and reply.get("id") == seq and "result" in reply, method
        return reply["result"]

    def call(name, **args):
        result = request("tools/call", dict(name=name, arguments=args))
        assert not result.get("isError"), name
        text = result["content"][0]["text"]
        assert json.loads(text) == result["structuredContent"]
        assert len(text.encode()) < 18000
        return result["structuredContent"]

    init = request("initialize", dict(protocolVersion=protocol, capabilities={},
                                     clientInfo=dict(name="smoke", version="1")))
    assert init["protocolVersion"] == protocol and init["serverInfo"]["name"] == "aissh"
    headers["MCP-Protocol-Version"] = init["protocolVersion"]
    assert client(token, "version").strip() == "AiSSH " + init["serverInfo"]["version"]
    request("notifications/initialized", {})
    tools = request("tools/list", {})["tools"]
    assert len(tools) == 6
    assert {tool["name"] for tool in tools} == {"list_hosts", "get_host_info", "run_command", "list_tasks", "get_task", "cancel_task"}
    assert [h["id"] for h in call("list_hosts")["hosts"]] == [target]
    assert [h["id"] for h in call("list_hosts", query="DEV")["hosts"]] == [target]
    assert call("list_hosts", query="Temporary")["hosts"] == []
    job = call("run_command", target=target, command="printf mcp-ok")
    assert job["source"] == "MCP" and job["target"] == target

    # Read every output page through separate HTTPS requests.
    args = dict(target=target, command='python3 -c "print(chr(0x4e2d)*17201)"',
                request_id="fixture-" + secrets.token_hex(12))
    number = call("run_command", **args)["id"]
    assert call("run_command", **args)["id"] == number
    output = bytearray()
    for _ in range(100):
        page = call("get_task", id=number, offset=len(output))
        if page["state"] in ("queued", "running"):
            time.sleep(.1)
            continue
        assert page["state"] == "success" and page["code"] == 0
        output.extend(page["output"].encode())
        if "next_offset" not in page:
            break
        assert page["next_offset"] == len(output)
    assert output.decode() == "中" * 17201 + "\n"
    assert call("list_tasks", before=number)["tasks"][0]["id"] == job["id"]
    active = call("run_command", target=target, command="exec sleep 15")["id"]
    for _ in range(2):
        response = call("cancel_task", id=active)
        assert response["id"] == active and response["state"] in ("canceling", "canceled")
    for _ in range(60):
        state = call("get_task", id=active)["state"]
        if state == "canceled":
            break
        assert state == "canceling"
        time.sleep(.1)
    assert state == "canceled"
    matches = call("list_tasks", target=target, state="canceled", query="exec sleep")
    assert [t["id"] for t in matches["tasks"]] == [active]
    print("Remote MCP task and cancel retries, UTF-8 output pages and history cursor passed.", flush=True)
    return active


def check_tools():
    t.check_tools()
    assert command("cloud", """test -n "$(head -c 1 /proc/cpuinfo)" && cat /proc/cpuinfo >/dev/null &&
    free -m >/dev/null && uptime >/dev/null && lscpu >/dev/null && echo ok""") == "ok"
    # Use only loopback and the private test network.
    assert command("cloud", "ping -c1 -W2 127.0.0.1 >/dev/null && echo ok") == "ok"
    assert "127.0.0.1" in command("cloud", "ip -br addr show")
    assert "127.0.0.1" in command("cloud", "ip -4 addr show")
    assert command("cloud", "hostname") == "aissh"
    assert command("cloud", "hostname -I")
    interface = command("cloud", "ifconfig lo")
    assert "127.0.0.1" in interface and "Permission denied" not in interface
    assert command("cloud", "dig +short target")
    assert command("cloud", "nc -zw2 target 2222 >/dev/null 2>&1 && echo ok") == "ok"
    # An outbound connection must not grant a shared-container listener.
    assert command("cloud", """msg=$(LC_ALL=C timeout 2 nc -l 127.0.0.1 23456 2>&1)
test "$?" = 1 && echo "$msg" | grep -q 'Operation not permitted' && echo blocked""") == "blocked"
    assert "/config" in command("cloud", "df -h")
    for invocation, mount in (("df -h .", "/config"), ('df -Th "$TMPDIR"', "/run"), ("df -i /tmp", "/tmp")):
        disk = command("cloud", invocation)
        assert len(disk.splitlines()) == 2 and disk.endswith(" " + mount), disk
    # ssh -G evaluates the per-user client configuration without connecting.
    assert command("cloud", """mkdir -m 700 -p ~/.ssh &&
printf 'Host test-alias\\n  Port 28022\\n' > ~/.ssh/config &&
ssh -G test-alias 2>/dev/null | grep '^port '""") == "port 28022"
    assert command("cloud", "top -bn1 | grep -c COMMAND") == "1"
    assert command("cloud", "top -b -n 2 -d 0.1 | grep -c COMMAND") == "2"
    assert command("cloud", "ps aux | grep -c COMMAND & ps aux | grep -c COMMAND & wait") == "1\n1"
    print("Debian shell, CPU information, network, disk and scoped process reports passed.", flush=True)


def run(tmp):
    base = fixtures(tmp)
    config = ["-v", base + "/config:/config"]
    cert = ["-v", base + "/ssl:/ssl:ro"]
    rejected(cert, "/config")
    rejected(config, "/ssl:ro")
    rejected(config + cert + ["-e", "AISSH_ORIGIN=https://mismatch.invalid"], "域名不符")
    check_admin(base, tmp)
    start(base, tmp, first=True)
    rejected(config + cert + ["-e", "AISSH_ORIGIN=" + ORIGIN], "正在使用")
    host = dict(name="SSH fixture", address="target", port=2222, user="shell", auth="key")
    pin = docker("exec", SSH, "ssh-keygen", "-lf", "/keys/host.pub").split()[1]
    assert api("hosts/fingerprint", host)["fingerprint"] == pin
    key = docker("exec", SSH, "cat", "/bridge/id") + "\n"
    remote = api("hosts", dict(host, fingerprint=pin, secret=key))["id"]
    assert command(remote, "echo ssh-persist") == "ssh-persist"
    print("HTTPS, initialization, private host login and pinned SSH passed.", flush=True)
    check_tools()
    if os.environ.get("AISSH_TEST_PTY"):
        address = docker("port", NAME, "8443")
        t.check_terminal(address, tmp / "server.pem")
        command("cloud", "cp ~/.bashrc ~/.bashrc.fixture")
        try:
            command("cloud", "printf '\\nunset PS0 PROMPT_COMMAND; set -u\\n' >> ~/.bashrc")
            t.check_terminal(address, tmp / "server.pem")
            command("cloud", "printf '\\nHISTSIZE=0\\n' >> ~/.bashrc")
            t.check_terminal(address, tmp / "server.pem", output_only=True)
        finally:
            command("cloud", "mv ~/.bashrc.fixture ~/.bashrc")

    default = next(h for h in api("hosts") if h["id"] == "cloud")
    assert command("cloud", "echo default > ~/proof; id -u") == "20000"
    dev = api("workspaces", {"name": "Dev", "mode": "persistent", "memory": 4096})
    other = api("workspaces", {"name": "Temporary", "mode": "temporary", "ttlMinutes": 1, "network": True})
    a, b = dev["id"], other["id"]
    assert dev["fingerprint"] != other["fingerprint"]
    assert command(a, "echo dev > ~/proof; id -u") == "20001"
    assert command(a, 'test ! -e ~/.ssh/config && test "$(realpath ~ws1)" = "$HOME" && echo ok') == "ok"
    assert int(command(a, "ulimit -v")) in (4194303, 4194304)
    assert command(b, "test ! -f ~/proof && id -u") == "20002"
    assert command(b, 'python3 -c "import socket; socket.socket(); print(1)"') == "1"
    assert command(b, "ping -c1 -W2 target >/dev/null && echo ok") == "ok"
    assert command(a, """if ping -c1 -W1 127.0.0.1 >/dev/null 2>&1 || ip addr >/dev/null 2>&1 ||
    hostname -I >/dev/null 2>&1 || ifconfig >/dev/null 2>&1; then
    exit 1
fi
echo offline""") == "offline"
    for invocation in ("ps aux", "ps -ef", "top -bn1"):
        output = command(a, invocation)
        assert "ws1" in output and "ws0" not in output and "ws2" not in output and "aissh" not in output
    assert command(a, """python3 - <<'PY'
import socket
try:
    socket.socket()
except PermissionError:
    print("offline")
PY""") == "offline"
    # Check actual opens, not just file modes. No secret bytes are returned.
    assert command(a, """for p in /config/data/aissh.db /config/data/master.key /config/logs/aissh.log \
/ssl/server.key /run/aissh/channels/cloud/id /config/workspaces/cloud/proof /proc/1/cmdline; do
  if head -c 1 "$p" >/dev/null 2>&1; then exit 1; fi
done; echo isolated""") == "isolated"
    for op in ("restart", "rebuild", "stop", "start"):
        item = api("workspaces/" + a + "/" + op, {})
        assert item["fingerprint"] == dev["fingerprint"]
        if op == "stop":
            api("tasks", {"target": a, "command": "pwd"}, expected=409)
        else:
            assert command(a, "cat ~/proof") == "dev"
    print("Persistent and temporary accounts, network policy and lifecycle passed.", flush=True)
    token = api("tokens", dict(name="CLI", hosts=[a], auto=True, days=1))["token"]
    limited = api("tokens", dict(name="Temp", hosts=[b], days=1))["token"]
    for grant, mode in ((token, "自动执行"), (limited, "逐条审批")):
        report = client(grant, "doctor")
        assert "功能匹配" in report and mode in report and grant not in report
    assert [x["id"] for x in json.loads(client(token, "hosts", "-q", "dev"))] == [a]
    print("Read-only connection checks and scoped host filters passed.", flush=True)
    assert [x["id"] for x in json.loads(client(token, "hosts"))] == [a]
    ran = json.loads(client(token, "run", a, "printf cli-ok"))
    assert ran["source"] == "CLI"
    canceled = check_mcp(tmp, token, a)
    api("workspaces", token=token, expected=403)
    api("tasks", {"target": remote, "command": "pwd"}, token=token, expected=403)
    pending = api("tasks", {"target": b, "command": "pwd"}, token=limited)
    marker = secrets.token_hex(16)
    assert command(remote, "TOKEN=" + marker + " echo redacted") == "redacted"
    print("Scoped CLI and MCP access passed. Removing and recreating the container…", flush=True)
    stop()
    start(base, tmp)
    hosts = {h["id"]: h for h in api("hosts")}
    for h in (default, dev, other):
        assert h["fingerprint"] == hosts[h["id"]]["fingerprint"]
    assert command("cloud", "cat ~/proof") == "default"
    assert command(a, "cat ~/proof", token=token) == "dev"
    retry = json.loads(client(token, "cancel", str(canceled)))
    assert retry["id"] == canceled and retry["state"] == "canceled"
    found = json.loads(client(token, "tasks", "-target", "Dev", "-state", "已取消", "-q", "#" + str(canceled)))
    assert [v["id"] for v in found] == [canceled]
    assert command(remote, "echo ssh-after-recreate") == "ssh-after-recreate"
    assert api("tasks/" + str(ran["id"]), token=token)["output"] == "cli-ok"
    query = "?q=%23" + str(ran["id"])
    for endpoint in ("tasks", "events"):
        assert [event["id"] for event in api(endpoint + query)] == [ran["id"]]
    assert api("export" + query)["id"] == ran["id"]
    print("Passwords, scoped grants, SSH credentials, host pins, work files and history survived.", flush=True)
    # Lose the container in the middle of a task. Nothing should resubmit it.
    once = api("tasks", {"target": a, "command": "echo called >> ~/once; sleep 60"})
    docker("exec", NAME, "sh", "-ec",
           "for n in $(seq 1 50); do test ! -s /config/workspaces/" + a +
           "/once || exit 0; sleep .1; done; exit 1")
    docker("kill", NAME)
    docker("rm", NAME)
    start(base, tmp)
    assert api("tasks/" + str(once["id"]))["state"] == "interrupted"
    assert command(a, "cat ~/once") == "called"
    print("Crash recovery did not repeat an accepted command.", flush=True)
    for _ in range(85):
        if not any(v["id"] == b for v in api("workspaces")["items"]):
            break
        time.sleep(1)
    api("hosts", token=limited, expected=401)
    assert api("tasks/" + str(pending["id"]))["state"] == "rejected"
    assert api("events?kind=workspace&target=" + b)
    stop()
    # Read only the host-side mirror after the application has been removed.
    raw = docker("run", "--rm", "--network", "none", "-v", FIXTURE + ":/site:ro",
                 "--entrypoint", "sh", IMAGE, "-ec", "cd /site/config; test -s data/aissh.db; "
                 "test -s data/master.key; test -s logs/aissh.log; test -s private/manager.log; "
                 "test ! -e workspaces/" + b + "; test -f workspaces/" + a + "/proof; cat logs/audit-*.jsonl")
    assert not any(x in raw for x in [marker, token, limited, t.PASSWORD, "BEGIN OPENSSH PRIVATE KEY"])
    lines = [json.loads(line) for line in raw.splitlines()]
    assert any(v["kind"] == "login" and v["state"] == "success" for v in lines)
    assert any(v["kind"] == "ssh" and v.get("target") == remote for v in lines)
    assert any(v.get("command") == "echo ssh-persist" and v["host"] == "SSH fixture · shell@target:2222"
               and v.get("exit_code") == 0 for v in lines)
    for source in ("CLI", "MCP"):
        # The submitter and the SSH login must stay linked even after the
        # container and the web session used to read the records are gone.
        task, = [v for v in lines if v.get("command") == "printf " + source.lower() + "-ok"
                 and v["source"] == source and v["state"] == "success"]
        login, = [v for v in lines if v.get("parent") == task["id"] and v["kind"] == "ssh"
                  and v["state"] == "success"]
        assert task["ip"] and login["ip"] == task["ip"] and login["source"] == source
        assert login["target"] == task["target"] == a and login["owner"] == task["owner"]
    decision, = [v for v in lines if v.get("parent") == canceled and v["kind"] == "access"]
    assert decision["source"] == "MCP" and decision["state"] == "success"
    assert any(v["id"] == once["id"] and v["state"] == "interrupted" for v in lines)
    assert [v["seq"] for v in lines] == list(range(1, len(lines) + 1))
    assert any(v.get("target") == b and v["owner"] == "system" for v in lines)
    print("Expiry, cleanup, audit sequencing, target hostname, command and redaction passed.", flush=True)


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("Run this test with assertions enabled.")
    try:
        with tempfile.TemporaryDirectory() as tmp:
            run(Path(tmp))
    except Exception:
        subprocess.run(["docker", "logs", "--tail", "15", NAME], check=False)
        raise
    finally:
        for args in (["rm", "-f", NAME, SSH, NAME + "-invalid"], ["network", "rm", NAME], ["volume", "rm", FIXTURE]):
            subprocess.run(["docker", *args], capture_output=True)
        if not os.environ.get("AISSH_TEST_IMAGE"):
            subprocess.run(["docker", "image", "rm", IMAGE], capture_output=True)
