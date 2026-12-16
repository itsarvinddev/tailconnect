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

# Native screen-capture helper (PipeWire + VA-API). It is C, so it is built
# only for the host architecture and only when a C compiler and the
# development files are installed; the Go binaries stay CGO_ENABLED=0 and fall
# back to GStreamer/ffmpeg capture when the helper is missing.
#   SKIP_LINUX_CAPTURE_HELPER=1     do not build it
#   REQUIRE_LINUX_CAPTURE_HELPER=1  fail instead of skipping
CAPTURE_HELPER=""
CAPTURE_HELPER_DEPS=""
host_deb_arch() {
  case "$(uname -m)" in
    x86_64) echo amd64 ;;
    aarch64|arm64) echo arm64 ;;
    *) uname -m ;;
  esac
}
skip_capture_helper() {
  if [ "${REQUIRE_LINUX_CAPTURE_HELPER:-0}" = "1" ]; then
    echo "error: tailassist-linux-capture: $1" >&2
    exit 1
  fi
  echo "warning: skipping tailassist-linux-capture: $1" >&2
  echo "warning: Linux Wayland capture will use the GStreamer/ffmpeg encoders instead." >&2
}
if [ "${SKIP_LINUX_CAPTURE_HELPER:-0}" = "1" ]; then
  skip_capture_helper "SKIP_LINUX_CAPTURE_HELPER=1"
elif [ "$ARCH" != "$(host_deb_arch)" ]; then
  skip_capture_helper "it is built natively and this host is $(host_deb_arch), not ${ARCH}"
elif ! command -v "${CC:-cc}" >/dev/null 2>&1; then
  skip_capture_helper "no C compiler (${CC:-cc})"
elif ! missing="$(make -s --no-print-directory -C apps/desktop/build/linux check-deps 2>&1)"; then
  skip_capture_helper "$(printf '%s' "$missing" | head -n 1)"
else
  echo "==> Building tailassist-linux-capture (linux/${ARCH})..."
  make -s -C apps/desktop/build/linux OUT="$STAGE/tailassist-linux-capture"
  strip "$STAGE/tailassist-linux-capture" 2>/dev/null || true
  CAPTURE_HELPER="$STAGE/tailassist-linux-capture"
  # Name the runtime packages of the libraries it links against on this build
  # host, so the .deb recommends exactly what the binary needs.
  if command -v dpkg >/dev/null 2>&1; then
    CAPTURE_HELPER_DEPS="$(
      ldd "$CAPTURE_HELPER" | awk '/=> \//{print $3}' | while read -r lib; do
        for p in "$lib" "$(readlink -f "$lib")" "/usr${lib}"; do
          pkg="$(dpkg -S "$p" 2>/dev/null | head -n 1 | cut -d: -f1)" && [ -n "$pkg" ] && { echo "$pkg"; break; }
        done
      done | grep -E '^(libpipewire|libva|libavcodec|libavfilter|libavutil)' | sort -u | paste -sd, - | sed 's/,/, /g'
    )" || CAPTURE_HELPER_DEPS=""
  fi
fi

# 1. Portable Linux tarball with desktop integration assets
PORTABLE="$STAGE/portable"
mkdir -p "$PORTABLE/share"
cp "$STAGE/tailassist-desktop" "$STAGE/tailassist-agent" "$STAGE/tailassist-updater" "$PORTABLE/"
if [ -n "$CAPTURE_HELPER" ]; then
  cp "$CAPTURE_HELPER" "$PORTABLE/"
fi
cp LICENSE README.md "$PORTABLE/"
cp internal/macunlock/dist/noVNC-NOTICE.txt "$PORTABLE/"
cp apps/desktop/build/linux/tailassist.desktop "$PORTABLE/share/"
cp apps/desktop/build/linux/99-tailassist-uinput.rules "$PORTABLE/share/"
cp apps/desktop/build/linux/tailassist-agent.service "$PORTABLE/share/"
cp apps/desktop/build/icons/tailassist.svg "$PORTABLE/share/"
cp apps/desktop/build/icons/tailassist-256.png "$PORTABLE/share/tailassist.png"

ARCHIVE_BASE="tailconnect_${VERSION}_linux_${ARCH}"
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
  if [ -n "$CAPTURE_HELPER" ]; then
    install -m 0755 "$CAPTURE_HELPER" "$DEB_ROOT/usr/bin/tailassist-linux-capture"
  fi
  install -m 0644 apps/desktop/build/linux/tailassist.desktop "$DEB_ROOT/usr/share/applications/tailassist.desktop"
  install -m 0644 apps/desktop/build/icons/tailassist.svg "$DEB_ROOT/usr/share/icons/hicolor/scalable/apps/tailassist.svg"
  install -m 0644 apps/desktop/build/icons/tailassist-256.png "$DEB_ROOT/usr/share/icons/hicolor/256x256/apps/tailassist.png"
  install -m 0644 apps/desktop/build/linux/99-tailassist-uinput.rules "$DEB_ROOT/usr/lib/udev/rules.d/99-tailassist-uinput.rules"
  install -m 0644 apps/desktop/build/linux/tailassist-agent.service "$DEB_ROOT/usr/lib/systemd/user/tailassist-agent.service"
  install -m 0644 LICENSE "$DEB_ROOT/usr/share/doc/tailassist/copyright"
  install -m 0644 internal/macunlock/dist/noVNC-NOTICE.txt "$DEB_ROOT/usr/share/doc/tailassist/noVNC-NOTICE.txt"

  RECOMMENDS="gstreamer1.0-tools, gstreamer1.0-pipewire, gstreamer1.0-plugins-good, gstreamer1.0-libav, python3-gi, gir1.2-gstreamer-1.0, gir1.2-gst-plugins-base-1.0, ffmpeg, wireplumber, wl-clipboard"
  if [ -n "$CAPTURE_HELPER" ]; then
    # The helper needs a VA-API driver with an encoder (Mesa for AMD,
    # intel-media-va-driver for Intel). Without one it exits and capture
    # falls back, so these stay recommendations.
    RECOMMENDS="${RECOMMENDS}${CAPTURE_HELPER_DEPS:+, ${CAPTURE_HELPER_DEPS}}, mesa-va-drivers | intel-media-va-driver | va-driver-all | va-driver"
  fi

  cat > "$DEB_ROOT/DEBIAN/control" <<EOF
Package: tailassist
Version: ${DEB_VERSION}
Section: net
Priority: optional
Architecture: ${ARCH}
Maintainer: Yuktiv <maintainers@tailassist.dev>
Recommends: ${RECOMMENDS}
Description: TailConnect remote desktop and meetings over Tailscale and WebRTC
 TailConnect embeds Tailscale (tsnet) and Pion WebRTC into a single binary for
 private tailnet and guest Funnel remote desktop support, group voice/video
 Meet, chat, clipboard sync, and resumable SHA-256 file transfers.
EOF

  dpkg-deb --root-owner-group --build "$DEB_ROOT" "${OUT_DIR}/${ARCHIVE_BASE}.deb" >/dev/null
  echo "==> Wrote ${OUT_DIR}/${ARCHIVE_BASE}.deb"
fi
