#!/usr/bin/env bash
set -Eeuo pipefail
trap 'printf "macOS packaging failed at line %s (exit %s)\n" "$LINENO" "$?" >&2' ERR

TEST_APP="${TAILCONNECT_MAC_TEST_APP:-0}"
BUNDLE_ID="dev.itsarvind.tailassist"
if [ "$TEST_APP" = "1" ]; then
  if [ "$(uname -s)" != "Darwin" ] || ! command -v swiftc >/dev/null 2>&1; then
    echo "TAILCONNECT_MAC_TEST_APP=1 requires macOS and swiftc for the native test shell" >&2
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
source "$ROOT_DIR/scripts/macos-signing.sh"
macos_configure_signing "${TAILCONNECT_REQUIRE_SIGNING:-0}"
if [ "${TAILCONNECT_REQUIRE_SIGNING:-0}" = 1 ] && ! command -v swiftc >/dev/null; then
  echo "A signed release requires the native Swift app shell." >&2
  exit 1
fi

if [ ! -f "apps/desktop/build/icons/tailconnect.icns" ]; then
  node scripts/gen-desktop-icons.mjs
fi

mkdir -p "$OUT_DIR"
STAGE="$(mktemp -d "${TAILCONNECT_MAC_TEMP_DIR:-${TMPDIR:-/tmp}}/tailassist-package.XXXXXX")"
trap 'rm -rf "$STAGE"' EXIT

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
  if [ -n "${TAILCONNECT_MAC_PREBUILT_DIR:-}" ]; then
    local name="${out##*/}"
    local go_arch native_arch source
    for go_arch in arm64 amd64; do
      if [ "$ARCH" != "universal" ] && [ "$ARCH" != "$go_arch" ]; then continue; fi
      native_arch=arm64
      if [ "$go_arch" = "amd64" ]; then native_arch=x86_64; fi
      source="${TAILCONNECT_MAC_PREBUILT_DIR}/${go_arch}/${name}"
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
cp apps/desktop/build/icons/tailconnect.icns "$APP_DIR/Contents/Resources/tailassist.icns"
cp LICENSE "$APP_DIR/Contents/Resources/LICENSE"
if [ -f "apps/desktop/build/icons/tailconnect-mark-1024.png" ]; then
  cp apps/desktop/build/icons/tailconnect-mark-1024.png "$APP_DIR/Contents/Resources/tailassist-mark.png"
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
    apps/desktop/build/darwin/TailConnectDisplay.m -o "$out"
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

compile_unlock_target() {
  local native_arch="$1"
  local role="$2"
  local out="$3"
  local service_flag=0
  if [ "$role" = "service" ]; then service_flag=1; fi
  clang -O2 -fobjc-arc -fblocks -mmacosx-version-min=13.0 -arch "$native_arch" \
    -DTAILCONNECT_UNLOCK_SERVICE="$service_flag" \
    -framework Foundation -framework ApplicationServices -framework CoreGraphics \
    -framework IOKit -framework Security -framework ServiceManagement \
    -framework SystemConfiguration \
    apps/desktop/build/darwin/TailConnectUnlock.m -o "$out"
}

if [ "$(uname -s)" = "Darwin" ] && command -v swiftc >/dev/null 2>&1; then
  SHELL_FRAMEWORKS=(
    -framework Cocoa -framework WebKit -framework ApplicationServices
    -framework CoreGraphics -framework CoreMedia -framework CoreVideo
    -framework AudioToolbox -framework ScreenCaptureKit -framework VideoToolbox
    -framework Metal -framework QuartzCore
    -framework Security -framework ServiceManagement
  )
  HID_FRAMEWORKS=(-framework ApplicationServices -framework CoreGraphics -framework IOKit apps/desktop/build/darwin/app/ConsoleSession.swift)
  # SMAppService daemon plist labels are machine-global, so omit LaunchDaemons from the test bundle.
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

    compile_swift_target arm64 apps/desktop/build/darwin/TailConnectHID.swift "$STAGE/tailassist-hid.arm64" "${HID_FRAMEWORKS[@]}"
    compile_swift_target x86_64 apps/desktop/build/darwin/TailConnectHID.swift "$STAGE/tailassist-hid.x86_64" "${HID_FRAMEWORKS[@]}"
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
    compile_swift_target "$SWIFT_ARCH" apps/desktop/build/darwin/TailConnectHID.swift "$APP_DIR/Contents/MacOS/tailassist-hid" "${HID_FRAMEWORKS[@]}"
  fi
else
  cat > "$APP_DIR/Contents/MacOS/TailAssist" <<'EOF'
#!/bin/sh
DIR="$(cd "$(dirname "$0")" && pwd)"
LOG_DIR="$HOME/Library/Logs/TailConnect"
mkdir -p "$LOG_DIR"
export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin:${PATH:-}"
nohup "$DIR/tailassist-desktop" >>"$LOG_DIR/desktop.log" 2>&1 </dev/null &
exit 0
EOF
  chmod 0755 "$APP_DIR/Contents/MacOS/TailAssist"
fi
cp LICENSE README.md "$STAGE/"

if [ "$(uname -s)" = Darwin ]; then
  macos_sign_app "$APP_DIR" "$BUNDLE_ID" "$STAGE"
fi

ARCHIVE_BASE="tailconnect_${VERSION}_darwin_${ARCH}"
ARCHIVE="$STAGE/TailConnect.app.tar.gz"
COPYFILE_DISABLE=1 tar -C "$STAGE" -czf "$ARCHIVE" TailAssist.app LICENSE README.md
if [ "$(uname -s)" = Darwin ] && [ "$MAC_NOTARIZE" = 1 ]; then
  # macOS tar COPYFILE_DISABLE=1 strips AppleDouble metadata; re-extract and verify codesign and stapler tickets survive.
  mkdir "$STAGE/unpacked"
  tar -xzf "$ARCHIVE" -C "$STAGE/unpacked"
  codesign --verify --deep --strict "$STAGE/unpacked/TailAssist.app"
  xcrun stapler validate "$STAGE/unpacked/TailAssist.app"
fi

if [ "$(uname -s)" = "Darwin" ] && command -v hdiutil >/dev/null 2>&1; then
  if [ "$TEST_APP" = "1" ]; then
    DMG_APP_NAME="TailConnect Test.app"
    DMG_VOLNAME="TailConnect Test"
  else
    DMG_APP_NAME="TailConnect.app"
    DMG_VOLNAME="TailConnect ${VERSION}"
  fi
  DMG_OUT="${OUT_DIR}/${ARCHIVE_BASE}.dmg"
  "$ROOT_DIR/scripts/build-macos-dmg.sh" "$APP_DIR" "$DMG_APP_NAME" "$DMG_VOLNAME" "$STAGE/TailConnect.dmg"
  macos_sign_dmg "$STAGE/TailConnect.dmg"
  mv -f "$STAGE/TailConnect.dmg" "$DMG_OUT"
  echo "==> Wrote ${DMG_OUT}"
fi
mv -f "$ARCHIVE" "${OUT_DIR}/${ARCHIVE_BASE}.app.tar.gz"
echo "==> Wrote ${OUT_DIR}/${ARCHIVE_BASE}.app.tar.gz"

if [ "$(uname -s)" = "Darwin" ] && [ "$TEST_APP" != "1" ] && command -v ditto >/dev/null 2>&1; then
  mkdir "$STAGE/zip"
  ditto "$APP_DIR" "$STAGE/zip/TailConnect.app"
  ditto -c -k --sequesterRsrc --keepParent "$STAGE/zip/TailConnect.app" "${OUT_DIR}/${ARCHIVE_BASE}.zip"
  if [ "$MAC_NOTARIZE" = 1 ]; then
    mkdir "$STAGE/zip-check"
    ditto -x -k "${OUT_DIR}/${ARCHIVE_BASE}.zip" "$STAGE/zip-check"
    codesign --verify --deep --strict "$STAGE/zip-check/TailConnect.app"
    xcrun stapler validate "$STAGE/zip-check/TailConnect.app"
  fi
  echo "==> Wrote ${OUT_DIR}/${ARCHIVE_BASE}.zip"
fi
