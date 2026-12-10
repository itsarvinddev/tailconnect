//go:build linux

package capture

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func TestWaylandPortalPathAndVariantParsers(t *testing.T) {
	gotPath := portalRequestPath(":1.245", "ta_cs_1")
	wantPath := dbus.ObjectPath("/org/freedesktop/portal/desktop/request/1_245/ta_cs_1")
	if gotPath != wantPath {
		t.Fatalf("portalRequestPath = %q, want %q", gotPath, wantPath)
	}

	h, err := extractSessionHandle(map[string]dbus.Variant{
		"session_handle": dbus.MakeVariant("/org/freedesktop/portal/desktop/session/1_245/ta_sess"),
	})
	if err != nil || h != "/org/freedesktop/portal/desktop/session/1_245/ta_sess" {
		t.Fatalf("extractSessionHandle(string) = (%q, %v)", h, err)
	}

	if _, err := extractSessionHandle(map[string]dbus.Variant{}); err == nil {
		t.Fatal("expected error for missing session_handle")
	}

	nodeID, restoreTok, err := extractPortalStream(map[string]dbus.Variant{
		"restore_token": dbus.MakeVariant("tok-persist-123"),
		"streams": dbus.MakeVariant([][]any{
			{uint32(77), map[string]dbus.Variant{"source_type": dbus.MakeVariant(uint32(1))}},
		}),
	})
	if err != nil || nodeID != 77 || restoreTok != "tok-persist-123" {
		t.Fatalf("extractPortalStream = (%d, %q, %v), want (77, tok-persist-123, nil)", nodeID, restoreTok, err)
	}

	if _, _, err := extractPortalStream(map[string]dbus.Variant{}); err == nil {
		t.Fatal("expected error for missing streams")
	}

	// Verify full-screen Monitor-only default, hidden vs embedded cursor mode, and persisted restore token.
	hiddenOpts := buildPortalSelectSourceOpts("sel_1", "tok_saved", false)
	if got := hiddenOpts["types"].Value().(uint32); got != portalSourceMonitor {
		t.Fatalf("expected Monitor-only types=%d, got %d", portalSourceMonitor, got)
	}
	if got := hiddenOpts["cursor_mode"].Value().(uint32); got != portalCursorHidden {
		t.Fatalf("expected portalCursorHidden=%d when showCursor=false, got %d", portalCursorHidden, got)
	}
	if got := hiddenOpts["persist_mode"].Value().(uint32); got != portalPersistUntilExit {
		t.Fatalf("expected persist_mode=%d, got %d", portalPersistUntilExit, got)
	}
	if got := hiddenOpts["restore_token"].Value().(string); got != "tok_saved" {
		t.Fatalf("expected restore_token='tok_saved', got %q", got)
	}
	shownOpts := buildPortalSelectSourceOpts("sel_2", "", true)
	if got := shownOpts["cursor_mode"].Value().(uint32); got != portalCursorEmbedded {
		t.Fatalf("expected portalCursorEmbedded=%d when showCursor=true, got %d", portalCursorEmbedded, got)
	}
	if _, exists := shownOpts["restore_token"]; exists {
		t.Fatal("did not expect restore_token when empty")
	}

	tokPath := filepath.Join(t.TempDir(), "wayland_screencast_token")
	t.Setenv("TAILASSIST_WAYLAND_TOKEN_PATH", tokPath)
	if got := loadWaylandRestoreToken(); got != "" {
		t.Fatalf("expected empty initial token, got %q", got)
	}
	saveWaylandRestoreToken("persist-token-xyz")
	if got := loadWaylandRestoreToken(); got != "persist-token-xyz" {
		t.Fatalf("expected persisted token 'persist-token-xyz', got %q", got)
	}
	saveWaylandRestoreToken("")
	if got := loadWaylandRestoreToken(); got != "" {
		t.Fatalf("expected cleared token, got %q", got)
	}
}

func TestBuildWaylandGstArgsAndIVFPipelineSmoke(t *testing.T) {
	args := buildWaylandGstArgs(88, 3, 240, 3200)
	if !slices.Contains(args, "fd=3") || !slices.Contains(args, "path=88") {
		t.Fatalf("expected fd=3 and path=88 in gst args: %v", args)
	}
	if !slices.Contains(args, "max-rate=120") || !slices.Contains(args, "video/x-raw,format=I420") {
		t.Fatalf("expected fps clamped to 120 on videorate and unlocked capsfilter in gst args: %v", args)
	}
	if w, h := clampWaylandCaptureSize(3440, 1440, 1920, 1080); w != 1920 || h != 804 {
		t.Fatalf("clampWaylandCaptureSize(3440,1440) = (%d,%d), want (1920,804)", w, h)
	}
	if w, h := clampWaylandCaptureSize(1920, 1080, 1920, 1080); w != 1920 || h != 1080 {
		t.Fatalf("clampWaylandCaptureSize(1920,1080) = (%d,%d), want (1920,1080)", w, h)
	}
	if !slices.Contains(args, "target-bitrate=3200000") || !slices.Contains(args, "avmux_ivf") {
		t.Fatalf("expected 3200000 bps and avmux_ivf in gst args: %v", args)
	}

	// Direct Mutter PipeWire sessions omit fd= and connect straight to path=<nodeID>.
	mutterArgs := buildWaylandGstArgs(92, -1, 30, 2500)
	for _, a := range mutterArgs {
		if strings.HasPrefix(a, "fd=") && a != "fd=1" {
			t.Fatalf("unexpected pipewiresrc fd arg in Mutter pipeline: %v", mutterArgs)
		}
	}
	if !slices.Contains(mutterArgs, "path=92") {
		t.Fatalf("expected path=92 in Mutter gst args: %v", mutterArgs)
	}
	mutterH264 := buildWaylandH264GstArgsWithGL(92, -1, 120, 0, "x264enc", true, 3440, 1440)
	for _, a := range mutterH264 {
		if strings.HasPrefix(a, "fd=") && a != "fd=1" {
			t.Fatalf("unexpected pipewiresrc fd arg in Mutter H.264 pipeline: %v", mutterH264)
		}
	}
	for _, want := range []string{
		"name=src",
		"keepalive-time=8",
		"leaky=downstream",
		"videorate",
		"drop-only=true",
		"max-rate=120",
		"glupload",
		"glcolorscale",
		"glcolorconvert",
		"video/x-raw(memory:GLMemory),format=I420,width=3440,height=1440",
		"gldownload",
		"sliced-threads=false",
		"qp-max=28",
		"bitrate=1250",
		"key-int-max=120",
		"option-string=repeat-headers=1",
		"video/x-h264,stream-format=byte-stream,alignment=au,profile=high",
		"sync=false",
	} {
		if !slices.Contains(mutterH264, want) {
			t.Fatalf("expected %q in Mutter H.264 gst args: %v", want, mutterH264)
		}
	}
	// Verify Balanced 1080p cap scales 3440x1440 down to 1920x804 cleanly.
	mutter1080 := buildWaylandH264GstArgsWithGL(92, -1, 30, 6000, "x264enc", true, 3440, 1440, 1920, 1080)
	if !slices.Contains(mutter1080, "video/x-raw(memory:GLMemory),format=I420,width=1920,height=804") {
		t.Fatalf("expected 1920x804 cap when maxBounds=1920x1080: %v", mutter1080)
	}
	// Verify native VA-API pipeline skips glcolorscale at 1:1 3440x1440.
	vaPrimary, vaFallback, vaW, vaH := buildWaylandVAAPICapturePipelines(92, -1, 120, 3440, 1440, 3840, 2160)
	if vaW != 3440 || vaH != 1440 {
		t.Fatalf("expected native 3440x1440 VA-API capture dims, got %dx%d", vaW, vaH)
	}
	if !strings.Contains(vaPrimary, "format=NV12,width=3440,height=1440") || strings.Contains(vaPrimary, "glcolorscale") {
		t.Fatalf("expected 1:1 native VA-API GL pipeline without glcolorscale: %s", vaPrimary)
	}
	if !strings.Contains(vaFallback, "format=NV12") {
		t.Fatalf("expected NV12 CPU fallback pipeline: %s", vaFallback)
	}
	appsinkStr := buildWaylandAppsinkPipelineString(mutterH264)
	if !strings.Contains(appsinkStr, "appsink name=sink sync=false max-buffers=1 drop=true") || strings.Contains(appsinkStr, "fdsink") || strings.Contains(appsinkStr, "videorate") {
		t.Fatalf("unexpected appsink conversion: %s", appsinkStr)
	}
	if got := x264ScaledKbps(12000, 60); got != 5000 {
		t.Fatalf("x264ScaledKbps(12000, 60) = %d, want 5000", got)
	}
	if got := x264ScaledKbps(18000, 120); got != 3750 {
		t.Fatalf("x264ScaledKbps(18000, 120) = %d, want 3750", got)
	}

	// Verify Mutter DisplayConfig parsing orders primary monitor first as display-0.
	entries := parseMutterDisplays(
		[]mutterMonitor{
			{
				Spec: mutterMonitorSpec{Connector: "HDMI-1", Vendor: "LG", Product: "27UL"},
				Modes: []mutterMonitorMode{
					{ID: "1920x1080@60", Width: 1920, Height: 1080, Properties: map[string]dbus.Variant{"is-current": dbus.MakeVariant(true)}},
				},
			},
			{
				Spec: mutterMonitorSpec{Connector: "DP-1", Vendor: "DEL", Product: "AW3425DWM"},
				Modes: []mutterMonitorMode{
					{ID: "3440x1440@180", Width: 3440, Height: 1440, Properties: map[string]dbus.Variant{"is-current": dbus.MakeVariant(true)}},
				},
			},
		},
		[]mutterLogicalMonitor{
			{X: 3440, Y: 0, Scale: 1.0, Primary: false, Monitors: []mutterMonitorSpec{{Connector: "HDMI-1"}}},
			{X: 0, Y: 0, Scale: 1.0, Primary: true, Monitors: []mutterMonitorSpec{{Connector: "DP-1"}}},
		},
	)
	if len(entries) != 2 || entries[0].Connector != "DP-1" || entries[0].Info.ID != "display-0" || !entries[0].Info.Primary {
		t.Fatalf("unexpected Mutter display ordering: %+v", entries)
	}
	if got := selectMutterConnector(entries, ""); got != "DP-1" {
		t.Fatalf("selectMutterConnector('') = %q, want DP-1", got)
	}
	if got := selectMutterConnector(entries, "display-1"); got != "HDMI-1" {
		t.Fatalf("selectMutterConnector('display-1') = %q, want HDMI-1", got)
	}

	// If GStreamer VP8+IVF plugins are available on this host, verify real IVF
	// frame output with the exact vp8enc + avmux_ivf + fdsink pipeline flags.
	gstPath, ok := waylandPipeWireReady()
	if !ok {
		t.Skip("GStreamer pipewiresrc/vp8enc/avmux_ivf not installed")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	smokeArgs := strings.Fields(
		"-q videotestsrc num-buffers=6 is-live=false ! video/x-raw,width=320,height=180,framerate=15/1 ! videoconvert ! vp8enc deadline=1 cpu-used=12 threads=2 lag-in-frames=0 error-resilient=1 target-bitrate=500000 keyframe-max-dist=30 ! avmux_ivf ! fdsink fd=1",
	)
	cmd := exec.CommandContext(ctx, gstPath, smokeArgs...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start gst-launch-1.0: %v", err)
	}
	defer func() { _ = cmd.Wait() }()

	reader, err := NewIVFReader(stdout)
	if err != nil {
		t.Fatalf("NewIVFReader from gst-launch-1.0 avmux_ivf failed: %v", err)
	}
	if reader.Header.Width != 320 || reader.Header.Height != 180 {
		t.Fatalf("unexpected IVF header dimensions %dx%d", reader.Header.Width, reader.Header.Height)
	}

	frames := 0
	for {
		f, fErr := reader.NextFrame("display-0", time.Second/15)
		if fErr != nil {
			break
		}
		if len(f.Data) == 0 {
			t.Fatal("received empty VP8 frame from gst-launch-1.0")
		}
		frames++
	}
	if frames < 3 {
		t.Fatalf("expected >=3 VP8 frames from GStreamer avmux_ivf pipeline, got %d", frames)
	}
}

func TestMutterScreenCastLiveSmoke(t *testing.T) {
	if os.Getenv("TAILASSIST_TEST_MUTTER_LIVE") != "1" {
		t.Skip("set TAILASSIST_TEST_MUTTER_LIVE=1 to run live GNOME Mutter ScreenCast test")
	}
	c := NewPlatformCapturer()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	displays, err := c.ListDisplays(ctx)
	if err != nil || len(displays) == 0 {
		t.Fatalf("ListDisplays failed: %v, %+v", err, displays)
	}
	t.Logf("Mutter displays: %+v", displays)
	show := false
	gotFrame := make(chan VideoFrame, 4)
	t0 := time.Now()
	if err := c.Start(ctx, CaptureOptions{
		DisplayID:   "display-0",
		TargetFPS:   120,
		Codec:       "auto",
		BitrateKbps: 12000,
		ShowCursor:  &show,
		OnVideoFrame: func(f VideoFrame) {
			select {
			case gotFrame <- f:
			default:
			}
		},
	}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = c.Stop() }()
	select {
	case f := <-gotFrame:
		t.Logf("ZERO-DIALOG MUTTER FIRST FRAME in %v: codec=%s key=%v bytes=%d", time.Since(t0), f.Codec, f.KeyFrame, len(f.Data))
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first encoded frame from Mutter ScreenCast")
	}
	if kr, ok := c.(KeyframeRequester); ok {
		if err := kr.RequestKeyframe(); err != nil {
			t.Fatalf("RequestKeyframe failed: %v", err)
		}
	}
	if lt, ok := c.(LiveTuner); ok {
		if err := lt.Tune(120, 18000); err != nil && err != ErrNotImplemented {
			t.Fatalf("LiveTuner.Tune(120, 18000) failed: %v", err)
		}
	}
	_ = c.Stop()

	// Verify live hardware VA-API HEVC Main (8-bit BT.709) and HEVC Main10 HDR
	// (10-bit BT.2020 PQ) directly from GNOME Mutter at native 3440x1440.
	caps := c.Capabilities(ctx)
	if !caps.HEVCSupported {
		t.Skip("host GPU does not advertise VA-API HEVC")
	}
	for _, tc := range []struct {
		name      string
		codec     string
		hdr       bool
		wantCodec string
		wantProf  string
		wantTrc   string
	}{
		{"hevc_main_bt709", "h265", false, "h265", "Main", "bt709"},
		{"hevc_main10_hdr_pq", "h265_hdr", true, "h265_hdr", "Main 10", "smpte2084"},
	} {
		if tc.hdr && !caps.HDRSupported {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			runCtx, runCancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer runCancel()
			ch := make(chan VideoFrame, 8)
			tStart := time.Now()
			if err := c.Start(runCtx, CaptureOptions{
				DisplayID:   "display-0",
				TargetFPS:   60,
				MaxWidth:    3840,
				MaxHeight:   2160,
				Codec:       tc.codec,
				HDR:         tc.hdr,
				BitrateKbps: 20000,
				ShowCursor:  &show,
				OnVideoFrame: func(f VideoFrame) {
					select {
					case ch <- f:
					default:
					}
				},
			}); err != nil {
				t.Fatalf("Start(%s) failed: %v", tc.name, err)
			}
			defer func() { _ = c.Stop() }()
			select {
			case f := <-ch:
				t.Logf("LIVE MUTTER %s FIRST FRAME in %v: codec=%s key=%v bytes=%d", tc.name, time.Since(tStart), f.Codec, f.KeyFrame, len(f.Data))
				if f.Codec != tc.wantCodec {
					t.Fatalf("frame codec = %q, want %q", f.Codec, tc.wantCodec)
				}
				if ffprobe, err := exec.LookPath("ffprobe"); err == nil {
					pr := exec.CommandContext(runCtx, ffprobe, "-v", "error", "-select_streams", "v:0",
						"-show_entries", "stream=codec_name,profile,width,height,pix_fmt,color_space,color_transfer,color_primaries",
						"-of", "compact", "-f", "hevc", "-i", "pipe:0")
					pr.Stdin = strings.NewReader(string(f.Data))
					out, _ := pr.CombinedOutput()
					probeStr := strings.TrimSpace(string(out))
					t.Logf("ffprobe(%s): %s", tc.name, probeStr)
					if !strings.Contains(probeStr, "profile="+tc.wantProf) || !strings.Contains(probeStr, "color_transfer="+tc.wantTrc) {
						t.Fatalf("unexpected ffprobe metadata for %s: %s", tc.name, probeStr)
					}
				}
			case <-time.After(4 * time.Second):
				t.Fatalf("timed out waiting for first %s frame", tc.name)
			}
		})
	}
}
