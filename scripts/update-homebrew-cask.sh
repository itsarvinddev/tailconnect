#!/usr/bin/env bash
set -euo pipefail

# Updates packaging/homebrew/tailconnect.rb (or an explicit output path) with the
# release version and macOS Universal 2 .dmg SHA-256 checksum.
#
# Usage: scripts/update-homebrew-cask.sh <version> <dmg_sha256> [output_path]

if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
  echo "Usage: $0 <version> <dmg_sha256> [output_path]" >&2
  exit 2
fi

RAW_VERSION="$1"
RAW_SHA256="$2"
CLEAN_VERSION="${RAW_VERSION#v}"
SHA_LOWER="$(printf '%s' "$RAW_SHA256" | tr '[:upper:]' '[:lower:]')"

if [ -z "$CLEAN_VERSION" ] || printf '%s' "$CLEAN_VERSION" | grep -qE '[^0-9A-Za-z._+-]'; then
  echo "ERROR: invalid version: $RAW_VERSION" >&2
  exit 2
fi

if ! printf '%s' "$SHA_LOWER" | grep -qE '^[0-9a-f]{64}$'; then
  echo "ERROR: dmg_sha256 must be a 64-character hex SHA-256 digest" >&2
  exit 2
fi

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SRC_CASK="${ROOT_DIR}/packaging/homebrew/tailconnect.rb"
OUT_CASK="${3:-$SRC_CASK}"

if [ ! -f "$SRC_CASK" ]; then
  echo "ERROR: Homebrew cask template not found at $SRC_CASK" >&2
  exit 1
fi

mkdir -p "$(dirname "$OUT_CASK")"
TMP_CASK="$(mktemp "${TMPDIR:-/tmp}/tailconnect-cask.XXXXXX")"
trap 'rm -f "$TMP_CASK"' EXIT

awk -v ver="$CLEAN_VERSION" -v sha="$SHA_LOWER" '
  /^[[:space:]]*version "/ { print "  version \"" ver "\""; next }
  /^[[:space:]]*sha256 /   { print "  sha256 \"" sha "\""; next }
  { print }
' "$SRC_CASK" > "$TMP_CASK"

if ! grep -qF "  version \"${CLEAN_VERSION}\"" "$TMP_CASK" || ! grep -qF "  sha256 \"${SHA_LOWER}\"" "$TMP_CASK"; then
  echo "ERROR: failed to stamp version/sha256 into $OUT_CASK" >&2
  exit 1
fi

mv "$TMP_CASK" "$OUT_CASK"
chmod 0644 "$OUT_CASK"
echo "Updated Homebrew cask: $OUT_CASK (version=${CLEAN_VERSION}, sha256=${SHA_LOWER})"
