#!/usr/bin/env bash
# 原生启动入口：使用发布包程序，或开发者通过 make build 生成的程序。
set -euo pipefail
cd "$(dirname "$0")/.."

if [ -x ./searchExcel ]; then
  exec ./searchExcel
fi
if [ -x ./build/searchExcel ]; then
  exec ./build/searchExcel
fi

echo '未找到搜表程序。请下载对应系统的原生程序包，解压后运行包内的启动脚本。'
echo '源码开发者可先执行 make build，再运行本脚本。'
exit 1
