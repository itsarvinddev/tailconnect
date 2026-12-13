package capture

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWindowsDDAGrabAndEncoderSelection(t *testing.T) {
	if !supportsWindowsDDAGrab(" ... ddagrab |->V Captures Windows Desktop via DXGI\n") {
		t.Fatal("expected ddagrab filter detection to return true")
	}
	if supportsWindowsDDAGrab(" ... gdigrab\n") {
		t.Fatal("expected ddagrab filter detection to return false when absent")
	}

	encList := " V..... h264_mf              H264 via MediaFoundation\n V..... h264_nvenc           NVIDIA NVENC H.264 encoder\n V..... libx264              libx264 H.264\n"
	encList += " V..... hevc_qsv Intel HEVC\r\n V..... hevc_amf AMD HEVC\n V..... fake h264_qsv in description only\n"
	if h264, hevc := selectWindowsEncoders(encList, func(string) bool { return true }); h264 != "h264_nvenc" || hevc != "hevc_qsv" {
		t.Fatalf("unexpected encoder preference: %q, %q", h264, hevc)
	}
	var tried []string
	h264, hevc := selectWindowsEncoders(encList, func(name string) bool {
		tried = append(tried, name)
		return name == "h264_mf" || name == "hevc_amf"
	})
	if h264 != "h264_mf" || hevc != "hevc_amf" || !slices.Equal(tried, []string{"h264_nvenc", "h264_mf", "hevc_qsv", "hevc_amf"}) {
		t.Fatalf("fallback selected %q, %q after %v", h264, hevc, tried)
	}
	if h264, hevc := selectWindowsEncoders(encList, func(name string) bool { return name == "libx264" }); h264 != "libx264" || hevc != "" {
		t.Fatalf("software only: %q, %q", h264, hevc)
	}
	if h264, hevc := selectWindowsEncoders(encList, func(string) bool { return false }); h264 != "" || hevc != "" {
		t.Fatalf("unavailable hardware advertised: %q, %q", h264, hevc)
	}
}

func TestWindowsEncoderProbeUsesLiveOptionsAndSyntheticVideo(t *testing.T) {
	for _, name := range []string{"h264_nvenc", "h264_qsv", "h264_amf", "h264_mf", "libx264", "hevc_mf", "hevc_qsv", "hevc_nvenc", "hevc_amf"} {
		args := windowsEncoderProbeArgs(name)
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "-f lavfi -i color=") || !strings.Contains(joined, "-frames:v 1 -c:v "+name+" ") || strings.Contains(joined, "grab") {
			t.Fatalf("unexpected probe: %v", args)
		}
		hevc := strings.HasPrefix(name, "hevc")
		live := buildWindowsCaptureArgs(windowsCaptureArgSpec{FPS: 30, UseDDAGrab: true, UseH264: !hevc, UseH265: hevc, H264Encoder: name, H265Encoder: name})
		if !slices.Equal(args[slices.Index(args, "-c:v"):], live[slices.Index(live, "-c:v"):]) {
			t.Fatalf("%s probe diverged from live encoder options", name)
		}
	}
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, ff, windowsEncoderProbeArgs("libx264")...).Output()
	if e, ok := err.(*exec.ExitError); ok {
		if strings.Contains(string(e.Stderr), "Unknown encoder") {
			t.Skip("libx264 unavailable")
		}
		t.Fatalf("failed to encode synthetic frame: %s", e.Stderr)
	}
	if err != nil || len(out) == 0 {
		t.Fatalf("probe output size %d: %v", len(out), err)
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
