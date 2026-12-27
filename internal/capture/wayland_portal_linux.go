//go:build linux

package capture

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/itsarvinddev/tailconnect/internal/config"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/linuxdistro"
)

const (
	portalDest                = "org.freedesktop.portal.Desktop"
	portalObjectPath          = dbus.ObjectPath("/org/freedesktop/portal/desktop")
	portalScreenCastIface     = "org.freedesktop.portal.ScreenCast"
	portalRemoteDesktopIface  = "org.freedesktop.portal.RemoteDesktop"
	portalRequestIface        = "org.freedesktop.portal.Request"
	portalSessionIface        = "org.freedesktop.portal.Session"
	portalSourceMonitor       = uint32(1)
	portalSourceWindow        = uint32(2)
	portalDeviceKeyboard      = uint32(1)
	portalDevicePointer       = uint32(2)
	portalCursorHidden        = uint32(1)
	portalCursorEmbedded      = uint32(2)
	portalPersistUntilRevoked = uint32(2)
	portalStartTimeout        = 60 * time.Second
	waylandTokenRemoteDesktop = "remotedesktop"

	mutterDisplayDest  = "org.gnome.Mutter.DisplayConfig"
	mutterDisplayPath  = dbus.ObjectPath("/org/gnome/Mutter/DisplayConfig")
	mutterDisplayIface = "org.gnome.Mutter.DisplayConfig"
	mutterScreenDest   = "org.gnome.Mutter.ScreenCast"
	mutterScreenPath   = dbus.ObjectPath("/org/gnome/Mutter/ScreenCast")
	mutterScreenIface  = "org.gnome.Mutter.ScreenCast"
	mutterSessionIface = "org.gnome.Mutter.ScreenCast.Session"
	mutterStreamIface  = "org.gnome.Mutter.ScreenCast.Stream"
	mutterCursorHidden = uint32(0)
	mutterCursorEmbed  = uint32(1)
	mutterStartTimeout = 5 * time.Second
)

func waylandRestoreTokenPath() string {
	if p := strings.TrimSpace(os.Getenv("TAILCONNECT_WAYLAND_TOKEN_PATH")); p != "" {
		return p
	}
	if dataDir := config.DataDirOverride(); dataDir != "" {
		return filepath.Join(dataDir, "wayland_screencast_token")
	}
	cfgDir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(cfgDir) == "" {
		return ""
	}
	return filepath.Join(config.DataDirIn(cfgDir), "wayland_screencast_token")
}

func waylandRestoreTokenPathFor(key string) string {
	p := waylandRestoreTokenPath()
	if p == "" || key == "" || key == waylandTokenMonitor {
		return p
	}
	return p + "-" + key
}

func loadWaylandRestoreToken() string { return loadWaylandRestoreTokenFor(waylandTokenMonitor) }

func saveWaylandRestoreToken(token string) { saveWaylandRestoreTokenFor(waylandTokenMonitor, token) }

func loadWaylandRestoreTokenFor(key string) string {
	p := waylandRestoreTokenPathFor(key)
	if p == "" {
		return ""
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func saveWaylandRestoreTokenFor(key, token string) {
	p := waylandRestoreTokenPathFor(key)
	if p == "" {
		return
	}
	tok := strings.TrimSpace(token)
	if tok == "" {
		_ = os.Remove(p)
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	_ = os.WriteFile(p, []byte(tok+"\n"), 0o600)
}

func buildPortalSelectSourceOpts(selectToken, restoreToken string, showCursor bool) map[string]dbus.Variant {
	return buildPortalSelectSourceOptsFor(selectToken, restoreToken, showCursor, portalSourceMonitor)
}

func buildPortalSelectSourceOptsWithCaps(selectToken, restoreToken string, showCursor bool, sourceType, portalVersion, availableCursorModes uint32) map[string]dbus.Variant {
	selectOpts := map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(selectToken),
		"types":        dbus.MakeVariant(sourceType),
		"multiple":     dbus.MakeVariant(false),
	}
	incCursor, cursorMode, incPersist := filterPortalSelectSourceOptions(portalVersion, availableCursorModes, showCursor)
	if incCursor {
		selectOpts["cursor_mode"] = dbus.MakeVariant(cursorMode)
	}
	if incPersist {
		selectOpts["persist_mode"] = dbus.MakeVariant(portalPersistUntilRevoked)
		if tok := strings.TrimSpace(restoreToken); tok != "" {
			selectOpts["restore_token"] = dbus.MakeVariant(tok)
		}
	}
	return selectOpts
}

func buildPortalSelectSourceOptsFor(selectToken, restoreToken string, showCursor bool, sourceType uint32) map[string]dbus.Variant {
	return buildPortalSelectSourceOptsWithCaps(selectToken, restoreToken, showCursor, sourceType, 0, 0)
}

var (
	waylandToolsOnce sync.Once
	waylandToolsOK   bool
	waylandGstPath   string

	waylandPyGstOnce sync.Once
	waylandPyGstOK   bool
	waylandPyPath    string

	waylandGLOnce sync.Once
	waylandGLOK   bool

	waylandVAAPIOnce   sync.Once
	waylandVAAPIFFmpeg string
	waylandVAAPIDevice string
	waylandVAAPIH264OK bool
	waylandVAAPIHEVCOK bool
)

func linuxVAAPIDevice() string {
	waylandFFmpegVAAPIReady()
	if waylandVAAPIDevice != "" {
		return waylandVAAPIDevice
	}
	return "/dev/dri/renderD128"
}

func waylandFFmpegVAAPIReady() (ffmpegPath string, hasH264, hasHEVC bool) {
	waylandVAAPIOnce.Do(func() {
		ff, err := exec.LookPath("ffmpeg")
		if err != nil {
			return
		}
		nodes := discoverVAAPIRenderNodes(filepath.Glob, func(p string) bool {
			f, openErr := os.OpenFile(p, os.O_RDWR, 0)
			if openErr != nil {
				return false
			}
			_ = f.Close()
			return true
		})
		ctx := context.Background()
		for _, dev := range nodes {
			h264OK := verifyVAAPIH264EncoderOnDevice(ctx, ff, dev) == nil
			hevcOK := verifyHEVCEncoderWithDevice(ctx, ff, "hevc_vaapi", dev, false) == nil
			if h264OK || hevcOK {
				waylandVAAPIFFmpeg = ff
				waylandVAAPIDevice = dev
				waylandVAAPIH264OK = h264OK
				waylandVAAPIHEVCOK = hevcOK
				return
			}
		}
	})
	return waylandVAAPIFFmpeg, waylandVAAPIH264OK, waylandVAAPIHEVCOK
}

func verifyVAAPIH264Encoder(ctx context.Context, ffmpegPath string) error {
	return verifyVAAPIH264EncoderOnDevice(ctx, ffmpegPath, "/dev/dri/renderD128")
}

func verifyVAAPIH264EncoderOnDevice(ctx context.Context, ffmpegPath, vaapiDevice string) error {
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-vaapi_device", vaapiDevice,
		"-f", "lavfi", "-i", "color=size=256x144:rate=1", "-frames:v", "1",
		"-vf", "format=nv12,hwupload",
		"-c:v", "h264_vaapi", "-profile:v", "constrained_baseline",
		"-f", "null", "-",
	}
	if out, err := exec.CommandContext(probeCtx, ffmpegPath, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("h264_vaapi unavailable on %s: %s (%w)", vaapiDevice, strings.TrimSpace(string(out)), err)
	}
	return nil
}

func waylandGstHasPlugin(plugin string) bool {
	if gstInspect, err := exec.LookPath("gst-inspect-1.0"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		ok := exec.CommandContext(ctx, gstInspect, plugin).Run() == nil
		cancel()
		return ok
	}
	if py, ok := waylandPyGstReady(); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		found := exec.CommandContext(
			ctx,
			py,
			"-c",
			"import sys, gi; gi.require_version('Gst', '1.0'); from gi.repository import Gst; Gst.init(None); sys.exit(0 if Gst.ElementFactory.find(sys.argv[1]) else 1)",
			plugin,
		).Run() == nil
		cancel()
		return found
	}
	return false
}

func waylandGLReady() bool {
	waylandGLOnce.Do(func() {
		for _, plugin := range []string{"glupload", "glcolorscale", "glcolorconvert", "gldownload"} {
			if !waylandGstHasPlugin(plugin) {
				return
			}
		}
		waylandGLOK = true
	})
	return waylandGLOK
}

func waylandPyGstReady() (string, bool) {
	waylandPyGstOnce.Do(func() {
		pyPath, err := exec.LookPath("python3")
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		checkErr := exec.CommandContext(
			ctx,
			pyPath,
			"-c",
			"import gi; gi.require_version('Gst', '1.0'); from gi.repository import Gst, GLib; Gst.init(None)",
		).Run()
		cancel()
		if checkErr != nil {
			return
		}
		waylandPyPath = pyPath
		waylandPyGstOK = true
	})
	return waylandPyPath, waylandPyGstOK
}

var waylandPyGstVideoOnce sync.Once
var waylandPyGstVideoOK bool

// Raw NV12 surfaces may have padded row strides, so GstVideo is required to read plane offsets and strides.
func waylandPyGstVideoReady() bool {
	waylandPyGstVideoOnce.Do(func() {
		py, ok := waylandPyGstReady()
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		waylandPyGstVideoOK = exec.CommandContext(ctx, py, "-c", "import gi; gi.require_version('GstVideo', '1.0'); from gi.repository import GstVideo; assert hasattr(GstVideo.VideoInfo, 'new_from_caps')").Run() == nil
	})
	return waylandPyGstVideoOK
}

const waylandPacerScript = `
def configure_pacing(pipe):
    src = pipe.get_by_name("src")
    if src is None:
        return
    # xdg-desktop-portal timestamps can jump from zero to system uptime, so disable the GStreamer pipeline clock and pace frames in the pad probe.
    if src.get_property("fd") >= 0:
        pipe.use_clock(None)
    pad = src.get_static_pad("src")
    if pad is None:
        return
    last_slot = None
    def on_src_buf(_pad, _info):
        nonlocal last_slot
        now = time.monotonic_ns()
        period = 1_000_000_000 // max(target_fps[0], 1)
        if last_slot is None or now - last_slot >= 2 * period:
            last_slot = now
        elif now + min(period // 8, 2_000_000) < last_slot + period:
            return Gst.PadProbeReturn.DROP
        else:
            last_slot += period
        return Gst.PadProbeReturn.OK
    pad.add_probe(Gst.PadProbeType.BUFFER, on_src_buf)
`

const linuxGstRunnerScript = waylandPacerScript + `
import os, signal, struct, sys, threading, time
import gi
gi.require_version("Gst", "1.0")
from gi.repository import Gst, GLib

# Mesa and GStreamer can log to fd 1, so dup the output pipe and redirect stdout to stderr to protect binary framing.
out_fd = os.dup(1)
os.dup2(2, 1)
sys.stdout = sys.stderr

Gst.init(None)
primary_desc = sys.argv[1]
fallback_desc = sys.argv[2] if len(sys.argv) > 2 and sys.argv[2].strip() else ""
initial_fps = 60
if len(sys.argv) > 3:
    try:
        initial_fps = max(5, min(120, int(sys.argv[3])))
    except Exception:
        initial_fps = 60

stop_event = threading.Event()
state_lock = threading.Lock()
active_pipe = [None]
active_sink = [None]
target_fps = [initial_fps]

def x264_scaled_kbps(kbps, fps):
    if fps > 25:
        return max(300, int(round(kbps * 25.0 / fps)))
    return max(300, int(kbps))

def write_frame(fd, header, data):
    pending = [memoryview(header), data]
    while pending:
        n = os.writev(fd, pending)
        if n <= 0:
            raise OSError("short write")
        while pending and n >= len(pending[0]):
            n -= len(pending.pop(0))
        if n:
            pending[0] = pending[0][n:]

def request_keyframe():
    with state_lock:
        pipe = active_pipe[0]
        sink = active_sink[0]
    if pipe is None:
        return
    pad = sink.get_static_pad("sink") if sink else None
    if pad is None:
        enc = pipe.get_by_name("enc")
        pad = enc.get_static_pad("src") if enc else None
    if pad is not None:
        s = Gst.Structure.new_empty("GstForceKeyUnit")
        s.set_value("all-headers", True)
        ev = Gst.Event.new_custom(Gst.EventType.CUSTOM_UPSTREAM, s)
        pad.push_event(ev)

def apply_tune(fps, kbps):
    fps = max(5, min(120, int(fps)))
    kbps = max(300, min(40000, int(kbps)))
    target_fps[0] = fps
    with state_lock:
        pipe = active_pipe[0]
    if pipe is None:
        return
    src = pipe.get_by_name("src")
    if src is not None:
        try:
            if src.get_property("keepalive-time") != 0:
                src.set_property("keepalive-time", max(8, min(200, 1000 // fps)))
        except Exception:
            pass
    rate = pipe.get_by_name("rate")
    if rate is not None:
        try:
            rate.set_property("max-rate", fps)
        except Exception:
            pass
    enc = pipe.get_by_name("enc")
    if enc is not None:
        factory = enc.get_factory()
        fname = factory.get_name() if factory else ""
        try:
            if fname == "vp8enc":
                enc.set_property("target-bitrate", kbps * 1000)
            elif fname == "openh264enc":
                enc.set_property("bitrate", kbps * 1000)
            elif fname == "x264enc":
                enc.set_property("bitrate", x264_scaled_kbps(kbps, fps))
            else:
                enc.set_property("bitrate", kbps)
        except Exception:
            pass
        key_int = min(max(fps, 30), 120)
        try:
            if fname in ("x264enc", "vah264enc"):
                enc.set_property("key-int-max", key_int)
            elif fname == "vaapih264enc":
                enc.set_property("keyframe-period", key_int)
            elif fname in ("nvh264enc", "openh264enc"):
                enc.set_property("gop-size", key_int)
            elif fname == "vp8enc":
                enc.set_property("keyframe-max-dist", key_int)
        except Exception:
            pass

def stdin_loop():
    for raw in sys.stdin:
        line = raw.strip()
        if not line:
            continue
        if line == "keyframe":
            request_keyframe()
        elif line.startswith("tune "):
            parts = line.split()
            if len(parts) >= 3:
                try:
                    apply_tune(int(parts[1]), int(parts[2]))
                except Exception:
                    pass
        elif line == "stop":
            break
    stop_event.set()

def handle_signal(*_args):
    stop_event.set()

signal.signal(signal.SIGTERM, handle_signal)
signal.signal(signal.SIGINT, handle_signal)

t = threading.Thread(target=stdin_loop, daemon=True)
t.start()

def run_pipeline(desc):
    try:
        pipe = Gst.parse_launch(desc)
    except GLib.Error:
        return 0
    configure_pacing(pipe)
    sink = pipe.get_by_name("sink")
    bus = pipe.get_bus()
    with state_lock:
        active_pipe[0] = pipe
        active_sink[0] = sink
    ret = pipe.set_state(Gst.State.PLAYING)
    if ret == Gst.StateChangeReturn.FAILURE:
        pipe.set_state(Gst.State.NULL)
        return 0
    frames = 0
    last_ns = 0
    try:
        while not stop_event.is_set():
            msg = bus.pop_filtered(Gst.MessageType.ERROR | Gst.MessageType.EOS)
            if msg is not None:
                break
            sample = sink.emit("try-pull-sample", 100_000_000)
            if sample is None:
                continue
            buf = sample.get_buffer()
            if buf is None:
                continue
            is_key = not bool(buf.get_flags() & Gst.BufferFlags.DELTA_UNIT)
            ok, mi = buf.map(Gst.MapFlags.READ)
            if not ok:
                continue
            try:
                with memoryview(mi.data) as data:
                    if not data:
                        continue
                    now_ns = time.monotonic_ns()
                    if last_ns > 0 and now_ns > last_ns:
                        dur_ns = min(max(now_ns - last_ns, 4_000_000), 250_000_000)
                    else:
                        dur_ns = 16_666_667
                    last_ns = now_ns
                    hdr = struct.pack(">IQB", len(data), dur_ns, 1 if is_key else 0)
                    write_frame(out_fd, hdr, data)
            except OSError:
                stop_event.set()
                break
            finally:
                buf.unmap(mi)
            frames += 1
    finally:
        with state_lock:
            if active_pipe[0] is pipe:
                active_pipe[0] = None
                active_sink[0] = None
        pipe.set_state(Gst.State.NULL)
    return frames

try:
    emitted = run_pipeline(primary_desc)
    if emitted == 0 and fallback_desc and not stop_event.is_set():
        run_pipeline(fallback_desc)
finally:
    try:
        os.close(out_fd)
    except OSError:
        pass
`

const linuxVAAPIRunnerScript = waylandPacerScript + `
import os, signal, subprocess, sys, threading, time
import gi
gi.require_version("Gst", "1.0")
gi.require_version("GstVideo", "1.0")
from gi.repository import GLib, Gst, GstVideo

out_fd = os.dup(1)
os.dup2(2, 1)
sys.stdout = sys.stderr

Gst.init(None)
primary_desc = sys.argv[1]
fallback_desc = sys.argv[2] if len(sys.argv) > 2 else ""
ffmpeg_bin = sys.argv[3]
codec_mode = sys.argv[4]
out_w = int(sys.argv[5])
out_h = int(sys.argv[6])
initial_fps = max(5, min(120, int(sys.argv[7])))
initial_kbps = max(300, min(40000, int(sys.argv[8])))
vaapi_device = sys.argv[9] if len(sys.argv) > 9 and sys.argv[9].strip() else "/dev/dri/renderD128"
encoder = sys.argv[10] if len(sys.argv) > 10 and sys.argv[10].strip() else ("hevc_vaapi" if codec_mode == "h265" else "h264_vaapi")

expected_nv12_bytes = out_w * out_h * 3 // 2

stop_event = threading.Event()
state_lock = threading.Lock()
active_pipe = [None]
target_fps = [initial_fps]
target_kbps = [initial_kbps]
active_kbps = [initial_kbps]
encoder_proc = [None]
encoder_restart_needed = [False]
last_restart_ns = [0]

def build_ffmpeg_cmd(fps, kbps):
    maxrate = int(round(kbps * 1.35))
    bufsize = max(500, kbps // 2)
    key_int = min(max(fps // 2, 15), 30)
    cmd = [
        ffmpeg_bin, "-hide_banner", "-loglevel", "error",
        # FFmpeg -fflags nobuffer discards the first rawvideo frame while probing on each encoder restart.
        "-flags", "low_delay",
    ]
    encoder = globals().get("encoder") or ("hevc_vaapi" if codec_mode == "h265" else "h264_vaapi")
    if encoder.endswith("_vaapi"):
        cmd += ["-vaapi_device", globals().get("vaapi_device", "/dev/dri/renderD128")]
    cmd += [
        "-f", "rawvideo", "-pix_fmt", "nv12",
        "-s", f"{out_w}x{out_h}", "-r", str(fps), "-i", "pipe:0",
    ]
    color = "setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=tv"
    rate = ["-b:v", f"{kbps}k", "-maxrate", f"{maxrate}k", "-bufsize", f"{bufsize}k"]
    if encoder == "hevc_vaapi":
        cmd += [
            "-vf", color + ",format=nv12,hwupload",
            "-c:v", "hevc_vaapi", "-profile:v", "main",
            "-rc_mode", "CBR", *rate,
            "-async_depth", "1", "-g", str(key_int), "-bf", "0", "-idr_interval", "0", "-aud", "1", "-flush_packets", "1",
            "-f", "hevc", "pipe:1",
        ]
    elif encoder == "h264_vaapi":
        cmd += [
            "-vf", color + ",format=nv12,hwupload",
            "-c:v", "h264_vaapi", "-profile:v", "constrained_baseline",
            "-rc_mode", "CBR", *rate,
            "-async_depth", "1", "-g", str(key_int), "-bf", "0", "-idr_interval", "0", "-aud", "1", "-flush_packets", "1",
            "-f", "h264", "pipe:1",
        ]
    elif encoder == "h264_nvenc":
        cmd += [
            "-vf", color,
            "-c:v", "h264_nvenc", "-preset", "p1", "-tune", "ull", "-zerolatency", "1",
            "-profile:v", "baseline", "-pix_fmt", "nv12", *rate,
            "-g", str(key_int), "-bf", "0", "-aud", "1", "-flush_packets", "1",
            "-f", "h264", "pipe:1",
        ]
    elif encoder == "libopenh264":
        cmd += [
            "-vf", color,
            "-c:v", "libopenh264", "-profile:v", "constrained_baseline", "-allow_skip_frames", "1",
            "-pix_fmt", "yuv420p", *rate,
            "-g", str(key_int), "-flush_packets", "1",
            "-f", "h264", "pipe:1",
        ]
    else:
        cmd += [
            "-vf", color,
            "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency",
            "-profile:v", "baseline", "-pix_fmt", "yuv420p",
            "-x264-params", "sliced-threads=0:repeat-headers=1:qpmax=28", *rate,
            "-g", str(key_int), "-bf", "0", "-aud", "1", "-flush_packets", "1",
            "-f", "h264", "pipe:1",
        ]
    return cmd

def stop_encoder_locked():
    proc = encoder_proc[0]
    encoder_proc[0] = None
    if proc is None:
        return
    # Flush and close stdin so FFmpeg drains its current Annex-B access unit cleanly on EOF instead of truncating a NAL.
    try:
        if proc.stdin:
            proc.stdin.flush()
            proc.stdin.close()
    except Exception:
        pass
    drain_timeout = 0.25 if stop_event.is_set() else 2.0
    try:
        proc.wait(timeout=drain_timeout)
    except Exception:
        try:
            proc.terminate()
            proc.wait(timeout=0.5)
        except Exception:
            try:
                proc.kill()
                proc.wait(timeout=0.5)
            except Exception:
                pass

def ensure_encoder_locked():
    proc = encoder_proc[0]
    if proc is not None and proc.poll() is None and not encoder_restart_needed[0]:
        return proc
    stop_encoder_locked()
    encoder_restart_needed[0] = False
    last_restart_ns[0] = time.monotonic_ns()
    fps = target_fps[0]
    kbps = target_kbps[0]
    active_kbps[0] = kbps
    proc = subprocess.Popen(
        build_ffmpeg_cmd(fps, kbps),
        stdin=subprocess.PIPE,
        stdout=out_fd,
        stderr=subprocess.DEVNULL,
        bufsize=0,
    )
    encoder_proc[0] = proc
    return proc

def apply_tune(fps, kbps):
    fps = max(5, min(120, int(fps)))
    kbps = max(300, min(40000, int(kbps)))
    with state_lock:
        target_fps[0] = fps
        target_kbps[0] = kbps
        pipe = active_pipe[0]
        if abs(kbps - active_kbps[0]) >= max(500, int(active_kbps[0] * 0.15)):
            encoder_restart_needed[0] = True
    if pipe is not None:
        src = pipe.get_by_name("src")
        if src is not None:
            try:
                if src.get_property("keepalive-time") != 0:
                    src.set_property("keepalive-time", max(8, min(200, 1000 // fps)))
            except Exception:
                pass

def stdin_loop():
    for raw in sys.stdin:
        line = raw.strip()
        if not line:
            continue
        if line.startswith("tune "):
            parts = line.split()
            if len(parts) >= 3:
                try:
                    apply_tune(int(parts[1]), int(parts[2]))
                except Exception:
                    pass
        elif line == "keyframe":
            now_ns = time.monotonic_ns()
            with state_lock:
                if now_ns - last_restart_ns[0] >= 1_000_000_000:
                    encoder_restart_needed[0] = True
        elif line == "stop":
            break
    stop_event.set()

def handle_signal(*_args):
    stop_event.set()

signal.signal(signal.SIGTERM, handle_signal)
signal.signal(signal.SIGINT, handle_signal)

threading.Thread(target=stdin_loop, daemon=True).start()

def write_raw_frame(proc, payload):
    pending = memoryview(payload)
    while pending:
        count = os.write(proc.stdin.fileno(), pending)
        if count <= 0:
            raise BrokenPipeError("encoder input closed")
        pending = pending[count:]

packed_scratch = None

def tightly_packed_nv12(sample, buf, data):
    global packed_scratch
    info = GstVideo.VideoInfo.new_from_caps(sample.get_caps())
    if info is None or info.width != out_w or info.height != out_h:
        raise ValueError("unexpected PipeWire frame dimensions")
    meta = GstVideo.buffer_get_video_meta(buf)
    strides = meta.stride if meta is not None else info.stride
    offsets = meta.offset if meta is not None else info.offset
    view = memoryview(data)
    if len(view) < expected_nv12_bytes or int(offsets[1]) < int(offsets[0]) + int(strides[0]) * (out_h - 1) + out_w:
        raise ValueError("truncated or overlapping NV12 planes")
    if int(strides[0]) == out_w and int(strides[1]) == out_w and int(offsets[0]) == 0 and int(offsets[1]) == out_w * out_h:
        return view[:expected_nv12_bytes]
    if packed_scratch is None:
        packed_scratch = memoryview(bytearray(expected_nv12_bytes))
    packed = packed_scratch
    dest = 0
    for plane, rows in ((0, out_h), (1, out_h // 2)):
        stride, offset = int(strides[plane]), int(offsets[plane])
        if stride < out_w or offset < 0 or offset + stride * (rows - 1) + out_w > len(view):
            raise ValueError("invalid NV12 plane layout")
        for row in range(rows):
            start = offset + row * stride
            packed[dest:dest + out_w] = view[start:start + out_w]
            dest += out_w
    return packed[:]

def run_pipeline(desc):
    try:
        pipe = Gst.parse_launch(desc)
    except GLib.Error:
        return 0
    configure_pacing(pipe)
    sink = pipe.get_by_name("sink")
    bus = pipe.get_bus()
    with state_lock:
        active_pipe[0] = pipe
    ret = pipe.set_state(Gst.State.PLAYING)
    if ret == Gst.StateChangeReturn.FAILURE:
        pipe.set_state(Gst.State.NULL)
        return 0
    frames = 0
    try:
        while not stop_event.is_set():
            msg = bus.pop_filtered(Gst.MessageType.ERROR | Gst.MessageType.EOS)
            if msg is not None:
                break
            sample = sink.emit("try-pull-sample", 100_000_000)
            if sample is None:
                continue
            buf = sample.get_buffer()
            if buf is None:
                continue
            ok, mi = buf.map(Gst.MapFlags.READ)
            if not ok:
                continue
            try:
                try:
                    payload = tightly_packed_nv12(sample, buf, mi.data)
                except ValueError:
                    if frames == 0:
                        break
                    continue
                with payload:
                    with state_lock:
                        proc = ensure_encoder_locked()
                    try:
                        write_raw_frame(proc, payload)
                        frames += 1
                    except (BrokenPipeError, OSError):
                        if frames == 0:
                            stop_event.set()
                            break
                        with state_lock:
                            encoder_restart_needed[0] = True
            finally:
                buf.unmap(mi)
    finally:
        with state_lock:
            if active_pipe[0] is pipe:
                active_pipe[0] = None
            stop_encoder_locked()
        pipe.set_state(Gst.State.NULL)
    return frames

try:
    emitted = run_pipeline(primary_desc)
    if emitted == 0 and fallback_desc and not stop_event.is_set():
        run_pipeline(fallback_desc)
finally:
    try:
        os.close(out_fd)
    except OSError:
        pass
`

func buildWaylandVAAPICapturePipelines(nodeID uint32, pipewireFD, fps, srcW, srcH, maxW, maxH int, fresh bool) (primary, fallback string, outW, outH int) {
	if fps <= 0 {
		fps = 60
	}
	if fps > 120 {
		fps = 120
	}
	if maxW <= 0 || maxH <= 0 {
		maxW, maxH = defaultMaxCaptureWidth, defaultMaxCaptureHeight
	}
	if srcW <= 0 || srcH <= 0 {
		srcW, srcH = 1920, 1080
	}
	outW, outH = clampWaylandCaptureSize(srcW, srcH, maxW, maxH)
	if outW <= 0 || outH <= 0 {
		outW, outH = 1920, 1080
	}
	prefix := buildWaylandGstPipelineString(waylandSourceArgs(nodeID, pipewireFD, fps, true, fresh))
	sinkSuffix := "appsink name=sink sync=false max-buffers=1 drop=true"
	fallback = fmt.Sprintf(
		"%s videoscale method=0 n-threads=6 ! video/x-raw,width=%d,height=%d ! videoconvert n-threads=6 ! video/x-raw,format=NV12 ! %s",
		prefix, outW, outH, sinkSuffix,
	)
	if pipewireFD >= 0 {
		// A portal PipeWire remote FD may close on failed GL negotiation, so use system-memory scaling on single-use portal FDs.
		return fallback, "", outW, outH
	}

	if outW == (srcW&^1) && outH == (srcH&^1) {
		primary = fmt.Sprintf(
			"%s glupload ! glcolorconvert ! video/x-raw(memory:GLMemory),format=NV12,width=%d,height=%d ! gldownload ! %s",
			prefix, outW, outH, sinkSuffix,
		)
	} else {
		primary = fmt.Sprintf(
			"%s glupload ! glcolorscale ! glcolorconvert ! video/x-raw(memory:GLMemory),format=NV12,width=%d,height=%d ! gldownload ! %s",
			prefix, outW, outH, sinkSuffix,
		)
	}
	return primary, fallback, outW, outH
}

func buildWaylandGstPipelineString(gstArgs []string) string {
	if len(gstArgs) > 0 && gstArgs[0] == "-q" {
		return strings.Join(gstArgs[1:], " ")
	}
	return strings.Join(gstArgs, " ")
}

func buildWaylandAppsinkPipelineString(gstArgs []string) string {
	cleaned := make([]string, 0, len(gstArgs))
	start := 0
	if len(gstArgs) > 0 && gstArgs[0] == "-q" {
		start = 1
	}
	for i := start; i < len(gstArgs); i++ {
		tok := gstArgs[i]
		if tok == "avmux_ivf" {
			if i+1 < len(gstArgs) && gstArgs[i+1] == "!" {
				i++
			}
			continue
		}
		if tok == "fdsink" {
			cleaned = append(cleaned, "appsink", "name=sink", "sync=false", "max-buffers=1", "drop=true")
			break
		}
		cleaned = append(cleaned, tok)
	}
	return strings.Join(cleaned, " ")
}

const x264AssumedVariableFPS = 25

// x264enc assumes 25 fps when PipeWire negotiates variable framerate 0/1, so scale bitrate by 25/fps to prevent bursting.
func x264ScaledKbps(bitrateKbps, fps int) int {
	if bitrateKbps <= 0 {
		bitrateKbps = 6000
	}
	if fps > x264AssumedVariableFPS {
		scaled := int(float64(bitrateKbps)*float64(x264AssumedVariableFPS)/float64(fps) + 0.5)
		if scaled < 300 {
			return 300
		}
		return scaled
	}
	return bitrateKbps
}

func waylandKeepaliveMs(fps int) int {
	if fps <= 0 {
		fps = 60
	}
	ms := 1000 / fps
	if ms < 8 {
		return 8
	}
	if ms > 200 {
		return 200
	}
	return ms
}

type waylandGstCaps struct {
	ready         bool
	canVP8        bool
	canH264       bool
	gstLaunchPath string
	parts         waylandGstParts
}

var (
	waylandGstCapsOnce sync.Once
	waylandGstCapsVal  waylandGstCaps
)

func waylandGStreamerCapabilities() waylandGstCaps {
	waylandGstCapsOnce.Do(func() {
		_, pyOK := waylandPyGstReady()
		gstLaunch, gstLaunchErr := exec.LookPath("gst-launch-1.0")
		hasGstLaunch := gstLaunchErr == nil
		hasPipeWire := waylandGstHasPlugin("pipewiresrc")
		hasConvertScale := hasPipeWire && waylandGstHasPlugin("videoconvert") && waylandGstHasPlugin("videoscale")
		hasAppsink := pyOK && hasConvertScale && waylandGstHasPlugin("appsink")
		hasVP8 := hasConvertScale && waylandGstHasPlugin("vp8enc")
		hasAvmuxIVF := hasGstLaunch && hasVP8 && waylandGstHasPlugin("avmux_ivf")
		h264Enc := ""
		if hasConvertScale {
			h264Enc, _ = waylandH264GstEncoder()
		}
		ready, canVP8 := waylandGStreamerCaptureReady(
			pyOK, hasPipeWire, hasConvertScale, hasAppsink, hasVP8, hasAvmuxIVF, hasGstLaunch, h264Enc != "",
		)
		waylandGstCapsVal = waylandGstCaps{
			ready:         ready,
			canVP8:        canVP8,
			canH264:       h264Enc != "",
			gstLaunchPath: gstLaunch,
			parts: waylandGstParts{
				python:       pyOK,
				pipeWireSrc:  hasPipeWire,
				convertScale: hasConvertScale,
				appsink:      hasAppsink,
				gstVideo:     hasAppsink && waylandPyGstVideoReady(),
				encoder:      hasVP8 || h264Enc != "",
			},
		}
	})
	return waylandGstCapsVal
}

// GStreamer encoder plugins are optional packages on most Linux distributions, while the ffmpeg CLI that is usually installed can encode the raw frames GStreamer captures.
func waylandFFmpegH264Encoder() (ffmpegPath, encoder string) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "", ""
	}
	_, hasVAAPI, _ := waylandFFmpegVAAPIReady()
	hasNVENC, _ := linuxFFmpegNVENCReady()
	hasX264, hasOpenH264, _ := linuxFFmpegSoftwareEncodersReady(ffmpegPath)
	encoder = selectWaylandFFmpegH264Encoder(hasVAAPI, hasNVENC, hasX264, hasOpenH264)
	if encoder == "" {
		return "", ""
	}
	return ffmpegPath, encoder
}

func waylandCaptureHint() string {
	parts := waylandGStreamerCapabilities().parts
	_, ffmpegErr := exec.LookPath("ffmpeg")
	_, ffEncoder := waylandFFmpegH264Encoder()
	missing := waylandCaptureMissing(parts, ffmpegErr == nil, ffEncoder != "")
	return waylandCaptureHintText(linuxdistro.Detect(), missing, linuxNativeHelperFailure())
}

func waylandPipeWireReady() (string, bool) {
	waylandToolsOnce.Do(func() {
		gstLaunch, err := exec.LookPath("gst-launch-1.0")
		if err != nil {
			return
		}
		gstInspect, err := exec.LookPath("gst-inspect-1.0")
		if err != nil {
			return
		}
		for _, plugin := range []string{"pipewiresrc", "vp8enc", "avmux_ivf"} {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			checkErr := exec.CommandContext(ctx, gstInspect, plugin).Run()
			cancel()
			if checkErr != nil {
				return
			}
		}
		waylandGstPath = gstLaunch
		waylandToolsOK = true
	})
	return waylandGstPath, waylandToolsOK
}

type waylandPortalSession struct {
	conn          *dbus.Conn
	sessionHandle dbus.ObjectPath
	nodeID        uint32
	pwFile        *os.File
	restoreToken  string
	isMutter      bool
	remoteDesktop bool
	inputTarget   *input.WaylandPortalTarget
	width         int
	height        int
}

func (s *waylandPortalSession) reopenPipeWireRemote(ctx context.Context) error {
	if s == nil || s.isMutter || s.conn == nil || s.sessionHandle == "" {
		return nil
	}
	if s.pwFile != nil {
		_ = s.pwFile.Close()
		s.pwFile = nil
	}
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var unixFD dbus.UnixFD
	if err := s.conn.Object(portalDest, portalObjectPath).CallWithContext(
		pCtx,
		portalScreenCastIface+".OpenPipeWireRemote",
		0,
		s.sessionHandle,
		map[string]dbus.Variant{},
	).Store(&unixFD); err != nil {
		return fmt.Errorf("portal OpenPipeWireRemote: %w", err)
	}
	pwFile := os.NewFile(uintptr(unixFD), "tailconnect-pipewire-remote")
	if pwFile == nil {
		return errors.New("portal OpenPipeWireRemote returned invalid file descriptor")
	}
	s.pwFile = pwFile
	return nil
}

func (s *waylandPortalSession) Close() {
	if s == nil {
		return
	}
	if s.inputTarget != nil {
		input.ClearWaylandPortalSession(s.inputTarget)
		s.inputTarget = nil
	}
	if s.pwFile != nil {
		_ = s.pwFile.Close()
		s.pwFile = nil
	}
	if s.conn != nil {
		if s.sessionHandle != "" {
			if s.isMutter {
				_ = s.conn.Object(mutterScreenDest, s.sessionHandle).Call(mutterSessionIface+".Stop", 0).Err
			} else {
				_ = s.conn.Object(portalDest, s.sessionHandle).Call(portalSessionIface+".Close", 0).Err
			}
		}
		_ = s.conn.Close()
		s.conn = nil
	}
}

type mutterMonitorSpec struct {
	Connector string
	Vendor    string
	Product   string
	Serial    string
}

type mutterMonitorMode struct {
	ID              string
	Width           int32
	Height          int32
	RefreshRate     float64
	PreferredScale  float64
	SupportedScales []float64
	Properties      map[string]dbus.Variant
}

type mutterMonitor struct {
	Spec       mutterMonitorSpec
	Modes      []mutterMonitorMode
	Properties map[string]dbus.Variant
}

type mutterLogicalMonitor struct {
	X          int32
	Y          int32
	Scale      float64
	Transform  uint32
	Primary    bool
	Monitors   []mutterMonitorSpec
	Properties map[string]dbus.Variant
}

type mutterDisplayEntry struct {
	Info       DisplayInfo
	Connector  string
	PhysWidth  int
	PhysHeight int
}

func parseMutterDisplays(monitors []mutterMonitor, logical []mutterLogicalMonitor) []mutterDisplayEntry {
	return parseMutterDisplaysWithLayout(monitors, logical, mutterLayoutModeLogical)
}

func parseMutterDisplaysWithLayout(monitors []mutterMonitor, logical []mutterLogicalMonitor, layoutMode uint32) []mutterDisplayEntry {
	resByConn := make(map[string][2]int, len(monitors))
	labelByConn := make(map[string]string, len(monitors))
	for _, mon := range monitors {
		conn := strings.TrimSpace(mon.Spec.Connector)
		if conn == "" {
			continue
		}
		var w, h int
		for _, mode := range mon.Modes {
			if cur, ok := mode.Properties["is-current"]; ok {
				if isCur, ok := cur.Value().(bool); ok && isCur {
					w, h = int(mode.Width), int(mode.Height)
					break
				}
			}
		}
		if (w <= 0 || h <= 0) && len(mon.Modes) > 0 {
			w, h = int(mon.Modes[0].Width), int(mon.Modes[0].Height)
		}
		if w > 0 && h > 0 {
			resByConn[conn] = [2]int{w, h}
		}
		name := strings.TrimSpace(strings.TrimSpace(mon.Spec.Vendor) + " " + strings.TrimSpace(mon.Spec.Product))
		if name == "" {
			name = conn
		} else {
			name = fmt.Sprintf("%s (%s)", name, conn)
		}
		labelByConn[conn] = name
	}

	var entries []mutterDisplayEntry
	seen := make(map[string]struct{})
	addConnector := func(conn string, x, y int, scale float64, transform uint32, primary bool) {
		conn = strings.TrimSpace(conn)
		if conn == "" {
			return
		}
		if _, dup := seen[conn]; dup {
			return
		}
		seen[conn] = struct{}{}
		res := resByConn[conn]
		if scale <= 0 {
			scale = 1.0
		}
		w, h, streamW, streamH := mutterMonitorDimensions(res[0], res[1], scale, transform, layoutMode)
		label := labelByConn[conn]
		if label == "" {
			label = conn
		}
		entries = append(entries, mutterDisplayEntry{
			Connector:  conn,
			PhysWidth:  streamW,
			PhysHeight: streamH,
			Info: DisplayInfo{
				Name:    label,
				X:       x,
				Y:       y,
				Width:   w,
				Height:  h,
				Scale:   scale,
				Primary: primary,
			},
		})
	}

	for _, lm := range logical {
		if lm.Primary && len(lm.Monitors) > 0 {
			addConnector(lm.Monitors[0].Connector, int(lm.X), int(lm.Y), lm.Scale, lm.Transform, true)
		}
	}
	for _, lm := range logical {
		for _, spec := range lm.Monitors {
			addConnector(spec.Connector, int(lm.X), int(lm.Y), lm.Scale, lm.Transform, lm.Primary)
		}
	}
	for _, mon := range monitors {
		addConnector(mon.Spec.Connector, 0, 0, 1.0, 0, len(entries) == 0)
	}
	for i := range entries {
		entries[i].Info.ID = fmt.Sprintf("display-%d", i)
		if i == 0 && !entries[i].Info.Primary {
			entries[i].Info.Primary = true
		}
	}
	return entries
}

func queryMutterDisplays(ctx context.Context, conn *dbus.Conn) ([]mutterDisplayEntry, error) {
	qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	var (
		serial   uint32
		monitors []mutterMonitor
		logical  []mutterLogicalMonitor
		props    map[string]dbus.Variant
	)
	obj := conn.Object(mutterDisplayDest, mutterDisplayPath)
	if err := obj.CallWithContext(qCtx, mutterDisplayIface+".GetCurrentState", 0).Store(&serial, &monitors, &logical, &props); err != nil {
		return nil, err
	}
	layoutMode := mutterLayoutModeLogical
	if v, ok := props["layout-mode"]; ok {
		if lm, ok := v.Value().(uint32); ok && (lm == mutterLayoutModeLogical || lm == mutterLayoutModePhysical) {
			layoutMode = lm
		}
	}
	entries := parseMutterDisplaysWithLayout(monitors, logical, layoutMode)
	if len(entries) == 0 {
		return nil, errors.New("Mutter DisplayConfig reported no active monitors")
	}
	return entries, nil
}

func listMutterDisplays(ctx context.Context) ([]DisplayInfo, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	entries, err := queryMutterDisplays(ctx, conn)
	if err != nil {
		return nil, err
	}
	out := make([]DisplayInfo, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Info)
	}
	return out, nil
}

func selectMutterConnector(entries []mutterDisplayEntry, displayID string) string {
	if len(entries) == 0 {
		return ""
	}
	want := strings.TrimSpace(displayID)
	if want == "" || want == "display-0" {
		return entries[0].Connector
	}
	for _, e := range entries {
		if e.Info.ID == want || strings.EqualFold(e.Connector, want) {
			return e.Connector
		}
	}
	if suffix, ok := strings.CutPrefix(want, "display-"); ok {
		if idx, err := strconv.Atoi(suffix); err == nil && idx >= 0 && idx < len(entries) {
			return entries[idx].Connector
		}
	}
	return entries[0].Connector
}

func openMutterScreenCast(ctx context.Context, displayID string, showCursor bool) (*waylandPortalSession, error) {
	mCtx, cancel := context.WithTimeout(ctx, mutterStartTimeout)
	defer cancel()

	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("connect session dbus: %w", err)
	}
	cleanupConn := true
	defer func() {
		if cleanupConn {
			_ = conn.Close()
		}
	}()

	entries, err := queryMutterDisplays(mCtx, conn)
	if err != nil {
		return nil, fmt.Errorf("mutter DisplayConfig: %w", err)
	}
	connector := selectMutterConnector(entries, displayID)
	if connector == "" {
		return nil, errors.New("mutter DisplayConfig returned no connector")
	}
	var monW, monH int
	for _, e := range entries {
		if e.Connector == connector {
			monW, monH = e.PhysWidth, e.PhysHeight
			if monW <= 0 || monH <= 0 {
				monW, monH = e.Info.Width, e.Info.Height
			}
			break
		}
	}

	var sessionPath dbus.ObjectPath
	scObj := conn.Object(mutterScreenDest, mutterScreenPath)
	if err := scObj.CallWithContext(
		mCtx,
		mutterScreenIface+".CreateSession",
		0,
		map[string]dbus.Variant{},
	).Store(&sessionPath); err != nil {
		return nil, fmt.Errorf("mutter CreateSession: %w", err)
	}
	if sessionPath == "" {
		return nil, errors.New("mutter CreateSession returned empty path")
	}

	stopSession := func() {
		_ = conn.Object(mutterScreenDest, sessionPath).Call(mutterSessionIface+".Stop", 0).Err
	}

	cursorMode := mutterCursorHidden
	if showCursor {
		cursorMode = mutterCursorEmbed
	}
	var streamPath dbus.ObjectPath
	sessObj := conn.Object(mutterScreenDest, sessionPath)
	if err := sessObj.CallWithContext(
		mCtx,
		mutterSessionIface+".RecordMonitor",
		0,
		connector,
		map[string]dbus.Variant{
			"cursor-mode": dbus.MakeVariant(cursorMode),
		},
	).Store(&streamPath); err != nil {
		stopSession()
		return nil, fmt.Errorf("mutter RecordMonitor(%s): %w", connector, err)
	}
	if streamPath == "" {
		stopSession()
		return nil, errors.New("mutter RecordMonitor returned empty stream path")
	}

	if err := conn.AddMatchSignal(
		dbus.WithMatchObjectPath(streamPath),
		dbus.WithMatchInterface(mutterStreamIface),
		dbus.WithMatchMember("PipeWireStreamAdded"),
	); err != nil {
		stopSession()
		return nil, fmt.Errorf("mutter AddMatchSignal: %w", err)
	}
	defer func() {
		_ = conn.RemoveMatchSignal(
			dbus.WithMatchObjectPath(streamPath),
			dbus.WithMatchInterface(mutterStreamIface),
			dbus.WithMatchMember("PipeWireStreamAdded"),
		)
	}()

	sigCh := make(chan *dbus.Signal, 4)
	conn.Signal(sigCh)
	defer conn.RemoveSignal(sigCh)

	if err := sessObj.CallWithContext(mCtx, mutterSessionIface+".Start", 0).Err; err != nil {
		stopSession()
		return nil, fmt.Errorf("mutter Session.Start: %w", err)
	}

	for {
		select {
		case <-mCtx.Done():
			stopSession()
			return nil, fmt.Errorf("mutter PipeWireStreamAdded timeout: %w", mCtx.Err())
		case sig, ok := <-sigCh:
			if !ok {
				stopSession()
				return nil, errors.New("dbus signal channel closed waiting for mutter stream")
			}
			if sig.Path != streamPath || sig.Name != mutterStreamIface+".PipeWireStreamAdded" {
				continue
			}
			if len(sig.Body) < 1 {
				continue
			}
			nodeID, ok := sig.Body[0].(uint32)
			if !ok || nodeID == 0 {
				stopSession()
				return nil, fmt.Errorf("mutter returned invalid PipeWire node ID %v", sig.Body[0])
			}
			cleanupConn = false
			return &waylandPortalSession{
				conn:          conn,
				sessionHandle: sessionPath,
				nodeID:        nodeID,
				isMutter:      true,
				width:         monW,
				height:        monH,
			}, nil
		}
	}
}

func openWaylandScreenCastPortal(ctx context.Context, sourceType uint32, restoreToken string, showCursor bool) (*waylandPortalSession, error) {
	pCtx, cancel := context.WithTimeout(ctx, portalStartTimeout)
	defer cancel()

	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("connect session dbus: %w", err)
	}
	cleanupConn := true
	defer func() {
		if cleanupConn {
			_ = conn.Close()
		}
	}()

	names := conn.Names()
	if len(names) == 0 {
		return nil, errors.New("dbus session connection has no unique name")
	}
	sender := names[0]
	portalObj := conn.Object(portalDest, portalObjectPath)
	if sourceType != portalSourceMonitor {
		prop, err := portalObj.GetProperty(portalScreenCastIface + ".AvailableSourceTypes")
		if err != nil {
			return nil, fmt.Errorf("portal AvailableSourceTypes: %w", err)
		}
		available, _ := prop.Value().(uint32)
		if err := requirePortalSourceType(available, sourceType); err != nil {
			return nil, err
		}
	}
	var portalVersion, availableCursorModes uint32
	if prop, pErr := portalObj.GetProperty(portalScreenCastIface + ".version"); pErr == nil {
		portalVersion, _ = prop.Value().(uint32)
	}
	if prop, pErr := portalObj.GetProperty(portalScreenCastIface + ".AvailableCursorModes"); pErr == nil {
		availableCursorModes, _ = prop.Value().(uint32)
	}

	createToken := randomPortalToken("cs")
	sessToken := randomPortalToken("sess")
	createReqPath := portalRequestPath(sender, createToken)
	createResults, err := callPortalStep(pCtx, conn, createReqPath, func() error {
		opts := map[string]dbus.Variant{
			"handle_token":         dbus.MakeVariant(createToken),
			"session_handle_token": dbus.MakeVariant(sessToken),
		}
		return portalObj.CallWithContext(pCtx, portalScreenCastIface+".CreateSession", 0, opts).Err
	})
	if err != nil {
		return nil, fmt.Errorf("portal CreateSession: %w", err)
	}
	sessionHandle, err := extractSessionHandle(createResults)
	if err != nil {
		return nil, err
	}

	selectToken := randomPortalToken("sel")
	selectReqPath := portalRequestPath(sender, selectToken)
	selectOpts := buildPortalSelectSourceOptsWithCaps(selectToken, restoreToken, showCursor, sourceType, portalVersion, availableCursorModes)
	if _, err := callPortalStep(pCtx, conn, selectReqPath, func() error {
		return portalObj.CallWithContext(pCtx, portalScreenCastIface+".SelectSources", 0, sessionHandle, selectOpts).Err
	}); err != nil {
		_ = conn.Object(portalDest, sessionHandle).Call(portalSessionIface+".Close", 0)
		return nil, fmt.Errorf("portal SelectSources: %w", err)
	}

	startToken := randomPortalToken("st")
	startReqPath := portalRequestPath(sender, startToken)
	startResults, err := callPortalStep(pCtx, conn, startReqPath, func() error {
		opts := map[string]dbus.Variant{
			"handle_token": dbus.MakeVariant(startToken),
		}
		return portalObj.CallWithContext(pCtx, portalScreenCastIface+".Start", 0, sessionHandle, "", opts).Err
	})
	if err != nil {
		_ = conn.Object(portalDest, sessionHandle).Call(portalSessionIface+".Close", 0)
		return nil, fmt.Errorf("portal Start: %w", err)
	}

	stream, err := extractPortalStream(startResults)
	if err != nil {
		_ = conn.Object(portalDest, sessionHandle).Call(portalSessionIface+".Close", 0)
		return nil, err
	}

	var unixFD dbus.UnixFD
	if err := portalObj.CallWithContext(
		pCtx,
		portalScreenCastIface+".OpenPipeWireRemote",
		0,
		sessionHandle,
		map[string]dbus.Variant{},
	).Store(&unixFD); err != nil {
		_ = conn.Object(portalDest, sessionHandle).Call(portalSessionIface+".Close", 0)
		return nil, fmt.Errorf("portal OpenPipeWireRemote: %w", err)
	}

	pwFile := os.NewFile(uintptr(unixFD), "tailconnect-pipewire-remote")
	if pwFile == nil {
		_ = conn.Object(portalDest, sessionHandle).Call(portalSessionIface+".Close", 0)
		return nil, errors.New("portal OpenPipeWireRemote returned invalid file descriptor")
	}

	stream.conn = conn
	stream.sessionHandle = sessionHandle
	stream.pwFile = pwFile
	cleanupConn = false
	return stream, nil
}

// A combined RemoteDesktop + ScreenCast portal session shares one consent prompt and supplies the stream node ID required by NotifyPointerMotionAbsolute when /dev/uinput is unavailable.
func openWaylandRemoteDesktopPortal(ctx context.Context, sourceType uint32, restoreToken string, showCursor bool) (*waylandPortalSession, error) {
	pCtx, cancel := context.WithTimeout(ctx, portalStartTimeout)
	defer cancel()

	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("connect session dbus: %w", err)
	}
	cleanupConn := true
	defer func() {
		if cleanupConn {
			_ = conn.Close()
		}
	}()

	names := conn.Names()
	if len(names) == 0 {
		return nil, errors.New("dbus session connection has no unique name")
	}
	sender := names[0]
	portalObj := conn.Object(portalDest, portalObjectPath)

	var rdVersion, scVersion, availableCursorModes uint32
	if prop, pErr := portalObj.GetProperty(portalRemoteDesktopIface + ".version"); pErr == nil {
		rdVersion, _ = prop.Value().(uint32)
	}
	if prop, pErr := portalObj.GetProperty(portalScreenCastIface + ".version"); pErr == nil {
		scVersion, _ = prop.Value().(uint32)
	}
	if prop, pErr := portalObj.GetProperty(portalScreenCastIface + ".AvailableCursorModes"); pErr == nil {
		availableCursorModes, _ = prop.Value().(uint32)
	}

	createToken := randomPortalToken("rdcs")
	sessToken := randomPortalToken("rdsess")
	createReqPath := portalRequestPath(sender, createToken)
	createResults, err := callPortalStep(pCtx, conn, createReqPath, func() error {
		opts := map[string]dbus.Variant{
			"handle_token":         dbus.MakeVariant(createToken),
			"session_handle_token": dbus.MakeVariant(sessToken),
		}
		return portalObj.CallWithContext(pCtx, portalRemoteDesktopIface+".CreateSession", 0, opts).Err
	})
	if err != nil {
		return nil, fmt.Errorf("portal RemoteDesktop.CreateSession: %w", err)
	}
	sessionHandle, err := extractSessionHandle(createResults)
	if err != nil {
		return nil, err
	}
	closeSession := func() {
		_ = conn.Object(portalDest, sessionHandle).Call(portalSessionIface+".Close", 0)
	}

	devToken := randomPortalToken("rddev")
	devReqPath := portalRequestPath(sender, devToken)
	devOpts := map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(devToken),
		"types":        dbus.MakeVariant(portalDeviceKeyboard | portalDevicePointer),
	}
	if rdVersion == 0 || rdVersion >= 2 {
		devOpts["persist_mode"] = dbus.MakeVariant(portalPersistUntilRevoked)
		if tok := strings.TrimSpace(restoreToken); tok != "" {
			devOpts["restore_token"] = dbus.MakeVariant(tok)
		}
	}
	if _, err := callPortalStep(pCtx, conn, devReqPath, func() error {
		return portalObj.CallWithContext(pCtx, portalRemoteDesktopIface+".SelectDevices", 0, sessionHandle, devOpts).Err
	}); err != nil {
		closeSession()
		return nil, fmt.Errorf("portal RemoteDesktop.SelectDevices: %w", err)
	}

	selectToken := randomPortalToken("rdsel")
	selectReqPath := portalRequestPath(sender, selectToken)
	// xdg-desktop-portal requires persist_mode and restore_token on RemoteDesktop.SelectDevices rather than ScreenCast.SelectSources in combined sessions.
	selectOpts := map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(selectToken),
		"types":        dbus.MakeVariant(sourceType),
		"multiple":     dbus.MakeVariant(false),
	}
	if incCursor, cursorMode, _ := filterPortalSelectSourceOptions(scVersion, availableCursorModes, showCursor); incCursor {
		selectOpts["cursor_mode"] = dbus.MakeVariant(cursorMode)
	}
	if _, err := callPortalStep(pCtx, conn, selectReqPath, func() error {
		return portalObj.CallWithContext(pCtx, portalScreenCastIface+".SelectSources", 0, sessionHandle, selectOpts).Err
	}); err != nil {
		closeSession()
		return nil, fmt.Errorf("portal ScreenCast.SelectSources: %w", err)
	}

	startToken := randomPortalToken("rdst")
	startReqPath := portalRequestPath(sender, startToken)
	startResults, err := callPortalStep(pCtx, conn, startReqPath, func() error {
		opts := map[string]dbus.Variant{
			"handle_token": dbus.MakeVariant(startToken),
		}
		return portalObj.CallWithContext(pCtx, portalRemoteDesktopIface+".Start", 0, sessionHandle, "", opts).Err
	})
	if err != nil {
		closeSession()
		return nil, fmt.Errorf("portal RemoteDesktop.Start: %w", err)
	}

	stream, err := extractPortalStream(startResults)
	if err != nil {
		closeSession()
		return nil, err
	}

	var unixFD dbus.UnixFD
	if err := portalObj.CallWithContext(
		pCtx,
		portalScreenCastIface+".OpenPipeWireRemote",
		0,
		sessionHandle,
		map[string]dbus.Variant{},
	).Store(&unixFD); err != nil {
		closeSession()
		return nil, fmt.Errorf("portal OpenPipeWireRemote: %w", err)
	}
	pwFile := os.NewFile(uintptr(unixFD), "tailconnect-pipewire-remote")
	if pwFile == nil {
		closeSession()
		return nil, errors.New("portal OpenPipeWireRemote returned invalid file descriptor")
	}

	var grantedDevices uint32
	if v, ok := startResults["devices"]; ok {
		grantedDevices, _ = v.Value().(uint32)
	}
	stream.conn = conn
	stream.sessionHandle = sessionHandle
	stream.pwFile = pwFile
	stream.remoteDesktop = true
	if grantedDevices != 0 {
		stream.inputTarget = &input.WaylandPortalTarget{
			Conn:          conn,
			SessionHandle: sessionHandle,
			StreamNodeID:  stream.nodeID,
			StreamWidth:   stream.width,
			StreamHeight:  stream.height,
			Devices:       grantedDevices,
		}
	}
	cleanupConn = false
	return stream, nil
}

func callPortalStep(
	ctx context.Context,
	conn *dbus.Conn,
	reqPath dbus.ObjectPath,
	invoke func() error,
) (map[string]dbus.Variant, error) {
	if err := conn.AddMatchSignal(
		dbus.WithMatchObjectPath(reqPath),
		dbus.WithMatchInterface(portalRequestIface),
		dbus.WithMatchMember("Response"),
	); err != nil {
		return nil, fmt.Errorf("add dbus match: %w", err)
	}
	defer func() {
		_ = conn.RemoveMatchSignal(
			dbus.WithMatchObjectPath(reqPath),
			dbus.WithMatchInterface(portalRequestIface),
			dbus.WithMatchMember("Response"),
		)
	}()

	sigCh := make(chan *dbus.Signal, 4)
	conn.Signal(sigCh)
	defer conn.RemoveSignal(sigCh)

	if err := invoke(); err != nil {
		return nil, err
	}

	for {
		select {
		case <-ctx.Done():
			_ = conn.Object(portalDest, reqPath).Call(portalRequestIface+".Close", 0)
			return nil, ctx.Err()
		case sig, ok := <-sigCh:
			if !ok {
				return nil, errors.New("dbus signal channel closed")
			}
			if sig.Path != reqPath || sig.Name != portalRequestIface+".Response" {
				continue
			}
			if len(sig.Body) < 2 {
				return nil, errors.New("malformed portal Response signal")
			}
			code, ok := sig.Body[0].(uint32)
			if !ok {
				return nil, errors.New("unexpected portal response code type")
			}
			if code == 1 {
				return nil, errors.New("screen share cancelled in Wayland portal")
			}
			if code != 0 {
				return nil, fmt.Errorf("Wayland portal request failed (code %d)", code)
			}
			results, ok := sig.Body[1].(map[string]dbus.Variant)
			if !ok {
				return map[string]dbus.Variant{}, nil
			}
			return results, nil
		}
	}
}

func portalRequestPath(sender, token string) dbus.ObjectPath {
	cleanSender := strings.TrimPrefix(strings.TrimSpace(sender), ":")
	cleanSender = strings.ReplaceAll(cleanSender, ".", "_")
	return dbus.ObjectPath(fmt.Sprintf("/org/freedesktop/portal/desktop/request/%s/%s", cleanSender, token))
}

func extractSessionHandle(results map[string]dbus.Variant) (dbus.ObjectPath, error) {
	v, ok := results["session_handle"]
	if !ok {
		return "", errors.New("portal CreateSession response missing session_handle")
	}
	switch s := v.Value().(type) {
	case string:
		if strings.TrimSpace(s) == "" {
			return "", errors.New("empty session_handle in portal CreateSession response")
		}
		return dbus.ObjectPath(s), nil
	case dbus.ObjectPath:
		if s == "" {
			return "", errors.New("empty session_handle in portal CreateSession response")
		}
		return s, nil
	default:
		return "", fmt.Errorf("unexpected session_handle type %T", v.Value())
	}
}

func extractPortalStream(results map[string]dbus.Variant) (*waylandPortalSession, error) {
	streamsVar, ok := results["streams"]
	if !ok {
		return nil, errors.New("portal Start response missing streams")
	}
	// ScreenCast streams have D-Bus signature a(ua{sv}), which godbus decodes as [][]any.
	list, ok := streamsVar.Value().([][]any)
	if !ok {
		return nil, fmt.Errorf("unexpected portal streams value type %T", streamsVar.Value())
	}
	if len(list) == 0 || len(list[0]) == 0 {
		return nil, errors.New("portal Start returned no streams")
	}
	id, ok := list[0][0].(uint32)
	if !ok || id == 0 {
		return nil, fmt.Errorf("invalid PipeWire node ID %v", list[0][0])
	}
	stream := &waylandPortalSession{nodeID: id}
	stream.restoreToken, _ = results["restore_token"].Value().(string)
	if len(list[0]) > 1 {
		props, _ := list[0][1].(map[string]dbus.Variant)
		size, _ := props["size"].Value().([]any)
		if len(size) == 2 {
			w, _ := size[0].(int32)
			h, _ := size[1].(int32)
			if w >= 2 && h >= 2 {
				stream.width, stream.height = int(w), int(h)
			}
		}
	}
	return stream, nil
}

func clampWaylandCaptureSize(srcW, srcH, maxW, maxH int) (int, int) {
	if srcW <= 0 || srcH <= 0 || maxW <= 0 || maxH <= 0 {
		return 0, 0
	}
	if srcW <= maxW && srcH <= maxH {
		return srcW &^ 1, srcH &^ 1
	}
	scaleW := float64(maxW) / float64(srcW)
	scaleH := float64(maxH) / float64(srcH)
	scale := scaleW
	if scaleH < scale {
		scale = scaleH
	}
	outW := int(float64(srcW)*scale+0.5) &^ 1
	outH := int(float64(srcH)*scale+0.5) &^ 1
	if outW < 2 {
		outW = 2
	}
	if outH < 2 {
		outH = 2
	}
	return outW, outH
}

func waylandVideoCaps(format string, gl bool, srcW, srcH, maxW, maxH int) string {
	caps := "video/x-raw"
	if gl {
		caps += "(memory:GLMemory)"
	}
	caps += ",format=" + format
	if w, h := clampWaylandCaptureSize(srcW, srcH, maxW, maxH); w > 0 && h > 0 {
		caps += fmt.Sprintf(",width=%d,height=%d", w, h)
	} else if maxW >= 2 && maxH >= 2 {
		bound := func(n int) string {
			// GStreamer caps integer ranges require two distinct endpoints, so emit a scalar when the even bound is 2.
			if n < 4 {
				return "2"
			}
			return fmt.Sprintf("(int)[2,%d,2]", n&^1)
		}
		caps += ",width=" + bound(maxW) + ",height=" + bound(maxH) + ",pixel-aspect-ratio=1/1"
	}
	return caps
}

func resolveWaylandDims(dims []int) (srcW, srcH, maxW, maxH int) {
	maxW, maxH = defaultMaxCaptureWidth, defaultMaxCaptureHeight
	if len(dims) >= 2 {
		srcW, srcH = dims[0], dims[1]
	}
	if len(dims) >= 4 && dims[2] > 0 && dims[3] > 0 {
		maxW, maxH = dims[2], dims[3]
	}
	return srcW, srcH, maxW, maxH
}

func appendWaylandScaleConvert(args []string, useGL bool, format string, srcW, srcH, maxW, maxH int) []string {
	if useGL && srcW > 0 && srcH > 0 {
		return append(args,
			"glupload",
			"!",
			"glcolorscale",
			"!",
			"glcolorconvert",
			"!",
			waylandVideoCaps(format, true, srcW, srcH, maxW, maxH),
			"!",
			"gldownload",
			"!",
		)
	}
	if w, h := clampWaylandCaptureSize(srcW, srcH, maxW, maxH); w > 0 && h > 0 {
		return append(args,
			"videoscale",
			"method=0",
			"n-threads=6",
			"!",
			fmt.Sprintf("video/x-raw,width=%d,height=%d", w, h),
			"!",
			"videoconvert",
			"n-threads=6",
			"!",
			"video/x-raw,format="+format,
			"!",
		)
	}
	return append(args,
		"videoconvert",
		"n-threads=6",
		"!",
		"video/x-raw,pixel-aspect-ratio=1/1",
		"!",
		"videoscale",
		"method=0",
		"n-threads=6",
		"!",
		waylandVideoCaps(format, false, srcW, srcH, maxW, maxH),
		"!",
	)
}

type waylandPipelineOptions struct {
	useGL, appsink, fresh bool
}

func waylandSourceArgs(nodeID uint32, pipewireFD, fps int, appsink, fresh bool) []string {
	args := []string{"-q", "pipewiresrc", "name=src"}
	if pipewireFD >= 0 {
		args = append(args, fmt.Sprintf("fd=%d", pipewireFD))
		if !appsink {
			// gst-launch cannot call use_clock(None), so mark the portal pipewiresrc non-live to avoid stalling when timestamps jump from 0 to uptime.
			args = append(args, "stream-properties=props,stream.is-live=(boolean)false")
		}
	}
	// Wayland PipeWire compositors stop emitting buffers while idle, so set keepalive-time unless fresh-only frames are requested.
	keepalive := waylandKeepaliveMs(fps)
	if fresh {
		keepalive = 0
	}
	args = append(args, fmt.Sprintf("path=%d", nodeID), "do-timestamp=true",
		fmt.Sprintf("keepalive-time=%d", keepalive),
		"!", "queue", "max-size-buffers=1", "leaky=downstream", "!")
	if !appsink {
		// max-rate alone leaves variable-rate PipeWire streams uncapped; explicit framerate caps with skip-to-first and max-duplication-time bound bursts across timestamp jumps.
		args = append(args, "videorate", "skip-to-first=true", "max-duplication-time=100000000")
		if fresh {
			args = append(args, "drop-only=true")
		}
		args = append(args, "!", fmt.Sprintf("video/x-raw(ANY),framerate=%d/1", fps), "!")
	}
	return args
}

func buildWaylandGstArgs(nodeID uint32, pipewireFD int, fps, bitrateKbps int, dims ...int) []string {
	return buildWaylandGstArgsWithGL(nodeID, pipewireFD, fps, bitrateKbps, waylandPipelineOptions{}, dims...)
}

func buildWaylandGstArgsWithGL(nodeID uint32, pipewireFD int, fps, bitrateKbps int, opts waylandPipelineOptions, dims ...int) []string {
	if fps <= 0 {
		fps = 60
	}
	if fps > 120 {
		fps = 120
	}
	if bitrateKbps <= 0 {
		bitrateKbps = 6000
	}
	srcW, srcH, maxW, maxH := resolveWaylandDims(dims)
	targetBitrate := bitrateKbps * 1000
	keyframeDist := min(max(fps, 30), 120)

	args := waylandSourceArgs(nodeID, pipewireFD, fps, opts.appsink, opts.fresh)
	args = appendWaylandScaleConvert(args, opts.useGL, "I420", srcW, srcH, maxW, maxH)
	args = append(args,
		"vp8enc",
		"name=enc",
		"deadline=1",
		"cpu-used=12",
		"threads=6",
		"lag-in-frames=0",
		"error-resilient=1",
		fmt.Sprintf("target-bitrate=%d", targetBitrate),
		fmt.Sprintf("keyframe-max-dist=%d", keyframeDist),
		"!",
		"avmux_ivf",
		"!",
		"fdsink",
		"name=sink",
		"fd=1",
		"sync=false",
	)
	return args
}

var (
	waylandH264Once  sync.Once
	waylandH264Enc   string
	waylandH264HW    bool
	waylandH264SWEnc string
)

const linuxGstProbeScript = `
import os, sys
import gi
gi.require_version("Gst", "1.0")
from gi.repository import Gst

out_fd = os.dup(1)
os.dup2(2, 1)
sys.stdout = sys.stderr
Gst.init(None)
pipe = Gst.parse_launch(sys.argv[1])
sink = pipe.get_by_name("sink")
bus = pipe.get_bus()
if pipe.set_state(Gst.State.PLAYING) == Gst.StateChangeReturn.FAILURE:
    pipe.set_state(Gst.State.NULL)
    sys.exit(1)
try:
    for _ in range(4):
        sample = sink.emit("try-pull-sample", 500_000_000)
        if sample is None:
            msg = bus.pop_filtered(Gst.MessageType.ERROR | Gst.MessageType.EOS)
            if msg is not None:
                break
            continue
        buf = sample.get_buffer()
        if buf is None:
            continue
        ok, mi = buf.map(Gst.MapFlags.READ)
        if not ok:
            continue
        try:
            if mi.data:
                os.write(out_fd, bytes(mi.data))
        finally:
            buf.unmap(mi)
finally:
    pipe.set_state(Gst.State.NULL)
    os.close(out_fd)
`

func probeWaylandH264GstEncoder(name string) bool {
	if !waylandGstHasPlugin(name) {
		return false
	}
	baseArgs := []string{"-q", "videotestsrc", "num-buffers=2", "!",
		"video/x-raw,format=" + waylandH264Format(name) + ",width=320,height=180,framerate=30/1", "!"}
	fullArgs := appendWaylandH264Encoder(baseArgs, name, 30, 1800)

	var (
		out []byte
		err error
	)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if gst, lookErr := exec.LookPath("gst-launch-1.0"); lookErr == nil {
		out, err = exec.CommandContext(ctx, gst, fullArgs...).Output()
	} else if py, pyOK := waylandPyGstReady(); pyOK {
		desc := buildWaylandAppsinkPipelineString(fullArgs)
		out, err = exec.CommandContext(ctx, py, "-u", "-c", linuxGstProbeScript, desc).Output()
	} else {
		return false
	}
	if err != nil || len(out) == 0 {
		return false
	}
	frame, err := NewH264Reader(bytes.NewReader(out)).NextFrame("probe", time.Second/30)
	return err == nil && frame.KeyFrame
}

func waylandH264GstEncoder() (encoder string, hardware bool) {
	waylandH264Once.Do(func() {
		for _, name := range linuxAllH264GstEncoderPriority() {
			// Installed GStreamer encoder plugins may still fail at runtime on NV12 or constrained-baseline with the host GPU driver, so probe the live options on synthetic video.
			if !probeWaylandH264GstEncoder(name) {
				continue
			}
			isHW := isWaylandHardwareH264GstEncoder(name)
			if waylandH264Enc == "" {
				waylandH264Enc = name
				waylandH264HW = isHW
			}
			if !isHW {
				waylandH264SWEnc = name
				return
			}
		}
	})
	return waylandH264Enc, waylandH264HW
}

func waylandSoftwareH264GstEncoder() string {
	waylandH264GstEncoder()
	return waylandH264SWEnc
}

func waylandH264Format(name string) string {
	switch name {
	case "vaapih264enc", "vah264enc", "nvh264enc":
		return "NV12"
	default:
		return "I420"
	}
}

func buildWaylandH264GstArgs(nodeID uint32, pipewireFD int, fps, bitrateKbps int, encName string, dims ...int) []string {
	return buildWaylandH264GstArgsWithGL(nodeID, pipewireFD, fps, bitrateKbps, encName, waylandPipelineOptions{}, dims...)
}

func buildWaylandH264GstArgsWithGL(nodeID uint32, pipewireFD int, fps, bitrateKbps int, encName string, opts waylandPipelineOptions, dims ...int) []string {
	if fps <= 0 {
		fps = 60
	}
	if fps > 120 {
		fps = 120
	}
	if bitrateKbps <= 0 {
		bitrateKbps = 6000
	}
	srcW, srcH, maxW, maxH := resolveWaylandDims(dims)
	args := waylandSourceArgs(nodeID, pipewireFD, fps, opts.appsink, opts.fresh)
	args = appendWaylandScaleConvert(args, opts.useGL, waylandH264Format(encName), srcW, srcH, maxW, maxH)
	if opts.appsink && encName == "x264enc" {
		bitrateKbps = x264ScaledKbps(bitrateKbps, fps)
	}
	return appendWaylandH264Encoder(args, encName, fps, bitrateKbps)
}

func appendWaylandH264Encoder(args []string, encName string, fps, bitrateKbps int) []string {
	keyInt := min(max(fps, 30), 120)
	switch encName {
	case "vaapih264enc":
		args = append(args, encName, "name=enc", "rate-control=cbr", fmt.Sprintf("bitrate=%d", bitrateKbps), fmt.Sprintf("keyframe-period=%d", keyInt))
	case "vah264enc":
		args = append(args,
			encName,
			"name=enc",
			fmt.Sprintf("bitrate=%d", bitrateKbps),
			fmt.Sprintf("key-int-max=%d", keyInt),
		)
	case "nvh264enc":
		args = append(args,
			"nvh264enc",
			"name=enc",
			"preset=low-latency-hp",
			fmt.Sprintf("bitrate=%d", bitrateKbps),
			fmt.Sprintf("gop-size=%d", keyInt),
		)
	case "openh264enc":
		args = append(args,
			"openh264enc",
			"name=enc",
			"usage-type=screen",
			"rate-control=bitrate",
			"complexity=low",
			fmt.Sprintf("bitrate=%d", openh264BitrateBps(bitrateKbps)),
			fmt.Sprintf("gop-size=%d", keyInt),
		)
	default:
		// In GStreamer x264enc, threads=6 without sliced-threads=true uses frame threading and queues five extra frames even with tune=zerolatency.
		args = append(args,
			"x264enc",
			"name=enc",
			"tune=zerolatency",
			"speed-preset=ultrafast",
			"sliced-threads=true",
			"bframes=0",
			"aud=false",
			"rc-lookahead=0",
			"vbv-buf-capacity=300",
			"qp-min=14",
			"qp-max=28",
			"threads=6",
			fmt.Sprintf("bitrate=%d", bitrateKbps),
			fmt.Sprintf("key-int-max=%d", keyInt),
			"option-string=repeat-headers=1",
		)
	}
	args = append(args,
		"!",
		"video/x-h264,stream-format=byte-stream,alignment=au,profile=constrained-baseline",
		"!",
		"fdsink",
		"name=sink",
		"fd=1",
		"sync=false",
	)
	return args
}

func randomPortalToken(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "ta_" + prefix + "_" + strconv.FormatInt(time.Now().Unix(), 10) + "_" + hex.EncodeToString(b[:])
}
