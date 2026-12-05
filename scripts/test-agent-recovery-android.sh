#!/bin/bash
set -euo pipefail
SHOP_RECOVERY_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SHOP_RECOVERY_DEPS="${SHOP_RECOVERY_DEPS:-$SHOP_RECOVERY_ROOT/.local/cache/recovery-tests}"
mkdir -p "$SHOP_RECOVERY_DEPS"
SHOP_RECOVERY_ECJ="${SHOP_RECOVERY_ECJ:-$SHOP_RECOVERY_DEPS/ecj-3.39.0.jar}"
SHOP_RECOVERY_JSON="${SHOP_RECOVERY_JSON:-$SHOP_RECOVERY_DEPS/json-20240303.jar}"
if [ ! -f "$SHOP_RECOVERY_ECJ" ]; then
  curl -fL https://repo.maven.apache.org/maven2/org/eclipse/jdt/ecj/3.39.0/ecj-3.39.0.jar -o "$SHOP_RECOVERY_ECJ"
fi
if [ ! -f "$SHOP_RECOVERY_JSON" ]; then
  curl -fL https://repo.maven.apache.org/maven2/org/json/json/20240303/json-20240303.jar -o "$SHOP_RECOVERY_JSON"
fi
SHOP_RECOVERY_JAVA="${SHOP_RECOVERY_JAVA:-$SHOP_RECOVERY_ROOT/.local/tools/java/bin/java}"
if [ ! -x "$SHOP_RECOVERY_JAVA" ]; then SHOP_RECOVERY_JAVA=java; fi
SHOP_RECOVERY_CLASSES="$(mktemp -d "${TMPDIR:-/tmp}/shopagent-recovery.XXXXXX")"
trap 'rm -rf "$SHOP_RECOVERY_CLASSES"' EXIT
find "$SHOP_RECOVERY_ROOT/android-native/recovery-tests" -name '*.java' > "$SHOP_RECOVERY_CLASSES/sources"
"$SHOP_RECOVERY_JAVA" -jar "$SHOP_RECOVERY_ECJ" -source 8 -target 8 -nowarn -cp "$SHOP_RECOVERY_JSON" \
  -d "$SHOP_RECOVERY_CLASSES" @"$SHOP_RECOVERY_CLASSES/sources" \
  "$SHOP_RECOVERY_ROOT/android-native/app/src/main/java/com/xzxg/shop/chat/AgentStreamController.java" \
  "$SHOP_RECOVERY_ROOT/android-native/app/src/main/java/com/xzxg/shop/chat/RunEventCursor.java"
"$SHOP_RECOVERY_JAVA" -cp "$SHOP_RECOVERY_CLASSES:$SHOP_RECOVERY_JSON" com.xzxg.shop.chat.AgentRecoveryTest
