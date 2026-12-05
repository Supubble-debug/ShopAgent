#!/bin/bash
cd "$(dirname "$0")"
bash scripts/dev.sh start
result=$?
if [ "$result" -eq 0 ]; then open http://localhost:5173; fi
echo "按回车关闭此窗口。"
read -r
exit "$result"
