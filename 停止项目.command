#!/bin/bash
cd "$(dirname "$0")"
bash scripts/dev.sh stop
echo "按回车关闭此窗口。"
read -r
