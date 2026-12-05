#!/usr/bin/env bash
# Offline tests + loopback simulated provider only. No paid model or MySQL tests.
set -euo pipefail
SHOP_BUDGET_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
source "$SHOP_BUDGET_ROOT/scripts/local-env.sh"
unset SHOPAGENT_RAG_TEST_DSN SHOPAGENT_RAG_LIVE SHOPAGENT_RAG_LIVE_REPORT GENERATION_TEST_OUTPUT
cd "$SHOP_BUDGET_ROOT/backend"
go test -json ./...
