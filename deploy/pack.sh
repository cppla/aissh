#!/bin/sh
# Create a single-image bundle from this checkout (no volumes or .env).
set -eu
unset CDPATH
cd "$(dirname "$0")/.."
if [ "$#" -gt 1 ]; then
  echo 'Usage: sh deploy/pack.sh [amd64|arm64|armv7]' >&2
  exit 1
fi
case "${1:-$(docker version --format '{{.Server.Arch}}')}" in
  arm64|aarch64) arch=arm64; platform=linux/arm64 ;;
  amd64|x86_64)  arch=amd64; platform=linux/amd64 ;;
  arm|armv7|arm/v7|armv7l) arch=armv7; platform=linux/arm/v7 ;;
  *) echo 'Specify amd64, arm64 or armv7.' >&2; exit 1 ;;
esac
mkdir -p dist
stage=$(mktemp -d dist/.pack.XXXXXXXXXXXX)
trap 'rm -rf "$stage"' EXIT
dir="$stage/aissh"
mkdir "$dir"
# Managers resolve this tag again when creating or rebuilding a workspace.
# Loading another bundle on the same Docker host must not move it.
image="aissh-offline:$arch-${stage##*.}"
sh deploy/image-compose.sh "$image" > "$dir/compose.yaml"
docker compose -p aisshcheck -f "$dir/compose.yaml" config --quiet
docker buildx build --platform "$platform" --tag "$image" \
  --output "type=docker,dest=$dir/images.tar" .
if [ ! -s "$dir/images.tar" ]; then
  echo '未导出镜像，请检查 Buildx 构建结果。' >&2
  exit 1
fi
# Bind the startup checks to this export without adding another file to copy.
checksum=$(LC_ALL=C cksum < "$dir/images.tar")
sed -e "s|@BUNDLE_IMAGE@|$image|" -e "s|@BUNDLE_CKSUM@|$checksum|" deploy/offline.sh > "$dir/start.sh"
chmod 0755 "$dir/start.sh"
cp deploy/OFFLINE.md "$dir/README.md"
cp LICENSE web/vendor/*.LICENSE "$dir/"
export COPYFILE_DISABLE=1 LC_ALL=C
tar --format=ustar -czf "$stage/archive.tar.gz" -C "$stage" aissh
mv "$stage/archive.tar.gz" "dist/aissh-linux-$arch.tar.gz"
echo "dist/aissh-linux-$arch.tar.gz"
