#!/usr/bin/env bash
set -euo pipefail

# Packages TailAssist for Windows as a portable .zip bundle (with side-by-side
# PerMonitorV2 DPI manifest, .ico icon, and zero-UAC PowerShell installer),
# plus an NSIS Setup.exe installer when makensis is available.
#
# Usage: scripts/package-windows.sh <version> <arch: amd64|arm64> [out_dir]
VERSION="${1:-0.1.0}"
ARCH="${2:-amd64}"
OUT_DIR="${3:-dist}"
CLEAN_VERSION="${VERSION#v}"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

if [ ! -f "apps/desktop/build/icons/tailassist.ico" ]; then
  node scripts/gen-desktop-icons.mjs
fi

mkdir -p "$OUT_DIR"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

echo "==> Building windows/${ARCH} binaries (version=${VERSION})..."
CGO_ENABLED=0 GOOS=windows GOARCH="$ARCH" go build -trimpath -tags embedui \
  -ldflags="-s -w -X main.appVersion=${VERSION}" \
  -o "$STAGE/tailassist-desktop.exe" ./apps/desktop
CGO_ENABLED=0 GOOS=windows GOARCH="$ARCH" go build -trimpath -tags embedui \
  -ldflags="-s -w -X main.appVersion=${VERSION}" \
  -o "$STAGE/tailassist-agent.exe" ./apps/agent

cp apps/desktop/build/windows/tailassist.manifest "$STAGE/tailassist-desktop.exe.manifest"
cp apps/desktop/build/icons/tailassist.ico "$STAGE/tailassist.ico"
cp apps/desktop/build/windows/Install-TailAssist.ps1 "$STAGE/Install-TailAssist.ps1"
cp LICENSE README.md "$STAGE/"

ARCHIVE_BASE="tailassist_${VERSION}_windows_${ARCH}"
ABS_OUT="$(cd "$OUT_DIR" && pwd)"

if command -v zip >/dev/null 2>&1; then
  (cd "$STAGE" && zip -q -r "${ABS_OUT}/${ARCHIVE_BASE}.zip" .)
else
  # Pure-Python fallback when zip CLI is absent.
  python3 - "$STAGE" "${ABS_OUT}/${ARCHIVE_BASE}.zip" <<'PY'
import os, sys, zipfile
src, out = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as zf:
    for root, _, files in os.walk(src):
        for name in sorted(files):
            full = os.path.join(root, name)
            zf.write(full, os.path.relpath(full, src))
PY
fi
echo "==> Wrote ${OUT_DIR}/${ARCHIVE_BASE}.zip"

if command -v makensis >/dev/null 2>&1; then
  makensis -V2 \
    -DAPP_VERSION="$CLEAN_VERSION" \
    -DSTAGE_DIR="$STAGE" \
    -DOUT_FILE="${ABS_OUT}/${ARCHIVE_BASE}-setup.exe" \
    apps/desktop/build/windows/installer.nsi
  echo "==> Wrote ${OUT_DIR}/${ARCHIVE_BASE}-setup.exe"
fi
