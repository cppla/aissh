#!/bin/sh
# Create an architecture-specific bundle from this checkout (no volumes or .env).
set -eu
cd "$(dirname "$0")/.."
docker compose -p aissh build
arch=$(docker image inspect --format '{{.Architecture}}' aissh-aissh:latest)
test "$arch" = "$(docker image inspect --format '{{.Architecture}}' aissh-cloud:latest)"
case "$arch" in arm64|amd64) ;; *) echo "Unsupported architecture: $arch" >&2; exit 1;; esac
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
dir="$stage/aissh"
mkdir -p dist "$dir"
web="aissh-offline-web:$arch"
cloud="aissh-offline-cloud:$arch"
docker tag aissh-aissh:latest "$web"
docker tag aissh-cloud:latest "$cloud"
docker image save "$web" "$cloud" -o "$dir/images.tar"
sed -e "s/^    build: \\.$/    image: $web/" \
    -e "s/^    build:$/    image: $cloud/" \
    -e '/^      context: /d' -e '/^      dockerfile: /d' compose.yaml > "$dir/compose.yaml"
cp deploy/offline.sh "$dir/start.sh"
cp deploy/OFFLINE.md "$dir/README.md"
cp LICENSE web/vendor/*.LICENSE "$dir/"
export COPYFILE_DISABLE=1 LC_ALL=C
tar --format=ustar -C "$stage" -czf "dist/aissh-linux-$arch.tar.gz" aissh
echo "dist/aissh-linux-$arch.tar.gz"
