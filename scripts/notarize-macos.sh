#!/usr/bin/env bash
set -euo pipefail

# Signs an existing TailConnect.app with a Developer ID Application certificate,
# notarizes it with Apple (`xcrun notarytool`), staples the ticket, and builds
# a signed + notarized + stapled .dmg for zero-Gatekeeper-warning distribution.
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
DMG_OUT="${2:-dist/tailassist_0.2.0_darwin_universal_notarized.dmg}"
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENTITLEMENTS="${ROOT_DIR}/apps/desktop/build/darwin/entitlements.plist"

if [ "$(uname -s)" != "Darwin" ]; then
  echo "Run this script on macOS." >&2
  exit 1
fi
if [ ! -d "$APP_PATH" ]; then
  echo "App bundle not found: $APP_PATH" >&2
  exit 1
fi

IDENTITY="${APPLE_SIGN_IDENTITY:-$(security find-identity -v -p codesigning | awk -F'"' '/Developer ID Application/ { print $2; exit }')}"
if [ -z "$IDENTITY" ]; then
  echo "ERROR: No 'Developer ID Application' certificate found. Export APPLE_SIGN_IDENTITY or install your Developer ID cert in Keychain." >&2
  exit 1
fi

echo "==> Signing $APP_PATH with: $IDENTITY"
xattr -cr "$APP_PATH"
for bin in tailassist-desktop tailassist-agent tailassist-updater tailassist-hid tailassist-display tailassist-unlock-service tailassist-unlock-client TailAssist; do
  if [ -f "$APP_PATH/Contents/MacOS/$bin" ]; then
    sign_identifier="$bin"
    case "$bin" in
      tailassist-unlock-service) sign_identifier="dev.itsarvind.tailassist.unlock-service" ;;
      tailassist-unlock-client) sign_identifier="dev.itsarvind.tailassist.unlock-client" ;;
      TailAssist) sign_identifier="dev.itsarvind.tailassist" ;;
    esac
    codesign --force --options runtime --timestamp --identifier "$sign_identifier" --sign "$IDENTITY" "$APP_PATH/Contents/MacOS/$bin"
  fi
done
codesign --force --options runtime --timestamp --entitlements "$ENTITLEMENTS" --sign "$IDENTITY" "$APP_PATH"
codesign --verify --deep --strict --verbose=2 "$APP_PATH"

STAGE="$(mktemp -d "${TAILASSIST_MAC_TEMP_DIR:-${TMPDIR:-/tmp}}/tailassist-package.XXXXXX")"
trap 'rm -rf "$STAGE"' EXIT

notarize_item() {
  local target="$1"
  if [ -n "${APPLE_NOTARY_PROFILE:-}" ]; then
    xcrun notarytool submit "$target" --keychain-profile "$APPLE_NOTARY_PROFILE" --wait
  elif [ -n "${APPLE_ID:-}" ] && [ -n "${APPLE_TEAM_ID:-}" ] && [ -n "${APPLE_APP_PASSWORD:-}" ]; then
    xcrun notarytool submit "$target" --apple-id "$APPLE_ID" --team-id "$APPLE_TEAM_ID" --password "$APPLE_APP_PASSWORD" --wait
  else
    echo "ERROR: Set APPLE_NOTARY_PROFILE or APPLE_ID + APPLE_TEAM_ID + APPLE_APP_PASSWORD." >&2
    exit 1
  fi
}

echo "==> Notarizing $APP_PATH..."
APP_ZIP="$STAGE/TailConnect.zip"
ditto -c -k --keepParent "$APP_PATH" "$APP_ZIP"
notarize_item "$APP_ZIP"
xcrun stapler staple "$APP_PATH"
spctl --assess --type execute --verbose=2 "$APP_PATH"

mkdir -p "$(dirname "$DMG_OUT")" "$STAGE/dmg"
cp -R "$APP_PATH" "$STAGE/dmg/TailConnect.app"
ln -s /Applications "$STAGE/dmg/Applications"
hdiutil create -volname "TailConnect" -srcfolder "$STAGE/dmg" -ov -format UDZO "$DMG_OUT" >/dev/null
codesign --force --timestamp --sign "$IDENTITY" "$DMG_OUT"
echo "==> Notarizing $DMG_OUT..."
notarize_item "$DMG_OUT"
xcrun stapler staple "$DMG_OUT"
echo "==> Verified & stapled zero-warning distribution DMG: $DMG_OUT"
