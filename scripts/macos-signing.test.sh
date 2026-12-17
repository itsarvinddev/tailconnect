#!/usr/bin/env bash
# Run on any platform. All Apple commands here are fixtures. No keys or network required.
set -euo pipefail
if [ "$#" = 0 ]; then
  for scenario in cross-build local profile account api-key; do
    bash "$0" "$scenario"
  done
  for scenario in wrong-os ad-hoc test-app bad-setting development ambiguous wrong-team wrong-name \
    missing-credentials rejected-credentials rejection bad-staple bad-cert no-runtime no-timestamp bad-dmg; do
    if bash "$0" "$scenario" >/dev/null 2>&1; then
      echo "Expected rejection in $scenario" >&2
      exit 1
    fi
  done
  echo "macOS signing fixture checks passed."
  exit 0
fi

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
source "$ROOT_DIR/scripts/macos-signing.sh"
unset APPLE_TEAM_ID APPLE_APP_PASSWORD APPLE_ID APPLE_SIGN_IDENTITY APPLE_NOTARY_PROFILE APPLE_API_KEY_PATH APPLE_API_KEY_ID APPLE_API_ISSUER
unset TAILASSIST_MAC_ADHOC TAILASSIST_MAC_TEST_APP
scenario="$1"
identity='Developer ID Application: Example Inc. (ABCDEFGHIJ)'
expected_fingerprint=0123456789ABCDEF0123456789ABCDEF01234567
uname() { case "$scenario" in wrong-os|cross-build) echo Linux ;; *) echo Darwin ;; esac; }
security() {
  echo '  1) 1111111111111111111111111111111111111111 "Apple Development: Example"'
  if [ "$scenario" != development ]; then echo "  2) $expected_fingerprint \"$identity\""; fi
  if [ "$scenario" = ambiguous ]; then
    echo '  3) 123456789ABCDEF0123456789ABCDEF012345670 "Developer ID Application: Another Team (1234567890)"'
  fi
}
xattr() { :; }
ditto() { :; }
hdiutil() { return 1; }
plutil() { cat; }
xcrun() {
  case "$1 $2" in
    '--find stapler') ;;
    'notarytool history')
      if [ "$scenario" = rejected-credentials ]; then return 1; fi
      case "$scenario" in
        account) [[ "$*" = *"--apple-id example --team-id ABCDEFGHIJ --password fixture"* ]] ;;
        api-key) [[ "$*" = *"--key /keys/AuthKey_FIXTURE.p8 --key-id FIXTURE --issuer issuer-fixture"* ]] ;;
        *) [[ "$*" = *"--keychain-profile fixture"* ]] ;;
      esac
      ;;
    'notarytool submit') if [ "$scenario" = rejection ]; then echo Invalid; else echo Accepted; fi ;;
    'stapler staple') ;;
    'stapler validate') [ "$scenario" != bad-staple ] ;;
    *) return 1 ;;
  esac
}
codesign() {
  case "$1" in
    --force)
      [[ "$*" = *"--sign $expected_fingerprint"* ]] && [[ "$*" = *"--timestamp"* ]] || return 1
      if [[ "$*" != *.dmg ]]; then [[ "$*" = *"--options runtime"* ]]; fi
      ;;
    --verify) ;;
    --display)
      if [ "$scenario" != no-runtime ]; then echo 'flags=0x10000(runtime)'; fi
      if [ "$scenario" != bad-cert ]; then echo "Authority=$identity"; fi
      if [ "$scenario" != no-timestamp ]; then echo 'Timestamp=Dec 15, 2026'; fi
      ;;
    *) return 1 ;;
  esac
}
spctl() {
  if [[ "$*" = *"--type open"* ]] && [ "$scenario" = bad-dmg ]; then return 1; fi
}

required=1
APPLE_NOTARY_PROFILE=fixture
case "$scenario" in
  cross-build|local) macos_configure_signing 0; exit 0 ;;
  ad-hoc) TAILASSIST_MAC_ADHOC=1 ;;
  test-app) TAILASSIST_MAC_TEST_APP=1 ;;
  bad-setting) required=yes ;;
  missing-credentials) unset APPLE_NOTARY_PROFILE; APPLE_ID=example ;;
  account) unset APPLE_NOTARY_PROFILE; APPLE_ID=example; APPLE_TEAM_ID=ABCDEFGHIJ; APPLE_APP_PASSWORD=fixture ;;
  api-key) unset APPLE_NOTARY_PROFILE; APPLE_API_KEY_PATH=/keys/AuthKey_FIXTURE.p8; APPLE_API_KEY_ID=FIXTURE; APPLE_API_ISSUER=issuer-fixture; APPLE_TEAM_ID=ABCDEFGHIJ ;;
  wrong-name) APPLE_SIGN_IDENTITY='Developer ID Application: Other' ;;
  wrong-team) APPLE_TEAM_ID=1234567890 ;;
esac
macos_configure_signing "$required"
if [ "$scenario" = profile ] || [ "$scenario" = account ] || [ "$scenario" = api-key ]; then
  [ "$MAC_SIGN_ID" = "$expected_fingerprint" ]
  [ "$MAC_SIGN_NAME" = "$identity" ]
  [ "$MAC_NOTARIZE" = 1 ]
fi
stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
mkdir -p "$stage/fixture.app/Contents/MacOS"
touch "$stage/fixture.app/Contents/MacOS/TailAssist"
macos_sign_app "$stage/fixture.app" dev.itsarvind.tailassist "$stage"
macos_sign_dmg "$stage/fixture.dmg"
