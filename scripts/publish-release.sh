#!/usr/bin/env bash
set -euo pipefail

# Publishes a release from the private draft that .github/workflows/release.yml
# prepares to the public update feed, the releases of $FEED_REPO. The app reads
# update-manifest.json from that repository's latest release, so publishing
# here is what makes in-app updates see the new version.
#
# Run it on the machine that holds the OpenPGP release key. It downloads the
# draft's ten packages, checks them against the build checksum list, signs the
# checksum list and update manifest with apps/release-sign, verifies the
# result, then creates the public release and checks the uploaded manifest
# byte for byte through its anonymous download URL.
#
# Usage: scripts/publish-release.sh <version> [--unsigned-native] [--prerelease]
#
#   <version>          the release tag, for example v0.2.21. It must match the
#                      draft's name and the version stamped into the packages.
#   --unsigned-native  the Windows packages lack Authenticode. (CI signs and
#                      notarizes the Mac packages with Developer ID, and the
#                      Mac job fails rather than ship them unsigned.) Without it,
#                      the script asks release-sign for -native-verified, which
#                      means you checked both yourself.
#   --prerelease       mark the public release as a prerelease. Installed apps
#                      ignore it, because GitHub's latest release skips
#                      prereleases.
#
# GnuPG asks for the key's passphrase. To supply it from a password manager
# instead, set TAILCONNECT_PASSPHRASE_FILE to a file holding only the
# passphrase; it is piped to release-sign and never put in arguments.

FEED_REPO="${TAILCONNECT_FEED_REPO:-itsarvinddev/tailconnect-releases}"
SOURCE_REPO="${TAILCONNECT_SOURCE_REPO:-itsarvinddev/tailconnect}"

usage() {
  echo "Usage: $0 <version> [--unsigned-native] [--prerelease]" >&2
  exit 2
}

[ "$#" -ge 1 ] || usage
VERSION="$1"
shift
NATIVE_FLAG="-native-verified"
PRERELEASE=()
for arg in "$@"; do
  case "$arg" in
    --unsigned-native) NATIVE_FLAG="-unsigned-native" ;;
    --prerelease) PRERELEASE=(--prerelease) ;;
    *) usage ;;
  esac
done
if ! printf '%s' "$VERSION" | grep -qE '^v[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.-]+)?$'; then
  echo "ERROR: version must look like v0.2.21 or v0.2.21-test.1, got: $VERSION" >&2
  exit 2
fi
for tool in gh go gpg sha256sum curl cmp; do
  command -v "$tool" >/dev/null || { echo "ERROR: $tool is required" >&2; exit 1; }
done

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${ROOT_DIR}/dist/release/${VERSION}"
if [ -e "$OUT" ]; then
  echo "ERROR: $OUT already exists; move it away to publish again from a clean download" >&2
  exit 1
fi
if gh release view "$VERSION" -R "$FEED_REPO" >/dev/null 2>&1; then
  echo "ERROR: $FEED_REPO already has a release $VERSION" >&2
  exit 1
fi

echo "==> Downloading the $VERSION draft from $SOURCE_REPO"
BUILD="${OUT}.build"
rm -rf "$BUILD"
mkdir -p "$BUILD" "$OUT"
gh release download "$VERSION" -R "$SOURCE_REPO" -D "$BUILD" -p "tailconnect_${VERSION}_*" -p BUILD-SHA256SUMS.txt
(cd "$BUILD" && sha256sum --strict --check BUILD-SHA256SUMS.txt)
mv "$BUILD"/tailconnect_"${VERSION}"_* "$OUT"/

echo "==> Signing the checksum list and update manifest (GnuPG may ask for the passphrase)"
if [ -n "${TAILCONNECT_PASSPHRASE_FILE:-}" ]; then
  (cd "$ROOT_DIR" && go run ./apps/release-sign -dir "$OUT" -version "$VERSION" "$NATIVE_FLAG" -passphrase-stdin <"$TAILCONNECT_PASSPHRASE_FILE")
else
  (cd "$ROOT_DIR" && go run ./apps/release-sign -dir "$OUT" -version "$VERSION" "$NATIVE_FLAG")
fi
(cd "$ROOT_DIR" && go run ./apps/release-sign -dir "$OUT" -version "$VERSION" -verify)

DMG_SHA="$(awk -v f="tailconnect_${VERSION}_darwin_universal.dmg" '$2 == f || $2 == "*"f {print $1}' "$OUT/SHA256SUMS.txt")"
"$ROOT_DIR/scripts/update-homebrew-cask.sh" "$VERSION" "$DMG_SHA" "$OUT/tailconnect.rb"

echo "==> Publishing $VERSION to $FEED_REPO"
NOTES="TailConnect ${VERSION}. Installed apps update from Settings, then Updates. To check a download by hand, see SHA256SUMS.txt, its signature SHA256SUMS.txt.asc and the public key tailconnect-release.asc."
if [ "$NATIVE_FLAG" = "-unsigned-native" ]; then
  NOTES="${NOTES} The Windows packages are not Authenticode signed yet, so Windows SmartScreen warns on first install. The macOS app is Developer ID signed and notarized."
fi
gh release create "$VERSION" -R "$FEED_REPO" "${PRERELEASE[@]}" --title "TailConnect ${VERSION}" --notes "$NOTES" "$OUT"/*

echo "==> Checking the public download"
CHECK="$(mktemp -d)"
trap 'rm -rf "$CHECK"' EXIT
for name in update-manifest.json update-manifest.json.asc; do
  curl -fsSL "https://github.com/${FEED_REPO}/releases/download/${VERSION}/${name}" -o "$CHECK/$name"
  cmp "$CHECK/$name" "$OUT/$name"
done
if [ "${#PRERELEASE[@]}" -eq 0 ]; then
  curl -fsSL "https://github.com/${FEED_REPO}/releases/latest/download/update-manifest.json" -o "$CHECK/latest.json"
  cmp "$CHECK/latest.json" "$OUT/update-manifest.json"
  echo "==> The update feed now serves $VERSION"
else
  echo "==> Published $VERSION as a prerelease; installed apps keep the previous latest release"
fi
rm -rf "$BUILD"
