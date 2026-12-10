package capture

import (
	"fmt"
	"strconv"
	"strings"
)

type windowsCaptureArgSpec struct {
	DisplayID        string
	Target           *DisplayInfo
	FPS              int
	BitrateKbps      int
	UseH264          bool
	H264Encoder      string // h264_nvenc, h264_qsv, h264_amf, h264_mf, libx264
	UseDDAGrab       bool
	HideCursor       bool
	AllowTestPattern bool
}

func parseWindowsDisplayIndex(displayID string) int {
	if suffix, ok := strings.CutPrefix(strings.TrimSpace(displayID), "display-"); ok {
		if parsed, err := strconv.Atoi(suffix); err == nil && parsed >= 0 {
			return parsed
		}
	}
	return 0
}

// supportsWindowsDDAGrab detects whether the bundled or system ffmpeg supports
// Direct3D11 DXGI Desktop Duplication (`ddagrab`) for zero-CPU-copy capture.
func supportsWindowsDDAGrab(filtersOutput string) bool {
	return strings.Contains(strings.ToLower(filtersOutput), "ddagrab")
}

// selectWindowsH264Encoder picks the fastest available Windows H.264 encoder
// from `ffmpeg -hide_banner -encoders` output.
func selectWindowsH264Encoder(encodersOutput string) string {
	lower := strings.ToLower(encodersOutput)
	for _, enc := range []string{"h264_nvenc", "h264_qsv", "h264_amf", "h264_mf", "libx264"} {
		if strings.Contains(lower, " "+enc+" ") || strings.Contains(lower, " "+enc+"\n") || strings.Contains(lower, " "+enc+"\r") {
			return enc
		}
	}
	return "h264_mf"
}

func buildWindowsCaptureArgs(spec windowsCaptureArgSpec) []string {
	fps := spec.FPS
	if fps <= 0 {
		fps = 60
	}
	if fps > 120 {
		fps = 120
	}
	bitrate := spec.BitrateKbps
	if bitrate <= 0 {
		bitrate = 6000
	}
	if bitrate > 25000 {
		bitrate = 25000
	}
	maxRate := int(float64(bitrate) * 1.35)
	bufSize := bitrate / 2
	if bufSize < 500 {
		bufSize = 500
	}

	args := []string{"-hide_banner", "-loglevel", "error", "-fflags", "nobuffer", "-flags", "low_delay"}
	scaleFilter := "scale=min(1920\\,iw):min(1080\\,ih):force_original_aspect_ratio=decrease:force_divisible_by=2"

	drawMouse := 1
	if spec.HideCursor {
		drawMouse = 0
	}

	switch {
	case spec.AllowTestPattern:
		args = append(args, "-re", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=1280x720:rate=%d", fps))
	case spec.UseDDAGrab:
		idx := parseWindowsDisplayIndex(spec.DisplayID)
		pixFmt := "nv12"
		if !spec.UseH264 {
			pixFmt = "yuv420p"
		}
		filterGraph := fmt.Sprintf(
			"ddagrab=output_idx=%d:framerate=%d:draw_mouse=%d,hwdownload,format=bgra,%s,format=%s",
			idx, fps, drawMouse, scaleFilter, pixFmt,
		)
		args = append(args,
			"-init_hw_device", "d3d11va",
			"-filter_complex", filterGraph,
		)
	default:
		args = append(args, "-f", "gdigrab", "-framerate", strconv.Itoa(fps), "-draw_mouse", strconv.Itoa(drawMouse))
		if spec.Target != nil && spec.Target.Width > 0 && spec.Target.Height > 0 {
			args = append(args,
				"-offset_x", strconv.Itoa(spec.Target.X),
				"-offset_y", strconv.Itoa(spec.Target.Y),
				"-video_size", fmt.Sprintf("%dx%d", spec.Target.Width, spec.Target.Height),
			)
		}
		args = append(args, "-i", "desktop", "-vf", scaleFilter)
	}

	if !spec.UseH264 {
		args = append(args,
			"-c:v", "libvpx",
			"-deadline", "realtime",
			"-cpu-used", "8",
			"-b:v", fmt.Sprintf("%dk", bitrate),
			"-f", "ivf",
			"pipe:1",
		)
		return args
	}

	enc := spec.H264Encoder
	if enc == "" {
		enc = "h264_mf"
	}
	switch enc {
	case "h264_nvenc":
		args = append(args,
			"-c:v", "h264_nvenc",
			"-preset", "p1",
			"-tune", "ull",
			"-zerolatency", "1",
			"-bf", "0",
			"-profile:v", "baseline",
			"-pix_fmt", "nv12",
			"-b:v", fmt.Sprintf("%dk", bitrate),
			"-maxrate", fmt.Sprintf("%dk", maxRate),
			"-bufsize", fmt.Sprintf("%dk", bufSize),
			"-g", strconv.Itoa(fps),
			"-f", "h264",
			"pipe:1",
		)
	case "h264_qsv":
		args = append(args,
			"-c:v", "h264_qsv",
			"-preset", "veryfast",
			"-bf", "0",
			"-profile:v", "baseline",
			"-pix_fmt", "nv12",
			"-b:v", fmt.Sprintf("%dk", bitrate),
			"-maxrate", fmt.Sprintf("%dk", maxRate),
			"-bufsize", fmt.Sprintf("%dk", bufSize),
			"-g", strconv.Itoa(fps),
			"-f", "h264",
			"pipe:1",
		)
	case "h264_amf":
		args = append(args,
			"-c:v", "h264_amf",
			"-usage", "ultralowlatency",
			"-quality", "speed",
			"-bf", "0",
			"-profile:v", "constrained_baseline",
			"-pix_fmt", "nv12",
			"-b:v", fmt.Sprintf("%dk", bitrate),
			"-maxrate", fmt.Sprintf("%dk", maxRate),
			"-bufsize", fmt.Sprintf("%dk", bufSize),
			"-g", strconv.Itoa(fps),
			"-f", "h264",
			"pipe:1",
		)
	case "libx264":
		args = append(args,
			"-c:v", "libx264",
			"-preset", "ultrafast",
			"-tune", "zerolatency",
			"-bf", "0",
			"-profile:v", "baseline",
			"-pix_fmt", "yuv420p",
			"-x264-params", "sliced-threads=0:repeat-headers=1:qpmax=34",
			"-b:v", fmt.Sprintf("%dk", bitrate),
			"-maxrate", fmt.Sprintf("%dk", maxRate),
			"-bufsize", fmt.Sprintf("%dk", bufSize),
			"-g", strconv.Itoa(fps),
			"-f", "h264",
			"pipe:1",
		)
	default:
		args = append(args,
			"-c:v", "h264_mf",
			"-rate_control", "cbr",
			"-b:v", fmt.Sprintf("%dk", bitrate),
			"-g", strconv.Itoa(fps),
			"-f", "h264",
			"pipe:1",
		)
	}
	return args
}
