#!/usr/bin/env bash
set -euo pipefail

# Signs /Applications/TailAssist.app locally on macOS with an installed
# Apple Development or Developer ID Application certificate so macOS TCC
# Accessibility & Screen Recording permissions match cleanly and persist
# across future rebuilds (unlike ad-hoc signatures whose CDHash changes).
#
# Usage: ./scripts/sign-macos-local.sh [/Applications/TailAssist.app] [identity]
APP_PATH="${1:-/Applications/TailAssist.app}"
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
  IDENTITY="$(security find-identity -v -p codesigning | awk -F'"' '/Developer ID Application|Apple Development/ { print $2; exit }')"
fi

if [ -z "$IDENTITY" ]; then
  echo "No Apple Development or Developer ID Application signing certificate found in Keychain." >&2
  exit 1
fi

echo "==> Signing $APP_PATH with: $IDENTITY"
for bin in tailassist-desktop tailassist-agent tailassist-hid TailAssist; do
  if [ -f "$APP_PATH/Contents/MacOS/$bin" ]; then
    codesign --force --sign "$IDENTITY" "$APP_PATH/Contents/MacOS/$bin"
  fi
done
codesign --force --sign "$IDENTITY" "$APP_PATH"
codesign --verify --deep --strict "$APP_PATH"
codesign -dvv "$APP_PATH" 2>&1 | grep -E "Identifier=|Authority=|TeamIdentifier=" || true
echo "==> Done! Launch TailAssist.app; macOS Accessibility & Screen Recording permissions will now persist across updates."
