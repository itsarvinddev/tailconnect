#!/usr/bin/env bash
set -euo pipefail

# Signs /Applications/TailConnect.app locally on macOS with an installed
# Apple Development or Developer ID Application certificate so macOS TCC
# Accessibility & Screen Recording permissions match cleanly and persist
# across future rebuilds (unlike ad-hoc signatures whose CDHash changes).
#
# Usage: ./scripts/sign-macos-local.sh [/Applications/TailConnect.app] [identity]
APP_PATH="${1:-/Applications/TailConnect.app}"
if [ -z "${1:-}" ] && [ ! -d "$APP_PATH" ] && [ -d /Applications/TailAssist.app ]; then
  APP_PATH=/Applications/TailAssist.app
fi
APP_PATH="${APP_PATH%/}"
IDENTITY="${2:-}"

if [ "$(uname -s)" != "Darwin" ]; then
  echo "Run this script locally on macOS." >&2
  exit 1
fi

if [ ! -d "$APP_PATH" ]; then
  echo "App bundle not found: $APP_PATH" >&2
  exit 1
fi

if [ -z "$IDENTITY" ]; then
  IDENTITY="$(security find-identity -v -p codesigning | awk -F'"' '/Developer ID Application/ { print $2; exit }')"
fi
if [ -z "$IDENTITY" ]; then
  IDENTITY="$(security find-identity -v -p codesigning | awk -F'"' '/Apple Development/ { print $2; exit }')"
fi

if [ -z "$IDENTITY" ]; then
  echo "No Apple Development or Developer ID Application signing certificate found in Keychain." >&2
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
    codesign --force --identifier "$sign_identifier" --sign "$IDENTITY" "$APP_PATH/Contents/MacOS/$bin"
  fi
done
codesign --force --sign "$IDENTITY" "$APP_PATH"
codesign --verify --deep --strict "$APP_PATH"
codesign -dvv "$APP_PATH" 2>&1 | grep -E "Identifier=|Authority=|TeamIdentifier=" || true
echo "==> Done! Launch $APP_PATH. macOS Accessibility & Screen Recording permissions will now persist across updates."
