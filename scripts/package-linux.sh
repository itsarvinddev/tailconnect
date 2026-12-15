#!/usr/bin/env bash
set -euo pipefail

# Packages TailConnect for Linux as a portable .tar.gz bundle AND a Debian .deb
# package (when dpkg-deb is installed) with .desktop launcher, icons, uinput
# udev rule, and systemd --user agent service.
#
# Usage: scripts/package-linux.sh <version> <arch: amd64|arm64> [out_dir]
VERSION="${1:-0.1.0}"
ARCH="${2:-amd64}"
OUT_DIR="${3:-dist}"
DEB_VERSION="${VERSION#v}"
# Debian sorts prereleases before their final release with a tilde.
DEB_VERSION="${DEB_VERSION/-/\~}"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

if [ ! -f "apps/desktop/build/icons/tailassist.svg" ]; then
  node scripts/gen-desktop-icons.mjs
fi

mkdir -p "$OUT_DIR"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

TS_BUILD_TAGS="$(tr -d '\r\n' < scripts/ts-build-tags.txt)"

echo "==> Building linux/${ARCH} binaries (version=${VERSION})..."
CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -tags "embedui,${TS_BUILD_TAGS}" \
  -ldflags="-s -w -X main.appVersion=${VERSION}" \
  -o "$STAGE/tailassist-desktop" ./apps/desktop
CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -tags slim_agent \
  -ldflags="-s -w -X main.appVersion=${VERSION}" \
  -o "$STAGE/tailassist-agent" ./apps/agent
CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath \
  -ldflags="-s -w" -o "$STAGE/tailassist-updater" ./apps/updater-helper

# 1. Portable Linux tarball with desktop integration assets
PORTABLE="$STAGE/portable"
mkdir -p "$PORTABLE/share"
cp "$STAGE/tailassist-desktop" "$STAGE/tailassist-agent" "$STAGE/tailassist-updater" "$PORTABLE/"
cp LICENSE README.md "$PORTABLE/"
cp internal/macunlock/dist/noVNC-NOTICE.txt "$PORTABLE/"
cp apps/desktop/build/linux/tailassist.desktop "$PORTABLE/share/"
cp apps/desktop/build/linux/99-tailassist-uinput.rules "$PORTABLE/share/"
cp apps/desktop/build/linux/tailassist-agent.service "$PORTABLE/share/"
cp apps/desktop/build/icons/tailassist.svg "$PORTABLE/share/"
cp apps/desktop/build/icons/tailassist-256.png "$PORTABLE/share/tailassist.png"

ARCHIVE_BASE="tailassist_${VERSION}_linux_${ARCH}"
tar -C "$PORTABLE" -czf "${OUT_DIR}/${ARCHIVE_BASE}.tar.gz" .
echo "==> Wrote ${OUT_DIR}/${ARCHIVE_BASE}.tar.gz"

# 2. Debian .deb package
if command -v dpkg-deb >/dev/null 2>&1; then
  DEB_ROOT="$STAGE/deb"
  mkdir -p \
    "$DEB_ROOT/DEBIAN" \
    "$DEB_ROOT/usr/bin" \
    "$DEB_ROOT/usr/share/applications" \
    "$DEB_ROOT/usr/share/icons/hicolor/scalable/apps" \
    "$DEB_ROOT/usr/share/icons/hicolor/256x256/apps" \
    "$DEB_ROOT/usr/lib/udev/rules.d" \
    "$DEB_ROOT/usr/lib/systemd/user" \
    "$DEB_ROOT/usr/share/doc/tailassist"

  install -m 0755 "$STAGE/tailassist-desktop" "$DEB_ROOT/usr/bin/tailassist-desktop"
  install -m 0755 "$STAGE/tailassist-agent" "$DEB_ROOT/usr/bin/tailassist-agent"
  install -m 0755 "$STAGE/tailassist-updater" "$DEB_ROOT/usr/bin/tailassist-updater"
  install -m 0644 apps/desktop/build/linux/tailassist.desktop "$DEB_ROOT/usr/share/applications/tailassist.desktop"
  install -m 0644 apps/desktop/build/icons/tailassist.svg "$DEB_ROOT/usr/share/icons/hicolor/scalable/apps/tailassist.svg"
  install -m 0644 apps/desktop/build/icons/tailassist-256.png "$DEB_ROOT/usr/share/icons/hicolor/256x256/apps/tailassist.png"
  install -m 0644 apps/desktop/build/linux/99-tailassist-uinput.rules "$DEB_ROOT/usr/lib/udev/rules.d/99-tailassist-uinput.rules"
  install -m 0644 apps/desktop/build/linux/tailassist-agent.service "$DEB_ROOT/usr/lib/systemd/user/tailassist-agent.service"
  install -m 0644 LICENSE "$DEB_ROOT/usr/share/doc/tailassist/copyright"
  install -m 0644 internal/macunlock/dist/noVNC-NOTICE.txt "$DEB_ROOT/usr/share/doc/tailassist/noVNC-NOTICE.txt"

  cat > "$DEB_ROOT/DEBIAN/control" <<EOF
Package: tailassist
Version: ${DEB_VERSION}
Section: net
Priority: optional
Architecture: ${ARCH}
Maintainer: Yuktiv <maintainers@tailassist.dev>
Recommends: gstreamer1.0-tools, gstreamer1.0-pipewire, gstreamer1.0-plugins-good, gstreamer1.0-libav, python3-gi, gir1.2-gstreamer-1.0, gir1.2-gst-plugins-base-1.0, ffmpeg, wireplumber, wl-clipboard
Description: TailConnect remote desktop and meetings over Tailscale and WebRTC
 TailConnect embeds Tailscale (tsnet) and Pion WebRTC into a single binary for
 private tailnet and guest Funnel remote desktop support, group voice/video
 Meet, chat, clipboard sync, and resumable SHA-256 file transfers.
EOF

  dpkg-deb --root-owner-group --build "$DEB_ROOT" "${OUT_DIR}/${ARCHIVE_BASE}.deb" >/dev/null
  echo "==> Wrote ${OUT_DIR}/${ARCHIVE_BASE}.deb"
fi
