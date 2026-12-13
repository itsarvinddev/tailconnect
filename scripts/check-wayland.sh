#!/usr/bin/env bash
# Linux hardware check. Requires Mutter with headless support, PipeWire,
# WirePlumber 0.5+, GStreamer (pipewire, GL, waylandsink, VP8, IVF, H.264),
# Python Gst/GstVideo bindings, and FFmpeg with an HEVC VA-API render node.
# Pass --portal to use headless Sway, xdg-desktop-portal and its wlr backend
# instead of Mutter. Only this private portal selects HEADLESS-1 automatically.
# Add --no-python to exercise the standalone VP8 and H.264 gst-launch path.
# TAILASSIST_WAYLAND_SYSROOT optionally points at unpacked Debian packages.
set -euo pipefail
backend=mutter
fallback=0
for arg in "$@"; do
    case "$arg" in
        --portal) backend=portal ;;
        --no-python) fallback=1 ;;
        *) echo "Usage: $0 [--portal] [--no-python]" >&2; exit 2 ;;
    esac
done
cd "$(dirname "$0")/.."
work=$(mktemp -d /tmp/tailassist-wayland.XXXXXXXX)
trap 'rm -rf -- "$work"' EXIT
mkdir -m 700 "$work/run"
go test -race -c -o "$work/capture.test" ./internal/capture

# Start with no inherited desktop, credentials, device routing, or D-Bus
# service activation. The only Wayland client displays a moving test pattern.
cat > "$work/bus.conf" <<EOF
<busconfig>
  <type>session</type>
  <listen>unix:dir=$work/run</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow own="*"/>
    <allow send_destination="*"/>
    <allow receive_sender="*"/>
    <allow send_requested_reply="false"/>
    <allow receive_requested_reply="false"/>
  </policy>
</busconfig>
EOF

extras=(TEST_BACKEND="$backend" TEST_NO_PYTHON="$fallback")
path=/usr/bin:/bin:/usr/libexec
if [[ -n ${TAILASSIST_WAYLAND_SYSROOT:-} ]]; then
    root=$(realpath -e "$TAILASSIST_WAYLAND_SYSROOT")
    path="$root/usr/bin:$root/usr/libexec:$path"
    lib="$root/usr/lib/$(dpkg-architecture -qDEB_HOST_MULTIARCH)"
    extras+=(LD_LIBRARY_PATH="$lib" GI_TYPELIB_PATH="$lib/girepository-1.0")
    # Load only the requested plugins from a partial, unpacked sysroot.
    mkdir "$work/gst"
    for plugin in libgstwaylandsink.so libgstvaapi.so libgstva.so; do
        file="$lib/gstreamer-1.0/$plugin"
        if [[ -f "$file" ]]; then ln -s "$file" "$work/gst/$plugin"; fi
    done
    extras+=(GST_PLUGIN_PATH_1_0="$work/gst")
    if [[ -e "$root/usr/share/xdg-desktop-portal/portals/wlr.portal" ]]; then
        extras+=(XDG_DESKTOP_PORTAL_DIR="$root/usr/share/xdg-desktop-portal/portals")
    fi
    for file in "$lib"/mutter-*/plugins/libdefault.so; do
        if [[ -f "$file" ]]; then extras+=(TEST_MUTTER_PLUGIN="$file"); break; fi
    done
fi

env -i HOME="$work" PATH="$path" LANG=C.UTF-8 XDG_RUNTIME_DIR="$work/run" \
    XDG_SESSION_TYPE=wayland GSETTINGS_BACKEND=memory "${extras[@]}" \
    DBUS_SYSTEM_BUS_ADDRESS="unix:path=$work/run/no-system-bus" \
    timeout --kill-after=5 100 dbus-run-session --config-file="$work/bus.conf" -- bash -s <<'SESSION'
set -euo pipefail
cd "$HOME"
pids=()
cleanup() {
    result=$?
    kill "${pids[@]}" 2>/dev/null || true
    wait || true
    if (( result )); then tail -n 10 ./*.log >&2 || true; fi
}
trap cleanup EXIT
wait_socket() {
    for _ in {1..100}; do
        if [[ -S "$XDG_RUNTIME_DIR/$1" ]]; then return; fi
        sleep 0.05
    done
    echo "Missing private socket $1" >&2
    exit 1
}

pipewire >pipewire.log 2>&1 & pids+=("$!")
wait_socket pipewire-0
# The policy profile links streams without scanning cameras or microphones.
wireplumber -p policy >wireplumber.log 2>&1 & pids+=("$!")
if [[ "$TEST_BACKEND" == portal ]]; then
    export XDG_CURRENT_DESKTOP=sway XDG_CONFIG_HOME="$HOME/.config"
    mkdir -p "$XDG_CONFIG_HOME"/{xdg-desktop-portal-wlr,xdg-desktop-portal}
    printf '%s\n' '[preferred]' 'default=wlr' >"$XDG_CONFIG_HOME/xdg-desktop-portal/portals.conf"
    printf '%s\n' '[screencast]' 'chooser_type=none' 'output_name=HEADLESS-1' >"$XDG_CONFIG_HOME/xdg-desktop-portal-wlr/config"
    printf '%s\n' 'output HEADLESS-1 mode 1280x720@60Hz' 'xwayland disable' >sway.conf
    WLR_BACKENDS=headless WLR_HEADLESS_OUTPUTS=1 WLR_RENDERER=pixman sway -c "$HOME/sway.conf" >sway.log 2>&1 & pids+=("$!")
    export WAYLAND_DISPLAY=wayland-1
    wait_socket "$WAYLAND_DISPLAY"
    xdg-desktop-portal-wlr >wlr.log 2>&1 & pids+=("$!")
    xdg-permission-store >permissions.log 2>&1 & pids+=("$!")
    gdbus wait --session --timeout 5 org.freedesktop.impl.portal.desktop.wlr
    gdbus wait --session --timeout 5 org.freedesktop.impl.portal.PermissionStore
    xdg-desktop-portal >portal.log 2>&1 & pids+=("$!")
    export TAILASSIST_TEST_SCREENCAST_PID=$!
    gdbus wait --session --timeout 5 org.freedesktop.portal.Desktop
else
    args=(--wayland --no-x11 --headless --virtual-monitor 1280x720@60 --wayland-display wayland-tailassist)
    if [[ -n ${TEST_MUTTER_PLUGIN:-} ]]; then args+=(--mutter-plugin "$TEST_MUTTER_PLUGIN"); fi
    mutter "${args[@]}" >mutter.log 2>&1 & pids+=("$!")
    export TAILASSIST_TEST_SCREENCAST_PID=$! WAYLAND_DISPLAY=wayland-tailassist
    wait_socket "$WAYLAND_DISPLAY"
fi
gst-launch-1.0 -q videotestsrc is-live=true pattern=ball ! \
    video/x-raw,format=BGRx,width=1280,height=720,framerate=60/1 ! \
    waylandsink fullscreen=true >source.log 2>&1 & pids+=("$!")
sleep 1
for pid in "${pids[@]}"; do kill -0 "$pid"; done
if (( TEST_NO_PYTHON )); then
    ln -s /bin/false "$HOME/python3"
    export PATH="$HOME:$PATH"
fi
./capture.test -test.v -test.timeout=80s -test.run '^TestWaylandIsolatedCapture$'
SESSION
