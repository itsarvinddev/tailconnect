#!/usr/bin/env bash
set -euo pipefail

# Packages TailAssist into a native macOS TailAssist.app bundle (.app.tar.gz,
# plus .dmg via hdiutil when run on macOS) and optionally signs with Developer ID.
#
# Usage: scripts/package-macos.sh <version> <arch: arm64|amd64> [out_dir]
VERSION="${1:-0.1.0}"
ARCH="${2:-arm64}"
OUT_DIR="${3:-dist}"
CLEAN_VERSION="${VERSION#v}"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

if [ ! -f "apps/desktop/build/icons/tailassist.icns" ]; then
  node scripts/gen-desktop-icons.mjs
fi

mkdir -p "$OUT_DIR"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

APP_DIR="$STAGE/TailAssist.app"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"

echo "==> Building darwin/${ARCH} binaries (version=${VERSION})..."
CGO_ENABLED=0 GOOS=darwin GOARCH="$ARCH" go build -trimpath -tags embedui \
  -ldflags="-s -w -X main.appVersion=${VERSION}" \
  -o "$APP_DIR/Contents/MacOS/tailassist-desktop" ./apps/desktop
CGO_ENABLED=0 GOOS=darwin GOARCH="$ARCH" go build -trimpath -tags embedui \
  -ldflags="-s -w -X main.appVersion=${VERSION}" \
  -o "$APP_DIR/Contents/MacOS/tailassist-agent" ./apps/agent

sed -e "s|<string>0.1.0</string>|<string>${CLEAN_VERSION}</string>|g" \
  apps/desktop/build/darwin/Info.plist > "$APP_DIR/Contents/Info.plist"
cp apps/desktop/build/icons/tailassist.icns "$APP_DIR/Contents/Resources/tailassist.icns"
if [ -f "apps/desktop/build/icons/tailassist-mark-1024.png" ]; then
  cp apps/desktop/build/icons/tailassist-mark-1024.png "$APP_DIR/Contents/Resources/tailassist-mark.png"
fi

# Build the native AppKit menu-bar launcher when running on macOS so
# LaunchServices receives immediate Cocoa check-in (preventing "not responding"
# dialogs) and exposes a native Menu Bar icon. On non-macOS cross-compile hosts,
# fall back to a detached POSIX launcher wrapper that exits immediately.
if [ "$(uname -s)" = "Darwin" ] && command -v swiftc >/dev/null 2>&1; then
  SWIFT_ARCH="arm64"
  if [ "$ARCH" = "amd64" ]; then
    SWIFT_ARCH="x86_64"
  fi
  echo "==> Compiling native macOS AppKit + WKWebView + ScreenCaptureKit shell (${SWIFT_ARCH})..."
  swiftc -O -target "${SWIFT_ARCH}-apple-macos13.0" \
    -framework Cocoa -framework WebKit -framework ApplicationServices -framework CoreGraphics \
    -framework CoreMedia -framework CoreVideo -framework ScreenCaptureKit -framework VideoToolbox \
    apps/desktop/build/darwin/TailAssistApp.swift \
    -o "$APP_DIR/Contents/MacOS/TailAssist"
  echo "==> Compiling native macOS CoreGraphics HID injector helper (${SWIFT_ARCH})..."
  swiftc -O -target "${SWIFT_ARCH}-apple-macos13.0" -framework ApplicationServices -framework CoreGraphics \
    apps/desktop/build/darwin/TailAssistHID.swift \
    -o "$APP_DIR/Contents/MacOS/tailassist-hid"
else
  cat > "$APP_DIR/Contents/MacOS/TailAssist" <<'EOF'
#!/bin/sh
DIR="$(cd "$(dirname "$0")" && pwd)"
LOG_DIR="$HOME/Library/Logs/TailAssist"
mkdir -p "$LOG_DIR"
export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin:${PATH:-}"
nohup "$DIR/tailassist-desktop" >>"$LOG_DIR/desktop.log" 2>&1 </dev/null &
exit 0
EOF
  chmod 0755 "$APP_DIR/Contents/MacOS/TailAssist"
fi
cp LICENSE README.md "$STAGE/"

if [ "$(uname -s)" = "Darwin" ] && [ -n "${APPLE_SIGN_IDENTITY:-}" ]; then
  echo "==> Signing TailAssist.app with hardened runtime..."
  codesign --force --deep --options runtime --timestamp \
    --entitlements apps/desktop/build/darwin/entitlements.plist \
    --sign "$APPLE_SIGN_IDENTITY" \
    "$APP_DIR"
fi

ARCHIVE_BASE="tailassist_${VERSION}_darwin_${ARCH}"
tar -C "$STAGE" -czf "${OUT_DIR}/${ARCHIVE_BASE}.app.tar.gz" TailAssist.app LICENSE README.md
echo "==> Wrote ${OUT_DIR}/${ARCHIVE_BASE}.app.tar.gz"

if [ "$(uname -s)" = "Darwin" ] && command -v hdiutil >/dev/null 2>&1; then
  DMG_STAGE="$STAGE/dmg"
  mkdir -p "$DMG_STAGE"
  cp -R "$APP_DIR" "$DMG_STAGE/"
  ln -s /Applications "$DMG_STAGE/Applications"
  hdiutil create -volname "TailAssist ${VERSION}" -srcfolder "$DMG_STAGE" \
    -ov -format UDZO "${OUT_DIR}/${ARCHIVE_BASE}.dmg" >/dev/null
  echo "==> Wrote ${OUT_DIR}/${ARCHIVE_BASE}.dmg"
fi
