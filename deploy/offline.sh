#!/bin/sh
set -eu
cd "$(dirname "$0")"
if ! docker compose version >/dev/null 2>&1; then
  echo '需要 Docker Compose v2 或更新版本。请安装 Docker Compose 插件后重试。' >&2
  exit 1
fi
version=$(docker version --format '{{.Server.APIVersion}}')
if ! awk -v version="$version" 'BEGIN { split(version, v, "."); exit !(v[1] > 1 || (v[1] == 1 && v[2] >= 45)) }'; then
  echo '多工作空间需要 Docker Engine 26 或更新版本（API 1.45）。' >&2
  exit 1
fi
docker compose config --quiet
docker image load -i images.tar
docker compose up --no-build --pull never -d --wait
if ! address=$(docker compose port aissh 8080) || [ -z "$address" ]; then
  echo '无法获取 AiSSH 的端口映射，请运行 docker compose ps 检查服务状态。' >&2
  exit 1
fi
printf 'AiSSH 已启动，服务端地址为 http://%s/\n' "$address"
if docker compose exec -T aissh test -e /data/setup-code; then
  echo '首次使用请执行 docker compose exec aissh aissh setup-code 获取一次性初始化码。'
fi
