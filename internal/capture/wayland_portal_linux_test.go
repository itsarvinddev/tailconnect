//go:build linux

package capture

import (
	"context"
	"os/exec"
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
}

func TestBuildWaylandGstArgsAndIVFPipelineSmoke(t *testing.T) {
	args := buildWaylandGstArgs(88, 3, 99, 3200)
	if !slices.Contains(args, "fd=3") || !slices.Contains(args, "path=88") {
		t.Fatalf("expected fd=3 and path=88 in gst args: %v", args)
	}
	if !slices.Contains(args, "video/x-raw,max-framerate=60/1") {
		t.Fatalf("expected fps clamped to 60 in gst args: %v", args)
	}
	if !slices.Contains(args, "target-bitrate=3200000") || !slices.Contains(args, "avmux_ivf") {
		t.Fatalf("expected 3200000 bps and avmux_ivf in gst args: %v", args)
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
