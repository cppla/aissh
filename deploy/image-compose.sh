#!/bin/sh
# Render a standalone Compose file for one prebuilt image, without build context.
set -eu
unset CDPATH
cd "$(dirname "$0")/.."
if [ "$#" -gt 1 ]; then
  echo 'Usage: sh deploy/image-compose.sh [image]' >&2
  exit 1
fi
image=${1-cppla/aissh:latest}
case "$image" in
  ''|-*|*[!a-zA-Z0-9._/:@-]*) echo 'Invalid image reference' >&2; exit 1 ;;
esac
printf 'x-aissh-image: &aissh-image "%s"\n' "$image"
sed -e '/^x-aissh-image:/d' -e '/^    build: \.[[:space:]]*$/d' -e '/^    pull_policy: never[[:space:]]*$/d' compose.yaml
