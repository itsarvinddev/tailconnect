#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
duration="${1:-2h}"
format=-v
if [[ "${TAILCONNECT_SOAK_JSON:-}" == 1 ]]; then format=-json; fi
TAILCONNECT_VIDEO_SOAK="$duration" TAILCONNECT_FILE_SOAK="$duration" \
  go test -race -count=1 "$format" -p=2 -timeout="${duration}10m" \
  -run '^Test(Staging|Video)SoakWallClock$' ./internal/files ./internal/rtc
