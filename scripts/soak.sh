#!/usr/bin/env bash
# Run bounded four-viewer media and temporary-file workloads concurrently.
set -euo pipefail
cd "$(dirname "$0")/.."
duration="${1:-2h}"
# JSON streams progress from both packages during a long run. A timeout
# relative to the requested duration also bounds setup and teardown stalls.
format=-v
if [[ "${TAILASSIST_SOAK_JSON:-}" == 1 ]]; then format=-json; fi
TAILASSIST_VIDEO_SOAK="$duration" TAILASSIST_FILE_SOAK="$duration" \
  go test -race -count=1 "$format" -p=2 -timeout="${duration}10m" \
  -run '^Test(Staging|Video)SoakWallClock$' ./internal/files ./internal/rtc
