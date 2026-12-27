#!/bin/sh
set -eu
cd "$(dirname "$0")"
docker compose version >/dev/null
docker image load -i images.tar
docker compose up --no-build --pull never -d --wait
echo 'AiSSH is listening on the server loopback interface.'
echo 'Run docker compose exec aissh aissh setup-code for first use.'
