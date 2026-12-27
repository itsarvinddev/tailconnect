#!/usr/bin/env bash
set -euo pipefail

# tailconnect-linux-capture links these libraries statically: every FFmpeg
# release renames libavcodec/libavfilter/libavutil, so a helper linked against
# one distribution's FFmpeg fails to load on all the others.
FFMPEG_VERSION="8.0.4"
# Checked against the FFmpeg release key FCF986EA15E6E293A5644F10B4322F04D67658D8.
FFMPEG_SHA256="4ac09a40b68b0d5328c195b264ed92021d821bfc26dfba80c3be25c47aec2e3a"
FFMPEG_URL="https://ffmpeg.org/releases/ffmpeg-${FFMPEG_VERSION}.tar.xz"
# NVENC SDK 12.1 headers run on NVIDIA GPU driver 530 and newer; later headers need a newer driver.
NVCODEC_VERSION="12.1.14.0"
NVCODEC_SHA256="62b30ab37e4e9be0d0c5b37b8fee4b094e38e570984d56e1135a6b6c2c164c9f"
NVCODEC_URL="https://github.com/FFmpeg/nv-codec-headers/releases/download/n${NVCODEC_VERSION}/nv-codec-headers-${NVCODEC_VERSION}.tar.gz"

ENCODERS="h264_vaapi,hevc_vaapi,av1_vaapi,h264_nvenc,hevc_nvenc,av1_nvenc"
FILTERS="buffer,buffersink,format,hwmap,hwupload,scale,scale_vaapi"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TOOLS_DIR="${TAILCONNECT_TOOLS_DIR:-$ROOT_DIR/.tools}"
CC_BIN="${CC:-cc}"
PKG_CONFIG_BIN="${PKG_CONFIG:-pkg-config}"

say() { echo "$@" >&2; }
die() { say "error: $*"; exit 1; }

for tool in "$CC_BIN" "$PKG_CONFIG_BIN" make curl tar xz sha256sum; do
  command -v "$tool" >/dev/null 2>&1 || die "building FFmpeg for tailconnect-linux-capture needs $tool"
done
for module in libva libva-drm libdrm; do
  "$PKG_CONFIG_BIN" --exists "$module" || die "missing pkg-config module $module (install libva-dev libdrm-dev)"
done

ASM_FLAGS=()
case "$(uname -m)" in
  x86_64|i?86)
    if ! command -v nasm >/dev/null 2>&1; then
      if [ "${REQUIRE_LINUX_CAPTURE_HELPER:-0}" = "1" ]; then
        die "a release build of FFmpeg needs nasm"
      fi
      say "warning: nasm not found; building FFmpeg without x86 assembly (slower CPU colour conversion)"
      ASM_FLAGS=(--disable-x86asm)
    fi
    ;;
esac

# FFmpeg objects built against one Linux C library do not always link against an
# older one, and the tools directory is shared between the host and release containers.
TOOLCHAIN_ID="$(
  {
    "$CC_BIN" -dumpmachine
    "$CC_BIN" -dumpfullversion 2>/dev/null || "$CC_BIN" -dumpversion
    getconf GNU_LIBC_VERSION 2>/dev/null || true
    "$PKG_CONFIG_BIN" --modversion libva libdrm
    printf '%s\n' "$FFMPEG_SHA256" "$NVCODEC_SHA256" "$ENCODERS" "$FILTERS" "${ASM_FLAGS[*]:-}"
  } | sha256sum | cut -c1-12
)"
PREFIX="$TOOLS_DIR/ffmpeg-capture-${FFMPEG_VERSION}-${TOOLCHAIN_ID}"
if [ -f "$PREFIX/.complete" ]; then
  echo "$PREFIX"
  exit 0
fi

fetch() {
  local url="$1" sha="$2" dest="$3"
  if [ ! -f "$dest" ] || ! printf '%s  %s\n' "$sha" "$dest" | sha256sum -c --status; then
    say "==> Downloading $(basename "$dest")..."
    curl -fsSL --retry 3 -o "$dest.part" "$url"
    printf '%s  %s\n' "$sha" "$dest.part" | sha256sum -c --status || die "$(basename "$dest") checksum mismatch"
    mv "$dest.part" "$dest"
  fi
}

mkdir -p "$TOOLS_DIR"
fetch "$FFMPEG_URL" "$FFMPEG_SHA256" "$TOOLS_DIR/ffmpeg-${FFMPEG_VERSION}.tar.xz"
fetch "$NVCODEC_URL" "$NVCODEC_SHA256" "$TOOLS_DIR/nv-codec-headers-${NVCODEC_VERSION}.tar.gz"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
rm -rf "$PREFIX"
mkdir -p "$PREFIX"

tar -xzf "$TOOLS_DIR/nv-codec-headers-${NVCODEC_VERSION}.tar.gz" -C "$WORK"
make -s -C "$WORK/nv-codec-headers-${NVCODEC_VERSION}" PREFIX="$PREFIX" install >/dev/null

say "==> Building static FFmpeg ${FFMPEG_VERSION} (${ENCODERS})..."
tar -xJf "$TOOLS_DIR/ffmpeg-${FFMPEG_VERSION}.tar.xz" -C "$WORK"
cd "$WORK/ffmpeg-${FFMPEG_VERSION}"
CONFIGURE=(
  --prefix="$PREFIX"
  --cc="$CC_BIN"
  --pkg-config="$PKG_CONFIG_BIN"
  --enable-static --disable-shared --enable-pic
  --disable-autodetect --disable-everything
  --disable-programs --disable-doc --disable-debug --disable-network
  --disable-avdevice --disable-avformat --disable-swresample
  --enable-vaapi --enable-libdrm --enable-ffnvcodec --enable-nvenc
  --enable-encoder="$ENCODERS"
  --enable-filter="$FILTERS"
)
if ! PKG_CONFIG_PATH="$PREFIX/lib/pkgconfig${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}" \
  ./configure "${CONFIGURE[@]}" "${ASM_FLAGS[@]}" >"$WORK/configure.log" 2>&1; then
  tail -n 40 "$WORK/configure.log" >&2
  tail -n 40 ffbuild/config.log >&2 || true
  die "FFmpeg configure failed"
fi
# FFmpeg configure silently drops a component whose dependency is missing, which
# would only show up later as a missing encoder on some customer's GPU.
for symbol in CONFIG_H264_VAAPI_ENCODER CONFIG_HEVC_VAAPI_ENCODER CONFIG_AV1_VAAPI_ENCODER \
  CONFIG_H264_NVENC_ENCODER CONFIG_HEVC_NVENC_ENCODER CONFIG_AV1_NVENC_ENCODER \
  CONFIG_HWMAP_FILTER CONFIG_HWUPLOAD_FILTER CONFIG_SCALE_FILTER CONFIG_SCALE_VAAPI_FILTER; do
  grep -Eq "^#define ${symbol} 1\$" config_components.h || die "FFmpeg configure left ${symbol} disabled"
done
JOBS="$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 2)"
if ! make -s -j"$JOBS" >"$WORK/build.log" 2>&1; then
  tail -n 40 "$WORK/build.log" >&2
  die "FFmpeg build failed"
fi
make -s install >/dev/null
install -m 0644 COPYING.LGPLv2.1 "$PREFIX/COPYING.LGPLv2.1"
{
  printf 'FFmpeg %s\nSource: %s\nSHA-256: %s\n' "$FFMPEG_VERSION" "$FFMPEG_URL" "$FFMPEG_SHA256"
  printf 'nv-codec-headers %s\nSource: %s\nSHA-256: %s\n' "$NVCODEC_VERSION" "$NVCODEC_URL" "$NVCODEC_SHA256"
  printf 'Configured with:'
  printf ' %s' "${CONFIGURE[@]/$PREFIX/PREFIX}" "${ASM_FLAGS[@]}"
  printf '\n'
} > "$PREFIX/BUILD-INFO.txt"
touch "$PREFIX/.complete"
echo "$PREFIX"
