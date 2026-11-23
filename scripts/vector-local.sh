#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/local-env.sh"
cd "$SHOP_ROOT"
case "${1:-status}" in
  setup)
    python3 -m venv .local/tools/vector-venv
    .local/tools/vector-venv/bin/python -m pip --cache-dir .local/cache/pip install \
      --only-binary=:all: 'pip==25.3' 'setuptools==80.9.0' -r scripts/vector-local-requirements.txt
    ;;
  enable)
    [ -x .local/tools/vector-venv/bin/python ] || { echo '请先执行 bash scripts/vector-local.sh setup' >&2; exit 1; }
    node scripts/vector-local.mjs enable
    bash scripts/dev.sh restart
    ;;
  disable)
    node scripts/vector-local.mjs disable
    bash scripts/dev.sh restart
    ;;
  status)
    node scripts/vector-local.mjs status
    bash scripts/dev.sh status
    ;;
  probe) node scripts/vector-local.mjs probe ;;
  test) node scripts/vector-memory-test.mjs ;;
  *) echo '用法：bash scripts/vector-local.sh {setup|enable|disable|status|probe|test}' >&2; exit 2 ;;
esac
