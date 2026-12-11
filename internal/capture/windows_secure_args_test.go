package capture

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestSecureDesktopEncoderInput(t *testing.T) {
	for _, kind := range []string{"h264", "h265", "vp8"} {
		spec := windowsCaptureArgSpec{FPS: 30, UseH264: kind == "h264", UseH265: kind == "h265", H264Encoder: "libx264", H265Encoder: "hevc_nvenc"}
		args := buildWindowsSecureArgs(spec, 640, 480)
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "testsrc") || strings.Contains(joined, "lavfi") || !strings.Contains(joined, "-f rawvideo -pixel_format bgra -video_size 640x480 -framerate 30 -i pipe:0") || !strings.HasSuffix(joined, "pipe:1") {
			t.Fatalf("invalid secure encoder args: %s", joined)
		}
		if kind == "h264" && !strings.Contains(joined, "-c:v libx264") {
			t.Fatal("encoder tail overwritten")
		}
	}
}
func TestSecureDesktopSoftwareEncoding(t *testing.T) {
	ffmpeg, e := exec.LookPath("ffmpeg")
	if e != nil {
		t.Skip("ffmpeg unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	args := buildWindowsSecureArgs(windowsCaptureArgSpec{FPS: 10, UseH264: true, H264Encoder: "libx264"}, 320, 200)
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	cmd.Stdin = bytes.NewReader(make([]byte, 320*200*4*3))
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	out, e := cmd.Output()
	if e != nil {
		if strings.Contains(diagnostic.String(), "Unknown encoder") {
			t.Skip("libx264 unavailable")
		}
		t.Fatalf("encode service BGRA frames: %v: %s", e, diagnostic.String())
	}
	reader := newAnnexBFrameReader(bytes.NewReader(out), "h264")
	if _, e = reader.NextFrame("display-0", 100*time.Millisecond); e != nil {
		t.Fatalf("encoded service frame is not valid H264: %v", e)
	}
}

func TestNormalizeWindowsSecureDisplayID(t *testing.T) {
	if got := normalizeWindowsSecureDisplayID(""); got != "display-0" {
		t.Fatalf("got %q, want display-0", got)
	}
	if got := normalizeWindowsSecureDisplayID("display-2"); got != "display-2" {
		t.Fatalf("got %q, want display-2", got)
	}
}
