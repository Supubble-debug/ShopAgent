#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/local-env.sh"
cd "$SHOP_ROOT"
RUN="$SHOP_ROOT/.local/run"
LOG="$SHOP_ROOT/.local/logs"
DATA="$SHOP_ROOT/.local/data"
TOOLS="$SHOP_ROOT/.local/tools"
SERVICE_LABEL=com.supubble.shopagent.local
SERVICE_TARGET="gui/$(id -u)/$SERVICE_LABEL"
mkdir -p "$RUN" "$LOG" "$DATA"

alive() {
  [ -f "$RUN/$1.pid" ] || return 1
  local pid command
  pid=$(cat "$RUN/$1.pid")
  [[ "$pid" =~ ^[0-9]+$ ]] || return 1
  kill -0 "$pid" 2>/dev/null || return 1
  command=$(ps -p "$pid" -o command=)
  [[ "$command" == *"$SHOP_ROOT/"* ]]
}

launch() {
  local name="$1" port="$2"
  shift 2
  if alive "$name"; then
    echo "$name 已在运行"
    return
  fi
  if lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1; then
    echo "端口 $port 已被其他进程占用，请先检查。" >&2
    exit 1
  fi
  nohup "$@" >>"$LOG/$name.log" 2>&1 </dev/null &
  echo $! >"$RUN/$name.pid"
}

wait_http() {
  local name="$1" url="$2" attempts="${3:-60}"
  for ((i=0; i<attempts; i++)); do
    if curl --noproxy '*' -fsS --max-time 2 "$url" >/dev/null 2>&1; then
      echo "$name 就绪"
      return
    fi
    if ! alive "$name"; then
      echo "$name 启动失败，请查看 $LOG/$name.log" >&2
      tail -20 "$LOG/$name.log" >&2
      exit 1
    fi
    sleep 1
  done
  echo "$name 启动超时，请查看 $LOG/$name.log" >&2
  exit 1
}

start_services() {
  for executable in mysql/bin/mysqld minio java/bin/java shopagent-api shopagent-import-products node/bin/node; do
    if [ ! -x "$TOOLS/$executable" ]; then
      echo "缺少 $executable，请先运行 bash scripts/setup-mac.sh" >&2
      exit 1
    fi
  done
  if [ ! -f "$SHOP_ROOT/.env.local" ]; then
    echo "缺少 .env.local，请先运行 bash scripts/setup-mac.sh" >&2
    exit 1
  fi
  launch mysql 3306 "$TOOLS/mysql/bin/mysqld" --no-defaults \
    --basedir="$TOOLS/mysql" --datadir="$DATA/mysql" \
    --bind-address=127.0.0.1 --port=3306 --mysqlx=OFF \
    --socket="$RUN/mysql.sock" --pid-file="$RUN/mysql.pid" \
    --innodb-buffer-pool-size=128M --innodb-redo-log-capacity=64M \
    --max-connections=30 --table-open-cache=256 --performance-schema=OFF \
    --log-error="$LOG/mysql-error.log"
  local ready=false
  for ((i=0; i<60; i++)); do
    if "$TOOLS/mysql/bin/mysqladmin" --no-defaults --socket="$RUN/mysql.sock" -uroot ping >/dev/null 2>&1; then
      ready=true
      break
    fi
    sleep 1
  done
  if [ "$ready" != true ]; then
    echo "MySQL 启动超时，请查看 $LOG/mysql-error.log" >&2
    exit 1
  fi
  if [ -f "$SHOP_ROOT/.local/mysql-bootstrap.sql" ]; then
    "$TOOLS/mysql/bin/mysql" --no-defaults --socket="$RUN/mysql.sock" -uroot --skip-password <"$SHOP_ROOT/.local/mysql-bootstrap.sql"
    rm "$SHOP_ROOT/.local/mysql-bootstrap.sql"
  fi
  echo "mysql 就绪"

  local vector_bootstrap="${BOOTSTRAP_VECTOR_INDEX:-false}"
  local image_vector_bootstrap="${BOOTSTRAP_IMAGE_VECTOR_INDEX:-true}"
  if [ -f "$DATA/vector-local/enabled" ]; then
    launch vector 19530 env OMP_NUM_THREADS=2 OPENBLAS_NUM_THREADS=2 VECLIB_MAXIMUM_THREADS=2 \
      "$TOOLS/vector-venv/bin/python" "$SHOP_ROOT/scripts/vector-lite-server.py" \
      --data "$DATA/vector-local/milvus.db" --token-file "$DATA/vector-local/token"
    wait_http vector http://127.0.0.1:19530/health
    vector_bootstrap=true
    image_vector_bootstrap=false
  fi

  launch minio 9000 env GOMEMLIMIT=256MiB GOMAXPROCS=2 "$TOOLS/minio" server "$DATA/minio" \
    --address 127.0.0.1:9000 --console-address 127.0.0.1:9001
  wait_http minio http://127.0.0.1:9000/minio/health/live

  launch nacos 8848 "$JAVA_HOME/bin/java" -Xms64m -Xmx256m -Xss512k \
    -XX:MaxMetaspaceSize=192m -XX:MaxDirectMemorySize=64m -XX:ActiveProcessorCount=2 \
    -Dnacos.standalone=true -Dnacos.functionMode=config -Dnacos.home="$TOOLS/nacos" \
    -Dderby.stream.error.file="$LOG/nacos/derby.log" \
    -Dloader.path="$TOOLS/nacos/plugins,$TOOLS/nacos/plugins/health,$TOOLS/nacos/plugins/cmdb" \
    -jar "$TOOLS/nacos/target/nacos-server.jar" \
    --spring.config.additional-location="file:$TOOLS/nacos/conf/" \
    --logging.config="$TOOLS/nacos/conf/nacos-logback.xml" \
    --server.address=127.0.0.1 --server.tomcat.threads.max=32 --server.tomcat.threads.min-spare=2 \
    --server.tomcat.basedir="$DATA/nacos/tomcat" --server.tomcat.accesslog.directory="$LOG/nacos/access"
  wait_http nacos http://127.0.0.1:8848/nacos/v1/console/health/readiness 120
  if [ ! -f "$DATA/nacos-configured" ]; then
    # Persist the low-memory infrastructure settings before the API merges defaults.
    local seed="$RUN/infra-seed.json"
    umask 077
    printf '{"configs":[{"config_key":"vector.enabled","config_value":"false","value_type":"bool","domain":"infra"},{"config_key":"minio.access_key","config_value":"%s","value_type":"string","domain":"infra","is_secret":true},{"config_key":"minio.secret_key","config_value":"%s","value_type":"string","domain":"infra","is_secret":true}]}' \
      "$MINIO_ROOT_USER" "$MINIO_ROOT_PASSWORD" >"$seed"
    local published
    published=$(curl --noproxy '*' -fsS --max-time 10 -X POST http://127.0.0.1:8848/nacos/v1/cs/configs \
      --data-urlencode 'dataId=xzxg-shop-infra-config.json' --data-urlencode 'group=XZXG_SHOP' \
      --data-urlencode "content@$seed" --data-urlencode 'type=json')
    rm "$seed"
    [ "$published" = true ] || { echo "Nacos 配置初始化失败" >&2; exit 1; }
    touch "$DATA/nacos-configured"
  fi

  cd "$SHOP_ROOT/backend"
  launch api 8080 env GOMEMLIMIT=384MiB BOOTSTRAP_VECTOR_INDEX="$vector_bootstrap" \
    BOOTSTRAP_IMAGE_VECTOR_INDEX="$image_vector_bootstrap" "$TOOLS/shopagent-api"
  wait_http api http://127.0.0.1:8080/api/v1/health 120
  if [ ! -f "$DATA/dataset-imported" ]; then
    echo "首次导入仓库商品数据……"
    ECOMMERCE_DATASET_ROOT="$SHOP_ROOT/quality/data/ecommerce_agent_dataset" \
      "$TOOLS/shopagent-import-products" >>"$LOG/import-products.log" 2>&1
    touch "$DATA/dataset-imported"
  fi
  cd "$SHOP_ROOT/frontend"
  launch frontend 5173 env NODE_OPTIONS=--max-old-space-size=512 "$TOOLS/node/bin/node" \
    "$SHOP_ROOT/frontend/node_modules/vite/bin/vite.js" --host 127.0.0.1 --port 5173 --strictPort
  wait_http frontend http://127.0.0.1:5173
  echo "后台：http://localhost:5173"
  echo "管理员：admin / admin123456"
  echo "停止：bash scripts/dev.sh stop"
}

stop_services() {
  local name pid
  for name in frontend api vector nacos minio mysql; do
    if alive "$name"; then
      pid=$(cat "$RUN/$name.pid")
      kill -TERM "$pid"
      for ((i=0; i<30; i++)); do
        kill -0 "$pid" 2>/dev/null || break
        sleep 1
      done
      if kill -0 "$pid" 2>/dev/null; then
        echo "$name 尚未退出，保留 PID，请查看日志。" >&2
        continue
      fi
      echo "$name 已停止"
    fi
    rm -f "$RUN/$name.pid"
  done
}

serve() {
  # launchd owns this process and its children, so they survive closing Terminal.
  trap 'stop_services' EXIT
  trap 'exit 0' TERM INT
  start_services
  while true; do
    sleep 15 &
    wait $!
    for name in mysql minio nacos api frontend; do
      if ! alive "$name"; then
        echo "$name 已退出，请查看 $LOG/$name.log" >&2
        exit 1
      fi
    done
    if [ -f "$DATA/vector-local/enabled" ] && ! alive vector; then
      echo "vector 已退出，请查看 $LOG/vector.log" >&2
      exit 1
    fi
  done
}

start() {
  if alive frontend && alive api; then
    echo "项目已在运行：http://localhost:5173"
    return
  fi
  if launchctl print "$SERVICE_TARGET" >/dev/null 2>&1; then
    launchctl kickstart "$SERVICE_TARGET"
  else
    # This plist stays in the project, outside ~/Library/LaunchAgents:
    # it is registered for this login only and does not start at the next login.
    cat >"$RUN/launchd.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>$SERVICE_LABEL</string>
<key>ProgramArguments</key><array><string>/bin/bash</string><string>$SHOP_ROOT/scripts/dev.sh</string><string>_serve</string></array>
<key>WorkingDirectory</key><string>$SHOP_ROOT</string>
<key>RunAtLoad</key><true/>
<key>ThrottleInterval</key><integer>1</integer>
<key>ExitTimeOut</key><integer>60</integer>
<key>StandardOutPath</key><string>$LOG/launcher.log</string>
<key>StandardErrorPath</key><string>$LOG/launcher.log</string>
</dict></plist>
EOF
    launchctl bootstrap "gui/$(id -u)" "$RUN/launchd.plist"
  fi
  for ((i=0; i<120; i++)); do
    if curl --noproxy '*' -fsS --max-time 2 http://127.0.0.1:5173/api/v1/health >/dev/null 2>&1; then
      echo "项目已就绪：http://localhost:5173"
      echo "管理员：admin / admin123456"
      return
    fi
    if [ "$i" -gt 2 ] && ! launchctl print "$SERVICE_TARGET" >/dev/null 2>&1; then
      echo "启动失败，请查看 $LOG/launcher.log" >&2
      tail -25 "$LOG/launcher.log" >&2
      exit 1
    fi
    sleep 1
  done
  echo "启动超时，请查看 $LOG/launcher.log" >&2
  exit 1
}

stop() {
  if launchctl print "$SERVICE_TARGET" >/dev/null 2>&1; then
    launchctl bootout "$SERVICE_TARGET"
    for ((i=0; i<60; i++)); do
      if ! alive mysql && ! alive minio && ! alive vector && ! alive nacos && ! alive api && ! alive frontend \
        && ! launchctl print "$SERVICE_TARGET" >/dev/null 2>&1; then
        echo "项目服务已停止"
        return
      fi
      sleep 1
    done
    echo "停止超时，请查看 $LOG/launcher.log" >&2
    exit 1
  fi
  stop_services
}

status() {
  local name pid rss total=0
  for name in mysql minio nacos api frontend vector; do
    if alive "$name"; then
      pid=$(cat "$RUN/$name.pid")
      rss=$(ps -p "$pid" -o rss= | tr -d ' ')
      if [ "$name" = vector ]; then
        # Milvus Lite has a native child process; include it in the memory total.
        rss=$(ps -axo pid=,ppid=,rss= | awk -v root="$pid" '
          {parent[$1]=$2; memory[$1]=$3}
          END {
            selected[root]=1
            for (round=0; round<10; round++)
              for (p in parent) if ((parent[p] in selected) && selected[parent[p]]) selected[p]=1
            for (p in selected) if (selected[p]) total+=memory[p]
            print total+0
          }')
      fi
      total=$((total + rss))
      printf '%-9s 运行中  PID %-6s RSS %s MB\n' "$name" "$pid" "$((rss / 1024))"
    else
      printf '%-9s 已停止\n' "$name"
    fi
  done
  echo "进程 RSS 合计约 $((total / 1024)) MB（不含操作系统缓存和浏览器）"
}

case "${1:-start}" in
  start) start ;;
  stop) stop ;;
  restart) stop; start ;;
  status) status ;;
  _serve) serve ;;
  build)
    go -C "$SHOP_ROOT/backend" build -p 4 -buildvcs=false -o "$TOOLS/shopagent-api" ./cmd/api
    go -C "$SHOP_ROOT/backend" build -p 4 -buildvcs=false -o "$TOOLS/shopagent-import-products" ./cmd/import-products
    npm --prefix "$SHOP_ROOT/frontend" run build
    ;;
  *) echo "用法：bash scripts/dev.sh {start|stop|restart|status|build}"; exit 2 ;;
esac
