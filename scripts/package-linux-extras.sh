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

content() {
  printf '  - src: %s\n    dst: %s\n' "$1" "$2"
  if [ -n "${4:-}" ]; then
    printf '    type: %s\n' "$4"
  fi
  printf '    file_info:\n      mode: %s\n' "$3"
}

CAPTURE_CONTENT=""
HELPER_RECOMMENDS=""
HELPER_DEPENDS=""
if [ -x "$PORTABLE/tailassist-linux-capture" ]; then
  CAPTURE_CONTENT="$(content "$PORTABLE/tailassist-linux-capture" /usr/bin/tailconnect-linux-capture 0755)"
  HELPER_RECOMMENDS="  - libva
  - libdrm
  - pipewire-libs"
  HELPER_DEPENDS="  - libva
  - libdrm
  - libpipewire"
fi

NOTICE_CONTENT=""
if [ -f "$PORTABLE/FFmpeg-NOTICE.txt" ]; then
  NOTICE_CONTENT="$(content "$PORTABLE/FFmpeg-NOTICE.txt" /usr/share/doc/tailconnect/FFmpeg-NOTICE.txt 0644 doc)"
fi

write_format_marker() {
  printf '%s\n' "$1" > "$STAGE/package-format"
  # Arch Linux's pacman -Qkk reports a modified file when nfpm rounds a fractional file time differently in the archive and its mtree.
  touch -r "$PORTABLE/tailassist-desktop" "$STAGE/package-format"
}
write_format_marker rpm
# Arch Linux's pacman -Qkk reports a modified link when nfpm stamps it with a build time that has a fraction of a second.
LINK_TIME="$(date -u -r "$PORTABLE/tailassist-desktop" +%Y-%m-%dT%H:%M:%SZ)"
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

cat > "$STAGE/rpm-posttrans.sh" <<'EOF'
#!/bin/sh
rmdir /usr/lib/tailassist /usr/share/licenses/tailassist /usr/share/doc/tailassist 2>/dev/null || true
exit 0
EOF
chmod 0755 "$STAGE/rpm-posttrans.sh"

cat > "$STAGE/nfpm.yaml" <<EOF
name: tailconnect
arch: ${ARCH}
platform: linux
version: ${VERSION}
version_schema: semver
release: "1"
section: net
maintainer: Yuktiv <maintainers@tailconnect.com>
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
${HELPER_RECOMMENDS}
replaces:
  - tailassist
provides:
  - tailassist
scripts:
  postinstall: ${STAGE}/rpm-postinst.sh
  postremove: ${STAGE}/rpm-postrm.sh
rpm:
  scripts:
    posttrans: ${STAGE}/rpm-posttrans.sh
contents:
$(content "$PORTABLE/tailassist-desktop" /usr/bin/tailconnect-desktop 0755)
$(content "$PORTABLE/tailassist-agent" /usr/bin/tailconnect-agent 0755)
$(content "$PORTABLE/tailassist-updater" /usr/bin/tailconnect-updater 0755)
  - src: tailconnect-desktop
    dst: /usr/bin/tailconnect
    type: symlink
    file_info:
      mtime: ${LINK_TIME}
${CAPTURE_CONTENT}
$(content "$PORTABLE/share/tailconnect.desktop" /usr/share/applications/tailconnect.desktop 0644)
$(content "$PORTABLE/share/tailconnect.svg" /usr/share/icons/hicolor/scalable/apps/tailconnect.svg 0644)
$(content "$PORTABLE/share/tailconnect.png" /usr/share/icons/hicolor/256x256/apps/tailconnect.png 0644)
$(content "$PORTABLE/share/70-tailconnect-uinput.rules" /usr/lib/udev/rules.d/70-tailconnect-uinput.rules 0644)
$(content "$PORTABLE/share/tailconnect-uinput.conf" /usr/lib/modules-load.d/tailconnect-uinput.conf 0644)
$(content "$PORTABLE/share/tailconnect-agent.service" /usr/lib/systemd/user/tailconnect-agent.service 0644)
$(content "$STAGE/package-format" /usr/lib/tailconnect/package-format 0644)
$(content "$PORTABLE/LICENSE" /usr/share/licenses/tailconnect/LICENSE 0644 license)
$(content "$PORTABLE/noVNC-NOTICE.txt" /usr/share/doc/tailconnect/noVNC-NOTICE.txt 0644 doc)
${NOTICE_CONTENT}
EOF

"$NFPM" package --config "$STAGE/nfpm.yaml" --packager rpm --target "${OUT_DIR}/${BASE}.rpm" >/dev/null
echo "==> Wrote ${OUT_DIR}/${BASE}.rpm"

# Arch Linux's pacman shows optional dependencies as "name: reason" and names
# packages differently from Fedora, so the rpm recommendations cannot be reused.
write_format_marker pacman
# Arch Linux's pacman orders 0.2.22beta.1 before 0.2.22, and its versions cannot hold a hyphen.
PACMAN_VERSION="${VERSION#v}"
PACMAN_VERSION="${PACMAN_VERSION/-/}"
PACMAN_VERSION="${PACMAN_VERSION//-/_}"
awk -v version="$PACMAN_VERSION" '
  /^version:/ { print "version: " version; next }
  /^version_schema:/ { print "version_schema: none"; next }
  /^recommends:$/ { skip = 1; next }
  skip && /^  - / { next }
  /^    type: (doc|license)$/ { next }
  { skip = 0; print }
' "$STAGE/nfpm.yaml" > "$STAGE/nfpm-arch.yaml"
cat >> "$STAGE/nfpm-arch.yaml" <<EOF
depends:
  - glibc
  - hicolor-icon-theme
${HELPER_DEPENDS}
conflicts:
  - tailassist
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
  packager: Yuktiv <maintainers@tailconnect.com>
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
  "$APPDIR/usr/share/doc/tailconnect" "$APPDIR/usr/share/tailconnect"
for program in desktop agent updater linux-capture; do
  if [ -x "$PORTABLE/tailassist-$program" ]; then
    install -m 0755 "$PORTABLE/tailassist-$program" "$APPDIR/usr/bin/tailconnect-$program"
  fi
done
install -m 0644 "$PORTABLE/share/tailconnect.desktop" "$APPDIR/usr/share/applications/tailconnect.desktop"
install -m 0644 "$PORTABLE/share/tailconnect.desktop" "$APPDIR/tailconnect.desktop"
install -m 0644 "$PORTABLE/share/tailconnect.svg" "$APPDIR/usr/share/icons/hicolor/scalable/apps/tailconnect.svg"
install -m 0644 "$PORTABLE/share/tailconnect.png" "$APPDIR/usr/share/icons/hicolor/256x256/apps/tailconnect.png"
install -m 0644 "$PORTABLE/share/tailconnect.png" "$APPDIR/tailconnect.png"
ln -s tailconnect.png "$APPDIR/.DirIcon"
install -m 0644 "$PORTABLE/LICENSE" "$PORTABLE/noVNC-NOTICE.txt" \
  "$PORTABLE/share/70-tailconnect-uinput.rules" "$PORTABLE/share/tailconnect-uinput.conf" \
  "$APPDIR/usr/share/doc/tailconnect/"
if [ -f "$PORTABLE/FFmpeg-NOTICE.txt" ]; then
  install -m 0644 "$PORTABLE/FFmpeg-NOTICE.txt" "$APPDIR/usr/share/doc/tailconnect/"
fi
install -m 0755 "$PORTABLE/install.sh" "$APPDIR/usr/share/tailconnect/install.sh"
install -m 0644 "$PORTABLE/share/tailconnect.desktop" "$PORTABLE/share/tailconnect.svg" "$PORTABLE/share/tailconnect.png" \
  "$APPDIR/usr/share/tailconnect/"
cat > "$APPDIR/AppRun" <<'EOF'
#!/bin/sh
HERE="$(dirname "$(readlink -f "$0")")"
LAUNCHER="$HERE/usr/share/tailconnect/install.sh"
case "${1:-}" in
  agent)
    shift
    exec "$HERE/usr/bin/tailconnect-agent" "$@"
    ;;
  --install-launcher)
    if [ -z "${APPIMAGE:-}" ]; then
      echo "TailConnect: --install-launcher only works when started from the .AppImage file" >&2
      exit 1
    fi
    exec sh "$LAUNCHER" --launcher-for "$APPIMAGE"
    ;;
  --remove-launcher)
    exec sh "$LAUNCHER" --remove-launcher
    ;;
esac
# An AppImage is a single file with no installer, so its first start adds the app launcher entry that points back at it.
if [ -n "${APPIMAGE:-}" ] && [ "${TAILCONNECT_NO_LAUNCHER:-0}" != "1" ]; then
  sh "$LAUNCHER" --launcher-for "$APPIMAGE" --first-run --quiet || true
fi
exec "$HERE/usr/bin/tailconnect-desktop" "$@"
EOF
chmod 0755 "$APPDIR/AppRun"

mksquashfs "$APPDIR" "$STAGE/app.squashfs" -root-owned -noappend -no-xattrs -all-time 0 \
  -comp zstd -Xcompression-level 19 -b 1M -quiet >/dev/null
APPIMAGE_OUT="${OUT_DIR}/${BASE}.AppImage"
cat "$RUNTIME" "$STAGE/app.squashfs" > "$APPIMAGE_OUT"
chmod 0755 "$APPIMAGE_OUT"
echo "==> Wrote ${APPIMAGE_OUT}"
