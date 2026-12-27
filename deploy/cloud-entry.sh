#!/bin/sh
set -eu
umask 077
unset AISSH_LISTEN AISSH_DATA
mkdir -p /run/sshd
# A managed shell sees only its own subdirectory of the channels volume.
# The original Compose shell keeps its existing key and home volumes.
keys=/keys
if [ "${AISSH_MANAGED:-}" = 1 ]; then
  if [ -z "${AISSH_WORKSPACE_ID:-}" ] || [ "$(cat /bridge/.workspace)" != "$AISSH_WORKSPACE_ID" ]; then
    echo "Invalid workspace channel mount" >&2
    exit 1
  fi
  keys=/bridge/keys
  mkdir -p "$keys"
fi
chmod 0700 "$keys"
if ! test -s "$keys/host"; then ssh-keygen -q -t ed25519 -N '' -f "$keys/host"; fi
if ! test -s /bridge/id; then ssh-keygen -q -t ed25519 -N '' -f /bridge/id; fi
cp "$keys/host.pub" /bridge/host.pub
chown 10001 /bridge/id
chmod 0400 /bridge/id
chmod 0644 /bridge/id.pub /bridge/host.pub
chmod 0711 /bridge
if [ "${AISSH_MANAGED:-}" = 1 ]; then
  # A Unix socket works even with Docker network mode "none". Only the
  # unprivileged Web service can use it, and SSH still authenticates both ends.
  rm -f /bridge/ssh.sock
  set -- /usr/sbin/sshd -D -e -f /etc/ssh/sshd_config -h "$keys/host" -o ListenAddress=127.0.0.1
  if [ "${AISSH_EXPIRES:-0}" -gt 0 ]; then
    remaining=$((AISSH_EXPIRES - $(date +%s)))
    [ "$remaining" -gt 0 ] || exit 0
    set -- timeout --kill-after=2 "$remaining" "$@"
  fi
  # Start listening only once sshd has successfully loaded its identity.
  (while ! test -s /run/sshd.pid; do sleep 0.05; done
   exec socat UNIX-LISTEN:/bridge/ssh.sock,fork,mode=0660,gid=10001 TCP4:127.0.0.1:2222) &
  exec "$@"
fi
exec /usr/sbin/sshd -D -e -f /etc/ssh/sshd_config -h "$keys/host"
