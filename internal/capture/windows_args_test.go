package capture

import (
	"slices"
	"strings"
	"testing"
)

func TestWindowsDDAGrabAndEncoderSelection(t *testing.T) {
	if !supportsWindowsDDAGrab(" ... ddagrab |->V Captures Windows Desktop via DXGI\n") {
		t.Fatal("expected ddagrab filter detection to return true")
	}
	if supportsWindowsDDAGrab(" ... gdigrab\n") {
		t.Fatal("expected ddagrab filter detection to return false when absent")
	}

	encList := " V..... h264_mf              H264 via MediaFoundation\n V..... h264_nvenc           NVIDIA NVENC H.264 encoder\n V..... libx264              libx264 H.264\n"
	if got := selectWindowsH264Encoder(encList); got != "h264_nvenc" {
		t.Fatalf("selectWindowsH264Encoder = %q, want h264_nvenc", got)
	}
	if got := selectWindowsH264Encoder(" V..... h264_mf H264\n"); got != "h264_mf" {
		t.Fatalf("selectWindowsH264Encoder fallback = %q, want h264_mf", got)
	}
}

func TestBuildWindowsCaptureArgs_DDAGrabNVENC(t *testing.T) {
	args := buildWindowsCaptureArgs(windowsCaptureArgSpec{
		DisplayID:   "display-1",
		FPS:         60,
		BitrateKbps: 4000,
		UseH264:     true,
		H264Encoder: "h264_nvenc",
		UseDDAGrab:  true,
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{"-init_hw_device d3d11va", "ddagrab=output_idx=1:framerate=60:draw_mouse=1", "-c:v h264_nvenc", "-tune ull", "-bf 0", "-f h264"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected args %q to contain %q", joined, want)
		}
	}
	if slices.Contains(args, "gdigrab") {
		t.Fatalf("did not expect gdigrab when ddagrab is enabled: %q", joined)
	}
}

func TestBuildWindowsCaptureArgs_GDIGrabFallback(t *testing.T) {
	args := buildWindowsCaptureArgs(windowsCaptureArgSpec{
		DisplayID:   "display-0",
		Target:      &DisplayInfo{ID: "display-0", X: 1920, Y: 0, Width: 2560, Height: 1440},
		FPS:         30,
		BitrateKbps: 2500,
		UseH264:     true,
		H264Encoder: "libx264",
		UseDDAGrab:  false,
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{"-f gdigrab", "-offset_x 1920", "-video_size 2560x1440", "-c:v libx264", "-profile:v baseline", "-tune zerolatency", "sliced-threads=0:repeat-headers=1:qpmax=28", "-color_primaries bt709", "-g 30"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected args %q to contain %q", joined, want)
		}
	}

	hdrArgs := strings.Join(buildWindowsCaptureArgs(windowsCaptureArgSpec{
		DisplayID:   "display-0",
		FPS:         60,
		MaxWidth:    3840,
		MaxHeight:   2160,
		BitrateKbps: 25000,
		UseH265:     true,
		HDR:         true,
		H265Encoder: "hevc_nvenc",
		UseDDAGrab:  true,
	}), " ")
	for _, want := range []string{"ddagrab=output_idx=0:framerate=60:draw_mouse=1:output_fmt=bgra", "min(3840\\,iw):min(2160\\,ih)", "format=nv12", "-c:v hevc_nvenc", "-profile:v main", "-color_primaries bt709", "-color_trc bt709", "-f hevc"} {
		if !strings.Contains(hdrArgs, want) {
			t.Fatalf("expected HDR Windows args %q to contain %q", hdrArgs, want)
		}
	}

	if strings.Contains(hdrArgs, "smpte2084") || strings.Contains(hdrArgs, "main10") {
		t.Fatal("unverified source must not be labelled HDR")
	}

	defaultBitrate := strings.Join(buildWindowsCaptureArgs(windowsCaptureArgSpec{
		DisplayID:   "display-0",
		FPS:         30,
		BitrateKbps: 0,
		UseH264:     true,
		H264Encoder: "libx264",
	}), " ")
	if !strings.Contains(defaultBitrate, "-b:v 6000k") {
		t.Fatalf("expected default Windows bitrate 6000k, got %q", defaultBitrate)
	}

	ultra120 := strings.Join(buildWindowsCaptureArgs(windowsCaptureArgSpec{
		DisplayID:   "display-0",
		FPS:         120,
		BitrateKbps: 18000,
		UseH264:     true,
		H264Encoder: "h264_nvenc",
		UseDDAGrab:  true,
	}), " ")
	for _, want := range []string{"ddagrab=output_idx=0:framerate=120:draw_mouse=1", "-b:v 18000k", "-g 120"} {
		if !strings.Contains(ultra120, want) {
			t.Fatalf("expected 120fps Windows args %q to contain %q", ultra120, want)
		}
	}

	hiddenDDA := strings.Join(buildWindowsCaptureArgs(windowsCaptureArgSpec{
		DisplayID:   "display-0",
		FPS:         30,
		BitrateKbps: 2500,
		UseH264:     true,
		H264Encoder: "h264_nvenc",
		UseDDAGrab:  true,
		HideCursor:  true,
	}), " ")
	if !strings.Contains(hiddenDDA, "draw_mouse=0") {
		t.Fatalf("expected ddagrab HideCursor args to contain draw_mouse=0, got %q", hiddenDDA)
	}

	hiddenGDI := strings.Join(buildWindowsCaptureArgs(windowsCaptureArgSpec{
		DisplayID:   "display-0",
		FPS:         30,
		BitrateKbps: 2500,
		UseH264:     true,
		H264Encoder: "libx264",
		UseDDAGrab:  false,
		HideCursor:  true,
	}), " ")
	if !strings.Contains(hiddenGDI, "-draw_mouse 0") {
		t.Fatalf("expected gdigrab HideCursor args to contain -draw_mouse 0, got %q", hiddenGDI)
	}
}

func TestBuildWindowsCaptureArgs_H264AMFConstrainedBaseline(t *testing.T) {
	args := buildWindowsCaptureArgs(windowsCaptureArgSpec{
		DisplayID:   "display-0",
		FPS:         60,
		BitrateKbps: 8000,
		UseH264:     true,
		H264Encoder: "h264_amf",
		UseDDAGrab:  true,
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{"-c:v h264_amf", "-usage ultralowlatency", "-quality speed", "-bf 0", "-profile:v constrained_baseline", "-pix_fmt nv12", "-f h264"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected h264_amf args %q to contain %q", joined, want)
		}
	}
	if strings.Contains(joined, "-profile:v baseline") {
		t.Fatalf("h264_amf must use constrained_baseline, not baseline: %q", joined)
	}
}

func TestWindowsDisplayMatchingOrderingAndNegativeGDICoords(t *testing.T) {
	raw := []DisplayInfo{
		{ID: "display-0", Name: `\\.\DISPLAY5`, X: -1920, Y: -200, Width: 1920, Height: 1080, Primary: false},
		{ID: "display-1", Name: `\\.\DISPLAY1`, X: 0, Y: 0, Width: 2560, Height: 1440, Primary: true},
	}
	ordered := orderWindowsDisplays(raw)
	if len(ordered) != 2 || ordered[0].ID != "display-0" || !ordered[0].Primary || ordered[0].Name != `\\.\DISPLAY1` {
		t.Fatalf("primary monitor must be ordered first as display-0: %+v", ordered)
	}
	if ordered[1].ID != "display-1" || ordered[1].Name != `\\.\DISPLAY5` || ordered[1].X != -1920 || ordered[1].Y != -200 {
		t.Fatalf("secondary monitor coordinates/name must be preserved: %+v", ordered)
	}

	// Match by Win32 device name (case-insensitive) and by display-N ID.
	byDevice, ok := findWindowsDisplay(ordered, `\\.\display5`)
	if !ok || byDevice.ID != "display-1" || byDevice.X != -1920 || byDevice.Y != -200 {
		t.Fatalf("findWindowsDisplay by Win32 device name = (%+v, %v)", byDevice, ok)
	}
	byID, ok := findWindowsDisplay(ordered, "display-1")
	if !ok || byID.Name != `\\.\DISPLAY5` {
		t.Fatalf("findWindowsDisplay by display-N = (%+v, %v)", byID, ok)
	}

	// ddagrab output_idx uses the resolved Target.ID index even when DisplayID is a Win32 name.
	ddaArgs := strings.Join(buildWindowsCaptureArgs(windowsCaptureArgSpec{
		DisplayID:   `\\.\DISPLAY5`,
		Target:      &byDevice,
		FPS:         60,
		BitrateKbps: 6000,
		UseH264:     true,
		H264Encoder: "h264_nvenc",
		UseDDAGrab:  true,
	}), " ")
	if !strings.Contains(ddaArgs, "ddagrab=output_idx=1:") {
		t.Fatalf("expected ddagrab output_idx=1 for matched Win32 display, got %q", ddaArgs)
	}
	if got := parseWindowsDisplayIndex(`\\.\DISPLAY2`); got != 1 {
		t.Fatalf("parseWindowsDisplayIndex(\\\\.\\DISPLAY2) = %d, want 1", got)
	}

	// gdigrab fallback preserves negative virtual-desktop offsets and exact monitor bounds.
	gdiArgs := strings.Join(buildWindowsCaptureArgs(windowsCaptureArgSpec{
		DisplayID:   `\\.\DISPLAY5`,
		Target:      &byDevice,
		FPS:         60,
		BitrateKbps: 6000,
		UseH264:     true,
		H264Encoder: "h264_amf",
		UseDDAGrab:  false,
	}), " ")
	for _, want := range []string{"-f gdigrab", "-offset_x -1920", "-offset_y -200", "-video_size 1920x1080", "-profile:v constrained_baseline"} {
		if !strings.Contains(gdiArgs, want) {
			t.Fatalf("expected negative-offset gdigrab args %q to contain %q", gdiArgs, want)
		}
	}
}
