#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/local-env.sh"
cd "$SHOP_ROOT"
scenario="${1:-normal}"
case "$scenario" in normal|timeout|read_error) ;; *) echo '用法：bash scripts/generation-demo.sh {normal|timeout|read_error}'; exit 2;; esac
run="$SHOP_ROOT/.local/run/generation-demo"
mkdir -p "$run/data"
if [ ! -f "$run/data/auto.cnf" ]; then
 "$SHOP_ROOT/.local/tools/mysql/bin/mysqld" --no-defaults --initialize-insecure --basedir="$SHOP_ROOT/.local/tools/mysql" --datadir="$run/data" >"$run/initialize.log" 2>&1
fi
if ! "$SHOP_ROOT/.local/tools/mysql/bin/mysqladmin" --no-defaults --socket="$run/mysql.sock" -uroot ping >/dev/null 2>&1; then
 "$SHOP_ROOT/.local/tools/mysql/bin/mysqld" --no-defaults --daemonize --basedir="$SHOP_ROOT/.local/tools/mysql" --datadir="$run/data" --skip-networking --mysqlx=OFF --socket="$run/mysql.sock" --pid-file="$run/mysql.pid" --innodb-buffer-pool-size=64M --innodb-redo-log-capacity=64M --max-connections=20 --performance-schema=OFF --log-error="$run/mysql.log"
fi
# Only the standalone demo is built; production API/model configuration is untouched.
go -C backend build -o "$SHOP_ROOT/.local/tools/generation-demo" ./cmd/generation-demo
exec "$SHOP_ROOT/.local/tools/generation-demo" -scenario "$scenario" -socket "$run/mysql.sock"
