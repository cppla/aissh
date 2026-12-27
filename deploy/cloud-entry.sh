#!/bin/sh
set -eu
# The controller receives a read-only client identity and a public host pin.
umask 077
if ! test -s /keys/host; then ssh-keygen -q -t ed25519 -N '' -f /keys/host; fi
if ! test -s /bridge/id; then ssh-keygen -q -t ed25519 -N '' -f /bridge/id; fi
cp /keys/host.pub /bridge/host.pub
chown 10001 /bridge/id
chmod 0400 /bridge/id
chmod 0644 /bridge/id.pub /bridge/host.pub
chmod 0711 /bridge
chmod 0700 /keys
exec /usr/sbin/sshd -D -e -f /etc/ssh/sshd_config
