#!/usr/bin/env bash
set -euo pipefail

VERSION="${1:-0.1.0}"
ARCH="${2:-amd64}"
OUT_DIR="${3:-dist}"
DEB_VERSION="${VERSION#v}"
# Debian dpkg sorts tilde (~) prereleases before their corresponding final release version.
DEB_VERSION="${DEB_VERSION/-/\~}"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

if [ ! -f "apps/desktop/build/icons/tailconnect.svg" ]; then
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
# The helper links a pinned FFmpeg statically so one build loads on every
# distribution; LINUX_CAPTURE_SYSTEM_FFMPEG=1 links the build host's FFmpeg
# instead, which only suits a package built for that one distribution release.
FFMPEG_PREFIX=""
if [ "${SKIP_LINUX_CAPTURE_HELPER:-0}" = "1" ]; then
  skip_capture_helper "SKIP_LINUX_CAPTURE_HELPER=1"
elif [ "$ARCH" != "$(host_deb_arch)" ]; then
  skip_capture_helper "it is built natively and this host is $(host_deb_arch), not ${ARCH}"
elif ! command -v "${CC:-cc}" >/dev/null 2>&1; then
  skip_capture_helper "no C compiler (${CC:-cc})"
elif [ "${LINUX_CAPTURE_SYSTEM_FFMPEG:-0}" != "1" ] && ! FFMPEG_PREFIX="$(./scripts/build-linux-ffmpeg.sh)"; then
  skip_capture_helper "could not build the bundled FFmpeg"
elif ! missing="$(make -s --no-print-directory -C apps/desktop/build/linux check-deps FFMPEG_PREFIX="$FFMPEG_PREFIX" 2>&1)"; then
  skip_capture_helper "$(printf '%s' "$missing" | head -n 1)"
else
  echo "==> Building tailassist-linux-capture (linux/${ARCH})..."
  make -s -C apps/desktop/build/linux OUT="$STAGE/tailassist-linux-capture" FFMPEG_PREFIX="$FFMPEG_PREFIX"
  strip "$STAGE/tailassist-linux-capture" 2>/dev/null || true
  CAPTURE_HELPER="$STAGE/tailassist-linux-capture"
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

PORTABLE="$STAGE/portable"
mkdir -p "$PORTABLE/share"
cp "$STAGE/tailassist-desktop" "$STAGE/tailassist-agent" "$STAGE/tailassist-updater" "$PORTABLE/"
if [ -n "$CAPTURE_HELPER" ]; then
  cp "$CAPTURE_HELPER" "$PORTABLE/"
fi
cp LICENSE README.md "$PORTABLE/"
cp internal/macunlock/dist/noVNC-NOTICE.txt "$PORTABLE/"
if [ -n "$CAPTURE_HELPER" ] && [ -n "$FFMPEG_PREFIX" ]; then
  {
    echo "The TailConnect screen capture helper includes FFmpeg (https://ffmpeg.org), licensed under"
    echo "the GNU Lesser General Public License version 2.1 or later. It was built"
    echo "from the unmodified source below by scripts/build-linux-ffmpeg.sh in the"
    echo "TailConnect source tree (https://github.com/itsarvinddev/tailconnect)."
    echo
    cat "$FFMPEG_PREFIX/BUILD-INFO.txt"
    echo
    cat "$FFMPEG_PREFIX/COPYING.LGPLv2.1"
  } > "$PORTABLE/FFmpeg-NOTICE.txt"
fi
install -m 0755 apps/desktop/build/linux/install.sh "$PORTABLE/install.sh"
cp apps/desktop/build/linux/tailconnect.desktop "$PORTABLE/share/"
cp apps/desktop/build/linux/70-tailconnect-uinput.rules "$PORTABLE/share/"
cp apps/desktop/build/linux/tailconnect-uinput.conf "$PORTABLE/share/"
cp apps/desktop/build/linux/tailconnect-agent.service "$PORTABLE/share/"
cp apps/desktop/build/icons/tailconnect.svg "$PORTABLE/share/tailconnect.svg"
cp apps/desktop/build/icons/tailconnect-256.png "$PORTABLE/share/tailconnect.png"

ARCHIVE_BASE="tailconnect_${VERSION}_linux_${ARCH}"
tar -C "$PORTABLE" -czf "${OUT_DIR}/${ARCHIVE_BASE}.tar.gz" .
echo "==> Wrote ${OUT_DIR}/${ARCHIVE_BASE}.tar.gz"

if command -v dpkg-deb >/dev/null 2>&1; then
  DEB_ROOT="$STAGE/deb"
  mkdir -p \
    "$DEB_ROOT/DEBIAN" \
    "$DEB_ROOT/usr/bin" \
    "$DEB_ROOT/usr/share/applications" \
    "$DEB_ROOT/usr/share/icons/hicolor/scalable/apps" \
    "$DEB_ROOT/usr/share/icons/hicolor/256x256/apps" \
    "$DEB_ROOT/usr/lib/udev/rules.d" \
    "$DEB_ROOT/usr/lib/modules-load.d" \
    "$DEB_ROOT/usr/lib/systemd/user" \
    "$DEB_ROOT/usr/lib/tailconnect" \
    "$DEB_ROOT/usr/share/doc/tailconnect"

  install -m 0755 "$STAGE/tailassist-desktop" "$DEB_ROOT/usr/bin/tailconnect-desktop"
  install -m 0755 "$STAGE/tailassist-agent" "$DEB_ROOT/usr/bin/tailconnect-agent"
  install -m 0755 "$STAGE/tailassist-updater" "$DEB_ROOT/usr/bin/tailconnect-updater"
  ln -s tailconnect-desktop "$DEB_ROOT/usr/bin/tailconnect"
  if [ -n "$CAPTURE_HELPER" ]; then
    install -m 0755 "$CAPTURE_HELPER" "$DEB_ROOT/usr/bin/tailconnect-linux-capture"
  fi
  install -m 0644 "$PORTABLE/share/tailconnect.desktop" "$DEB_ROOT/usr/share/applications/tailconnect.desktop"
  install -m 0644 "$PORTABLE/share/tailconnect.svg" "$DEB_ROOT/usr/share/icons/hicolor/scalable/apps/tailconnect.svg"
  install -m 0644 "$PORTABLE/share/tailconnect.png" "$DEB_ROOT/usr/share/icons/hicolor/256x256/apps/tailconnect.png"
  install -m 0644 "$PORTABLE/share/70-tailconnect-uinput.rules" "$DEB_ROOT/usr/lib/udev/rules.d/70-tailconnect-uinput.rules"
  install -m 0644 "$PORTABLE/share/tailconnect-uinput.conf" "$DEB_ROOT/usr/lib/modules-load.d/tailconnect-uinput.conf"
  install -m 0644 "$PORTABLE/share/tailconnect-agent.service" "$DEB_ROOT/usr/lib/systemd/user/tailconnect-agent.service"
  printf 'deb\n' > "$DEB_ROOT/usr/lib/tailconnect/package-format"
  chmod 0644 "$DEB_ROOT/usr/lib/tailconnect/package-format"
  install -m 0644 LICENSE "$DEB_ROOT/usr/share/doc/tailconnect/copyright"
  install -m 0644 internal/macunlock/dist/noVNC-NOTICE.txt "$DEB_ROOT/usr/share/doc/tailconnect/noVNC-NOTICE.txt"
  if [ -f "$PORTABLE/FFmpeg-NOTICE.txt" ]; then
    install -m 0644 "$PORTABLE/FFmpeg-NOTICE.txt" "$DEB_ROOT/usr/share/doc/tailconnect/FFmpeg-NOTICE.txt"
  fi

  RECOMMENDS="gstreamer1.0-tools, gstreamer1.0-pipewire, gstreamer1.0-plugins-base, gstreamer1.0-plugins-good, gstreamer1.0-gl, gstreamer1.0-plugins-ugly | gstreamer1.0-plugins-bad, gstreamer1.0-libav, python3-gi, gir1.2-gstreamer-1.0, gir1.2-gst-plugins-base-1.0, ffmpeg, wireplumber | pipewire-media-session, pulseaudio-utils, wl-clipboard, xclip | xsel, xdg-utils"
  if [ -n "$CAPTURE_HELPER" ]; then
    RECOMMENDS="${RECOMMENDS}${CAPTURE_HELPER_DEPS:+, ${CAPTURE_HELPER_DEPS}}, mesa-va-drivers | intel-media-va-driver | va-driver-all | va-driver"
  fi

  cat > "$DEB_ROOT/DEBIAN/control" <<EOF
Package: tailconnect
Version: ${DEB_VERSION}
Section: net
Priority: optional
Architecture: ${ARCH}
Maintainer: Yuktiv <maintainers@tailconnect.com>
Replaces: tailassist
Conflicts: tailassist
Provides: tailassist
Recommends: ${RECOMMENDS}
Description: TailConnect remote desktop and meetings over Tailscale and WebRTC
 TailConnect embeds Tailscale (tsnet) and Pion WebRTC into a single binary for
 private tailnet and guest Funnel remote desktop support, group voice/video
 Meet, chat, clipboard sync, and resumable SHA-256 file transfers.
EOF

  cat > "$DEB_ROOT/DEBIAN/postinst" <<'EOF'
#!/bin/sh
set -e
if [ "$1" = "configure" ]; then
  if command -v modprobe >/dev/null 2>&1; then
    modprobe uinput 2>/dev/null || true
  fi
  if command -v udevadm >/dev/null 2>&1; then
    udevadm control --reload-rules 2>/dev/null || true
    udevadm trigger --subsystem-match=misc --sysname-match=uinput 2>/dev/null || true
  fi
  if command -v update-desktop-database >/dev/null 2>&1; then
    update-desktop-database -q /usr/share/applications 2>/dev/null || true
  fi
  if command -v gtk-update-icon-cache >/dev/null 2>&1; then
    gtk-update-icon-cache -q -t -f /usr/share/icons/hicolor 2>/dev/null || true
  fi
  if command -v runuser >/dev/null 2>&1 && command -v getent >/dev/null 2>&1; then
    getent passwd | while IFS=: read -r name _ uid _ _ home _; do
      [ "$uid" -ge 1000 ] 2>/dev/null || continue
      [ -d "$home/.config/systemd/user" ] || continue
      runuser -u "$name" -- sh -c '
        cd "$1/.config/systemd/user" 2>/dev/null || exit 0
        for old in *.wants/tailassist-agent.service; do
          [ -L "$old" ] || continue
          ln -sf /usr/lib/systemd/user/tailconnect-agent.service "${old%/*}/tailconnect-agent.service" && rm -f "$old"
        done
        if [ -d tailassist-agent.service.d ] && [ ! -e tailconnect-agent.service.d ]; then
          mv tailassist-agent.service.d tailconnect-agent.service.d
        fi' sh "$home" </dev/null 2>/dev/null || true
    done || true
  fi
  for old in /etc/systemd/user/*.wants/tailassist-agent.service; do
    [ -L "$old" ] || continue
    ln -sf /usr/lib/systemd/user/tailconnect-agent.service "${old%/*}/tailconnect-agent.service" && rm -f "$old" || true
  done
  if [ -d /etc/systemd/user/tailassist-agent.service.d ] && [ ! -e /etc/systemd/user/tailconnect-agent.service.d ]; then
    mv /etc/systemd/user/tailassist-agent.service.d /etc/systemd/user/tailconnect-agent.service.d || true
  fi
fi
exit 0
EOF
  chmod 0755 "$DEB_ROOT/DEBIAN/postinst"

  cat > "$DEB_ROOT/DEBIAN/postrm" <<'EOF'
#!/bin/sh
set -e
if [ "$1" = "remove" ] || [ "$1" = "purge" ]; then
  if command -v udevadm >/dev/null 2>&1; then
    udevadm control --reload-rules 2>/dev/null || true
  fi
  if command -v update-desktop-database >/dev/null 2>&1; then
    update-desktop-database -q /usr/share/applications 2>/dev/null || true
  fi
  if command -v gtk-update-icon-cache >/dev/null 2>&1; then
    gtk-update-icon-cache -q -t -f /usr/share/icons/hicolor 2>/dev/null || true
  fi
fi
exit 0
EOF
  chmod 0755 "$DEB_ROOT/DEBIAN/postrm"

  dpkg-deb --root-owner-group --build "$DEB_ROOT" "${OUT_DIR}/${ARCHIVE_BASE}.deb" >/dev/null
  echo "==> Wrote ${OUT_DIR}/${ARCHIVE_BASE}.deb"
fi
