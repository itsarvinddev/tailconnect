//go:build linux

package overlay

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

// linuxOverlayScript is a lightweight, self-contained GTK3 + Cairo overlay
// helper launched on-demand ONLY when remote control, annotations, or virtual
// remote cursors are active on a Linux desktop session.
//
// Features:
//   - Floating, draggable, hideable "Remote Control Active" HUD pill with Stop button
//   - Click-through transparent fullscreen Cairo overlay for laser pointers,
//     freehand annotations, and named virtual remote cursors
//   - Local pointer movement detector for simultaneous dual-cursor mode
const linuxOverlayScript = `import base64, ctypes, json, math, os, struct, sys, threading, time, zlib
try:
    import gi
    gi.require_version("Gtk", "3.0")
    gi.require_version("Gdk", "3.0")
    from gi.repository import Gtk, Gdk, GLib
except Exception:
    sys.exit(0)
try:
    gi.require_version("Gio", "2.0")
    from gi.repository import Gio
except Exception:
    Gio = None

# Direct ctypes bindings to libcairo/libgdk/libgobject eliminate the optional
# python3-gi-cairo dependency (absent on stock Ubuntu/Debian) while keeping
# native zero-copy hardware-composited ARGB32 vector drawing and click-through.
_libgobj = ctypes.CDLL("libgobject-2.0.so.0")
_libcairo = ctypes.CDLL("libcairo.so.2")
_libgdk = ctypes.CDLL("libgdk-3.so.0")

_py_capsule_ptr = ctypes.pythonapi.PyCapsule_GetPointer
_py_capsule_ptr.restype = ctypes.c_void_p
_py_capsule_ptr.argtypes = [ctypes.py_object, ctypes.c_char_p]

def _gptr(obj):
    return _py_capsule_ptr(obj.__gpointer__, None)

_DRAW_CB_TYPE = ctypes.CFUNCTYPE(ctypes.c_int, ctypes.c_void_p, ctypes.c_void_p, ctypes.c_void_p)
_libgobj.g_signal_connect_data.argtypes = [
    ctypes.c_void_p, ctypes.c_char_p, ctypes.c_void_p, ctypes.c_void_p, ctypes.c_void_p, ctypes.c_int
]
_libgobj.g_signal_connect_data.restype = ctypes.c_ulong

class _CairoTextExtents(ctypes.Structure):
    _fields_ = [
        ("x_bearing", ctypes.c_double),
        ("y_bearing", ctypes.c_double),
        ("width", ctypes.c_double),
        ("height", ctypes.c_double),
        ("x_advance", ctypes.c_double),
        ("y_advance", ctypes.c_double),
    ]

_libcairo.cairo_set_operator.argtypes = [ctypes.c_void_p, ctypes.c_int]
_libcairo.cairo_set_source_rgba.argtypes = [ctypes.c_void_p, ctypes.c_double, ctypes.c_double, ctypes.c_double, ctypes.c_double]
_libcairo.cairo_paint.argtypes = [ctypes.c_void_p]
_libcairo.cairo_set_line_cap.argtypes = [ctypes.c_void_p, ctypes.c_int]
_libcairo.cairo_set_line_join.argtypes = [ctypes.c_void_p, ctypes.c_int]
_libcairo.cairo_set_line_width.argtypes = [ctypes.c_void_p, ctypes.c_double]
_libcairo.cairo_new_path.argtypes = [ctypes.c_void_p]
_libcairo.cairo_new_sub_path.argtypes = [ctypes.c_void_p]
_libcairo.cairo_close_path.argtypes = [ctypes.c_void_p]
_libcairo.cairo_move_to.argtypes = [ctypes.c_void_p, ctypes.c_double, ctypes.c_double]
_libcairo.cairo_line_to.argtypes = [ctypes.c_void_p, ctypes.c_double, ctypes.c_double]
_libcairo.cairo_arc.argtypes = [ctypes.c_void_p, ctypes.c_double, ctypes.c_double, ctypes.c_double, ctypes.c_double, ctypes.c_double]
_libcairo.cairo_stroke.argtypes = [ctypes.c_void_p]
_libcairo.cairo_fill.argtypes = [ctypes.c_void_p]
_libcairo.cairo_fill_preserve.argtypes = [ctypes.c_void_p]
_libcairo.cairo_select_font_face.argtypes = [ctypes.c_void_p, ctypes.c_char_p, ctypes.c_int, ctypes.c_int]
_libcairo.cairo_set_font_size.argtypes = [ctypes.c_void_p, ctypes.c_double]
_libcairo.cairo_text_extents.argtypes = [ctypes.c_void_p, ctypes.c_char_p, ctypes.POINTER(_CairoTextExtents)]
_libcairo.cairo_show_text.argtypes = [ctypes.c_void_p, ctypes.c_char_p]
_libcairo.cairo_region_create.restype = ctypes.c_void_p
_libcairo.cairo_region_destroy.argtypes = [ctypes.c_void_p]
_libgdk.gdk_window_input_shape_combine_region.argtypes = [ctypes.c_void_p, ctypes.c_void_p, ctypes.c_int, ctypes.c_int]

class _XFixesCursorImage(ctypes.Structure):
    _fields_ = [
        ("x", ctypes.c_short), ("y", ctypes.c_short),
        ("width", ctypes.c_ushort), ("height", ctypes.c_ushort),
        ("xhot", ctypes.c_ushort), ("yhot", ctypes.c_ushort),
        ("cursor_serial", ctypes.c_ulong),
        ("pixels", ctypes.POINTER(ctypes.c_ulong)),
        ("atom", ctypes.c_ulong),
        ("name", ctypes.c_char_p),
    ]

_libx11 = None
_libxfixes = None
_x11_dpy = None
try:
    _libx11 = ctypes.CDLL("libX11.so.6")
    _libxfixes = ctypes.CDLL("libXfixes.so.3")
    _libx11.XOpenDisplay.restype = ctypes.c_void_p
    _libx11.XOpenDisplay.argtypes = [ctypes.c_char_p]
    _libx11.XFree.argtypes = [ctypes.c_void_p]
    _libxfixes.XFixesGetCursorImage.restype = ctypes.POINTER(_XFixesCursorImage)
    _libxfixes.XFixesGetCursorImage.argtypes = [ctypes.c_void_p]
    _x11_dpy = _libx11.XOpenDisplay(None)
except Exception:
    _x11_dpy = None

_XCURSOR_TO_CSS = {
    "default": "default", "left_ptr": "default", "arrow": "default", "top_left_arrow": "default",
    "text": "text", "xterm": "text", "ibeam": "text", "vertical-text": "vertical-text",
    "pointer": "pointer", "hand": "pointer", "hand1": "pointer", "hand2": "pointer", "pointing_hand": "pointer",
    "crosshair": "crosshair", "cross": "crosshair", "tcross": "crosshair", "plus": "crosshair",
    "move": "move", "fleur": "move", "all-scroll": "all-scroll", "size_all": "move",
    "grab": "grab", "openhand": "grab", "grabbing": "grabbing", "closedhand": "grabbing", "dnd-move": "grabbing",
    "ew-resize": "ew-resize", "sb_h_double_arrow": "ew-resize", "size_hor": "ew-resize", "h_double_arrow": "ew-resize", "e-resize": "ew-resize", "w-resize": "ew-resize", "left_side": "ew-resize", "right_side": "ew-resize",
    "ns-resize": "ns-resize", "sb_v_double_arrow": "ns-resize", "size_ver": "ns-resize", "v_double_arrow": "ns-resize", "n-resize": "ns-resize", "s-resize": "ns-resize", "top_side": "ns-resize", "bottom_side": "ns-resize",
    "nwse-resize": "nwse-resize", "size_fdiag": "nwse-resize", "bd_double_arrow": "nwse-resize", "top_left_corner": "nwse-resize", "bottom_right_corner": "nwse-resize", "nw-resize": "nwse-resize", "se-resize": "nwse-resize",
    "nesw-resize": "nesw-resize", "size_bdiag": "nesw-resize", "fd_double_arrow": "nesw-resize", "top_right_corner": "nesw-resize", "bottom_left_corner": "nesw-resize", "ne-resize": "nesw-resize", "sw-resize": "nesw-resize",
    "col-resize": "col-resize", "split_h": "col-resize",
    "row-resize": "row-resize", "split_v": "row-resize",
    "wait": "wait", "watch": "wait",
    "progress": "progress", "left_ptr_watch": "progress", "half-busy": "progress",
    "not-allowed": "not-allowed", "crossed_circle": "not-allowed", "forbidden": "not-allowed", "no-drop": "no-drop", "dnd-no-drop": "no-drop",
    "copy": "copy", "dnd-copy": "copy",
    "alias": "alias", "dnd-link": "alias",
    "context-menu": "context-menu",
    "help": "help", "question_arrow": "help", "whats_this": "help",
    "zoom-in": "zoom-in", "zoom-out": "zoom-out", "cell": "cell",
}

def _map_xcursor_css(raw_name):
    if not raw_name:
        return "default"
    key = raw_name.decode("utf-8", "ignore").strip().lower()
    if key in _XCURSOR_TO_CSS:
        return _XCURSOR_TO_CSS[key]
    if "text" in key or "ibeam" in key or "xterm" in key:
        return "text"
    if "hand" in key or "pointer" in key:
        return "pointer"
    if "grabbing" in key or "closed" in key:
        return "grabbing"
    if "grab" in key or "openhand" in key:
        return "grab"
    if "not-allowed" in key or "forbidden" in key or "no-drop" in key:
        return "not-allowed"
    if "watch" in key or "wait" in key:
        return "wait"
    if "cross" in key:
        return "crosshair"
    return "default"

def emit_payload(obj):
    try:
        sys.stdout.write(json.dumps(obj) + "\n")
        sys.stdout.flush()
    except Exception:
        pass

def _png_chunk(tag, data):
    return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", zlib.crc32(tag + data) & 0xFFFFFFFF)

def _encode_rgba_png(rgba_bytes, w, h):
    ihdr = struct.pack(">IIBBBBB", w, h, 8, 6, 0, 0, 0)
    row_len = w * 4
    raw = bytearray()
    for y in range(h):
        raw.append(0)
        off = y * row_len
        raw.extend(rgba_bytes[off:off + row_len])
    idat = zlib.compress(bytes(raw), 6)
    return b"\x89PNG\r\n\x1a\n" + _png_chunk(b"IHDR", ihdr) + _png_chunk(b"IDAT", idat) + _png_chunk(b"IEND", b"")

def _downsample_rgba(rgba_bytes, w, h, hx, hy, max_dim=32):
    if max(w, h) <= max_dim:
        return rgba_bytes, w, h, max(0, min(w - 1, hx)), max(0, min(h - 1, hy))
    scale = max_dim / float(max(w, h))
    ow = max(1, int(round(w * scale)))
    oh = max(1, int(round(h * scale)))
    out = bytearray(ow * oh * 4)
    for dy in range(oh):
        sy = min(h - 1, int(dy / scale))
        srow = sy * w * 4
        drow = dy * ow * 4
        for dx in range(ow):
            sx = min(w - 1, int(dx / scale))
            si = srow + sx * 4
            di = drow + dx * 4
            out[di:di + 4] = rgba_bytes[si:si + 4]
    nhx = max(0, min(ow - 1, int(round(hx * scale))))
    nhy = max(0, min(oh - 1, int(round(hy * scale))))
    return bytes(out), ow, oh, nhx, nhy

class _MutterPipeWireCursorWatcher:
    """Streams real compositor cursor bitmaps (I-beam, pointer hand, resize,
    custom app cursors) across all native GNOME Wayland apps via Mutter
    ScreenCast cursor-mode=2 + PipeWire SPA_META_Cursor."""
    def __init__(self, on_active_cb):
        self._on_active = on_active_cb
        self._lock = threading.Lock()
        self._running = False
        self._thread = None
        self._pw = None
        self._ml = None
        self._last_sig = None
        self._png_cache = {}

    def start(self):
        if not os.environ.get("WAYLAND_DISPLAY") or Gio is None:
            return
        with self._lock:
            if self._running:
                return
            self._running = True
            self._last_sig = None
            t = threading.Thread(target=self._run, daemon=True)
            self._thread = t
            t.start()

    def stop(self):
        with self._lock:
            self._running = False
            pw = self._pw
            ml = self._ml
        if pw and ml:
            try:
                pw.pw_main_loop_quit(ml)
            except Exception:
                pass

    def _is_running(self):
        with self._lock:
            return self._running

    def _run(self):
        bus = None
        sess = None
        sub_id = None
        pw = None
        ml = None
        stream = None
        try:
            pw = ctypes.CDLL("libpipewire-0.3.so.0")
            pw.pw_init.argtypes = [ctypes.c_void_p, ctypes.c_void_p]
            pw.pw_main_loop_new.argtypes = [ctypes.c_void_p]; pw.pw_main_loop_new.restype = ctypes.c_void_p
            pw.pw_main_loop_get_loop.argtypes = [ctypes.c_void_p]; pw.pw_main_loop_get_loop.restype = ctypes.c_void_p
            pw.pw_main_loop_run.argtypes = [ctypes.c_void_p]
            pw.pw_main_loop_quit.argtypes = [ctypes.c_void_p]
            pw.pw_main_loop_destroy.argtypes = [ctypes.c_void_p]
            pw.pw_properties_new.restype = ctypes.c_void_p
            pw.pw_stream_new_simple.argtypes = [ctypes.c_void_p, ctypes.c_char_p, ctypes.c_void_p, ctypes.c_void_p, ctypes.c_void_p]; pw.pw_stream_new_simple.restype = ctypes.c_void_p
            pw.pw_stream_connect.argtypes = [ctypes.c_void_p, ctypes.c_uint32, ctypes.c_uint32, ctypes.c_uint32, ctypes.POINTER(ctypes.c_void_p), ctypes.c_uint32]; pw.pw_stream_connect.restype = ctypes.c_int
            pw.pw_stream_update_params.argtypes = [ctypes.c_void_p, ctypes.POINTER(ctypes.c_void_p), ctypes.c_uint32]; pw.pw_stream_update_params.restype = ctypes.c_int
            pw.pw_stream_dequeue_buffer.argtypes = [ctypes.c_void_p]; pw.pw_stream_dequeue_buffer.restype = ctypes.c_void_p
            pw.pw_stream_queue_buffer.argtypes = [ctypes.c_void_p, ctypes.c_void_p]
            pw.pw_stream_destroy.argtypes = [ctypes.c_void_p]

            bus = Gio.bus_get_sync(Gio.BusType.SESSION, None)
            dc = Gio.DBusProxy.new_sync(bus, 0, None, "org.gnome.Mutter.DisplayConfig", "/org/gnome/Mutter/DisplayConfig", "org.gnome.Mutter.DisplayConfig", None)
            state = dc.call_sync("GetCurrentState", None, 0, 2000, None).unpack()
            connector = ""
            for lm in state[2]:
                if lm[4] and lm[5]:
                    connector = lm[5][0][0]
                    break
            if not connector and state[1]:
                connector = state[1][0][0][0]
            if not connector or not self._is_running():
                return

            sc = Gio.DBusProxy.new_sync(bus, 0, None, "org.gnome.Mutter.ScreenCast", "/org/gnome/Mutter/ScreenCast", "org.gnome.Mutter.ScreenCast", None)
            sess_path = sc.call_sync("CreateSession", GLib.Variant("(a{sv})", ({},)), 0, 2000, None).unpack()[0]
            sess = Gio.DBusProxy.new_sync(bus, 0, None, "org.gnome.Mutter.ScreenCast", sess_path, "org.gnome.Mutter.ScreenCast.Session", None)
            stream_path = sess.call_sync("RecordMonitor", GLib.Variant("(sa{sv})", (connector, {"cursor-mode": GLib.Variant("u", 2)})), 0, 2000, None).unpack()[0]

            node_holder = []
            evt = threading.Event()
            def on_sig(_conn, _sender, _path, _iface, _sig, params):
                try:
                    node_holder.append(params.unpack()[0])
                    evt.set()
                except Exception:
                    pass
            sub_id = bus.signal_subscribe("org.gnome.Mutter.ScreenCast", "org.gnome.Mutter.ScreenCast.Stream", "PipeWireStreamAdded", stream_path, None, 0, on_sig)
            sess.call_sync("Start", None, 0, 2000, None)
            if not evt.wait(2.5) or not node_holder or not self._is_running():
                return
            node_id = int(node_holder[0])

            def pad8(b):
                r = len(b) % 8
                return b if r == 0 else b + b"\x00" * (8 - r)
            def pod_id(v): return struct.pack("<III4x", 4, 3, v)
            def pod_int(v): return struct.pack("<IIi4x", 4, 4, v)
            def pod_choice(ct, vt, vals):
                body = struct.pack("<IIII", ct, 0, 4, vt) + b"".join(struct.pack("<I" if vt == 3 else "<i", x) for x in vals)
                return pad8(struct.pack("<II", len(body), 19) + body)
            def pod_prop(k, p, fl=0): return struct.pack("<II", k, fl) + p
            def pod_obj(ot, oi, props):
                body = struct.pack("<II", ot, oi) + b"".join(props)
                return pad8(struct.pack("<II", len(body), 15) + body)

            fmt_pod = pod_obj(0x40003, 3, [
                pod_prop(1, pod_id(2)),
                pod_prop(2, pod_id(1)),
                pod_prop(0x20001, pod_choice(3, 3, [8, 8, 12, 11, 7])),
            ])
            cursor_meta_pod = pod_obj(0x40005, 6, [
                pod_prop(1, pod_id(5)),
                pod_prop(2, pod_int(589872)),
            ])

            class SpaMeta(ctypes.Structure):
                _fields_ = [("type", ctypes.c_uint32), ("size", ctypes.c_uint32), ("data", ctypes.c_void_p)]
            class SpaBuffer(ctypes.Structure):
                _fields_ = [("n_metas", ctypes.c_uint32), ("n_datas", ctypes.c_uint32), ("metas", ctypes.POINTER(SpaMeta)), ("datas", ctypes.c_void_p)]
            class PwBuffer(ctypes.Structure):
                _fields_ = [("buffer", ctypes.POINTER(SpaBuffer)), ("user_data", ctypes.c_void_p), ("size", ctypes.c_uint64), ("requested", ctypes.c_uint64), ("time", ctypes.c_uint64)]
            class SpaMetaCursor(ctypes.Structure):
                _fields_ = [("id", ctypes.c_uint32), ("flags", ctypes.c_uint32), ("pos_x", ctypes.c_int32), ("pos_y", ctypes.c_int32), ("hs_x", ctypes.c_int32), ("hs_y", ctypes.c_int32), ("bitmap_offset", ctypes.c_uint32)]
            class SpaMetaBitmap(ctypes.Structure):
                _fields_ = [("format", ctypes.c_uint32), ("w", ctypes.c_uint32), ("h", ctypes.c_uint32), ("stride", ctypes.c_int32), ("offset", ctypes.c_uint32)]

            CB_DESTROY = ctypes.CFUNCTYPE(None, ctypes.c_void_p)
            CB_STATE = ctypes.CFUNCTYPE(None, ctypes.c_void_p, ctypes.c_int, ctypes.c_int, ctypes.c_char_p)
            CB_CONTROL = ctypes.CFUNCTYPE(None, ctypes.c_void_p, ctypes.c_uint32, ctypes.c_void_p)
            CB_IO = ctypes.CFUNCTYPE(None, ctypes.c_void_p, ctypes.c_uint32, ctypes.c_void_p, ctypes.c_uint32)
            CB_PARAM = ctypes.CFUNCTYPE(None, ctypes.c_void_p, ctypes.c_uint32, ctypes.c_void_p)
            CB_ADD_BUF = ctypes.CFUNCTYPE(None, ctypes.c_void_p, ctypes.c_void_p)
            CB_REM_BUF = ctypes.CFUNCTYPE(None, ctypes.c_void_p, ctypes.c_void_p)
            CB_PROC = ctypes.CFUNCTYPE(None, ctypes.c_void_p)
            class PwStreamEvents(ctypes.Structure):
                _fields_ = [
                    ("version", ctypes.c_uint32),
                    ("destroy", CB_DESTROY),
                    ("state_changed", CB_STATE),
                    ("control_info", CB_CONTROL),
                    ("io_changed", CB_IO),
                    ("param_changed", CB_PARAM),
                    ("add_buffer", CB_ADD_BUF),
                    ("remove_buffer", CB_REM_BUF),
                    ("process", CB_PROC),
                    ("drained", ctypes.c_void_p),
                    ("command", ctypes.c_void_p),
                    ("trigger_done", ctypes.c_void_p),
                ]

            pw.pw_init(None, None)
            ml = pw.pw_main_loop_new(None)
            with self._lock:
                self._pw = pw
                self._ml = ml
                if not self._running:
                    return
            loop = pw.pw_main_loop_get_loop(ml)
            stream_ref = [None]
            meta_buf = ctypes.create_string_buffer(cursor_meta_pod)

            def on_state(_data, _old, st, _err):
                if st == -1:
                    pw.pw_main_loop_quit(ml)

            def on_param(_data, pid, pod):
                if pid == 4 and pod and stream_ref[0]:
                    arr = (ctypes.c_void_p * 1)(ctypes.addressof(meta_buf))
                    pw.pw_stream_update_params(stream_ref[0], arr, 1)

            def on_process(_data):
                if not stream_ref[0]:
                    return
                b = pw.pw_stream_dequeue_buffer(stream_ref[0])
                if not b:
                    return
                try:
                    pwb = ctypes.cast(b, ctypes.POINTER(PwBuffer)).contents
                    sb = pwb.buffer.contents
                    for i in range(sb.n_metas):
                        m = sb.metas[i]
                        if m.type == 5 and m.data:
                            cur = ctypes.cast(m.data, ctypes.POINTER(SpaMetaCursor)).contents
                            if cur.bitmap_offset:
                                bmp_addr = m.data + cur.bitmap_offset
                                bmp = ctypes.cast(bmp_addr, ctypes.POINTER(SpaMetaBitmap)).contents
                                w, h, stride = int(bmp.w), int(bmp.h), int(bmp.stride)
                                if 1 <= w <= 256 and 1 <= h <= 256 and stride >= w * 4:
                                    pix_addr = bmp_addr + bmp.offset
                                    raw_rows = ctypes.string_at(pix_addr, h * stride)
                                    hx, hy = int(cur.hs_x), int(cur.hs_y)
                                    sig = (w, h, hx, hy, int(bmp.format), zlib.crc32(raw_rows))
                                    if sig != self._last_sig:
                                        self._last_sig = sig
                                        cached = self._png_cache.get(sig)
                                        if cached is None:
                                            rgba = bytearray(w * h * 4)
                                            is_bgra = int(bmp.format) in (8, 12)
                                            for y in range(h):
                                                row = raw_rows[y * stride:y * stride + w * 4]
                                                dst_off = y * w * 4
                                                if is_bgra:
                                                    for x in range(w):
                                                        si = x * 4
                                                        di = dst_off + si
                                                        rgba[di] = row[si + 2]
                                                        rgba[di + 1] = row[si + 1]
                                                        rgba[di + 2] = row[si]
                                                        rgba[di + 3] = row[si + 3]
                                                else:
                                                    rgba[dst_off:dst_off + w * 4] = row
                                            ds, ow, oh, nhx, nhy = _downsample_rgba(bytes(rgba), w, h, hx, hy, 32)
                                            png_b64 = base64.b64encode(_encode_rgba_png(ds, ow, oh)).decode("ascii")
                                            cached = {
                                                "event": "cursor_shape",
                                                "shape": "default",
                                                "image_png": png_b64,
                                                "hotspot_x": nhx,
                                                "hotspot_y": nhy,
                                                "width": ow,
                                                "height": oh,
                                            }
                                            if len(self._png_cache) > 64:
                                                self._png_cache.clear()
                                            self._png_cache[sig] = cached
                                        self._on_active(True)
                                        emit_payload(cached)
                            break
                except Exception:
                    pass
                finally:
                    pw.pw_stream_queue_buffer(stream_ref[0], b)

            ev = PwStreamEvents()
            ev.version = 0
            cb_state = CB_STATE(on_state)
            cb_param = CB_PARAM(on_param)
            cb_proc = CB_PROC(on_process)
            ev.state_changed = cb_state
            ev.param_changed = cb_param
            ev.process = cb_proc

            props = pw.pw_properties_new(b"media.type", b"Video", b"media.category", b"Capture", b"media.role", b"Screen", None)
            stream = pw.pw_stream_new_simple(loop, b"tailassist-cursor-watch", props, ctypes.byref(ev), None)
            stream_ref[0] = stream
            fmt_buf = ctypes.create_string_buffer(fmt_pod)
            fmt_arr = (ctypes.c_void_p * 1)(ctypes.addressof(fmt_buf))
            if pw.pw_stream_connect(stream, 0, node_id, 5, fmt_arr, 1) == 0:
                pw.pw_main_loop_run(ml)
        except Exception:
            pass
        finally:
            self._on_active(False)
            if pw and stream:
                try:
                    pw.pw_stream_destroy(stream)
                except Exception:
                    pass
            if pw and ml:
                try:
                    pw.pw_main_loop_destroy(ml)
                except Exception:
                    pass
            with self._lock:
                self._ml = None
                self._running = False
            if bus and sub_id is not None:
                try:
                    bus.signal_unsubscribe(sub_id)
                except Exception:
                    pass
            if sess:
                try:
                    sess.call_sync("Stop", None, 0, 1000, None)
                except Exception:
                    pass

CAIRO_OPERATOR_SOURCE = 1
CAIRO_OPERATOR_OVER = 2
CAIRO_LINE_CAP_ROUND = 1
CAIRO_LINE_JOIN_ROUND = 1
CAIRO_FONT_SLANT_NORMAL = 0
CAIRO_FONT_WEIGHT_BOLD = 1

class _CairoCtx:
    __slots__ = ("_cr",)
    def __init__(self, cr_ptr):
        self._cr = cr_ptr
    def set_operator(self, op):
        _libcairo.cairo_set_operator(self._cr, op)
    def set_source_rgba(self, r, g, b, a):
        _libcairo.cairo_set_source_rgba(self._cr, float(r), float(g), float(b), float(a))
    def paint(self):
        _libcairo.cairo_paint(self._cr)
    def set_line_cap(self, cap):
        _libcairo.cairo_set_line_cap(self._cr, cap)
    def set_line_join(self, join):
        _libcairo.cairo_set_line_join(self._cr, join)
    def set_line_width(self, w):
        _libcairo.cairo_set_line_width(self._cr, float(w))
    def new_path(self):
        _libcairo.cairo_new_path(self._cr)
    def new_sub_path(self):
        _libcairo.cairo_new_sub_path(self._cr)
    def close_path(self):
        _libcairo.cairo_close_path(self._cr)
    def move_to(self, x, y):
        _libcairo.cairo_move_to(self._cr, float(x), float(y))
    def line_to(self, x, y):
        _libcairo.cairo_line_to(self._cr, float(x), float(y))
    def arc(self, xc, yc, r, a1, a2):
        _libcairo.cairo_arc(self._cr, float(xc), float(yc), float(r), float(a1), float(a2))
    def stroke(self):
        _libcairo.cairo_stroke(self._cr)
    def fill(self):
        _libcairo.cairo_fill(self._cr)
    def fill_preserve(self):
        _libcairo.cairo_fill_preserve(self._cr)
    def select_font_face(self, family, slant, weight):
        _libcairo.cairo_select_font_face(self._cr, family.encode("utf-8"), slant, weight)
    def set_font_size(self, sz):
        _libcairo.cairo_set_font_size(self._cr, float(sz))
    def text_extents(self, text):
        ext = _CairoTextExtents()
        _libcairo.cairo_text_extents(self._cr, text.encode("utf-8"), ctypes.byref(ext))
        return ext
    def show_text(self, text):
        _libcairo.cairo_show_text(self._cr, text.encode("utf-8"))

LASER_TTL = 1.4
CURSOR_TTL = 1.5

def hex_to_rgb(h):
    h = (h or "#38BDF8").lstrip("#")
    if len(h) != 6:
        return (0.22, 0.74, 0.97)
    try:
        return (int(h[0:2], 16) / 255.0, int(h[2:4], 16) / 255.0, int(h[4:6], 16) / 255.0)
    except Exception:
        return (0.22, 0.74, 0.97)

def emit_event(name):
    try:
        sys.stdout.write(json.dumps({"event": name}) + "\n")
        sys.stdout.flush()
    except Exception:
        pass

class TailAssistOverlayApp:
    def __init__(self):
        self.hud_active = False
        self.hud_paused = False
        self.hud_hidden = False
        self.hud_controllers = []
        self.hud_direct = False
        self.hud_started_at = 0.0
        self.drag_active = False
        self.drag_offset = (0, 0)

        self.strokes = []
        self.lasers = {}
        self.cursors = {}
        self.last_remote_px = None
        self.prev_ptr_px = None
        self.last_local_notify = 0.0

        screen = Gdk.Screen.get_default()
        if screen is None:
            sys.exit(0)
        self.screen = screen
        self.display_rect = self._primary_monitor_rect()

        self.canvas_win = self._build_canvas_window()
        self.hud_win = self._build_hud_window()

        self.tick_id = None
        self.hud_passthrough_id = None
        self.last_cursor_serial = None
        self.last_cursor_css = ""
        self.wayland_cursor_active = False
        self.wayland_cursor_watcher = _MutterPipeWireCursorWatcher(self._set_wayland_cursor_active)
        self.hud_timer_id = GLib.timeout_add(1000, self._tick_hud_timer)
        self.poll_id = GLib.timeout_add(60, self._poll_local_pointer)
        self.cursor_poll_id = GLib.timeout_add(80, self._poll_cursor_shape)

    def _set_wayland_cursor_active(self, active):
        self.wayland_cursor_active = bool(active)

    def _primary_monitor_rect(self):
        display = Gdk.Display.get_default()
        if display:
            mon = display.get_primary_monitor() or (display.get_monitor(0) if display.get_n_monitors() > 0 else None)
            if mon:
                g = mon.get_geometry()
                return (g.x, g.y, max(g.width, 1), max(g.height, 1))
        return (0, 0, max(self.screen.get_width(), 1), max(self.screen.get_height(), 1))

    def _build_canvas_window(self):
        win = Gtk.Window(type=Gtk.WindowType.POPUP)
        win.set_decorated(False)
        win.set_app_paintable(True)
        win.set_keep_above(True)
        win.set_skip_taskbar_hint(True)
        win.set_skip_pager_hint(True)
        win.set_accept_focus(False)
        win.set_focus_on_map(False)
        win.stick()
        vis = self.screen.get_rgba_visual()
        if vis:
            win.set_visual(vis)

        area = Gtk.DrawingArea()
        win.add(area)
        self.canvas_area = area
        # Connect GTK draw signal via libgobject so we receive the native cairo_t*
        # directly without needing python3-gi-cairo.
        self._draw_cb = _DRAW_CB_TYPE(self._on_draw_canvas_raw)
        _libgobj.g_signal_connect_data(
            _gptr(area),
            b"draw",
            ctypes.cast(self._draw_cb, ctypes.c_void_p),
            None,
            None,
            0,
        )

        x, y, w, h = self.display_rect
        win.set_default_size(w, h)
        win.move(x, y)
        win.connect("realize", lambda w_: self._make_click_through(w_))
        win.connect("map-event", lambda w_, _e: self._make_click_through(w_) or False)
        return win

    def _make_click_through(self, win):
        gdk_win = win.get_window()
        if gdk_win:
            try:
                gdk_win.set_pass_through(True)
            except Exception:
                pass
            try:
                empty_reg = _libcairo.cairo_region_create()
                if empty_reg:
                    _libgdk.gdk_window_input_shape_combine_region(_gptr(gdk_win), empty_reg, 0, 0)
                    _libcairo.cairo_region_destroy(empty_reg)
            except Exception:
                pass

    def _build_hud_window(self):
        # POPUP (X11 override-redirect via XWayland) stays above all fullscreen apps
        # and never creates a GNOME Dock / taskbar icon.
        win = Gtk.Window(type=Gtk.WindowType.POPUP)
        win.set_title("TailConnect Remote Control")
        win.set_decorated(False)
        win.set_app_paintable(True)
        win.set_keep_above(True)
        win.set_skip_taskbar_hint(True)
        win.set_skip_pager_hint(True)
        win.set_accept_focus(False)
        win.set_focus_on_map(False)
        win.set_resizable(False)
        win.stick()
        vis = self.screen.get_rgba_visual()
        if vis:
            win.set_visual(vis)

        css = Gtk.CssProvider()
        css.load_from_data(b"""
        window { background: transparent; }
        .ta-hud {
            background-color: rgba(15, 18, 26, 0.94);
            border: 1px solid rgba(245, 158, 11, 0.52);
            border-radius: 999px;
            padding: 5px 8px 5px 11px;
            color: #F3F5F9;
            box-shadow: 0 8px 24px rgba(0, 0, 0, 0.45);
        }
        .ta-hud-paused {
            background-color: rgba(15, 22, 36, 0.94);
            border: 1px solid rgba(56, 189, 248, 0.62);
            border-radius: 999px;
            padding: 5px 8px 5px 11px;
            color: #F3F5F9;
        }
        .ta-hud-mini {
            background-color: rgba(15, 18, 26, 0.88);
            border: 1px solid rgba(245, 158, 11, 0.55);
            border-radius: 999px;
            padding: 4px 9px;
            color: #FBBF24;
        }
        .ta-grip { color: rgba(255, 255, 255, 0.34); font-size: 11px; }
        .ta-dot-live { color: #F59E0B; font-size: 10px; }
        .ta-dot-paused { color: #38BDF8; font-size: 10px; }
        .ta-badge {
            background-color: rgba(245, 158, 11, 0.16);
            color: #FCD34D;
            border-radius: 999px;
            padding: 1px 7px;
            font-size: 10px;
            font-weight: 700;
        }
        .ta-badge-paused {
            background-color: rgba(56, 189, 248, 0.18);
            color: #7DD3FC;
            border-radius: 999px;
            padding: 1px 7px;
            font-size: 10px;
            font-weight: 700;
        }
        .ta-label { color: #F8FAFC; font-size: 12px; font-weight: 600; }
        .ta-timer { color: #94A3B8; font-size: 11px; font-family: monospace; }
        .ta-sep { background-color: rgba(255, 255, 255, 0.14); min-width: 1px; margin: 3px 2px; }
        .ta-btn {
            background-color: rgba(255, 255, 255, 0.08);
            color: #E2E8F0;
            border: 1px solid rgba(255, 255, 255, 0.14);
            border-radius: 999px;
            padding: 2px 9px;
            font-size: 11px;
            font-weight: 600;
            min-height: 22px;
        }
        .ta-btn:hover { background-color: rgba(255, 255, 255, 0.18); }
        .ta-btn-resume {
            background-color: rgba(56, 189, 248, 0.22);
            color: #BAE6FD;
            border: 1px solid rgba(56, 189, 248, 0.50);
            border-radius: 999px;
            padding: 2px 9px;
            font-size: 11px;
            font-weight: 600;
            min-height: 22px;
        }
        .ta-stop {
            background-color: #DC2626;
            color: #FFFFFF;
            border: none;
            border-radius: 999px;
            padding: 2px 11px;
            font-size: 11px;
            font-weight: 700;
            min-height: 22px;
        }
        .ta-stop:hover { background-color: #EF4444; }
        """)
        Gtk.StyleContext.add_provider_for_screen(
            self.screen, css, Gtk.STYLE_PROVIDER_PRIORITY_APPLICATION
        )

        self.hud_box = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=7)
        self.hud_box.get_style_context().add_class("ta-hud")

        self.grip_lbl = Gtk.Label(label="⋮⋮")
        self.grip_lbl.get_style_context().add_class("ta-grip")
        self.dot_lbl = Gtk.Label(label="●")
        self.dot_lbl.get_style_context().add_class("ta-dot-live")
        self.badge_lbl = Gtk.Label(label="REMOTE")
        self.badge_lbl.get_style_context().add_class("ta-badge")
        self.hud_lbl = Gtk.Label(label="Remote Control Active")
        self.hud_lbl.get_style_context().add_class("ta-label")
        self.timer_lbl = Gtk.Label(label="00:00")
        self.timer_lbl.get_style_context().add_class("ta-timer")

        self.sep_box = Gtk.Box()
        self.sep_box.get_style_context().add_class("ta-sep")

        self.pause_btn = Gtk.Button(label="Pause")
        self.pause_btn.get_style_context().add_class("ta-btn")
        self.pause_btn.connect("clicked", lambda _: emit_event("pause_control"))

        self.clear_btn = Gtk.Button(label="Clear")
        self.clear_btn.set_tooltip_text("Clear screen drawings & laser")
        self.clear_btn.get_style_context().add_class("ta-btn")
        self.clear_btn.connect("clicked", lambda _: emit_event("clear_annotations"))

        self.hide_btn = Gtk.Button(label="Hide")
        self.hide_btn.get_style_context().add_class("ta-btn")
        self.hide_btn.connect("clicked", lambda _: self._toggle_hud_hidden())

        self.stop_btn = Gtk.Button(label="Stop")
        self.stop_btn.get_style_context().add_class("ta-stop")
        self.stop_btn.connect("clicked", lambda _: emit_event("stop_control"))

        self.hud_box.pack_start(self.grip_lbl, False, False, 0)
        self.hud_box.pack_start(self.dot_lbl, False, False, 0)
        self.hud_box.pack_start(self.badge_lbl, False, False, 0)
        self.hud_box.pack_start(self.hud_lbl, False, False, 0)
        self.hud_box.pack_start(self.timer_lbl, False, False, 0)
        self.hud_box.pack_start(self.sep_box, False, False, 0)
        self.hud_box.pack_start(self.pause_btn, False, False, 0)
        self.hud_box.pack_start(self.clear_btn, False, False, 0)
        self.hud_box.pack_start(self.hide_btn, False, False, 0)
        self.hud_box.pack_start(self.stop_btn, False, False, 0)

        eb = Gtk.EventBox()
        eb.set_visible_window(False)
        eb.add_events(Gdk.EventMask.BUTTON_PRESS_MASK | Gdk.EventMask.BUTTON_RELEASE_MASK | Gdk.EventMask.POINTER_MOTION_MASK)
        eb.add(self.hud_box)
        eb.connect("button-press-event", self._on_hud_press)
        eb.connect("motion-notify-event", self._on_hud_motion)
        eb.connect("button-release-event", self._on_hud_release)
        win.add(eb)
        self._reposition_hud(win)
        return win

    def _on_hud_press(self, widget, event):
        if event.button == 1:
            wx, wy = self.hud_win.get_position()
            self.drag_active = True
            self.drag_offset = (int(event.x_root) - wx, int(event.y_root) - wy)
        return False

    def _on_hud_motion(self, widget, event):
        if self.drag_active:
            nx = int(event.x_root) - self.drag_offset[0]
            ny = int(event.y_root) - self.drag_offset[1]
            self.hud_win.move(nx, ny)
        return False

    def _on_hud_release(self, widget, event):
        self.drag_active = False
        self._emit_hud_bounds()
        return False

    def _emit_hud_bounds(self):
        if not self.hud_active or not getattr(self, "hud_win", None):
            emit_payload({"event": "hud_bounds", "visible": False, "x": 0.0, "y": 0.0, "w": 0.0, "h": 0.0})
            return
        try:
            wx, wy = self.hud_win.get_position()
            ww, wh = self.hud_win.get_size()
            dx, dy, dw, dh = self.display_rect
            if dw > 0 and dh > 0 and ww > 0 and wh > 0:
                emit_payload({
                    "event": "hud_bounds",
                    "visible": True,
                    "x": (wx - dx) / float(dw),
                    "y": (wy - dy) / float(dh),
                    "w": ww / float(dw),
                    "h": wh / float(dh),
                })
        except Exception:
            pass

    def _set_hud_passthrough(self, duration_ms):
        if not self.hud_active or not getattr(self, "hud_win", None):
            return
        gdk_win = self.hud_win.get_window()
        if not gdk_win:
            return
        try:
            empty_reg = _libcairo.cairo_region_create()
            if empty_reg:
                _libgdk.gdk_window_input_shape_combine_region(_gptr(gdk_win), empty_reg, 0, 0)
                _libcairo.cairo_region_destroy(empty_reg)
        except Exception:
            return
        if self.hud_passthrough_id is not None:
            GLib.source_remove(self.hud_passthrough_id)
        self.hud_passthrough_id = GLib.timeout_add(max(80, int(duration_ms or 220)), self._restore_hud_input)

    def _restore_hud_input(self):
        self.hud_passthrough_id = None
        if getattr(self, "hud_win", None):
            gdk_win = self.hud_win.get_window()
            if gdk_win:
                try:
                    _libgdk.gdk_window_input_shape_combine_region(_gptr(gdk_win), None, 0, 0)
                except Exception:
                    pass
        return False

    def _poll_cursor_shape(self):
        if self.wayland_cursor_active or not self.hud_active or self.hud_paused or not _x11_dpy or not _libxfixes:
            return True
        try:
            img = _libxfixes.XFixesGetCursorImage(_x11_dpy)
            if img:
                c = img.contents
                serial = int(c.cursor_serial)
                if serial != self.last_cursor_serial:
                    self.last_cursor_serial = serial
                    css = _map_xcursor_css(c.name)
                    if css != self.last_cursor_css:
                        self.last_cursor_css = css
                        emit_payload({"event": "cursor_shape", "shape": css})
                _libx11.XFree(img)
        except Exception:
            pass
        return True

    def _reposition_hud(self, win=None):
        target = win if win is not None else getattr(self, "hud_win", None)
        if target is None:
            return
        x, y, w, _ = self.display_rect
        target.move(x + max(0, (w - 460) // 2), y + 12)

    def _format_elapsed(self):
        if not self.hud_active or self.hud_started_at <= 0:
            return "00:00"
        secs = max(0, int(time.monotonic() - self.hud_started_at))
        m, s = divmod(secs, 60)
        return f"{m:02d}:{s:02d}"

    def _tick_hud_timer(self):
        if self.hud_active:
            self.timer_lbl.set_text(self._format_elapsed())
        return True

    def _toggle_hud_hidden(self):
        self.hud_hidden = not self.hud_hidden
        self._refresh_hud()

    def _refresh_hud(self):
        if not self.hud_active:
            self.hud_win.hide()
            self._emit_hud_bounds()
            return
        ctx = self.hud_box.get_style_context()
        ctx.remove_class("ta-hud")
        ctx.remove_class("ta-hud-paused")
        ctx.remove_class("ta-hud-mini")

        dot_ctx = self.dot_lbl.get_style_context()
        dot_ctx.remove_class("ta-dot-live")
        dot_ctx.remove_class("ta-dot-paused")
        dot_ctx.add_class("ta-dot-paused" if self.hud_paused else "ta-dot-live")

        badge_ctx = self.badge_lbl.get_style_context()
        badge_ctx.remove_class("ta-badge")
        badge_ctx.remove_class("ta-badge-paused")
        badge_ctx.add_class("ta-badge-paused" if self.hud_paused else "ta-badge")

        pause_ctx = self.pause_btn.get_style_context()
        pause_ctx.remove_class("ta-btn")
        pause_ctx.remove_class("ta-btn-resume")
        pause_ctx.add_class("ta-btn-resume" if self.hud_paused else "ta-btn")

        self.timer_lbl.set_text(self._format_elapsed())

        if self.hud_hidden:
            ctx.add_class("ta-hud-mini")
            self.hide_btn.set_label("Show")
        else:
            ctx.add_class("ta-hud-paused" if self.hud_paused else "ta-hud")
            names = ", ".join(self.hud_controllers[:2])
            if len(self.hud_controllers) > 2:
                names += f" +{len(self.hud_controllers) - 2}"
            if self.hud_paused:
                self.badge_lbl.set_text("PAUSED")
                self.pause_btn.set_label("Resume")
            else:
                self.badge_lbl.set_text("DIRECT" if self.hud_direct else "REMOTE")
                self.pause_btn.set_label("Pause")
            self.hud_lbl.set_text(names if names else "Remote Control")
            self.hide_btn.set_label("Hide")

        self.hud_win.show_all()
        if self.hud_hidden:
            self.badge_lbl.hide()
            self.hud_lbl.hide()
            self.sep_box.hide()
            self.pause_btn.hide()
            self.clear_btn.hide()
            self.stop_btn.hide()
        self.hud_win.resize(1, 1)
        GLib.idle_add(lambda: (self._emit_hud_bounds(), False)[1])

    def _ensure_canvas_visibility(self):
        has_content = bool(self.strokes or self.lasers or self.cursors)
        if has_content:
            if not self.canvas_win.get_visible():
                x, y, w, h = self.display_rect
                self.canvas_win.resize(w, h)
                self.canvas_win.move(x, y)
                self.canvas_win.show_all()
                self._make_click_through(self.canvas_win)
            self.canvas_area.queue_draw()
            if self.tick_id is None:
                self.tick_id = GLib.timeout_add(33, self._on_tick)
        else:
            if self.canvas_win.get_visible():
                self.canvas_win.hide()
            if self.tick_id is not None:
                GLib.source_remove(self.tick_id)
                self.tick_id = None

    def _on_tick(self):
        now = time.monotonic()
        for aid in list(self.lasers.keys()):
            pts = [p for p in self.lasers[aid]["points"] if now - p[2] < LASER_TTL]
            if pts:
                self.lasers[aid]["points"] = pts
            else:
                del self.lasers[aid]
        for aid in list(self.cursors.keys()):
            if now - self.cursors[aid]["at"] > CURSOR_TTL:
                del self.cursors[aid]
        if self.strokes or self.lasers or self.cursors:
            self.canvas_area.queue_draw()
            if not self.lasers and not self.cursors:
                self.tick_id = None
                return False
            return True
        self.canvas_win.hide()
        self.tick_id = None
        return False

    def _poll_local_pointer(self):
        if not self.hud_active:
            self.prev_ptr_px = None
            return True
        if self.last_remote_px is not None:
            try:
                display = Gdk.Display.get_default()
                seat = display.get_default_seat() if display else None
                ptr = seat.get_pointer() if seat else None
                if ptr:
                    _, px, py = ptr.get_position()
                    prev = self.prev_ptr_px
                    self.prev_ptr_px = (px, py)
                    rx, ry = self.last_remote_px
                    if prev is not None and math.hypot(px - prev[0], py - prev[1]) > 10.0 and math.hypot(px - rx, py - ry) > 28.0:
                        now = time.monotonic()
                        if now - self.last_local_notify > 0.25:
                            self.last_local_notify = now
                            emit_event("local_mouse_active")
            except Exception:
                pass
        return True

    def _on_draw_canvas_raw(self, _widget_ptr, cr_ptr, _user_data):
        if not cr_ptr:
            return 0
        try:
            self._on_draw_canvas(self.canvas_area, _CairoCtx(cr_ptr))
        except Exception:
            pass
        return 0

    def _on_draw_canvas(self, widget, cr):
        cr.set_operator(CAIRO_OPERATOR_SOURCE)
        cr.set_source_rgba(0, 0, 0, 0)
        cr.paint()
        cr.set_operator(CAIRO_OPERATOR_OVER)

        w = widget.get_allocated_width()
        h = widget.get_allocated_height()
        if w <= 0 or h <= 0:
            return False

        now = time.monotonic()
        cr.set_line_cap(CAIRO_LINE_CAP_ROUND)
        cr.set_line_join(CAIRO_LINE_JOIN_ROUND)

        # 1. Freehand strokes
        for st in self.strokes:
            pts = st["points"]
            if not pts:
                continue
            r, g, b = hex_to_rgb(st["color"])
            def trace():
                cr.new_path()
                cr.move_to(pts[0][0] * w, pts[0][1] * h)
                if len(pts) == 1:
                    cr.line_to(pts[0][0] * w + 0.2, pts[0][1] * h + 0.2)
                else:
                    for px, py in pts[1:]:
                        cr.line_to(px * w, py * h)
            trace()
            cr.set_source_rgba(0, 0, 0, 0.5)
            cr.set_line_width(6.5)
            cr.stroke()
            trace()
            cr.set_source_rgba(r, g, b, 0.96)
            cr.set_line_width(3.4)
            cr.stroke()

        # 2. Laser pointers
        for laser in self.lasers.values():
            pts = laser["points"]
            if not pts:
                continue
            r, g, b = hex_to_rgb(laser["color"])
            for i in range(1, len(pts)):
                age = max(0.0, now - pts[i][2])
                alpha = max(0.0, 1.0 - age / LASER_TTL)
                if alpha <= 0.02:
                    continue
                cr.new_path()
                cr.move_to(pts[i - 1][0] * w, pts[i - 1][1] * h)
                cr.line_to(pts[i][0] * w, pts[i][1] * h)
                cr.set_source_rgba(r, g, b, alpha * 0.72)
                cr.set_line_width(2.0 + alpha * 4.5)
                cr.stroke()
            hx, hy, hat = pts[-1]
            ha = max(0.0, 1.0 - (now - hat) / LASER_TTL)
            if ha > 0.02:
                px, py = hx * w, hy * h
                cr.arc(px, py, 14, 0, math.tau)
                cr.set_source_rgba(r, g, b, ha * 0.30)
                cr.fill()
                cr.arc(px, py, 5.5, 0, math.tau)
                cr.set_source_rgba(r, g, b, ha)
                cr.fill()
                cr.arc(px, py, 2.2, 0, math.tau)
                cr.set_source_rgba(1, 1, 1, ha)
                cr.fill()
                self._draw_badge(cr, px + 13, py - 10, laser["name"], (r, g, b), ha)

        # 3. Named virtual remote cursors
        for cur in self.cursors.values():
            px = cur["x"] * w
            py = cur["y"] * h
            r, g, b = hex_to_rgb(cur["color"])
            if cur.get("clicking"):
                cr.arc(px, py, 16, 0, math.tau)
                cr.set_source_rgba(r, g, b, 0.35)
                cr.fill()
                cr.arc(px, py, 16, 0, math.tau)
                cr.set_source_rgba(r, g, b, 0.85)
                cr.set_line_width(1.8)
                cr.stroke()

            # Pointer arrow silhouette
            cr.new_path()
            cr.move_to(px, py)
            cr.line_to(px, py + 18)
            cr.line_to(px + 4.8, py + 13.8)
            cr.line_to(px + 8.5, py + 20.5)
            cr.line_to(px + 11.2, py + 19.0)
            cr.line_to(px + 7.5, py + 12.6)
            cr.line_to(px + 13.2, py + 12.2)
            cr.close_path()
            cr.set_source_rgba(r, g, b, 0.98)
            cr.fill_preserve()
            cr.set_source_rgba(1, 1, 1, 0.95)
            cr.set_line_width(1.6)
            cr.stroke()

            label = cur["name"]
            if cur.get("dual_mode"):
                label = f"{label}"
            self._draw_badge(cr, px + 14, py + 14, label, (r, g, b), 0.96)
        return False

    def _draw_badge(self, cr, x, y, text, rgb, alpha):
        label = (text or "Remote")[:22]
        cr.select_font_face("Sans", CAIRO_FONT_SLANT_NORMAL, CAIRO_FONT_WEIGHT_BOLD)
        cr.set_font_size(11.5)
        ext = cr.text_extents(label)
        pad_x, pad_y = 7, 4
        bw = ext.width + pad_x * 2
        bh = ext.height + pad_y * 2 + 2
        bx = min(max(4, x), max(4, self.display_rect[2] - bw - 6))
        by = min(max(4, y), max(4, self.display_rect[3] - bh - 6))
        rad = 6
        cr.new_sub_path()
        cr.arc(bx + bw - rad, by + rad, rad, -math.pi / 2, 0)
        cr.arc(bx + bw - rad, by + bh - rad, rad, 0, math.pi / 2)
        cr.arc(bx + rad, by + bh - rad, rad, math.pi / 2, math.pi)
        cr.arc(bx + rad, by + rad, rad, math.pi, 3 * math.pi / 2)
        cr.close_path()
        cr.set_source_rgba(0.06, 0.07, 0.10, 0.88 * alpha)
        cr.fill_preserve()
        cr.set_source_rgba(rgb[0], rgb[1], rgb[2], 0.9 * alpha)
        cr.set_line_width(1.2)
        cr.stroke()
        cr.set_source_rgba(0.96, 0.97, 0.99, alpha)
        cr.move_to(bx + pad_x, by + pad_y + ext.height)
        cr.show_text(label)

    def handle_command(self, cmd):
        kind = cmd.get("kind")
        if kind == "hud":
            was_active = self.hud_active
            self.hud_active = bool(cmd.get("active"))
            self.hud_paused = bool(cmd.get("paused"))
            self.hud_controllers = list(cmd.get("controllers") or [])
            self.hud_direct = bool(cmd.get("direct_remote"))
            if self.hud_active and not was_active:
                self.hud_started_at = time.monotonic()
                self.wayland_cursor_watcher.start()
            if not self.hud_active:
                self.hud_hidden = False
                self.hud_paused = False
                self.hud_started_at = 0.0
                self.last_remote_px = None
                self.wayland_cursor_watcher.stop()
            self._refresh_hud()
        elif kind == "display":
            d = cmd.get("display") or {}
            w = int(d.get("width", 0))
            h = int(d.get("height", 0))
            if w > 0 and h > 0:
                self.display_rect = (int(d.get("x", 0)), int(d.get("y", 0)), w, h)
                self._reposition_hud()
                if self.canvas_win.get_visible():
                    self.canvas_win.resize(w, h)
                    self.canvas_win.move(self.display_rect[0], self.display_rect[1])
        elif kind == "annotation":
            ev = cmd.get("annotation") or {}
            self._apply_annotation(ev)
            self._ensure_canvas_visibility()
        elif kind == "cursor":
            c = cmd.get("cursor") or {}
            aid = c.get("actor_id") or "remote"
            if not c.get("visible", True) or not c.get("dual_mode", False):
                self.cursors.pop(aid, None)
            else:
                nx = min(max(float(c.get("x", 0.0)), 0.0), 1.0)
                ny = min(max(float(c.get("y", 0.0)), 0.0), 1.0)
                self.cursors[aid] = {
                    "x": nx,
                    "y": ny,
                    "name": c.get("actor_name") or aid,
                    "color": c.get("color") or "#38BDF8",
                    "clicking": bool(c.get("clicking")),
                    "dual_mode": True,
                    "at": time.monotonic(),
                }
            self._ensure_canvas_visibility()
        elif kind == "hud_passthrough":
            self._set_hud_passthrough(cmd.get("duration_ms", 240))
        elif kind == "remote_pointer":
            rx = float(cmd.get("remote_x", 0.0))
            ry = float(cmd.get("remote_y", 0.0))
            dx, dy, dw, dh = self.display_rect
            self.last_remote_px = (dx + rx * dw, dy + ry * dh)
        elif kind == "clear_cursors":
            self.cursors.clear()
            self.last_remote_px = None
            self._ensure_canvas_visibility()
        elif kind == "clear_all":
            self.hud_active = False
            self.hud_hidden = False
            self.strokes.clear()
            self.lasers.clear()
            self.cursors.clear()
            self.last_remote_px = None
            self.wayland_cursor_watcher.stop()
            self._refresh_hud()
            self._ensure_canvas_visibility()
        return False

    def _apply_annotation(self, ev):
        k = ev.get("kind")
        aid = ev.get("actor_id") or "peer"
        aname = ev.get("actor_name") or aid
        color = ev.get("color") or "#F43F5E"
        now = time.monotonic()
        if k == "laser":
            pt = (min(max(float(ev.get("x", 0)), 0.0), 1.0), min(max(float(ev.get("y", 0)), 0.0), 1.0), now)
            entry = self.lasers.get(aid)
            if entry:
                entry["name"] = aname
                entry["color"] = color
                entry["points"].append(pt)
                if len(entry["points"]) > 28:
                    entry["points"] = entry["points"][-28:]
            else:
                self.lasers[aid] = {"name": aname, "color": color, "points": [pt]}
        elif k == "stroke_start":
            sid = ev.get("stroke_id") or ""
            if sid:
                pt = (min(max(float(ev.get("x", 0)), 0.0), 1.0), min(max(float(ev.get("y", 0)), 0.0), 1.0))
                self.strokes.append({"id": sid, "actor_id": aid, "color": color, "points": [pt]})
                if len(self.strokes) > 80:
                    self.strokes = self.strokes[-80:]
        elif k == "stroke_point":
            sid = ev.get("stroke_id") or ""
            pt = (min(max(float(ev.get("x", 0)), 0.0), 1.0), min(max(float(ev.get("y", 0)), 0.0), 1.0))
            for st in reversed(self.strokes):
                if st["id"] == sid and st["actor_id"] == aid:
                    if len(st["points"]) < 600:
                        st["points"].append(pt)
                    break
        elif k == "undo":
            for i in range(len(self.strokes) - 1, -1, -1):
                if self.strokes[i]["actor_id"] == aid:
                    self.strokes.pop(i)
                    break
        elif k == "clear":
            self.strokes.clear()
            self.lasers.clear()

app = TailAssistOverlayApp()

def stdin_reader():
    for raw in sys.stdin:
        raw = raw.strip()
        if not raw:
            continue
        try:
            cmd = json.loads(raw)
        except Exception:
            continue
        GLib.idle_add(app.handle_command, cmd)
    GLib.idle_add(lambda: (app.wayland_cursor_watcher.stop(), Gtk.main_quit(), False)[2])

t = threading.Thread(target=stdin_reader, daemon=True)
t.start()
Gtk.main()
`

type linuxOverlayEvent struct {
	Event    string  `json:"event"`
	Shape    string  `json:"shape,omitempty"`
	ImagePNG string  `json:"image_png,omitempty"`
	HotspotX int     `json:"hotspot_x,omitempty"`
	HotspotY int     `json:"hotspot_y,omitempty"`
	Width    int     `json:"width,omitempty"`
	Height   int     `json:"height,omitempty"`
	Visible  bool    `json:"visible,omitempty"`
	X        float64 `json:"x,omitempty"`
	Y        float64 `json:"y,omitempty"`
	W        float64 `json:"w,omitempty"`
	H        float64 `json:"h,omitempty"`
}

type linuxDriver struct {
	mu                 sync.Mutex
	cmd                *exec.Cmd
	stdin              io.WriteCloser
	closed             bool
	active             bool
	mouseWatchStop     chan struct{}
	onStopControl      func()
	onLocalMouseActive func()
	onAction           func(action string)
	onCursorShape      func(protocol.CursorShapeEvent)
	onHUDBounds        func(HUDRect)
}

// NewPlatformDriver returns the Linux GTK3+Cairo on-demand native overlay driver.
func NewPlatformDriver() Driver {
	return &linuxDriver{}
}

func (d *linuxDriver) SetCallbacks(onStopControl func(), onLocalMouseActive func()) {
	d.mu.Lock()
	d.onStopControl = onStopControl
	d.onLocalMouseActive = onLocalMouseActive
	d.mu.Unlock()
}

func (d *linuxDriver) SetActionCallback(onAction func(action string)) {
	d.mu.Lock()
	d.onAction = onAction
	d.mu.Unlock()
}

func (d *linuxDriver) SetCursorShapeCallback(onShape func(protocol.CursorShapeEvent)) {
	d.mu.Lock()
	d.onCursorShape = onShape
	d.mu.Unlock()
}

func (d *linuxDriver) SetHUDBoundsCallback(onBounds func(HUDRect)) {
	d.mu.Lock()
	d.onHUDBounds = onBounds
	d.mu.Unlock()
}

func hasLinuxDisplay() bool {
	return strings.TrimSpace(os.Getenv("DISPLAY")) != "" ||
		strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != ""
}

func (d *linuxDriver) ensureStartedLocked() error {
	if d.closed {
		return io.ErrClosedPipe
	}
	if d.cmd != nil && d.stdin != nil {
		return nil
	}
	if !hasLinuxDisplay() {
		return os.ErrNotExist
	}
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		return err
	}
	cmd := exec.Command(pyBin, "-u", "-c", linuxOverlayScript)
	// Force GDK_BACKEND=x11 whenever X11 / XWayland DISPLAY is present: on GNOME
	// Wayland, GTK3's native Wayland backend cannot map parentless POPUP windows
	// or position floating HUDs, whereas XWayland maps click-through transparent
	// override-redirect overlays cleanly above all windows with zero Dock icons.
	if strings.TrimSpace(os.Getenv("DISPLAY")) != "" {
		cmd.Env = append(os.Environ(), "GDK_BACKEND=x11")
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return err
	}
	d.cmd = cmd
	d.stdin = stdin
	go func() {
		sc := bufio.NewScanner(stderr)
		logged := 0
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line != "" && logged < 20 {
				logged++
				slog.Warn("linux overlay helper", "stderr", line)
			}
		}
	}()
	go d.readEvents(cmd, stdout)
	return nil
}

func (d *linuxDriver) readEvents(cmd *exec.Cmd, stdout io.ReadCloser) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 256*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev linuxOverlayEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		d.mu.Lock()
		stopCb := d.onStopControl
		mouseCb := d.onLocalMouseActive
		actionCb := d.onAction
		shapeCb := d.onCursorShape
		boundsCb := d.onHUDBounds
		d.mu.Unlock()
		switch ev.Event {
		case "stop_control":
			if stopCb != nil {
				stopCb()
			}
		case "local_mouse_active":
			if mouseCb != nil {
				mouseCb()
			}
		case "pause_control", "clear_annotations", "focus_app":
			if actionCb != nil {
				actionCb(ev.Event)
			}
		case "cursor_shape":
			if shapeCb != nil && (ev.Shape != "" || ev.ImagePNG != "") {
				shape := ev.Shape
				if shape == "" {
					shape = "default"
				}
				shapeCb(protocol.CursorShapeEvent{
					Shape:    shape,
					ImagePNG: ev.ImagePNG,
					HotspotX: ev.HotspotX,
					HotspotY: ev.HotspotY,
					Width:    ev.Width,
					Height:   ev.Height,
				})
			}
		case "hud_bounds":
			if boundsCb != nil {
				boundsCb(HUDRect{
					X:       ev.X,
					Y:       ev.Y,
					Width:   ev.W,
					Height:  ev.H,
					Visible: ev.Visible,
				})
			}
		}
	}
	_ = cmd.Wait()
	d.mu.Lock()
	if d.cmd == cmd {
		d.cmd = nil
		d.stdin = nil
	}
	d.mu.Unlock()
}

func (d *linuxDriver) startPhysicalMouseWatcherLocked() {
	if d.mouseWatchStop != nil {
		return
	}
	stopCh := make(chan struct{})
	d.mouseWatchStop = stopCh
	go d.watchPhysicalLinuxMice(stopCh)
}

func (d *linuxDriver) stopPhysicalMouseWatcherLocked() {
	if d.mouseWatchStop != nil {
		close(d.mouseWatchStop)
		d.mouseWatchStop = nil
	}
}

// watchPhysicalLinuxMice passively observes physical (non-TailConnect) pointer
// evdev nodes when readable by the user's `input` group, enabling instant
// conflict-free dual-cursor detection on both Wayland (GNOME/KDE) and X11.
func (d *linuxDriver) watchPhysicalLinuxMice(stopCh <-chan struct{}) {
	matches, err := filepath.Glob("/sys/class/input/event*")
	if err != nil || len(matches) == 0 {
		return
	}
	var opened []*os.File
	for _, sysPath := range matches {
		nameBytes, err := os.ReadFile(filepath.Join(sysPath, "device", "name"))
		if err != nil {
			continue
		}
		name := strings.TrimSpace(string(nameBytes))
		low := strings.ToLower(name)
		if strings.Contains(low, "tailassist") || strings.Contains(low, "xwaykeyz") || strings.Contains(low, "virtual") {
			continue
		}
		relCaps, _ := os.ReadFile(filepath.Join(sysPath, "device", "capabilities", "rel"))
		relStr := strings.TrimSpace(string(relCaps))
		isMouse := relStr != "" && relStr != "0"
		if !isMouse {
			// Check touchpads via device name heuristics if REL isn't advertised.
			if !strings.Contains(low, "touchpad") && !strings.Contains(low, "trackpad") && !strings.Contains(low, "mouse") {
				continue
			}
		}
		devPath := filepath.Join("/dev/input", filepath.Base(sysPath))
		f, err := os.Open(devPath)
		if err != nil {
			continue
		}
		opened = append(opened, f)
	}
	if len(opened) == 0 {
		return
	}
	go func() {
		<-stopCh
		for _, f := range opened {
			_ = f.Close()
		}
	}()

	var wg sync.WaitGroup
	for _, f := range opened {
		wg.Add(1)
		go func(file *os.File) {
			defer wg.Done()
			const evSize = 24 // 64-bit Linux struct input_event
			buf := make([]byte, evSize*8)
			var lastNotify time.Time
			for {
				n, rErr := file.Read(buf)
				if rErr != nil || n == 0 {
					return
				}
				moved := false
				for off := 0; off+evSize <= n; off += evSize {
					evType := binary.LittleEndian.Uint16(buf[off+16 : off+18])
					evCode := binary.LittleEndian.Uint16(buf[off+18 : off+20])
					evVal := int32(binary.LittleEndian.Uint32(buf[off+20 : off+24]))
					// EV_REL (2) REL_X (0) / REL_Y (1) or EV_ABS (3) ABS_X (0) / ABS_Y (1)
					if (evType == 2 && (evCode == 0 || evCode == 1) && evVal != 0) ||
						(evType == 3 && (evCode == 0 || evCode == 1)) {
						moved = true
						break
					}
				}
				if !moved || time.Since(lastNotify) < 120*time.Millisecond {
					continue
				}
				lastNotify = time.Now()
				d.mu.Lock()
				cb := d.onLocalMouseActive
				d.mu.Unlock()
				if cb != nil {
					cb()
				}
			}
		}(f)
	}
	wg.Wait()
}

func (d *linuxDriver) Send(cmd Command) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}

	if cmd.Kind == "hud" {
		d.active = cmd.Active
		if cmd.Active {
			d.startPhysicalMouseWatcherLocked()
		} else {
			d.stopPhysicalMouseWatcherLocked()
		}
	}

	// Do not spawn the GTK helper process just to deliver a clear/inactive command when idle.
	if d.cmd == nil {
		if cmd.Kind == "clear_all" || cmd.Kind == "clear_cursors" || (cmd.Kind == "hud" && !cmd.Active) || cmd.Kind == "display" {
			return
		}
		if err := d.ensureStartedLocked(); err != nil {
			return
		}
	}

	raw, err := json.Marshal(cmd)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	if _, err := d.stdin.Write(raw); err != nil {
		d.stopProcessLocked()
	}

	if cmd.Kind == "clear_all" {
		d.active = false
		d.stopPhysicalMouseWatcherLocked()
	}
}

func (d *linuxDriver) stopProcessLocked() {
	if d.stdin != nil {
		_ = d.stdin.Close()
		d.stdin = nil
	}
	if d.cmd != nil {
		cmd := d.cmd
		d.cmd = nil
		go func() { _ = cmd.Wait() }()
	}
}

func (d *linuxDriver) Close() error {
	d.mu.Lock()
	d.closed = true
	d.active = false
	d.stopPhysicalMouseWatcherLocked()
	d.stopProcessLocked()
	d.mu.Unlock()
	return nil
}
