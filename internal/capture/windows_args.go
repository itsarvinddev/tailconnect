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
	MaxWidth         int
	MaxHeight        int
	BitrateKbps      int
	UseH264          bool
	UseH265          bool
	HDR              bool
	H265Encoder      string
	H264Encoder      string // h264_nvenc, h264_qsv, h264_amf, h264_mf, libx264
	UseDDAGrab       bool
	HideCursor       bool
	AllowTestPattern bool
}

func parseWindowsDisplayIndexOK(displayID string) (int, bool) {
	trimmed := strings.TrimSpace(displayID)
	if suffix, ok := strings.CutPrefix(trimmed, "display-"); ok {
		if parsed, err := strconv.Atoi(suffix); err == nil && parsed >= 0 {
			return parsed, true
		}
	}
	lower := strings.ToLower(trimmed)
	if suffix, ok := strings.CutPrefix(lower, `\\.\display`); ok {
		if parsed, err := strconv.Atoi(suffix); err == nil && parsed >= 1 {
			return parsed - 1, true
		}
	}
	return 0, false
}

func parseWindowsDisplayIndex(displayID string) int {
	if idx, ok := parseWindowsDisplayIndexOK(displayID); ok {
		return idx
	}
	return 0
}

func resolveWindowsOutputIndex(displayID string, target *DisplayInfo) int {
	if target != nil {
		if idx, ok := parseWindowsDisplayIndexOK(target.ID); ok {
			return idx
		}
	}
	return parseWindowsDisplayIndex(displayID)
}

// findWindowsDisplay matches either a canonical "display-N" ID or a Win32
// device name (e.g. `\\.\DISPLAY2`), falling back to the primary display.
func findWindowsDisplay(displays []DisplayInfo, displayID string) (DisplayInfo, bool) {
	if len(displays) == 0 {
		return DisplayInfo{}, false
	}
	id := strings.TrimSpace(displayID)
	if id != "" {
		for _, d := range displays {
			if strings.EqualFold(d.ID, id) {
				return d, true
			}
		}
		for _, d := range displays {
			if strings.EqualFold(strings.TrimSpace(d.Name), id) {
				return d, true
			}
		}
	}
	for _, d := range displays {
		if d.Primary {
			return d, true
		}
	}
	return displays[0], true
}

// orderWindowsDisplays places the primary monitor first so "display-0" aligns
// with DXGI adapter 0 output 0 while preserving each monitor's Win32 device
// name and virtual desktop coordinates (including negative offsets).
func orderWindowsDisplays(displays []DisplayInfo) []DisplayInfo {
	if len(displays) == 0 {
		return displays
	}
	ordered := make([]DisplayInfo, 0, len(displays))
	for _, d := range displays {
		if d.Primary {
			ordered = append(ordered, d)
		}
	}
	for _, d := range displays {
		if !d.Primary {
			ordered = append(ordered, d)
		}
	}
	for i := range ordered {
		ordered[i].ID = fmt.Sprintf("display-%d", i)
	}
	return ordered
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

// selectWindowsHEVCEncoders returns hardware candidates; availability is checked
// by actually encoding one frame before starting a live HEVC stream.
func selectWindowsHEVCEncoders(output string) []string {
	var found []string
	lower := strings.ToLower(output)
	for _, encoder := range []string{"hevc_nvenc", "hevc_qsv", "hevc_amf", "hevc_mf"} {
		for _, line := range strings.Split(lower, "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && fields[1] == encoder {
				found = append(found, encoder)
				break
			}
		}
	}
	return found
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
	if bitrate > 40000 {
		bitrate = 40000
	}
	maxRate := int(float64(bitrate) * 1.35)
	bufSize := bitrate / 2
	if bufSize < 500 {
		bufSize = 500
	}
	maxW, maxH := spec.MaxWidth, spec.MaxHeight
	if maxW <= 0 || maxH <= 0 {
		maxW, maxH = 3840, 2160
	}

	args := []string{"-hide_banner", "-loglevel", "error", "-fflags", "nobuffer", "-flags", "low_delay"}
	scaleFilter := fmt.Sprintf("scale=min(%d\\,iw):min(%d\\,ih):force_original_aspect_ratio=decrease:force_divisible_by=2", maxW, maxH)

	drawMouse := 1
	if spec.HideCursor {
		drawMouse = 0
	}

	// Source color conversion must be verified before exposing HDR.
	switch {
	case spec.AllowTestPattern:
		args = append(args, "-re", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=1280x720:rate=%d", fps))
	case spec.UseDDAGrab:
		idx := resolveWindowsOutputIndex(spec.DisplayID, spec.Target)
		// output_fmt=bgra asks Windows DXGI Desktop Duplication to automatically
		// tone-map HDR desktops into clean SDR BT.709 for SDR viewers.
		pixFmt := "nv12"
		if !spec.UseH264 && !spec.UseH265 {
			pixFmt = "yuv420p"
		}
		filterGraph := fmt.Sprintf(
			"ddagrab=output_idx=%d:framerate=%d:draw_mouse=%d:output_fmt=bgra,hwdownload,format=bgra,%s,setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=tv,format=%s",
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
		vf := scaleFilter
		if spec.UseH264 || spec.UseH265 {
			vf += ",setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=tv"
		}
		args = append(args, "-i", "desktop", "-vf", vf)
	}

	if !spec.UseH264 && !spec.UseH265 {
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

	if spec.UseH265 {
		encoder := spec.H265Encoder
		args = append(args, "-c:v", encoder)
		switch encoder {
		case "hevc_nvenc":
			args = append(args, "-preset", "p1", "-tune", "ull", "-zerolatency", "1")
		case "hevc_qsv":
			args = append(args, "-preset", "veryfast", "-look_ahead", "0")
		case "hevc_amf":
			args = append(args, "-usage", "ultralowlatency", "-quality", "speed")
		case "hevc_mf":
			args = append(args, "-rate_control", "cbr")
		}
		profile := "main"
		pixFmt := "nv12"
		colorArgs := []string{"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709"}
		args = append(args, "-bf", "0")
		if encoder != "hevc_mf" {
			args = append(args, "-profile:v", profile)
		}
		args = append(args, "-pix_fmt", pixFmt)
		args = append(args, colorArgs...)
		return append(args, "-b:v", fmt.Sprintf("%dk", bitrate), "-maxrate", fmt.Sprintf("%dk", maxRate), "-bufsize", fmt.Sprintf("%dk", bufSize), "-g", strconv.Itoa(fps), "-f", "hevc", "pipe:1")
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
			"-color_primaries", "bt709",
			"-color_trc", "bt709",
			"-colorspace", "bt709",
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
			"-color_primaries", "bt709",
			"-color_trc", "bt709",
			"-colorspace", "bt709",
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
			"-color_primaries", "bt709",
			"-color_trc", "bt709",
			"-colorspace", "bt709",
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
			"-color_primaries", "bt709",
			"-color_trc", "bt709",
			"-colorspace", "bt709",
			"-x264-params", "sliced-threads=0:repeat-headers=1:qpmax=28",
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
			"-color_primaries", "bt709",
			"-color_trc", "bt709",
			"-colorspace", "bt709",
			"-b:v", fmt.Sprintf("%dk", bitrate),
			"-g", strconv.Itoa(fps),
			"-f", "h264",
			"pipe:1",
		)
	}
	return args
}
