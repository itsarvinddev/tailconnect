#!/usr/bin/env bash
set -euo pipefail

# Packages TailAssist into a native macOS TailAssist.app bundle (.app.tar.gz,
# plus .dmg via hdiutil when run on macOS), supporting arm64, amd64, or
# Universal 2 (arm64 + x86_64 via lipo), Developer ID hardened-runtime signing,
# and Apple Notarization + stapling.
#
# Usage: scripts/package-macos.sh <version> <arch: arm64|amd64|universal> [out_dir]
# Optional signing/notarization env vars (macOS only):
#   APPLE_SIGN_IDENTITY   e.g. "Developer ID Application: Your Name (TEAMID)"
#   APPLE_NOTARY_PROFILE  Keychain profile created with `xcrun notarytool store-credentials`
#   (or APPLE_ID + APPLE_TEAM_ID + APPLE_APP_PASSWORD)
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

build_go_bin() {
  local pkg="$1"
  local out="$2"
  if [ "$ARCH" = "universal" ]; then
    if ! command -v lipo >/dev/null 2>&1; then
      echo "ERROR: universal macOS packaging requires macOS lipo" >&2
      exit 1
    fi
    CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -tags embedui \
      -ldflags="-s -w -X main.appVersion=${VERSION}" -o "${out}.arm64" "$pkg"
    CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -tags embedui \
      -ldflags="-s -w -X main.appVersion=${VERSION}" -o "${out}.amd64" "$pkg"
    lipo -create -output "$out" "${out}.arm64" "${out}.amd64"
    rm -f "${out}.arm64" "${out}.amd64"
  else
    CGO_ENABLED=0 GOOS=darwin GOARCH="$ARCH" go build -trimpath -tags embedui \
      -ldflags="-s -w -X main.appVersion=${VERSION}" -o "$out" "$pkg"
  fi
}

echo "==> Building darwin/${ARCH} binaries (version=${VERSION})..."
build_go_bin ./apps/desktop "$APP_DIR/Contents/MacOS/tailassist-desktop"
build_go_bin ./apps/agent "$APP_DIR/Contents/MacOS/tailassist-agent"

sed -e "s|<string>0.1.0</string>|<string>${CLEAN_VERSION}</string>|g" \
  apps/desktop/build/darwin/Info.plist > "$APP_DIR/Contents/Info.plist"
cp apps/desktop/build/icons/tailassist.icns "$APP_DIR/Contents/Resources/tailassist.icns"
if [ -f "apps/desktop/build/icons/tailassist-mark-1024.png" ]; then
  cp apps/desktop/build/icons/tailassist-mark-1024.png "$APP_DIR/Contents/Resources/tailassist-mark.png"
fi
if [ -f "scripts/sign-macos-local.sh" ]; then
  cp scripts/sign-macos-local.sh "$APP_DIR/Contents/Resources/sign-macos-local.sh"
  chmod 0755 "$APP_DIR/Contents/Resources/sign-macos-local.sh"
fi

compile_display_target() {
  local native_arch="$1"
  local out="$2"
  clang -O2 -fobjc-arc -mmacosx-version-min=13.0 -arch "$native_arch" \
    -framework Foundation -framework CoreGraphics \
    apps/desktop/build/darwin/TailAssistDisplay.m -o "$out"
}

compile_swift_target() {
  local swift_arch="$1"
  local src="$2"
  local out="$3"
  shift 3
  swiftc -O -target "${swift_arch}-apple-macos13.0" "$@" "$src" -o "$out"
}

if [ "$(uname -s)" = "Darwin" ] && command -v swiftc >/dev/null 2>&1; then
  SHELL_FRAMEWORKS=(
    -framework Cocoa -framework WebKit -framework ApplicationServices
    -framework CoreGraphics -framework CoreMedia -framework CoreVideo
    -framework AudioToolbox -framework ScreenCaptureKit -framework VideoToolbox
  )
  HID_FRAMEWORKS=(-framework ApplicationServices -framework CoreGraphics)

  if [ "$ARCH" = "universal" ]; then
    echo "==> Compiling Universal 2 (arm64 + x86_64) native macOS shell & HID helper..."
    compile_display_target arm64 "$STAGE/tailassist-display.arm64"
    compile_display_target x86_64 "$STAGE/tailassist-display.x86_64"
    lipo -create -output "$APP_DIR/Contents/MacOS/tailassist-display" "$STAGE/tailassist-display.arm64" "$STAGE/tailassist-display.x86_64"
    compile_swift_target arm64 apps/desktop/build/darwin/TailAssistApp.swift "$STAGE/TailAssist.arm64" "${SHELL_FRAMEWORKS[@]}"
    compile_swift_target x86_64 apps/desktop/build/darwin/TailAssistApp.swift "$STAGE/TailAssist.x86_64" "${SHELL_FRAMEWORKS[@]}"
    lipo -create -output "$APP_DIR/Contents/MacOS/TailAssist" "$STAGE/TailAssist.arm64" "$STAGE/TailAssist.x86_64"
    rm -f "$STAGE/TailAssist.arm64" "$STAGE/TailAssist.x86_64"

    compile_swift_target arm64 apps/desktop/build/darwin/TailAssistHID.swift "$STAGE/tailassist-hid.arm64" "${HID_FRAMEWORKS[@]}"
    compile_swift_target x86_64 apps/desktop/build/darwin/TailAssistHID.swift "$STAGE/tailassist-hid.x86_64" "${HID_FRAMEWORKS[@]}"
    lipo -create -output "$APP_DIR/Contents/MacOS/tailassist-hid" "$STAGE/tailassist-hid.arm64" "$STAGE/tailassist-hid.x86_64"
    rm -f "$STAGE/tailassist-hid.arm64" "$STAGE/tailassist-hid.x86_64"
  else
    SWIFT_ARCH="arm64"
    if [ "$ARCH" = "amd64" ]; then
      SWIFT_ARCH="x86_64"
    fi
    compile_display_target "$SWIFT_ARCH" "$APP_DIR/Contents/MacOS/tailassist-display"
    echo "==> Compiling native macOS AppKit + WKWebView + ScreenCaptureKit + AudioToolbox shell (${SWIFT_ARCH})..."
    compile_swift_target "$SWIFT_ARCH" apps/desktop/build/darwin/TailAssistApp.swift "$APP_DIR/Contents/MacOS/TailAssist" "${SHELL_FRAMEWORKS[@]}"
    echo "==> Compiling native macOS CoreGraphics HID injector helper (${SWIFT_ARCH})..."
    compile_swift_target "$SWIFT_ARCH" apps/desktop/build/darwin/TailAssistHID.swift "$APP_DIR/Contents/MacOS/tailassist-hid" "${HID_FRAMEWORKS[@]}"
  fi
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

notarize_path() {
  local target="$1"
  if [ -n "${APPLE_NOTARY_PROFILE:-}" ]; then
    xcrun notarytool submit "$target" --keychain-profile "$APPLE_NOTARY_PROFILE" --wait
  elif [ -n "${APPLE_ID:-}" ] && [ -n "${APPLE_TEAM_ID:-}" ] && [ -n "${APPLE_APP_PASSWORD:-}" ]; then
    xcrun notarytool submit "$target" \
      --apple-id "$APPLE_ID" \
      --team-id "$APPLE_TEAM_ID" \
      --password "$APPLE_APP_PASSWORD" \
      --wait
  else
    return 1
  fi
}

SHOULD_NOTARIZE=0
if [ -n "${APPLE_NOTARY_PROFILE:-}" ] || { [ -n "${APPLE_ID:-}" ] && [ -n "${APPLE_TEAM_ID:-}" ] && [ -n "${APPLE_APP_PASSWORD:-}" ]; }; then
  SHOULD_NOTARIZE=1
fi

if [ "$(uname -s)" = "Darwin" ] && [ -n "${APPLE_SIGN_IDENTITY:-}" ]; then
  echo "==> Signing TailAssist.app inner binaries + bundle with hardened runtime..."
  for bin in tailassist-desktop tailassist-agent tailassist-hid tailassist-display TailAssist; do
    if [ -f "$APP_DIR/Contents/MacOS/$bin" ]; then
      codesign --force --options runtime --timestamp \
        --sign "$APPLE_SIGN_IDENTITY" \
        "$APP_DIR/Contents/MacOS/$bin"
    fi
  done
  codesign --force --options runtime --timestamp \
    --entitlements apps/desktop/build/darwin/entitlements.plist \
    --sign "$APPLE_SIGN_IDENTITY" \
    "$APP_DIR"
  codesign --verify --deep --strict --verbose=2 "$APP_DIR"

  if [ "$SHOULD_NOTARIZE" = "1" ]; then
    echo "==> Submitting TailAssist.app to Apple Notarization service..."
    APP_ZIP="$STAGE/TailAssist-notarize.zip"
    ditto -c -k --keepParent "$APP_DIR" "$APP_ZIP"
    notarize_path "$APP_ZIP"
    rm -f "$APP_ZIP"
    xcrun stapler staple "$APP_DIR"
    spctl --assess --type execute --verbose=2 "$APP_DIR" || true
  fi
fi

ARCHIVE_BASE="tailassist_${VERSION}_darwin_${ARCH}"
tar -C "$STAGE" -czf "${OUT_DIR}/${ARCHIVE_BASE}.app.tar.gz" TailAssist.app LICENSE README.md
echo "==> Wrote ${OUT_DIR}/${ARCHIVE_BASE}.app.tar.gz"

if [ "$(uname -s)" = "Darwin" ] && command -v hdiutil >/dev/null 2>&1; then
  DMG_STAGE="$STAGE/dmg"
  mkdir -p "$DMG_STAGE"
  cp -R "$APP_DIR" "$DMG_STAGE/"
  ln -s /Applications "$DMG_STAGE/Applications"
  DMG_OUT="${OUT_DIR}/${ARCHIVE_BASE}.dmg"
  hdiutil create -volname "TailAssist ${VERSION}" -srcfolder "$DMG_STAGE" \
    -ov -format UDZO "$DMG_OUT" >/dev/null
  if [ -n "${APPLE_SIGN_IDENTITY:-}" ]; then
    codesign --force --timestamp --sign "$APPLE_SIGN_IDENTITY" "$DMG_OUT"
    if [ "$SHOULD_NOTARIZE" = "1" ]; then
      echo "==> Notarizing and stapling ${DMG_OUT}..."
      notarize_path "$DMG_OUT"
      xcrun stapler staple "$DMG_OUT"
    fi
  fi
  echo "==> Wrote ${DMG_OUT}"
fi
