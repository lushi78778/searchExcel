#!/usr/bin/env bash
# 准备空数据目录，通过 Docker Compose 启动并等待健康检查通过。
set -euo pipefail
cd "$(dirname "$0")"
if ! command -v docker >/dev/null 2>&1; then
  echo '请先安装并打开 Docker Desktop，再运行本脚本。'
  exit 1
fi
if ! docker info >/dev/null 2>&1; then
  echo 'Docker 尚未就绪，请打开 Docker Desktop，等待启动完成后重试。'
  exit 1
fi
if [ -d data.db ]; then
  echo 'data.db 应是文件，目前是目录。请先备份并检查该目录，再修正名称后重试。'
  exit 1
fi
mkdir -p files
[ -e data.db ] || touch data.db
printf '正在启动搜表，首次运行需要下载镜像，请稍候…\n'
docker compose up -d --build --wait
printf '\n启动成功，请访问 http://127.0.0.1:8080\n停止服务：docker compose down\n'
case "$(uname -s)" in
 Darwin) open 'http://127.0.0.1:8080' || true ;;
 Linux) if command -v xdg-open >/dev/null 2>&1; then xdg-open 'http://127.0.0.1:8080' >/dev/null 2>&1 || true; fi ;;
esac
