#!/usr/bin/env bash
# Shared by the package builder and standalone notarization. Callers use set -euo pipefail.

macos_notarytool() {
  if [ -n "${APPLE_NOTARY_PROFILE:-}" ]; then
    xcrun notarytool "$@" --keychain-profile "$APPLE_NOTARY_PROFILE"
  elif [ -n "${APPLE_API_KEY_PATH:-}" ]; then
    xcrun notarytool "$@" --key "$APPLE_API_KEY_PATH" --key-id "$APPLE_API_KEY_ID" --issuer "$APPLE_API_ISSUER"
  else
    xcrun notarytool "$@" --apple-id "$APPLE_ID" --team-id "$APPLE_TEAM_ID" --password "$APPLE_APP_PASSWORD"
  fi
}

macos_select_developer_id() {
  local identities index fingerprint label count=0
  identities="$(security find-identity -v -p codesigning)"
  # Resolve the exact certificate once. Never let codesign pick a partial
  # name or switch publishers when a second team is added to the Keychain.
  while read -r index fingerprint label; do
    label="${label#\"}"
    label="${label%\"}"
    case "$label" in "Developer ID Application: "*) ;; *) continue ;; esac
    if [ -n "${APPLE_SIGN_IDENTITY:-}" ] && [ "$label" != "$APPLE_SIGN_IDENTITY" ] && [ "$fingerprint" != "$APPLE_SIGN_IDENTITY" ]; then
      continue
    fi
    if [ -n "${APPLE_TEAM_ID:-}" ] && [[ "$label" != *" ($APPLE_TEAM_ID)" ]]; then continue; fi
    MAC_SIGN_ID="$fingerprint"
    MAC_SIGN_NAME="$label"
    count=$((count+1))
  done <<< "$identities"
  if [ "$count" -ne 1 ]; then
    echo "Expected one valid Developer ID Application identity (found $count). Install the certificate with its private key or set APPLE_SIGN_IDENTITY to its exact name or fingerprint." >&2
    return 1
  fi
}

macos_configure_signing() {
  local required="$1" tool
  MAC_SIGN_ID="${APPLE_SIGN_IDENTITY:-}"
  MAC_SIGN_NAME="$MAC_SIGN_ID"
  MAC_NOTARIZE=0
  if [ -n "${APPLE_NOTARY_PROFILE:-}" ] \
    || { [ -n "${APPLE_API_KEY_PATH:-}" ] && [ -n "${APPLE_API_KEY_ID:-}" ] && [ -n "${APPLE_API_ISSUER:-}" ]; } \
    || { [ -n "${APPLE_ID:-}" ] && [ -n "${APPLE_TEAM_ID:-}" ] && [ -n "${APPLE_APP_PASSWORD:-}" ]; }; then
    MAC_NOTARIZE=1
  fi
  case "$required" in
    0) ;;
    1)
      if [ "$(uname -s)" != Darwin ]; then
        echo "Signed macOS releases require macOS." >&2
        return 1
      fi
      if [ "${TAILASSIST_MAC_ADHOC:-0}" != 0 ] || [ "${TAILASSIST_MAC_TEST_APP:-0}" != 0 ]; then
        echo "Release signing cannot use ad hoc or test builds." >&2
        return 1
      fi
      if [ "$MAC_NOTARIZE" != 1 ]; then
        echo "Set APPLE_NOTARY_PROFILE, APPLE_API_KEY_PATH with APPLE_API_KEY_ID and APPLE_API_ISSUER, or APPLE_ID with APPLE_TEAM_ID and APPLE_APP_PASSWORD for release notarization." >&2
        return 1
      fi
      for tool in security codesign xcrun spctl ditto hdiutil plutil; do
        command -v "$tool" >/dev/null || { echo "Missing macOS release tool: $tool" >&2; return 1; }
      done
      xcrun --find stapler >/dev/null
      macos_select_developer_id
      # Check the credentials before compiling or submitting anything.
      macos_notarytool history --output-format json >/dev/null
      return 0
      ;;
    *) echo "TAILCONNECT_REQUIRE_SIGNING must be 0 or 1." >&2; return 1 ;;
  esac

  if [ -z "$MAC_SIGN_ID" ] && [ "${TAILASSIST_MAC_ADHOC:-0}" != 1 ] && [ "$(uname -s)" = Darwin ]; then
    # A stable local identity keeps development permissions across updates.
    if security show-keychain-info "$HOME/Library/Keychains/login.keychain-db" >/dev/null 2>&1; then
      MAC_SIGN_ID="$(security find-identity -v -p codesigning | awk -F'"' '
        /^ *[0-9]+\)/ && $2 ~ /^Developer ID Application:/ && !release { release=$2 }
        /^ *[0-9]+\)/ && $2 ~ /^Apple Development:/ && !dev { dev=$2 }
        END { print release ? release : dev }')"
      MAC_SIGN_NAME="$MAC_SIGN_ID"
    fi
  fi
  if [[ "$MAC_SIGN_NAME" != "Developer ID Application: "* ]]; then MAC_NOTARIZE=0; fi
}

macos_verify_signature() {
  local target="$1" details
  codesign --verify --strict --verbose=2 "$target"
  details="$(codesign --display --verbose=4 "$target" 2>&1)"
  if ! grep -Fqx "Authority=$MAC_SIGN_NAME" <<< "$details" || ! grep -q '^Timestamp=' <<< "$details"; then
    echo "Missing secure timestamp or unexpected signing identity on $target" >&2
    return 1
  fi
  if [ "$2" = app ] && [[ "$details" != *"(runtime)"* ]]; then
    echo "Hardened runtime missing on $target" >&2
    return 1
  fi
}

macos_notarize() {
  local submission="$1" target="$2" kind="$3" result
  result="$(macos_notarytool submit "$submission" --wait --output-format plist)"
  if [ "$(plutil -extract status raw -o - - <<< "$result")" != Accepted ]; then
    echo "Apple did not accept $submission. Check the notarytool log for this submission." >&2
    plutil -p - <<< "$result" >&2
    return 1
  fi
  xcrun stapler staple "$target"
  xcrun stapler validate "$target"
  macos_verify_signature "$target" "$kind"
  if [ "$kind" = app ]; then
    spctl --assess --type execute --verbose=2 "$target"
  else
    spctl --assess --type open --context context:primary-signature --verbose=2 "$target"
  fi
}

macos_sign_app() {
  local app="$1" bundle_id="$2" stage="$3" bin path identifier
  local options=(--sign "${MAC_SIGN_ID:--}")
  if [ -n "$MAC_SIGN_ID" ]; then options+=(--timestamp); fi
  if [[ "$MAC_SIGN_NAME" = "Developer ID Application: "* ]]; then
    options+=(--options runtime)
  fi
  echo "==> Signing TailConnect.app with ${MAC_SIGN_NAME:-an ad hoc development signature}..."
  xattr -cr "$app"
  for bin in tailassist-desktop tailassist-agent tailassist-updater tailassist-hid tailassist-display tailassist-unlock-service tailassist-unlock-client TailAssist; do
    path="$app/Contents/MacOS/$bin"
    if [ ! -f "$path" ]; then continue; fi
    case "$bin" in
      tailassist-unlock-service) identifier="dev.itsarvind.tailassist.unlock-service" ;;
      tailassist-unlock-client) identifier="dev.itsarvind.tailassist.unlock-client" ;;
      TailAssist) identifier="$bundle_id" ;;
      *) identifier="$bin" ;;
    esac
    codesign --force "${options[@]}" --identifier "$identifier" "$path"
    if [ "$MAC_NOTARIZE" = 1 ]; then macos_verify_signature "$path" app; fi
  done
  if [[ "$MAC_SIGN_NAME" = "Developer ID Application: "* ]]; then
    options+=(--entitlements "$ROOT_DIR/apps/desktop/build/darwin/entitlements.plist")
  fi
  codesign --force "${options[@]}" --identifier "$bundle_id" "$app"
  codesign --verify --deep --strict --verbose=2 "$app"
  if [ "$MAC_NOTARIZE" = 1 ]; then
    echo "==> Notarizing TailConnect.app..."
    local archive="$stage/TailConnect-notarize.zip"
    ditto -c -k --keepParent "$app" "$archive"
    macos_notarize "$archive" "$app" app
    rm -f "$archive"
  fi
}

macos_sign_dmg() {
  local image="$1"
  if [ -n "$MAC_SIGN_ID" ]; then
    codesign --force --timestamp --sign "$MAC_SIGN_ID" "$image"
    if [ "$MAC_NOTARIZE" = 1 ]; then
      echo "==> Notarizing disk image..."
      macos_notarize "$image" "$image" dmg
    fi
  fi
}
