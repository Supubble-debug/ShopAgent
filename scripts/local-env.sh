#!/bin/bash
# Source this file to use this project's private toolchain.
if [ -n "${BASH_VERSION:-}" ]; then
  SHOP_ENV_FILE="${BASH_SOURCE[0]}"
elif [ -n "${ZSH_VERSION:-}" ]; then
  SHOP_ENV_FILE="${(%):-%x}"
else
  echo "请使用 bash 或 zsh 加载本文件。" >&2
  return 1
fi
SHOP_ROOT="$(cd "$(dirname "$SHOP_ENV_FILE")/.." && pwd)"
export PATH="$SHOP_ROOT/.local/tools/node/bin:$SHOP_ROOT/.local/tools/go/bin:$SHOP_ROOT/.local/tools/mysql/bin:$PATH"
export GOCACHE="$SHOP_ROOT/.local/cache/go-build"
export GOMODCACHE="$SHOP_ROOT/.local/cache/go-mod"
export npm_config_cache="$SHOP_ROOT/.local/cache/npm"
export CGO_ENABLED=0 GOTOOLCHAIN=local GOMAXPROCS=4
export GOFLAGS=-buildvcs=false
export JAVA_HOME="$SHOP_ROOT/.local/tools/java"
if [ -f "$SHOP_ROOT/.env.local" ]; then
  set -a
  source "$SHOP_ROOT/.env.local"
  set +a
fi
