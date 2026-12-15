#!/usr/bin/env bash
set -euo pipefail

# Runs TailConnect's full Go critical-path benchmark suite (benchstat-compatible)
# and the headless Chromium CDP frame-budget & AudioContext profiler.
#
# Usage:
#   ./scripts/run-benchmarks.sh [count] [benchtime]
# Example:
#   ./scripts/run-benchmarks.sh 3 500ms

COUNT="${1:-1}"
BENCHTIME="${2:-500ms}"
OUT_DIR="${BENCH_OUT_DIR:-.bench-results}"
mkdir -p "${OUT_DIR}"

echo "==> Running Go critical-path benchmarks (count=${COUNT}, benchtime=${BENCHTIME})"
go test \
  -run='^$' \
  -bench='.' \
  -benchmem \
  -count="${COUNT}" \
  -benchtime="${BENCHTIME}" \
  ./internal/protocol \
  ./internal/capture \
  ./internal/rtc \
  ./internal/signaling \
  ./internal/input \
  ./internal/files \
  ./internal/storage \
  ./internal/clipboard | tee "${OUT_DIR}/go-bench.txt"

echo ""
echo "==> Running SQLite EXPLAIN QUERY PLAN & contention audits (-race)"
go test -count=1 -race -run='TestSQLiteQueryPlanAudit|TestSQLiteWALConcurrentReadWriteContention|TestFileTransfer_8WayContentionOutOfOrderAndListLatency|TestLinuxUinput_AtomicBatchAndLatencyUnderLoad|TestPionLoopback_4K60MultiViewerRTPLatencyHistogram' \
  ./internal/storage ./internal/files ./internal/input ./internal/rtc

echo ""
echo "==> Running Headless Chromium CDP frame-budget, layout-thrash & AudioContext profiler"
if [ ! -f "internal/webui/dist/index.html" ]; then
  bun run build:web
fi
bun scripts/bench-frontend-cdp.mjs | tee "${OUT_DIR}/cdp-bench.json"

echo ""
echo "Benchmarks complete. Saved to ${OUT_DIR}/go-bench.txt and ${OUT_DIR}/cdp-bench.json"
