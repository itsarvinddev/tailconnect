#!/usr/bin/env bash
set -Eeuo pipefail

# Builds a polished, HiDPI Retina macOS .dmg installer with:
#   - Compact 660x400 pt Finder icon-view window (no toolbar/sidebar/status bar)
#   - HiDPI @1x/@2x multi-representation TIFF background (adaptive Dark & Light)
#   - TailConnect.app positioned left (180,204) -> Applications positioned right (480,204)
#   - Custom TailConnect .VolumeIcon.icns on the mounted volume
#   - Deterministic binary .DS_Store (zero AppleScript / Finder GUI flakiness)
#
# Usage:
#   scripts/build-macos-dmg.sh <app_bundle_path> <app_display_name> <volname> <out_dmg> [appearance: adaptive|dark]

if [ "$#" -lt 4 ] || [ "$#" -gt 5 ]; then
  echo "Usage: $0 <app_bundle_path> <app_display_name> <volname> <out_dmg> [adaptive|dark]" >&2
  exit 2
fi

APP_SRC="$1"
APP_NAME="$2"
VOLNAME="$3"
OUT_DMG="$4"
APPEARANCE="${5:-adaptive}"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
LAYOUT_SWIFT="${ROOT_DIR}/scripts/macos-dmg-layout.swift"
ICON_PNG="${ROOT_DIR}/apps/desktop/build/icons/tailassist-256.png"
ICON_ICNS="${ROOT_DIR}/apps/desktop/build/icons/tailassist.icns"

if [ ! -d "$APP_SRC" ]; then
  echo "ERROR: app bundle not found: $APP_SRC" >&2
  exit 1
fi

WORK="$(mktemp -d "${TAILASSIST_MAC_TEMP_DIR:-${TMPDIR:-/tmp}}/tailassist-dmg.XXXXXX")"
MOUNT_DIR=""

cleanup() {
  if [ -n "$MOUNT_DIR" ] && [ -d "$MOUNT_DIR" ]; then
    hdiutil detach "$MOUNT_DIR" -force >/dev/null 2>&1 || true
  fi
  rm -rf "$WORK"
}
trap cleanup EXIT

STAGE="$WORK/stage"
mkdir -p "$STAGE/.background"
cp -R "$APP_SRC" "$STAGE/$APP_NAME"
ln -s /Applications "$STAGE/Applications"

TITLE="${APP_NAME%.app}"
if [ -f "$ICON_ICNS" ]; then
  cp "$ICON_ICNS" "$STAGE/.VolumeIcon.icns"
fi

# Generate crisp @1x (660x400) and @2x (1320x800) Retina artwork and combine into a single HiDPI TIFF.
HAS_LAYOUT=0
if command -v swift >/dev/null 2>&1 && [ -f "$LAYOUT_SWIFT" ] && [ -f "$ICON_PNG" ]; then
  swift "$LAYOUT_SWIFT" render \
    --icon "$ICON_PNG" \
    --out-1x "$WORK/bg.png" \
    --out-2x "$WORK/bg@2x.png" \
    --title "$TITLE" \
    --appearance "$APPEARANCE"
  if command -v tiffutil >/dev/null 2>&1; then
    tiffutil -cathidpicheck "$WORK/bg.png" "$WORK/bg@2x.png" -out "$STAGE/.background/background.tiff" >/dev/null
    BG_FILENAME="background.tiff"
  else
    cp "$WORK/bg@2x.png" "$STAGE/.background/background.png"
    BG_FILENAME="background.png"
  fi
  HAS_LAYOUT=1
fi

RW_DMG="$WORK/rw.dmg"

retry_hdiutil() {
  local label="$1"
  shift
  local attempt
  for attempt in 1 2 3 4 5; do
    if "$@" >/dev/null; then
      return 0
    fi
    echo "hdiutil ${label} attempt ${attempt} failed (retrying in 3s)..." >&2
    sleep 3
  done
  echo "ERROR: hdiutil ${label} failed after 5 attempts" >&2
  return 1
}

# Create a read-write HFS+ image so we can record exact mounted CNIDs, custom volume
# icon FinderInfo, hidden flags, and binary .DS_Store before compressing to UDZO.
rm -f "$RW_DMG"
retry_hdiutil "create-rw" hdiutil create \
  -fs HFS+ \
  -volname "$VOLNAME" \
  -srcfolder "$STAGE" \
  -format UDRW \
  -ov "$RW_DMG"

MOUNT_DIR="$WORK/mnt"
mkdir -p "$MOUNT_DIR"
retry_hdiutil "attach-rw" hdiutil attach \
  -readwrite -noverify -noautoopen -nobrowse \
  -mountpoint "$MOUNT_DIR" "$RW_DMG"

if [ -f "$MOUNT_DIR/.VolumeIcon.icns" ]; then
  # Set kHasCustomIcon (0x0400) on the root volume's FinderInfo so the mounted disk
  # and Finder title bar display TailConnect's icon instead of a generic drive icon.
  xattr -wx com.apple.FinderInfo \
    0000000000000000040000000000000000000000000000000000000000000000 \
    "$MOUNT_DIR" 2>/dev/null || true
  chflags hidden "$MOUNT_DIR/.VolumeIcon.icns" 2>/dev/null || true
fi

if [ "$HAS_LAYOUT" = "1" ] && [ -f "$MOUNT_DIR/.background/${BG_FILENAME}" ]; then
  chflags hidden "$MOUNT_DIR/.background" 2>/dev/null || true
  swift "$LAYOUT_SWIFT" dsstore \
    --mount "$MOUNT_DIR" \
    --volname "$VOLNAME" \
    --app "$APP_NAME" \
    --bg "$MOUNT_DIR/.background/${BG_FILENAME}"
fi

rm -rf "$MOUNT_DIR/.fseventsd" "$MOUNT_DIR/.Trashes" 2>/dev/null || true
sync

# Detach cleanly (Spotlight mds_stores occasionally holds a brief reference on macOS 15+).
detached=0
for attempt in 1 2 3 4 5; do
  if hdiutil detach "$MOUNT_DIR" >/dev/null 2>&1; then
    detached=1
    break
  fi
  sleep 2
done
if [ "$detached" != "1" ]; then
  hdiutil detach "$MOUNT_DIR" -force >/dev/null 2>&1 || true
fi
MOUNT_DIR=""

mkdir -p "$(dirname "$OUT_DMG")"
TMP_OUT="$WORK/final.dmg"
rm -f "$TMP_OUT"
retry_hdiutil "convert-udzo" hdiutil convert \
  "$RW_DMG" -format UDZO -imagekey zlib-level=9 -ov -o "$TMP_OUT"
mv -f "$TMP_OUT" "$OUT_DMG"
