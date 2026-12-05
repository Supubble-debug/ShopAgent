#!/bin/bash
# Project-local Apple Silicon setup. No sudo, Homebrew, Docker, or shell-profile edits.
set -euo pipefail
cd "$(dirname "$0")/.."
SHOP_ROOT="$PWD"
TOOLS="$SHOP_ROOT/.local/tools"
DOWNLOADS="$SHOP_ROOT/.local/downloads"
DATA="$SHOP_ROOT/.local/data"
mkdir -p "$TOOLS" "$DOWNLOADS" "$DATA" .local/logs .local/run .local/cache
if [ "$(uname -s)-$(uname -m)" != Darwin-arm64 ]; then
  echo "此安装脚本适用于 Apple Silicon Mac。" >&2
  exit 1
fi

checksum() {
  if [ "$3" = md5 ]; then
    [ "$(md5 -q "$1")" = "$2" ]
  else
    [ "$(shasum -a 256 "$1" | awk '{print $1}')" = "$2" ]
  fi
}

fetch() {
  local file="$1" url="$2" expected="$3" algorithm="${4:-sha256}"
  if [ -f "$file" ] && checksum "$file" "$expected" "$algorithm"; then
    echo "已校验：$(basename "$file")"
    return
  fi
  # Set HTTPS_PROXY yourself if your network needs one; no proxy settings are changed here.
  curl -fL --retry 3 --connect-timeout 20 --max-time 1800 "$url" -o "$file.part"
  checksum "$file.part" "$expected" "$algorithm" || { echo "校验失败：$file" >&2; exit 1; }
  mv "$file.part" "$file"
}

fetch "$DOWNLOADS/go.tar.gz" 'https://go.dev/dl/go1.27.3.darwin-arm64.tar.gz' \
  dd3908cf20959d798c1e06ebe5b72213f0505ce01373b40ce3110975a6cd99c2
fetch "$DOWNLOADS/node.tar.gz" 'https://nodejs.org/dist/v24.22.1/node-v24.22.1-darwin-arm64.tar.gz' \
  89c682593d76cd44233fa53b1563264e7de9cbb189cad169135c5b4fadfbc0a7
fetch "$DOWNLOADS/mysql.tar.gz" 'https://cdn.mysql.com/Downloads/MySQL-8.4/mysql-8.4.13-macos15-arm64.tar.gz' \
  73926da59774274b5cdfe78cd2150840 md5
fetch "$DOWNLOADS/java.tar.gz" 'https://github.com/adoptium/temurin17-binaries/releases/download/jdk-17.0.21%2B9/OpenJDK17U-jre_aarch64_mac_hotspot_17.0.21_9.tar.gz' \
  a5ab5bacd6e719d5a5570580ed14dceb2ed532208a39af927906b9742da1745e
fetch "$DOWNLOADS/nacos.tar.gz" 'https://github.com/alibaba/nacos/releases/download/2.3.2/nacos-server-2.3.2.tar.gz' \
  70914c8f36e27aa5b8b6f186374002d6 md5
fetch "$TOOLS/minio" 'https://github.com/minio/minio/releases/download/RELEASE.2025-04-22T22-12-26Z/minio.darwin-arm64.RELEASE.2025-04-22T22-12-26Z' \
  bbdcbdd30118b478a6fe6f701264ea1139c11acd4aba5ddd7c4f1e5e8893b1ba

for item in 'go:go/bin/go' 'node:node-v24.22.1-darwin-arm64/bin/node' \
  'mysql:mysql-8.4.13-macos15-arm64/bin/mysqld' \
  'java:jdk-17.0.21+9-jre/Contents/Home/bin/java' 'nacos:nacos/target/nacos-server.jar'; do
  archive="${item%%:*}"
  target="${item#*:}"
  if [ ! -f "$TOOLS/$target" ]; then tar -xzf "$DOWNLOADS/$archive.tar.gz" -C "$TOOLS"; fi
done
[ -e "$TOOLS/node" ] || ln -s node-v24.22.1-darwin-arm64 "$TOOLS/node"
[ -e "$TOOLS/mysql" ] || ln -s mysql-8.4.13-macos15-arm64 "$TOOLS/mysql"
[ -e "$TOOLS/java" ] || ln -s jdk-17.0.21+9-jre/Contents/Home "$TOOLS/java"
chmod +x "$TOOLS/minio" scripts/*.sh ./*.command

# Keep Nacos' embedded Derby database and logs with the other local state.
for item in data logs; do
  destination="$DATA/nacos"
  if [ "$item" = logs ]; then destination="$SHOP_ROOT/.local/logs/nacos"; fi
  if [ ! -L "$TOOLS/nacos/$item" ]; then
    if [ -d "$TOOLS/nacos/$item" ]; then
      if [ -e "$destination" ]; then
        echo "Nacos $destination 已存在，请手动检查，避免覆盖数据。" >&2
        exit 1
      fi
      mv "$TOOLS/nacos/$item" "$destination"
    else
      mkdir -p "$destination"
    fi
    ln -s "$destination" "$TOOLS/nacos/$item"
  fi
done

umask 077
if [ ! -f .env.local ]; then
  db_password=$(openssl rand -hex 24)
  root_password=$(openssl rand -hex 24)
  minio_password=$(openssl rand -hex 24)
  cat >.env.local <<EOF
# Local development only. Do not commit this file or share its credentials.
APP_ENV=development
API_ADDR=127.0.0.1:8080
MYSQL_DSN='shopagent:$db_password@tcp(127.0.0.1:3306)/xzxg_shop?parseTime=true&loc=Local'
NACOS_ADDR=http://127.0.0.1:8848
BOOTSTRAP_VECTOR_INDEX=false
MINIO_ROOT_USER=shopagent
MINIO_ROOT_PASSWORD=$minio_password
DASHSCOPE_API_KEY=
AI_BASE_URL=https://dashscope.aliyuncs.com/compatible-mode/v1
AI_SMALL_MODEL=qwen3.5-flash
AI_LARGE_MODEL=qwen3.8-flash
EOF
  cat >.local/mysql-bootstrap.sql <<EOF
ALTER USER 'root'@'localhost' IDENTIFIED BY '$root_password';
CREATE DATABASE IF NOT EXISTS xzxg_shop CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;
CREATE USER IF NOT EXISTS 'shopagent'@'localhost' IDENTIFIED BY '$db_password';
GRANT ALL PRIVILEGES ON xzxg_shop.* TO 'shopagent'@'localhost';
EOF
  cat >.local/mysql-client.cnf <<EOF
[client]
user=root
password=$root_password
socket=$SHOP_ROOT/.local/run/mysql.sock
EOF
  chmod 600 .env.local .local/mysql-bootstrap.sql .local/mysql-client.cnf
fi
if [ ! -d "$DATA/mysql/mysql" ]; then
  "$TOOLS/mysql/bin/mysqld" --no-defaults --initialize-insecure --basedir="$TOOLS/mysql" \
    --datadir="$DATA/mysql" --innodb-buffer-pool-size=128M --log-error="$SHOP_ROOT/.local/logs/mysql-init.log"
fi

source scripts/local-env.sh
npm ci --prefix frontend --no-audit --no-fund
go -C backend mod download
bash scripts/dev.sh build
echo "安装完成。双击 启动项目.command，或执行 bash scripts/dev.sh start。"
