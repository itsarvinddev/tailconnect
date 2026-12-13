//go:build linux

package capture

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLinuxX11VAAPIArgs(t *testing.T) {
	target := &DisplayInfo{Width: 3840, Height: 2160, X: 1920}
	for _, args := range [][]string{
		buildLinuxH264FFmpegArgs(":0", target, 60, 6000, 1920, 1080, "h264_vaapi", false, true),
		buildLinuxHEVCFFmpegArgs(":0", target, 60, 6000, 1920, 1080, "hevc_vaapi", false, true),
	} {
		initial := slices.Clone(args)
		gpu, fallback := linuxX11VAAPIArgs(args, 1920, 1080)
		vf := slices.Index(gpu, "-vf") + 1
		if !slices.Equal(initial, fallback) || !strings.HasPrefix(fallback[vf], "scale=") {
			t.Fatalf("lost software scaling fallback: %v", fallback)
		}
		for _, want := range []string{"format=bgr0,hwupload,scale_vaapi=", `w=min(1920\,iw):h=min(1080\,ih)`, "force_divisible_by=2:format=nv12", "out_color_matrix=bt709", "out_range=tv"} {
			if !strings.Contains(gpu[vf], want) {
				t.Fatalf("missing %q in %q", want, gpu[vf])
			}
		}
		gpu[vf] = initial[vf]
		if !slices.Equal(gpu, initial) {
			t.Fatalf("VA-API scaling changed capture or codec settings: %v", gpu)
		}
	}
	for _, args := range [][]string{
		buildLinuxH264FFmpegArgs("", target, 60, 6000, 1920, 1080, "h264_vaapi", true, true),
		buildLinuxH264FFmpegArgs(":0", target, 60, 6000, 1920, 1080, "libx264", false, true),
		buildLinuxHEVCFFmpegArgs(":0", target, 60, 6000, 1920, 1080, "hevc_nvenc", false, true),
		buildLinuxFFmpegArgs(":0", target, 60, 6000, false, true),
	} {
		if gpu, fallback := linuxX11VAAPIArgs(args, 1920, 1080); fallback != nil || !slices.Equal(gpu, args) {
			t.Fatalf("unexpected acceleration for %v", args)
		}
	}
}

func TestLinuxX11FallbackHonorsStop(t *testing.T) {
	c := &LinuxCapturer{gen: 1, running: true}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	cmd, pipe := c.retryX11(ctx, 1, "/bin/sh", []string{"-c", "printf fallback"})
	if cmd == nil || cmd != c.cmd {
		t.Fatal("fallback child not registered with Stop")
	}
	out, err := io.ReadAll(pipe)
	if waitErr := cmd.Wait(); err != nil || waitErr != nil || string(out) != "fallback" {
		t.Fatalf("fallback = %q, %v, %v", out, err, waitErr)
	}
	c.cmd = nil
	_ = c.Stop()
	if late, _ := c.retryX11(ctx, 1, "/bin/true", nil); late != nil {
		_ = late.Wait()
		t.Fatal("stale fallback started after Stop")
	}
}

// BenchmarkLinuxVAAPIScale compares software conversion with GPU conversion,
// keeping the VA-API encoder constant. Each iteration uses 90 synthetic 4K
// BGR0 frames and a 1080p target. No display or capture source is opened.
// TAILASSIST_HW_BENCH=1 go test ./internal/capture -run '^$' -bench LinuxVAAPIScale -benchtime=1x -count=3
func BenchmarkLinuxVAAPIScale(b *testing.B) {
	if os.Getenv("TAILASSIST_HW_BENCH") != "1" {
		b.Skip("set TAILASSIST_HW_BENCH=1 on a host with VA-API video processing")
	}
	for _, args := range [][]string{
		buildLinuxH264FFmpegArgs(":0", nil, 60, 6000, 1920, 1080, "h264_vaapi", false, true),
		buildLinuxHEVCFFmpegArgs(":0", nil, 60, 6000, 1920, 1080, "hevc_vaapi", false, true),
	} {
		gpu, cpu := linuxX11VAAPIArgs(args, 1920, 1080)
		codec := args[slices.Index(args, "-c:v")+1]
		for i, pipeline := range [][]string{cpu, gpu} {
			name := []string{"cpu", "gpu"}[i]
			b.Run(codec+"/"+name, func(b *testing.B) {
				prefix := []string{"-hide_banner", "-nostdin", "-loglevel", "error", "-vaapi_device", "/dev/dri/renderD128",
					"-f", "lavfi", "-i", "smptebars=size=3840x2160:rate=60,format=bgr0", "-frames:v", "90"}
				cmdArgs := append(prefix, pipeline[slices.Index(pipeline, "-vf"):]...)
				var cpuTime time.Duration
				var encoded []byte
				for b.Loop() {
					ctx, cancel := context.WithTimeout(b.Context(), 30*time.Second)
					cmd := exec.CommandContext(ctx, "ffmpeg", cmdArgs...)
					cmd.Stderr = os.Stderr
					out, err := cmd.Output()
					cancel()
					if err != nil || len(out) == 0 {
						b.Fatalf("ffmpeg produced %d bytes: %v", len(out), err)
					}
					encoded = out
					cpuTime += cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
				}
				// Validate the final batch outside timing. A missing or malformed
				// frame must not make the faster path appear more efficient.
				kind := "h264"
				if codec == "hevc_vaapi" {
					kind = "h265"
				}
				reader := newAnnexBFrameReader(bytes.NewReader(encoded), kind)
				for i := range 90 {
					if _, err := reader.NextFrame("synthetic", time.Second/60); err != nil {
						b.Fatalf("frame %d: %v", i, err)
					}
				}
				b.ReportMetric(float64(cpuTime.Microseconds())/(90*float64(b.N)), "cpu-us/frame")
			})
		}
	}
}
