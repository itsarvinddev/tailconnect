#!/usr/bin/env bash
set -euo pipefail

# Packages TailConnect for Windows as a portable .zip bundle (with side-by-side
# PerMonitorV2 DPI manifest, .ico icon, and zero-UAC PowerShell installer),
# plus an NSIS Setup.exe installer when makensis is available.
#
# Usage: scripts/package-windows.sh <version> <arch: amd64|arm64> [out_dir]
# Signing: Git Bash on Windows with WINDOWS_SIGN_THUMBPRINT and the Windows SDK.
# Alternatively, send the intermediate ZIP and trusted SHA-256 to sign-windows.ps1.
VERSION="${1:-0.1.0}"
ARCH="${2:-amd64}"
OUT_DIR="${3:-dist}"
CLEAN_VERSION="${VERSION#v}"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

SIGN_WINDOWS="${TAILCONNECT_REQUIRE_SIGNING:-0}"
case "$SIGN_WINDOWS" in
  0|1) ;;
  *) echo "TAILCONNECT_REQUIRE_SIGNING must be 0 or 1" >&2; exit 1 ;;
esac
if [ -n "${WINDOWS_SIGN_THUMBPRINT:-}" ]; then SIGN_WINDOWS=1; fi
if [ "$SIGN_WINDOWS" = 1 ]; then
  if ! [[ "${WINDOWS_SIGN_THUMBPRINT:-}" =~ ^[0-9a-fA-F]{40}$ ]]; then
    echo "Set WINDOWS_SIGN_THUMBPRINT to the 40-hex certificate thumbprint." >&2
    exit 1
  fi
  for tool in cygpath powershell.exe signtool.exe makensis.exe; do
    if ! command -v "$tool" >/dev/null 2>&1; then
      echo "Missing $tool. Sign in Git Bash on Windows, or run scripts/sign-windows.ps1 on an intermediate ZIP." >&2
      exit 1
    fi
  done
fi

if [ ! -f "apps/desktop/build/icons/tailassist.ico" ]; then
  node scripts/gen-desktop-icons.mjs
fi

mkdir -p "$OUT_DIR"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

TS_BUILD_TAGS="$(tr -d '\r\n' < scripts/ts-build-tags.txt)"

echo "==> Building windows/${ARCH} binaries (version=${VERSION})..."
CGO_ENABLED=0 GOOS=windows GOARCH="$ARCH" go build -trimpath -tags "embedui,${TS_BUILD_TAGS}" \
  -ldflags="-s -w -X main.appVersion=${VERSION}" \
  -o "$STAGE/tailassist-desktop.exe" ./apps/desktop
CGO_ENABLED=0 GOOS=windows GOARCH="$ARCH" go build -trimpath -tags slim_agent \
  -ldflags="-s -w -X main.appVersion=${VERSION}" \
  -o "$STAGE/tailassist-agent.exe" ./apps/agent
CGO_ENABLED=0 GOOS=windows GOARCH="$ARCH" go build -trimpath \
  -ldflags="-s -w" -o "$STAGE/tailassist-updater.exe" ./apps/updater-helper

CGO_ENABLED=0 GOOS=windows GOARCH="$ARCH" go build -trimpath \
  -ldflags="-s -w" -o "$STAGE/tailassist-windows-service.exe" ./apps/windows-service
if [ -n "${WINDOWS_NATIVE_CAPTURE_BIN:-}" ] && [ -f "${WINDOWS_NATIVE_CAPTURE_BIN}" ]; then
  echo "==> Bundling native Windows DXGI/MediaFoundation capture helper..."
  cp "${WINDOWS_NATIVE_CAPTURE_BIN}" "$STAGE/tailassist-win-capture.exe"
fi
cp apps/desktop/build/windows/Install-RemoteUnlock.ps1 "$STAGE/Install-RemoteUnlock.ps1"
cp apps/desktop/build/windows/Install-VirtualDisplay.ps1 "$STAGE/Install-VirtualDisplay.ps1"

cp apps/desktop/build/windows/tailassist.manifest "$STAGE/tailassist-desktop.exe.manifest"
cp apps/desktop/build/icons/tailassist.ico "$STAGE/tailassist.ico"
cp apps/desktop/build/windows/Install-TailAssist.ps1 "$STAGE/Install-TailAssist.ps1"
cp LICENSE README.md "$STAGE/"
# The helper links libopus statically; BSD-3-Clause asks binaries to carry its
# notice. The shipped README holds it, so the payload file list stays the same.
if [ -f "$STAGE/tailassist-win-capture.exe" ]; then
  printf '\n## Third-party notices\n\n```text\n%s\n```\n' "$(cat LICENSES/libopus-BSD-3-Clause.txt)" >> "$STAGE/README.md"
fi

# Optionally bundle static ffmpeg.exe side-by-side so Windows hosts get zero-setup
# DXGI Desktop Duplication (ddagrab) + hardware NVENC/QSV/AMF/MediaFoundation capture
# without requiring any separate ffmpeg installation.
if [ -n "${WINDOWS_FFMPEG_BIN:-}" ] && [ -f "${WINDOWS_FFMPEG_BIN}" ]; then
  echo "==> Bundling Windows ffmpeg.exe from ${WINDOWS_FFMPEG_BIN}..."
  cp "${WINDOWS_FFMPEG_BIN}" "$STAGE/ffmpeg.exe"
elif [ "${BUNDLE_FFMPEG:-0}" = "1" ] && [ "$ARCH" = "amd64" ]; then
  # Gyan's essentials build, pinned through its GitHub mirror: gyan.dev itself
  # has returned 503 for long stretches, and a pinned file builds reproducibly.
  if [ -n "${WINDOWS_FFMPEG_URL:-}" ]; then
    FFMPEG_URL="$WINDOWS_FFMPEG_URL"
    FFMPEG_SHA256="${WINDOWS_FFMPEG_SHA256:-}"
  else
    FFMPEG_URL="https://github.com/GyanD/codexffmpeg/releases/download/9.1/ffmpeg-9.1-essentials_build.zip"
    FFMPEG_SHA256="b9bbbb3acece000cbeec994f856649354e52c773807841e78908374b24d658fd"
  fi
  echo "==> Downloading Windows static ffmpeg.exe (${FFMPEG_URL}) for zero-setup capture..."
  FFMPEG_ZIP="$STAGE/_ffmpeg.zip"
  curl -fsSL --retry 5 --retry-delay 10 --retry-all-errors --retry-max-time 300 -o "$FFMPEG_ZIP" "$FFMPEG_URL"
  if [ -n "$FFMPEG_SHA256" ]; then
    echo "$FFMPEG_SHA256  $FFMPEG_ZIP" | sha256sum --check --strict --quiet
  fi
  python3 - "$FFMPEG_ZIP" "$STAGE/ffmpeg.exe" <<'PY'
import sys, zipfile
zip_path, dst_path = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(zip_path) as zf:
    match = next((n for n in zf.namelist() if n.lower().endswith("/bin/ffmpeg.exe") or n.lower() == "ffmpeg.exe"), None)
    if not match:
        raise SystemExit("ffmpeg.exe not found inside downloaded archive")
    with zf.open(match) as src, open(dst_path, "wb") as dst:
        dst.write(src.read())
PY
  rm -f "$FFMPEG_ZIP"
  echo "==> Bundled ffmpeg.exe ($(du -h "$STAGE/ffmpeg.exe" | cut -f1))"
fi

ARCHIVE_BASE="tailconnect_${VERSION}_windows_${ARCH}"
ABS_OUT="$(cd "$OUT_DIR" && pwd)"

if [ "$SIGN_WINDOWS" = 1 ]; then
  powershell.exe -NoProfile -NonInteractive -File "$(cygpath -aw scripts/sign-windows.ps1)" \
    -StageDirectory "$(cygpath -aw "$STAGE")" -PackageName "$ARCHIVE_BASE" \
    -OutputDirectory "$(cygpath -aw "$ABS_OUT")"
  exit 0
fi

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
