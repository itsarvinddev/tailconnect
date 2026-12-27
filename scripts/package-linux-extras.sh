#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
  echo "Usage: $0 <version> <amd64|arm64> [out_dir]" >&2
  exit 2
fi

VERSION="$1"
ARCH="$2"
OUT_DIR="${3:-dist}"
NFPM_VERSION="v2.49.2"
APPIMAGE_RUNTIME_RELEASE="20251108"

case "$ARCH" in
  amd64)
    APPIMAGE_ARCH=x86_64
    APPIMAGE_RUNTIME_SHA256=2fca8b443c92510f1483a883f60061ad09b46b978b2631c807cd873a47ec260d
    ;;
  arm64)
    APPIMAGE_ARCH=aarch64
    APPIMAGE_RUNTIME_SHA256=00cbdfcf917cc6c0ff6d3347d59e0ca1f7f45a6df1a428a0d6d8a78664d87444
    ;;
  *)
    echo "ERROR: unsupported Linux architecture: $ARCH" >&2
    exit 2
    ;;
esac

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"
mkdir -p "$OUT_DIR"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"
BASE="tailconnect_${VERSION}_linux_${ARCH}"
PORTABLE_ARCHIVE="${OUT_DIR}/${BASE}.tar.gz"
if [ ! -f "$PORTABLE_ARCHIVE" ]; then
  echo "ERROR: run scripts/package-linux.sh first; missing $PORTABLE_ARCHIVE" >&2
  exit 1
fi

TOOLS_DIR="${TAILCONNECT_TOOLS_DIR:-$ROOT_DIR/.tools}"
mkdir -p "$TOOLS_DIR"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT
PORTABLE="$STAGE/portable"
mkdir -p "$PORTABLE"
tar -xzf "$PORTABLE_ARCHIVE" -C "$PORTABLE"

for bin in tailassist-desktop tailassist-agent tailassist-updater; do
  if [ ! -x "$PORTABLE/$bin" ]; then
    echo "ERROR: $PORTABLE_ARCHIVE has no executable $bin" >&2
    exit 1
  fi
done

NFPM="${NFPM:-$TOOLS_DIR/nfpm-$NFPM_VERSION}"
if [ ! -x "$NFPM" ]; then
  echo "==> Installing nfpm ${NFPM_VERSION}..."
  GOBIN="$STAGE/gobin" go install "github.com/goreleaser/nfpm/v2/cmd/nfpm@${NFPM_VERSION}"
  install -m 0755 "$STAGE/gobin/nfpm" "$NFPM"
fi

CAPTURE_CONTENT=""
if [ -x "$PORTABLE/tailassist-linux-capture" ]; then
  CAPTURE_CONTENT="  - src: ${PORTABLE}/tailassist-linux-capture
    dst: /usr/bin/tailassist-linux-capture
    file_info:
      mode: 0755"
fi

NOTICE_CONTENT=""
if [ -f "$PORTABLE/FFmpeg-NOTICE.txt" ]; then
  NOTICE_CONTENT="  - src: ${PORTABLE}/FFmpeg-NOTICE.txt
    dst: /usr/share/doc/tailassist/FFmpeg-NOTICE.txt
    type: doc"
fi

printf 'rpm\n' > "$STAGE/package-format"
cat > "$STAGE/rpm-postinst.sh" <<'EOF'
#!/bin/sh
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
exit 0
EOF
chmod 0755 "$STAGE/rpm-postinst.sh"

cat > "$STAGE/rpm-postrm.sh" <<'EOF'
#!/bin/sh
if command -v udevadm >/dev/null 2>&1; then
  udevadm control --reload-rules 2>/dev/null || true
fi
if command -v update-desktop-database >/dev/null 2>&1; then
  update-desktop-database -q /usr/share/applications 2>/dev/null || true
fi
if command -v gtk-update-icon-cache >/dev/null 2>&1; then
  gtk-update-icon-cache -q -t -f /usr/share/icons/hicolor 2>/dev/null || true
fi
exit 0
EOF
chmod 0755 "$STAGE/rpm-postrm.sh"

cat > "$STAGE/nfpm.yaml" <<EOF
name: tailassist
arch: ${ARCH}
platform: linux
version: ${VERSION}
version_schema: semver
release: "1"
section: net
maintainer: Yuktiv <maintainers@tailassist.dev>
vendor: Yuktiv
homepage: https://tailconnect.com
license: GPL-3.0-only
description: |-
  TailConnect remote desktop and meetings over Tailscale and WebRTC.
  TailConnect embeds Tailscale (tsnet) and Pion WebRTC into a single binary for
  private tailnet and guest Funnel remote desktop support, group voice/video
  Meet, chat, clipboard sync, and resumable SHA-256 file transfers.
recommends:
  - gstreamer1
  - gstreamer1-plugins-base
  - gstreamer1-plugins-good
  - gstreamer1-plugin-openh264
  - gstreamer1-plugins-bad-free
  - gstreamer1-plugin-libav
  - pipewire-gstreamer
  - pipewire-utils
  - pulseaudio-utils
  - python3-gobject
  - wireplumber
  - wl-clipboard
  - xclip
  - xdg-utils
  - /usr/bin/ffmpeg
scripts:
  postinstall: ${STAGE}/rpm-postinst.sh
  postremove: ${STAGE}/rpm-postrm.sh
contents:
  - src: ${PORTABLE}/tailassist-desktop
    dst: /usr/bin/tailassist-desktop
    file_info:
      mode: 0755
  - src: ${PORTABLE}/tailassist-agent
    dst: /usr/bin/tailassist-agent
    file_info:
      mode: 0755
  - src: ${PORTABLE}/tailassist-updater
    dst: /usr/bin/tailassist-updater
    file_info:
      mode: 0755
${CAPTURE_CONTENT}
  - src: ${PORTABLE}/share/tailassist.desktop
    dst: /usr/share/applications/tailassist.desktop
  - src: ${PORTABLE}/share/tailassist.svg
    dst: /usr/share/icons/hicolor/scalable/apps/tailassist.svg
  - src: ${PORTABLE}/share/tailassist.png
    dst: /usr/share/icons/hicolor/256x256/apps/tailassist.png
  - src: ${PORTABLE}/share/70-tailassist-uinput.rules
    dst: /usr/lib/udev/rules.d/70-tailassist-uinput.rules
  - src: ${PORTABLE}/share/tailassist-uinput.conf
    dst: /usr/lib/modules-load.d/tailassist-uinput.conf
  - src: ${PORTABLE}/share/tailassist-agent.service
    dst: /usr/lib/systemd/user/tailassist-agent.service
  - src: ${STAGE}/package-format
    dst: /usr/lib/tailassist/package-format
  - src: ${PORTABLE}/LICENSE
    dst: /usr/share/licenses/tailassist/LICENSE
    type: license
  - src: ${PORTABLE}/noVNC-NOTICE.txt
    dst: /usr/share/doc/tailassist/noVNC-NOTICE.txt
    type: doc
${NOTICE_CONTENT}
EOF

"$NFPM" package --config "$STAGE/nfpm.yaml" --packager rpm --target "${OUT_DIR}/${BASE}.rpm" >/dev/null
echo "==> Wrote ${OUT_DIR}/${BASE}.rpm"

# Arch Linux's pacman shows optional dependencies as "name: reason" and names
# packages differently from Fedora, so the rpm recommendations cannot be reused.
printf 'pacman\n' > "$STAGE/package-format"
# Arch Linux's pacman orders 0.2.22beta.1 before 0.2.22, and its versions cannot hold a hyphen.
PACMAN_VERSION="${VERSION#v}"
PACMAN_VERSION="${PACMAN_VERSION/-/}"
PACMAN_VERSION="${PACMAN_VERSION//-/_}"
awk -v version="$PACMAN_VERSION" '
  /^version:/ { print "version: " version; next }
  /^version_schema:/ { print "version_schema: none"; next }
  /^recommends:$/ { skip = 1; next }
  skip && /^  - / { next }
  { skip = 0; print }
' "$STAGE/nfpm.yaml" > "$STAGE/nfpm-arch.yaml"
cat >> "$STAGE/nfpm-arch.yaml" <<EOF
recommends:
  - "chromium: opens TailConnect in its own window"
  - "pipewire: screen and audio capture on Wayland"
  - "wireplumber: screen and audio capture on Wayland"
  - "xdg-desktop-portal: asks which screen to share on Wayland"
  - "gstreamer: screen capture"
  - "gst-plugin-pipewire: screen capture on Wayland"
  - "gst-plugins-base: screen capture"
  - "gst-plugins-good: screen capture"
  - "gst-plugins-bad: H.264 screen video"
  - "gst-libav: H.264 screen video"
  - "python-gobject: screen sharing on Wayland"
  - "ffmpeg: screen capture on X11 and video encoding"
  - "libpulse: system audio sharing"
  - "wl-clipboard: clipboard sync on Wayland"
  - "xclip: clipboard sync on X11"
  - "xdg-utils: opens links in the default browser"
archlinux:
  packager: Yuktiv <maintainers@tailassist.dev>
  scripts:
    postupgrade: ${STAGE}/rpm-postinst.sh
EOF
ARCH_PKG="${OUT_DIR}/${BASE}.pkg.tar.zst"
"$NFPM" package --config "$STAGE/nfpm-arch.yaml" --packager archlinux --target "$ARCH_PKG" >/dev/null
echo "==> Wrote ${ARCH_PKG}"

if ! command -v mksquashfs >/dev/null 2>&1; then
  echo "ERROR: AppImage packaging requires mksquashfs (squashfs-tools)" >&2
  exit 1
fi

RUNTIME="$TOOLS_DIR/appimage-runtime-${APPIMAGE_RUNTIME_RELEASE}-${APPIMAGE_ARCH}"
if [ ! -f "$RUNTIME" ] || ! printf '%s  %s\n' "$APPIMAGE_RUNTIME_SHA256" "$RUNTIME" | sha256sum -c --status; then
  echo "==> Downloading AppImage runtime ${APPIMAGE_RUNTIME_RELEASE} (${APPIMAGE_ARCH})..."
  curl -fsSL --retry 3 -o "$STAGE/runtime" \
    "https://github.com/AppImage/type2-runtime/releases/download/${APPIMAGE_RUNTIME_RELEASE}/runtime-${APPIMAGE_ARCH}"
  if ! printf '%s  %s\n' "$APPIMAGE_RUNTIME_SHA256" "$STAGE/runtime" | sha256sum -c --status; then
    echo "ERROR: AppImage runtime checksum mismatch" >&2
    exit 1
  fi
  install -m 0644 "$STAGE/runtime" "$RUNTIME"
fi

APPDIR="$STAGE/TailConnect.AppDir"
mkdir -p "$APPDIR/usr/bin" "$APPDIR/usr/share/applications" \
  "$APPDIR/usr/share/icons/hicolor/scalable/apps" "$APPDIR/usr/share/icons/hicolor/256x256/apps" \
  "$APPDIR/usr/share/doc/tailassist"
for bin in tailassist-desktop tailassist-agent tailassist-updater tailassist-linux-capture; do
  if [ -x "$PORTABLE/$bin" ]; then
    install -m 0755 "$PORTABLE/$bin" "$APPDIR/usr/bin/$bin"
  fi
done
install -m 0644 "$PORTABLE/share/tailassist.desktop" "$APPDIR/usr/share/applications/tailassist.desktop"
install -m 0644 "$PORTABLE/share/tailassist.desktop" "$APPDIR/tailassist.desktop"
install -m 0644 "$PORTABLE/share/tailassist.svg" "$APPDIR/usr/share/icons/hicolor/scalable/apps/tailassist.svg"
install -m 0644 "$PORTABLE/share/tailassist.png" "$APPDIR/usr/share/icons/hicolor/256x256/apps/tailassist.png"
install -m 0644 "$PORTABLE/share/tailassist.png" "$APPDIR/tailassist.png"
ln -s tailassist.png "$APPDIR/.DirIcon"
install -m 0644 "$PORTABLE/LICENSE" "$PORTABLE/noVNC-NOTICE.txt" \
  "$PORTABLE/share/70-tailassist-uinput.rules" "$PORTABLE/share/tailassist-uinput.conf" \
  "$APPDIR/usr/share/doc/tailassist/"
if [ -f "$PORTABLE/FFmpeg-NOTICE.txt" ]; then
  install -m 0644 "$PORTABLE/FFmpeg-NOTICE.txt" "$APPDIR/usr/share/doc/tailassist/"
fi
cat > "$APPDIR/AppRun" <<'EOF'
#!/bin/sh
HERE="$(dirname "$(readlink -f "$0")")"
case "${1:-}" in
  agent)
    shift
    exec "$HERE/usr/bin/tailassist-agent" "$@"
    ;;
esac
exec "$HERE/usr/bin/tailassist-desktop" "$@"
EOF
chmod 0755 "$APPDIR/AppRun"

mksquashfs "$APPDIR" "$STAGE/app.squashfs" -root-owned -noappend -no-xattrs -all-time 0 \
  -comp zstd -Xcompression-level 19 -b 1M -quiet >/dev/null
APPIMAGE_OUT="${OUT_DIR}/${BASE}.AppImage"
cat "$RUNTIME" "$STAGE/app.squashfs" > "$APPIMAGE_OUT"
chmod 0755 "$APPIMAGE_OUT"
echo "==> Wrote ${APPIMAGE_OUT}"
