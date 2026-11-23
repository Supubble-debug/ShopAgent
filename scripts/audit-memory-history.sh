#!/usr/bin/env bash
# Read-only MySQL audit; no store startup, migrations, model calls or config writes.
set -euo pipefail
SHOP_AUDIT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
source "$SHOP_AUDIT_ROOT/scripts/local-env.sh"
SHOP_AUDIT_TMP="$(mktemp -d "${TMPDIR:-/tmp}/shopagent-history-audit.XXXXXX")"
trap 'rm -rf "$SHOP_AUDIT_TMP"' EXIT
cd "$SHOP_AUDIT_ROOT/backend"
go build -o "$SHOP_AUDIT_TMP/history-audit" ./cmd/history-audit
cd "$SHOP_AUDIT_ROOT"
"$SHOP_AUDIT_TMP/history-audit" "$@"
