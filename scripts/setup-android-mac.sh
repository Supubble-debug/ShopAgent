#!/bin/bash
# Project-local Android command-line tools; does not install Studio or an emulator.
set -euo pipefail
SHOP_ANDROID_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$SHOP_ANDROID_ROOT"
if [ "$(uname -s)-$(uname -m)" != Darwin-arm64 ]; then
  echo "此脚本适用于 Apple Silicon Mac。" >&2
  exit 1
fi
TOOLS="$SHOP_ANDROID_ROOT/.local/tools"
DOWNLOADS="$SHOP_ANDROID_ROOT/.local/downloads"
mkdir -p "$TOOLS" "$DOWNLOADS" "$SHOP_ANDROID_ROOT/.local/logs"

fetch() {
  local file="$1" url="$2" expected="$3" algorithm="$4"
  if [ -f "$file" ] && [ "$(shasum -a "$algorithm" "$file" | awk '{print $1}')" = "$expected" ]; then
    echo "已校验：$(basename "$file")"
    return
  fi
  curl -fL --retry 3 --connect-timeout 20 --max-time 1800 "$url" -o "$file.part"
  [ "$(shasum -a "$algorithm" "$file.part" | awk '{print $1}')" = "$expected" ] || {
    echo "下载校验失败：$file" >&2; exit 1;
  }
  mv "$file.part" "$file"
}

fetch "$DOWNLOADS/android-jdk.tar.gz" \
  'https://github.com/adoptium/temurin17-binaries/releases/download/jdk-17.0.21%2B9/OpenJDK17U-jdk_aarch64_mac_hotspot_17.0.21_9.tar.gz' \
  78b08c7f5a0598242d5719c022e19479cb4a3aa45c37c19726a757a469ed1c15 256
if [ ! -x "$TOOLS/jdk-17.0.21+9/Contents/Home/bin/javac" ]; then
  tar -xzf "$DOWNLOADS/android-jdk.tar.gz" -C "$TOOLS"
fi
export JAVA_HOME="$TOOLS/jdk-17.0.21+9/Contents/Home"
export ANDROID_HOME="$TOOLS/android-sdk"
export ANDROID_USER_HOME="$SHOP_ANDROID_ROOT/.local/data/android"
export JAVA_TOOL_OPTIONS="${JAVA_TOOL_OPTIONS:-} -Xmx512m -XX:ActiveProcessorCount=2"
mkdir -p "$ANDROID_HOME/cmdline-tools" "$ANDROID_USER_HOME"
fetch "$DOWNLOADS/android-commandlinetools.zip" \
  'https://dl.google.com/android/repository/commandlinetools-mac-13114758_latest.zip' \
  c3e06a1959762e89167d1cbaa988605f6f7c1d24 1
if [ ! -x "$ANDROID_HOME/cmdline-tools/19.0/bin/sdkmanager" ]; then
  unzip -q "$DOWNLOADS/android-commandlinetools.zip" -d "$ANDROID_HOME/cmdline-tools"
  mv "$ANDROID_HOME/cmdline-tools/cmdline-tools" "$ANDROID_HOME/cmdline-tools/19.0"
fi
SDKMANAGER="$ANDROID_HOME/cmdline-tools/19.0/bin/sdkmanager"
echo "接受 Android SDK 许可并安装编译与真机调试所需组件（不安装模拟器）……"
(yes || true) | "$SDKMANAGER" --sdk_root="$ANDROID_HOME" --licenses \
  >"$SHOP_ANDROID_ROOT/.local/logs/android-sdk-licenses.log" 2>&1
"$SDKMANAGER" --sdk_root="$ANDROID_HOME" \
  'platform-tools' 'platforms;android-35' 'build-tools;35.0.0'
echo "Android 工具已就绪。构建：bash scripts/android-device.sh build"
