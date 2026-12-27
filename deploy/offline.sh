#!/bin/sh
set -eu
unset CDPATH
cd "$(dirname "$0")"
# An old COMPOSE_FILE or compose.override.yaml may select different images.
compose() {
  docker compose -f compose.yaml "$@"
}
if ! docker compose up --help 2>/dev/null | awk '
  $1 == "--wait" { waitFlag = 1 }
  $1 == "--pull" { pullFlag = 1 }
  END { exit !(waitFlag && pullFlag) }
'; then
  echo '请安装或更新 Docker Compose 插件，需要支持 up --wait --pull never。' >&2
  exit 1
fi
version=$(docker version --format '{{.Server.APIVersion}}')
if ! awk -v version="$version" 'BEGIN {
  if (version !~ /^[0-9]+\.[0-9]+$/) exit 1
  split(version, v, ".")
  exit !(v[1] > 1 || (v[1] == 1 && v[2] >= 45))
}'; then
  echo '多工作空间需要 Docker Engine 26 或更新版本（API 1.45）。' >&2
  exit 1
fi
# The previous tag may still exist locally and silently start an old release.
images=$(compose config --images)
if [ "$(printf '%s\n' "$images" | sort -u)" != '@BUNDLE_IMAGE@' ] ||
   [ ! -s images.tar ] || [ "$(LC_ALL=C cksum < images.tar)" != '@BUNDLE_CKSUM@' ]; then
  echo '离线文件不完整或版本不匹配，请从同一个离线包重新解压 compose.yaml、images.tar 和 start.sh。' >&2
  exit 1
fi
docker image load -i images.tar
compose up --no-build --pull never -d --wait
origin=$(compose exec -T aissh printenv AISSH_ORIGIN)
if [ -n "$origin" ]; then
  printf 'AiSSH 已启动，访问地址为 %s\n' "$origin"
elif address=$(compose port aissh 8080) && [ -n "$address" ]; then
  printf 'AiSSH 已启动，服务端地址为 http://%s/\n' "$address"
else
  echo '无法获取 AiSSH 的端口映射，请运行 docker compose -f compose.yaml ps 检查服务状态。' >&2
  exit 1
fi
if compose exec -T aissh test -e /data/setup-code; then
  echo '首次使用请执行 docker compose -f compose.yaml exec aissh aissh setup-code 获取一次性初始化码。'
fi
