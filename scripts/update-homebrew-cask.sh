#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -lt 3 ] || [ "$#" -gt 4 ]; then
  echo "Usage: $0 <version> <arm64_dmg_sha256> <amd64_dmg_sha256> [output_path]" >&2
  exit 2
fi

RAW_VERSION="$1"
CLEAN_VERSION="${RAW_VERSION#v}"
ARM_SHA="$(printf '%s' "$2" | tr '[:upper:]' '[:lower:]')"
INTEL_SHA="$(printf '%s' "$3" | tr '[:upper:]' '[:lower:]')"

if [ -z "$CLEAN_VERSION" ] || printf '%s' "$CLEAN_VERSION" | grep -qE '[^0-9A-Za-z._+-]'; then
  echo "ERROR: invalid version: $RAW_VERSION" >&2
  exit 2
fi

for sha in "$ARM_SHA" "$INTEL_SHA"; do
  if ! printf '%s' "$sha" | grep -qE '^[0-9a-f]{64}$'; then
    echo "ERROR: each DMG digest must be a 64-character hex SHA-256 digest" >&2
    exit 2
  fi
done

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SRC_CASK="${ROOT_DIR}/packaging/homebrew/tailconnect.rb"
OUT_CASK="${4:-$SRC_CASK}"

if [ ! -f "$SRC_CASK" ]; then
  echo "ERROR: Homebrew cask template not found at $SRC_CASK" >&2
  exit 1
fi

mkdir -p "$(dirname "$OUT_CASK")"
TMP_CASK="$(mktemp "${TMPDIR:-/tmp}/tailconnect-cask.XXXXXX")"
trap 'rm -f "$TMP_CASK"' EXIT

awk -v ver="$CLEAN_VERSION" -v arm="$ARM_SHA" -v intel="$INTEL_SHA" '
  /^[[:space:]]*version "/      { print "  version \"" ver "\""; next }
  /^[[:space:]]*sha256 arm:/    { print "  sha256 arm:   \"" arm "\","; next }
  /^[[:space:]]*intel: /        { print "         intel: \"" intel "\""; next }
  { print }
' "$SRC_CASK" > "$TMP_CASK"

if ! grep -qF "  version \"${CLEAN_VERSION}\"" "$TMP_CASK" || ! grep -qF "arm:   \"${ARM_SHA}\"" "$TMP_CASK" || ! grep -qF "intel: \"${INTEL_SHA}\"" "$TMP_CASK"; then
  echo "ERROR: failed to stamp version/sha256 into $OUT_CASK" >&2
  exit 1
fi

mv "$TMP_CASK" "$OUT_CASK"
chmod 0644 "$OUT_CASK"
echo "Updated Homebrew cask: $OUT_CASK (version=${CLEAN_VERSION}, arm64=${ARM_SHA}, amd64=${INTEL_SHA})"
