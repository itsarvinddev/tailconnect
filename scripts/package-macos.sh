#!/usr/bin/env bash
set -Eeuo pipefail
trap 'printf "macOS packaging failed at line %s (exit %s)\n" "$LINENO" "$?" >&2' ERR

# Packages TailConnect into a native macOS TailConnect.app bundle (.app.tar.gz,
# plus .dmg via hdiutil when run on macOS), supporting arm64, amd64, or
# Universal 2 (arm64 + x86_64 via lipo), Developer ID hardened-runtime signing,
# and Apple Notarization + stapling.
#
# Usage: scripts/package-macos.sh <version> <arch: arm64|amd64|universal> [out_dir]
# Optional signing/notarization env vars (macOS only):
#   APPLE_SIGN_IDENTITY   e.g. "Developer ID Application: Your Name (TEAMID)"
#   APPLE_NOTARY_PROFILE  Keychain profile created with `xcrun notarytool store-credentials`
#   (or APPLE_ID + APPLE_TEAM_ID + APPLE_APP_PASSWORD)
#   TAILASSIST_MAC_PREBUILT_DIR  Optional cross-built Go binaries, grouped by arm64/amd64.
#   TAILASSIST_MAC_TEST_APP=1   Native, local-only test bundle with isolated state and permissions.
TEST_APP="${TAILASSIST_MAC_TEST_APP:-0}"
BUNDLE_ID="dev.itsarvind.tailassist"
if [ "$TEST_APP" = "1" ]; then
  # The native shell enforces the test configuration. Never ship the fallback
  # shell with a test identity and production defaults.
  if [ "$(uname -s)" != "Darwin" ] || ! command -v swiftc >/dev/null 2>&1; then
    echo "TAILASSIST_MAC_TEST_APP=1 requires macOS and swiftc for the native test shell" >&2
    exit 1
  fi
  BUNDLE_ID="dev.itsarvind.tailassist.test"
fi
VERSION="${1:-0.1.0}"
ARCH="${2:-arm64}"
OUT_DIR="${3:-dist}"
CLEAN_VERSION="${VERSION#v}"
SHORT_VERSION="${CLEAN_VERSION%%[-+]*}"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

if [ ! -f "apps/desktop/build/icons/tailassist.icns" ]; then
  node scripts/gen-desktop-icons.mjs
fi

mkdir -p "$OUT_DIR"
STAGE="$(mktemp -d "${TAILASSIST_MAC_TEMP_DIR:-${TMPDIR:-/tmp}}/tailassist-package.XXXXXX")"
trap 'rm -rf "$STAGE"' EXIT

# Keep the archive root and native launcher names required by released
# updaters. DMGs install the same signed bundle as TailConnect.app.
APP_DIR="$STAGE/TailAssist.app"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"

build_go_bin() {
  local pkg="$1"
  local out="$2"
  local tags="${3:-}"
  local tag_args=()
  if [ -n "$tags" ]; then
    tag_args=(-tags "$tags")
  fi
  if [ -n "${TAILASSIST_MAC_PREBUILT_DIR:-}" ]; then
    local name="${out##*/}"
    local go_arch native_arch source
    for go_arch in arm64 amd64; do
      if [ "$ARCH" != "universal" ] && [ "$ARCH" != "$go_arch" ]; then continue; fi
      native_arch=arm64
      if [ "$go_arch" = "amd64" ]; then native_arch=x86_64; fi
      source="${TAILASSIST_MAC_PREBUILT_DIR}/${go_arch}/${name}"
      if [ ! -f "$source" ] || [ "$(lipo -archs "$source")" != "$native_arch" ]; then
        echo "ERROR: missing or incorrect ${go_arch} prebuilt Go binary: $source" >&2
        exit 1
      fi
      if [ "$ARCH" = "universal" ]; then
        cp "$source" "${out}.${go_arch}"
      else
        cp "$source" "$out"
      fi
    done
    if [ "$ARCH" = "universal" ]; then
      lipo -create -output "$out" "${out}.arm64" "${out}.amd64"
      rm -f "${out}.arm64" "${out}.amd64"
    fi
    chmod 0755 "$out"
    return
  fi
  if [ "$ARCH" = "universal" ]; then
    if ! command -v lipo >/dev/null 2>&1; then
      echo "ERROR: universal macOS packaging requires macOS lipo" >&2
      exit 1
    fi
    CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath ${tag_args[@]+"${tag_args[@]}"} \
      -ldflags="-s -w -X main.appVersion=${VERSION}" -o "${out}.arm64" "$pkg"
    CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath ${tag_args[@]+"${tag_args[@]}"} \
      -ldflags="-s -w -X main.appVersion=${VERSION}" -o "${out}.amd64" "$pkg"
    lipo -create -output "$out" "${out}.arm64" "${out}.amd64"
    rm -f "${out}.arm64" "${out}.amd64"
  else
    CGO_ENABLED=0 GOOS=darwin GOARCH="$ARCH" go build -trimpath ${tag_args[@]+"${tag_args[@]}"} \
      -ldflags="-s -w -X main.appVersion=${VERSION}" -o "$out" "$pkg"
  fi
}

TS_BUILD_TAGS="$(tr -d '\r\n' < scripts/ts-build-tags.txt)"

echo "==> Building darwin/${ARCH} binaries (version=${VERSION})..."
build_go_bin ./apps/desktop "$APP_DIR/Contents/MacOS/tailassist-desktop" "embedui,${TS_BUILD_TAGS}"
if [ "$TEST_APP" != "1" ]; then
  build_go_bin ./apps/agent "$APP_DIR/Contents/MacOS/tailassist-agent" slim_agent
  build_go_bin ./apps/updater-helper "$APP_DIR/Contents/MacOS/tailassist-updater" ""
fi

sed -e "s|<string>0.1.0</string>|<string>${SHORT_VERSION}</string>|g" \
  apps/desktop/build/darwin/Info.plist > "$APP_DIR/Contents/Info.plist"
if [ "$TEST_APP" = "1" ]; then
  plutil -replace CFBundleName -string "TailConnect Test" "$APP_DIR/Contents/Info.plist"
  plutil -replace CFBundleDisplayName -string "TailConnect Test" "$APP_DIR/Contents/Info.plist"
  plutil -replace CFBundleIdentifier -string "$BUNDLE_ID" "$APP_DIR/Contents/Info.plist"
fi
cp apps/desktop/build/icons/tailassist.icns "$APP_DIR/Contents/Resources/tailassist.icns"
cp LICENSE "$APP_DIR/Contents/Resources/LICENSE"
if [ -f "apps/desktop/build/icons/tailassist-mark-1024.png" ]; then
  cp apps/desktop/build/icons/tailassist-mark-1024.png "$APP_DIR/Contents/Resources/tailassist-mark.png"
fi
if [ "$TEST_APP" != "1" ] && [ -f "scripts/sign-macos-local.sh" ]; then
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
  local srcs=()
  local src_count=0
  if [ -d "$src" ]; then
    local f
    for f in "$src"/*.swift; do
      if [ -f "$f" ]; then
        srcs+=("$f")
        src_count=$((src_count + 1))
      fi
    done
    if [ "$src_count" -eq 0 ]; then
      echo "ERROR: no Swift source files found in $src" >&2
      exit 1
    fi
  else
    srcs=("$src")
    src_count=1
  fi
  if [ -n "${CLANG_MODULE_CACHE_PATH:-}" ]; then
    swiftc -O -target "${swift_arch}-apple-macos13.0" -module-cache-path "$CLANG_MODULE_CACHE_PATH" ${@+"$@"} "${srcs[@]}" -o "$out"
  else
    swiftc -O -target "${swift_arch}-apple-macos13.0" ${@+"$@"} "${srcs[@]}" -o "$out"
  fi
}

# Unlock is optional at runtime: packaging never registers or launches it.
compile_unlock_target() {
  local native_arch="$1"
  local role="$2"
  local out="$3"
  local service_flag=0
  if [ "$role" = "service" ]; then service_flag=1; fi
  clang -O2 -fobjc-arc -fblocks -mmacosx-version-min=13.0 -arch "$native_arch" \
    -DTAILASSIST_UNLOCK_SERVICE="$service_flag" \
    -framework Foundation -framework ApplicationServices -framework CoreGraphics \
    -framework IOKit -framework Security -framework ServiceManagement \
    -framework SystemConfiguration \
    apps/desktop/build/darwin/TailAssistUnlock.m -o "$out"
}

if [ "$(uname -s)" = "Darwin" ] && command -v swiftc >/dev/null 2>&1; then
  SHELL_FRAMEWORKS=(
    -framework Cocoa -framework WebKit -framework ApplicationServices
    -framework CoreGraphics -framework CoreMedia -framework CoreVideo
    -framework AudioToolbox -framework ScreenCaptureKit -framework VideoToolbox
    -framework Security -framework ServiceManagement
  )
  HID_FRAMEWORKS=(-framework ApplicationServices -framework CoreGraphics -framework IOKit apps/desktop/build/darwin/app/ConsoleSession.swift)
  # The unlock service uses a system-wide launchd label shared by installations.
  if [ "$TEST_APP" != "1" ]; then
    mkdir -p "$APP_DIR/Contents/Library/LaunchDaemons"
    cp apps/desktop/build/darwin/dev.itsarvind.tailassist.unlock.plist "$APP_DIR/Contents/Library/LaunchDaemons/"
    for role in service client; do
      if [ "$ARCH" = "universal" ]; then
        compile_unlock_target arm64 "$role" "$STAGE/tailassist-unlock-$role.arm64"
        compile_unlock_target x86_64 "$role" "$STAGE/tailassist-unlock-$role.x86_64"
        lipo -create -output "$APP_DIR/Contents/MacOS/tailassist-unlock-$role" \
          "$STAGE/tailassist-unlock-$role.arm64" "$STAGE/tailassist-unlock-$role.x86_64"
        rm -f "$STAGE/tailassist-unlock-$role.arm64" "$STAGE/tailassist-unlock-$role.x86_64"
      else
        native_arch=arm64
        if [ "$ARCH" = "amd64" ]; then native_arch=x86_64; fi
        compile_unlock_target "$native_arch" "$role" "$APP_DIR/Contents/MacOS/tailassist-unlock-$role"
      fi
    done
  fi


  if [ "$ARCH" = "universal" ]; then
    echo "==> Compiling Universal 2 (arm64 + x86_64) native macOS shell & HID helper..."
    compile_display_target arm64 "$STAGE/tailassist-display.arm64"
    compile_display_target x86_64 "$STAGE/tailassist-display.x86_64"
    lipo -create -output "$APP_DIR/Contents/MacOS/tailassist-display" "$STAGE/tailassist-display.arm64" "$STAGE/tailassist-display.x86_64"
    rm -f "$STAGE/tailassist-display.arm64" "$STAGE/tailassist-display.x86_64"
    compile_swift_target arm64 apps/desktop/build/darwin/app "$STAGE/TailAssist.arm64" "${SHELL_FRAMEWORKS[@]}"
    compile_swift_target x86_64 apps/desktop/build/darwin/app "$STAGE/TailAssist.x86_64" "${SHELL_FRAMEWORKS[@]}"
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
    compile_swift_target "$SWIFT_ARCH" apps/desktop/build/darwin/app "$APP_DIR/Contents/MacOS/TailAssist" "${SHELL_FRAMEWORKS[@]}"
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

SIGN_IDENTITY="${APPLE_SIGN_IDENTITY:-}"
if [ "$(uname -s)" = "Darwin" ] && [ -z "$SIGN_IDENTITY" ] && [ "${TAILASSIST_MAC_ADHOC:-0}" != "1" ]; then
  # Auto-detect a stable Apple code-signing certificate when the keychain is
  # unlocked so macOS TCC Accessibility & Screen Recording permissions persist
  # automatically across every update (ad-hoc builds change CDHash every build).
  if security show-keychain-info "$HOME/Library/Keychains/login.keychain-db" >/dev/null 2>&1; then
    SIGN_IDENTITY="$(security find-identity -v -p codesigning 2>/dev/null | awk -F'"' '/Developer ID Application/ { print $2; exit }')"
    if [ -z "$SIGN_IDENTITY" ]; then
      SIGN_IDENTITY="$(security find-identity -v -p codesigning 2>/dev/null | awk -F'"' '/Apple Development/ { print $2; exit }')"
    fi
  else
    echo "==> Notice: macOS login keychain is locked in this session; unlock it (security unlock-keychain) or run locally on macOS to sign with your persistent Apple certificate." >&2
  fi
fi

if [ "$(uname -s)" = "Darwin" ] && [ -n "$SIGN_IDENTITY" ]; then
  IS_DEVELOPER_ID=0
  case "$SIGN_IDENTITY" in
    "Developer ID Application:"*) IS_DEVELOPER_ID=1 ;;
  esac
  if [ "$IS_DEVELOPER_ID" = "1" ]; then
    echo "==> Signing TailConnect.app inner binaries + bundle with Developer ID hardened runtime ($SIGN_IDENTITY)..."
  else
    echo "==> Signing TailConnect.app inner binaries + bundle with stable Apple certificate ($SIGN_IDENTITY)..."
  fi
  xattr -cr "$APP_DIR"
  for bin in tailassist-desktop tailassist-agent tailassist-updater tailassist-hid tailassist-display tailassist-unlock-service tailassist-unlock-client TailAssist; do
    if [ -f "$APP_DIR/Contents/MacOS/$bin" ]; then
      sign_identifier="$bin"
      case "$bin" in
        tailassist-unlock-service) sign_identifier="dev.itsarvind.tailassist.unlock-service" ;;
        tailassist-unlock-client) sign_identifier="dev.itsarvind.tailassist.unlock-client" ;;
        TailAssist) sign_identifier="$BUNDLE_ID" ;;
      esac
      if [ "$IS_DEVELOPER_ID" = "1" ]; then
        codesign --force --options runtime --timestamp \
          --identifier "$sign_identifier" --sign "$SIGN_IDENTITY" \
          "$APP_DIR/Contents/MacOS/$bin"
      else
        codesign --force --timestamp \
          --identifier "$sign_identifier" --sign "$SIGN_IDENTITY" \
          "$APP_DIR/Contents/MacOS/$bin"
      fi
    fi
  done
  if [ "$IS_DEVELOPER_ID" = "1" ]; then
    codesign --force --options runtime --timestamp \
      --entitlements apps/desktop/build/darwin/entitlements.plist \
      --identifier "$BUNDLE_ID" --sign "$SIGN_IDENTITY" \
      "$APP_DIR"
  else
    codesign --force --timestamp \
      --identifier "$BUNDLE_ID" --sign "$SIGN_IDENTITY" \
      "$APP_DIR"
  fi
  codesign --verify --deep --strict --verbose=2 "$APP_DIR"

  if [ "$SHOULD_NOTARIZE" = "1" ] && [ "$IS_DEVELOPER_ID" = "1" ]; then
    echo "==> Submitting TailConnect.app to Apple Notarization service..."
    APP_ZIP="$STAGE/TailConnect-notarize.zip"
    ditto -c -k --keepParent "$APP_DIR" "$APP_ZIP"
    notarize_path "$APP_ZIP"
    rm -f "$APP_ZIP"
    xcrun stapler staple "$APP_DIR"
    spctl --assess --type execute --verbose=2 "$APP_DIR"
  fi
elif [ "$(uname -s)" = "Darwin" ] && command -v codesign >/dev/null 2>&1; then
  echo "==> Ad-hoc signing TailConnect.app inner binaries + bundle (no Apple signing identity available; set APPLE_SIGN_IDENTITY for persistent TCC permissions across updates)..."
  for bin in tailassist-desktop tailassist-agent tailassist-updater tailassist-hid tailassist-display tailassist-unlock-service tailassist-unlock-client TailAssist; do
    if [ -f "$APP_DIR/Contents/MacOS/$bin" ]; then
      sign_identifier="$bin"
      case "$bin" in
        tailassist-unlock-service) sign_identifier="dev.itsarvind.tailassist.unlock-service" ;;
        tailassist-unlock-client) sign_identifier="dev.itsarvind.tailassist.unlock-client" ;;
        TailAssist) sign_identifier="$BUNDLE_ID" ;;
      esac
      codesign --force --identifier "$sign_identifier" --sign - \
        "$APP_DIR/Contents/MacOS/$bin"
    fi
  done
  codesign --force --identifier "$BUNDLE_ID" --sign - "$APP_DIR"
  codesign --verify --deep --strict --verbose=2 "$APP_DIR"
fi

ARCHIVE_BASE="tailassist_${VERSION}_darwin_${ARCH}"
COPYFILE_DISABLE=1 tar -C "$STAGE" -czf "${OUT_DIR}/${ARCHIVE_BASE}.app.tar.gz" TailAssist.app LICENSE README.md
echo "==> Wrote ${OUT_DIR}/${ARCHIVE_BASE}.app.tar.gz"

if [ "$(uname -s)" = "Darwin" ] && command -v hdiutil >/dev/null 2>&1; then
  DMG_STAGE="$STAGE/dmg"
  mkdir -p "$DMG_STAGE"
  # Dragging the test app from the DMG must not replace a regular install.
  if [ "$TEST_APP" = "1" ]; then
    cp -R "$APP_DIR" "$DMG_STAGE/TailConnect Test.app"
  else
    cp -R "$APP_DIR" "$DMG_STAGE/TailConnect.app"
  fi
  ln -s /Applications "$DMG_STAGE/Applications"
  DMG_OUT="${OUT_DIR}/${ARCHIVE_BASE}.dmg"
  hdiutil create -volname "TailConnect ${VERSION}" -srcfolder "$DMG_STAGE" \
    -ov -format UDZO "$DMG_OUT" >/dev/null
  if [ -n "$SIGN_IDENTITY" ]; then
    codesign --force --timestamp --sign "$SIGN_IDENTITY" "$DMG_OUT"
    if [ "$SHOULD_NOTARIZE" = "1" ] && [ "$IS_DEVELOPER_ID" = "1" ]; then
      echo "==> Notarizing and stapling ${DMG_OUT}..."
      notarize_path "$DMG_OUT"
      xcrun stapler staple "$DMG_OUT"
    fi
  fi
  echo "==> Wrote ${DMG_OUT}"
fi
