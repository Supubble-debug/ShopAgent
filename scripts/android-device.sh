#!/bin/bash
set -euo pipefail
SHOP_ANDROID_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
export JAVA_HOME="$SHOP_ANDROID_ROOT/.local/tools/jdk-17.0.21+9/Contents/Home"
export ANDROID_HOME="$SHOP_ANDROID_ROOT/.local/tools/android-sdk"
export ANDROID_USER_HOME="$SHOP_ANDROID_ROOT/.local/data/android"
export GRADLE_USER_HOME="$SHOP_ANDROID_ROOT/.local/cache/android-gradle"
export PATH="$JAVA_HOME/bin:$ANDROID_HOME/platform-tools:$PATH"
APK="$SHOP_ANDROID_ROOT/android-native/app/build/outputs/apk/debug/app-debug.apk"
ADB="$ANDROID_HOME/platform-tools/adb"
mkdir -p "$ANDROID_USER_HOME" "$GRADLE_USER_HOME"

require_tools() {
  if [ ! -x "$JAVA_HOME/bin/javac" ] || [ ! -x "$ADB" ]; then
    echo "请先执行：bash scripts/setup-android-mac.sh" >&2
    exit 1
  fi
}

build() {
  require_tools
  cd "$SHOP_ANDROID_ROOT/android-native"
  bash ./gradlew --no-daemon --max-workers=2 \
    '-Dorg.gradle.jvmargs=-Xmx1024m -XX:MaxMetaspaceSize=512m -XX:ActiveProcessorCount=2 -Dfile.encoding=UTF-8' \
    -PshopApiBase=http://127.0.0.1:8080/api/v1 :app:assembleDebug
  echo "APK：$APK"
}

require_device() {
  require_tools
  local devices count
  devices=$("$ADB" devices)
  if [ -n "${ANDROID_SERIAL:-}" ]; then
    "$ADB" get-state >/dev/null
    return
  fi
  count=$(printf '%s\n' "$devices" | awk '$2 == "device" {n++} END {print n+0}')
  if [ "$count" -ne 1 ]; then
    printf '%s\n' "$devices"
    echo "请连接一台安卓手机，开启 USB 调试并允许此电脑。多台设备时设置 ANDROID_SERIAL。" >&2
    exit 1
  fi
}

connect() {
  require_device
  curl --noproxy '*' -fsS --max-time 5 http://127.0.0.1:8080/api/v1/health >/dev/null || {
    echo "后端未就绪，请先执行：bash scripts/dev.sh start" >&2; exit 1;
  }
  "$ADB" reverse tcp:8080 tcp:8080
  "$ADB" reverse --list
}

case "${1:-status}" in
  build) build ;;
  install)
    require_device
    [ -f "$APK" ] || build
    connect
    "$ADB" install -r "$APK"
    "$ADB" shell am start -n com.xzxg.shop/.app.MainActivity
    ;;
  connect) connect ;;
  status)
    require_tools
    "$ADB" devices -l
    bash "$SHOP_ANDROID_ROOT/scripts/dev.sh" status
    ;;
  stop)
    require_device
    "$ADB" shell am force-stop com.xzxg.shop
    "$ADB" reverse --remove tcp:8080
    echo "客户端已停止，USB 端口转发已移除；电脑后端可用 bash scripts/dev.sh stop 关闭。"
    ;;
  *) echo "用法：bash scripts/android-device.sh {build|install|connect|status|stop}" >&2; exit 2 ;;
esac
