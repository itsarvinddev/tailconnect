package capture

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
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
		if strings.Contains(joined, "nobuffer") || strings.Contains(joined, "testsrc") || strings.Contains(joined, "lavfi") || !strings.Contains(joined, "-f rawvideo -pixel_format bgra -video_size 640x480 -framerate 30 -i pipe:0") || !strings.HasSuffix(joined, "pipe:1") {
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
	const frames = 3
	cmd.Stdin = bytes.NewReader(make([]byte, 320*200*4*frames))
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
	for i := range frames {
		frame, err := reader.NextFrame("synthetic", 100*time.Millisecond)
		if err != nil || (i == 0 && !frame.KeyFrame) {
			t.Fatalf("service frame %d/%d, keyframe=%v, err=%v", i+1, frames, frame.KeyFrame, err)
		}
	}
	if _, err := reader.NextFrame("synthetic", 100*time.Millisecond); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF after %d service frames, got %v", frames, err)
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

// Exercise the same probe and raw pipe as the Windows service. This test can
// also run on Linux with FFmpeg for coverage without a Windows host. It never
// starts the service or reads any desktop, microphone or clipboard data.
func TestWindowsSecureSyntheticEncoder(t *testing.T) {
	if os.Getenv("TAILASSIST_WIN_CAPTURE_SMOKE") == "" {
		t.Skip("set TAILASSIST_WIN_CAPTURE_SMOKE=warp or hardware")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		if os.Getenv("TAILASSIST_WIN_CAPTURE_SMOKE") == "hardware" {
			t.Fatal("hardware smoke test requires FFmpeg on PATH")
		}
		t.Skip("no FFmpeg on PATH")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	listed, err := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-encoders").CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	h264, hevc := selectWindowsEncoders(string(listed), func(encoder string) bool {
		probe, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		return exec.CommandContext(probe, ffmpeg, windowsEncoderProbeArgs(encoder)...).Run() == nil
	})
	if h264 == "" {
		t.Fatal("no working H.264 encoder on synthetic input")
	}
	const width, height, frames = 640, 360, 6
	var raw bytes.Buffer
	for i := range frames {
		level := byte(25 + 40*i)
		raw.Write(bytes.Repeat([]byte{level, level, level, 255}, width*height))
	}
	for _, encoder := range []string{h264, hevc} {
		if encoder == "" {
			t.Log("no working HEVC encoder")
			continue
		}
		t.Run(encoder, func(t *testing.T) {
			isHEVC := encoder == hevc
			spec := windowsCaptureArgSpec{FPS: 15, BitrateKbps: 2000, UseH264: !isHEVC, UseH265: isHEVC, H264Encoder: h264, H265Encoder: hevc}
			encode := exec.CommandContext(ctx, ffmpeg, buildWindowsSecureArgs(spec, width, height)...)
			encode.Stdin = bytes.NewReader(raw.Bytes())
			encode.Stderr = os.Stderr
			stream, err := encode.Output()
			if err != nil {
				t.Fatalf("BGRA encoder: %v", err)
			}
			format := "h264"
			if isHEVC {
				format = "hevc"
			}
			decode := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-nostdin", "-loglevel", "error", "-xerror", "-f", format, "-i", "pipe:0", "-vf", "scale=1:1,format=gray", "-f", "rawvideo", "pipe:1")
			decode.Stdin = bytes.NewReader(stream)
			decode.Stderr = os.Stderr
			gray, err := decode.Output()
			if err != nil || len(gray) != frames {
				t.Fatalf("decoded %d/%d frames: %v", len(gray), frames, err)
			}
			// Encoders differ on full versus limited range. The luma ramp
			// must still advance on every frame without repeats or reordering.
			for i := 1; i < len(gray); i++ {
				if int(gray[i])-int(gray[i-1]) < 15 {
					t.Fatalf("luminance ramp broken at frame %d: %v", i, gray)
				}
			}
			t.Logf("decoded all %d synthetic BGRA frames in order (%d encoded bytes)", frames, len(stream))
		})
	}
}
