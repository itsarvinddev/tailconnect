#!/usr/bin/env bash
set -euo pipefail

# Produce a notarized disk image from a copy of an existing production app.
# The input app and its installed permissions are left untouched.
#
# Usage:
#   APPLE_SIGN_IDENTITY="Developer ID Application: Name (TEAMID)" \
#   APPLE_NOTARY_PROFILE="tailassist-notary" \
#   ./scripts/notarize-macos.sh [/Applications/TailConnect.app] [out.dmg]
APP_PATH="${1:-/Applications/TailConnect.app}"
if [ -z "${1:-}" ] && [ ! -d "$APP_PATH" ] && [ -d /Applications/TailAssist.app ]; then
  APP_PATH=/Applications/TailAssist.app
fi
APP_PATH="${APP_PATH%/}"
DMG_OUT="${2:-dist/TailConnect-notarized.dmg}"
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
source "$ROOT_DIR/scripts/macos-signing.sh"

if [ ! -d "$APP_PATH" ]; then
  echo "App bundle not found: $APP_PATH" >&2
  exit 1
fi
macos_configure_signing 1
BUNDLE_ID="$(plutil -extract CFBundleIdentifier raw -o - "$APP_PATH/Contents/Info.plist")"
if [ "$BUNDLE_ID" != dev.itsarvind.tailassist ]; then
  echo "Expected a production TailConnect bundle." >&2
  exit 1
fi

STAGE="$(mktemp -d "${TAILASSIST_MAC_TEMP_DIR:-${TMPDIR:-/tmp}}/tailassist-package.XXXXXX")"
trap 'rm -rf "$STAGE"' EXIT
mkdir -p "$(dirname "$DMG_OUT")" "$STAGE/dmg"
APP_COPY="$STAGE/dmg/TailConnect.app"
ditto "$APP_PATH" "$APP_COPY"
macos_sign_app "$APP_COPY" "$BUNDLE_ID" "$STAGE"
ln -s /Applications "$STAGE/dmg/Applications"
hdiutil create -volname TailConnect -srcfolder "$STAGE/dmg" -format UDZO "$STAGE/TailConnect.dmg" >/dev/null
macos_sign_dmg "$STAGE/TailConnect.dmg"
mv -f "$STAGE/TailConnect.dmg" "$DMG_OUT"
echo "==> Verified signed and notarized disk image: $DMG_OUT"
