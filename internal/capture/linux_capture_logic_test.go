package capture

import (
	"slices"
	"testing"
)

func TestWaylandGStreamerCaptureReady(t *testing.T) {
	t.Run("python_gst_without_avmux_ivf", func(t *testing.T) {
		ready, canVP8 := waylandGStreamerCaptureReady(true, true, true, true, true, false, false, false)
		if !ready || !canVP8 {
			t.Fatalf("python Gst without avmux_ivf should be ready: ready=%v canVP8=%v", ready, canVP8)
		}
	})
	t.Run("python_gst_h264_only", func(t *testing.T) {
		ready, canVP8 := waylandGStreamerCaptureReady(true, true, true, true, false, false, false, true)
		if !ready || canVP8 {
			t.Fatalf("python Gst with H.264 only should be ready without VP8: ready=%v canVP8=%v", ready, canVP8)
		}
	})
	t.Run("gst_launch_h264_without_avmux_ivf", func(t *testing.T) {
		ready, canVP8 := waylandGStreamerCaptureReady(false, true, true, false, true, false, true, true)
		if !ready || canVP8 {
			t.Fatalf("gst-launch with H.264 and no avmux_ivf should be ready without VP8: ready=%v canVP8=%v", ready, canVP8)
		}
	})
	t.Run("gst_launch_vp8_needs_avmux_ivf", func(t *testing.T) {
		ready, canVP8 := waylandGStreamerCaptureReady(false, true, true, false, true, false, true, false)
		if ready || canVP8 {
			t.Fatalf("gst-launch VP8 without avmux_ivf must not be ready: ready=%v canVP8=%v", ready, canVP8)
		}
	})
	t.Run("missing_pipewiresrc", func(t *testing.T) {
		ready, canVP8 := waylandGStreamerCaptureReady(true, false, true, true, true, true, true, true)
		if ready || canVP8 {
			t.Fatalf("missing pipewiresrc must not be ready: ready=%v canVP8=%v", ready, canVP8)
		}
	})
}

func TestSelectLinuxX11VideoPlan(t *testing.T) {
	t.Run("h264_falls_back_to_libopenh264", func(t *testing.T) {
		codec, enc, err := selectLinuxX11VideoPlan("h264", false, false, false, false, true, true)
		if err != nil || codec != "h264" || enc != "libopenh264" {
			t.Fatalf("h264 with openh264 only = (%q, %q, %v)", codec, enc, err)
		}
	})
	t.Run("h264_falls_back_to_vp8_without_x264_or_openh264", func(t *testing.T) {
		codec, enc, err := selectLinuxX11VideoPlan("h264", false, false, false, false, false, true)
		if err != nil || codec != "vp8" || enc != "libvpx" {
			t.Fatalf("h264 with only libvpx = (%q, %q, %v)", codec, enc, err)
		}
	})
	t.Run("auto_prefers_vaapi", func(t *testing.T) {
		codec, enc, err := selectLinuxX11VideoPlan("auto", false, true, true, true, true, true)
		if err != nil || codec != "h264" || enc != "h264_vaapi" {
			t.Fatalf("auto with vaapi = (%q, %q, %v)", codec, enc, err)
		}
	})
	t.Run("test_pattern_keeps_vp8", func(t *testing.T) {
		codec, enc, err := selectLinuxX11VideoPlan("", true, true, true, true, true, true)
		if err != nil || codec != "vp8" || enc != "libvpx" {
			t.Fatalf("test pattern = (%q, %q, %v)", codec, enc, err)
		}
	})
	t.Run("no_encoders_returns_error", func(t *testing.T) {
		if _, _, err := selectLinuxX11VideoPlan("h264", false, false, false, false, false, false); err == nil {
			t.Fatal("expected error when ffmpeg has no video encoders")
		}
	})
}

func TestMutterMonitorDimensions(t *testing.T) {
	w, h, sw, sh := mutterMonitorDimensions(3840, 2160, 2.0, 0, mutterLayoutModeLogical)
	if w != 1920 || h != 1080 || sw != 3840 || sh != 2160 {
		t.Fatalf("4K@2x logical = (%d,%d,%d,%d), want (1920,1080,3840,2160)", w, h, sw, sh)
	}
	w, h, sw, sh = mutterMonitorDimensions(3840, 2160, 1.5, 0, mutterLayoutModeLogical)
	if w != 2560 || h != 1440 || sw != 3840 || sh != 2160 {
		t.Fatalf("4K@1.5x logical = (%d,%d,%d,%d), want (2560,1440,3840,2160)", w, h, sw, sh)
	}
	w, h, sw, sh = mutterMonitorDimensions(3840, 2160, 2.0, 1, mutterLayoutModeLogical)
	if w != 1080 || h != 1920 || sw != 2160 || sh != 3840 {
		t.Fatalf("4K@2x rotated = (%d,%d,%d,%d), want (1080,1920,2160,3840)", w, h, sw, sh)
	}
	w, h, sw, sh = mutterMonitorDimensions(3840, 2160, 2.0, 0, mutterLayoutModePhysical)
	if w != 3840 || h != 2160 || sw != 3840 || sh != 2160 {
		t.Fatalf("4K@2x physical = (%d,%d,%d,%d), want (3840,2160,3840,2160)", w, h, sw, sh)
	}
}

func TestWaylandMonitorTokenKey(t *testing.T) {
	for in, want := range map[string]string{
		"":           "monitor",
		"display-0":  "monitor",
		"primary":    "monitor",
		"display-1":  "monitor-display-1",
		"HDMI-A-1":   "monitor-HDMI-A-1",
		"disp/1..2!": "monitor-disp_1__2",
	} {
		if got := waylandMonitorTokenKey(in); got != want {
			t.Errorf("waylandMonitorTokenKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFilterPortalSelectSourceOptions(t *testing.T) {
	incCur, curMode, incPersist := filterPortalSelectSourceOptions(4, 3, true)
	if !incCur || curMode != 2 || !incPersist {
		t.Fatalf("v4 embedded cursor = (%v,%d,%v)", incCur, curMode, incPersist)
	}
	incCur, curMode, incPersist = filterPortalSelectSourceOptions(3, 3, false)
	if !incCur || curMode != 1 || incPersist {
		t.Fatalf("v3 hidden cursor = (%v,%d,%v)", incCur, curMode, incPersist)
	}
	incCur, _, incPersist = filterPortalSelectSourceOptions(1, 0, true)
	if incCur || incPersist {
		t.Fatalf("v1 should omit cursor and persist: incCur=%v incPersist=%v", incCur, incPersist)
	}
	incCur, curMode, _ = filterPortalSelectSourceOptions(4, 1, true)
	if !incCur || curMode != 1 {
		t.Fatalf("hidden-only portal = (%v,%d)", incCur, curMode)
	}
}

func TestDiscoverVAAPIRenderNodes(t *testing.T) {
	glob := func(string) ([]string, error) {
		return []string{"/dev/dri/renderD130", "/dev/dri/renderD128", "/dev/dri/renderD129", "/dev/dri/renderDfoo"}, nil
	}
	writable := func(p string) bool { return p != "/dev/dri/renderD128" }
	got := discoverVAAPIRenderNodes(glob, writable)
	want := []string{"/dev/dri/renderD129", "/dev/dri/renderD130"}
	if !slices.Equal(got, want) {
		t.Fatalf("render nodes = %v, want %v", got, want)
	}
}

func TestOpenH264BitrateBps(t *testing.T) {
	if got := openh264BitrateBps(0); got != 6_000_000 {
		t.Fatalf("default bitrate = %d, want 6000000", got)
	}
	if got := openh264BitrateBps(100); got != 300_000 {
		t.Fatalf("clamped min bitrate = %d, want 300000", got)
	}
	if got := openh264BitrateBps(8000); got != 8_000_000 {
		t.Fatalf("8000 kbps = %d, want 8000000", got)
	}
}

func TestParseXrandrPrimaryNotFirstMonitor(t *testing.T) {
	raw := `Screen 0: minimum 320 x 200, current 4480 x 1440, maximum 16384 x 16384
HDMI-1 connected 1920x1080+0+0 (normal left inverted right x axis y axis) 476mm x 268mm
DP-1 connected primary 2560x1440+1920+0 (normal left inverted right x axis y axis) 597mm x 336mm`

	displays := ParseXrandrOutput(raw)
	if len(displays) != 2 {
		t.Fatalf("expected 2 displays, got %d", len(displays))
	}
	if displays[0].Primary {
		t.Fatalf("non-primary first monitor falsely marked primary: %+v", displays)
	}
	if !displays[1].Primary || displays[1].Name != "DP-1" {
		t.Fatalf("second monitor DP-1 should be primary: %+v", displays)
	}
	if picked, ok := FindDisplayByID(displays, ""); !ok || picked.Name != "DP-1" {
		t.Fatalf("default display should pick primary DP-1, got %+v", picked)
	}

	rawNoPrimary := `HDMI-1 connected 1920x1080+0+0
DP-1 connected 2560x1440+1920+0`
	displays = ParseXrandrOutput(rawNoPrimary)
	if len(displays) != 2 || !displays[0].Primary || displays[1].Primary {
		t.Fatalf("expected fallback primary on first monitor, got %+v", displays)
	}
}
