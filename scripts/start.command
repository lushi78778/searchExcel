#!/usr/bin/env bash
cd "$(dirname "$0")" || exit 1
bash ./start.sh
result=$?
if [ "$result" -ne 0 ]; then
  printf '\n启动未完成，请根据上方提示处理。按回车关闭窗口。\n'
  read -r _
fi
exit "$result"
