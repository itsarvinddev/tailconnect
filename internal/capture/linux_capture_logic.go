package capture

import (
	"errors"
	"math"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/itsarvinddev/tailconnect/internal/linuxdistro"
)

const (
	mutterLayoutModeLogical  uint32 = 1
	mutterLayoutModePhysical uint32 = 2
)

func waylandGStreamerCaptureReady(
	pyOK, hasPipeWireSrc, hasConvertScale, hasAppsink, hasVP8Enc, hasAvmuxIVF, hasGstLaunch, hasH264Enc bool,
) (ready bool, canVP8 bool) {
	if !hasPipeWireSrc || !hasConvertScale {
		return false, false
	}
	if pyOK && hasAppsink {
		canVP8 = hasVP8Enc
		return canVP8 || hasH264Enc, canVP8
	}
	if hasGstLaunch {
		canVP8 = hasVP8Enc && hasAvmuxIVF
		return canVP8 || hasH264Enc, canVP8
	}
	return false, false
}

type waylandGstParts struct {
	python       bool
	pipeWireSrc  bool
	convertScale bool
	appsink      bool
	gstVideo     bool
	encoder      bool
}

func (p waylandGstParts) rawFrames() bool {
	return p.python && p.pipeWireSrc && p.convertScale && p.appsink && p.gstVideo
}

func selectWaylandFFmpegH264Encoder(hasVAAPI, hasNVENC, hasX264, hasOpenH264 bool) string {
	switch {
	case hasVAAPI:
		return "h264_vaapi"
	case hasNVENC:
		return "h264_nvenc"
	case hasX264:
		return "libx264"
	case hasOpenH264:
		return "libopenh264"
	}
	return ""
}

func waylandCaptureMissing(parts waylandGstParts, hasFFmpeg, hasFFmpegEncoder bool) []linuxdistro.Component {
	var missing []linuxdistro.Component
	if !parts.python {
		missing = append(missing, linuxdistro.PythonGStreamer)
	}
	if !parts.pipeWireSrc {
		missing = append(missing, linuxdistro.PipeWireSource)
	}
	if !parts.convertScale || !parts.appsink || !parts.gstVideo {
		missing = append(missing, linuxdistro.BasePlugins)
	}
	if !parts.encoder && !hasFFmpegEncoder {
		if hasFFmpeg {
			missing = append(missing, linuxdistro.VideoEncoder)
		} else {
			missing = append(missing, linuxdistro.FFmpeg)
		}
	}
	return missing
}

func waylandCaptureHintText(family linuxdistro.Family, missing []linuxdistro.Component, helperFailure string) string {
	hint := "Wayland screen sharing needs GStreamer with its PipeWire source and a video encoder."
	if install := family.InstallHint(missing...); install != "" {
		hint += " " + install
	}
	return hint + nativeHelperFailureNote(helperFailure)
}

func nativeHelperFailureNote(helperFailure string) string {
	if helperFailure == "" {
		return ""
	}
	return " The built-in hardware capture helper could not start (" + helperFailure + ")."
}

func selectLinuxX11VideoPlan(
	reqCodec string,
	allowTestPattern bool,
	hasH264VAAPI, hasH264NVENC, hasLibx264, hasOpenH264, hasVP8 bool,
) (codec, encoder string, err error) {
	pickH264 := func() string {
		switch {
		case hasH264VAAPI:
			return "h264_vaapi"
		case hasH264NVENC:
			return "h264_nvenc"
		case hasLibx264:
			return "libx264"
		case hasOpenH264:
			return "libopenh264"
		default:
			return ""
		}
	}

	switch normalizeCaptureCodec(reqCodec) {
	case "h264":
		if enc := pickH264(); enc != "" {
			return "h264", enc, nil
		}
		if hasVP8 {
			return "vp8", "libvpx", nil
		}
		return "", "", errors.New("ffmpeg has no usable H.264 or VP8 video encoder")
	case "vp8":
		if hasVP8 {
			return "vp8", "libvpx", nil
		}
		if enc := pickH264(); enc != "" {
			return "h264", enc, nil
		}
		return "", "", errors.New("ffmpeg has no usable VP8 or H.264 video encoder")
	case "", "auto":
		if !allowTestPattern {
			if hasH264VAAPI {
				return "h264", "h264_vaapi", nil
			}
			if hasH264NVENC {
				return "h264", "h264_nvenc", nil
			}
		}
		if hasVP8 {
			return "vp8", "libvpx", nil
		}
		if enc := pickH264(); enc != "" {
			return "h264", enc, nil
		}
		return "", "", errors.New("ffmpeg has no usable VP8 or H.264 video encoder")
	default:
		if hasVP8 {
			return "vp8", "libvpx", nil
		}
		if enc := pickH264(); enc != "" {
			return "h264", enc, nil
		}
		return "", "", errors.New("ffmpeg has no usable video encoder")
	}
}

func mutterMonitorDimensions(physW, physH int, scale float64, transform, layoutMode uint32) (width, height, streamW, streamH int) {
	if physW <= 0 || physH <= 0 {
		physW, physH = 1920, 1080
	}
	streamW, streamH = physW, physH
	// Mutter DisplayConfig odd transform values rotate the output by 90 or 270 degrees.
	if transform%2 == 1 {
		streamW, streamH = physH, physW
	}
	if layoutMode == mutterLayoutModeLogical && scale > 0 {
		width = max(1, int(math.Round(float64(streamW)/scale)))
		height = max(1, int(math.Round(float64(streamH)/scale)))
		return width, height, streamW, streamH
	}
	return streamW, streamH, streamW, streamH
}

func waylandMonitorTokenKey(displayID string) string {
	id := strings.TrimSpace(displayID)
	if id == "" || id == "display-0" || strings.EqualFold(id, "primary") {
		return "monitor"
	}
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	clean := strings.Trim(b.String(), "_-")
	if clean == "" || clean == "display-0" {
		return "monitor"
	}
	return "monitor-" + clean
}

func filterPortalSelectSourceOptions(portalVersion, availableCursorModes uint32, showCursor bool) (includeCursor bool, cursorMode uint32, includePersist bool) {
	const (
		cursorHidden   uint32 = 1
		cursorEmbedded uint32 = 2
	)
	includePersist = portalVersion == 0 || portalVersion >= 4
	want := cursorEmbedded
	if !showCursor {
		want = cursorHidden
	}
	if portalVersion == 1 {
		return false, 0, includePersist
	}
	if availableCursorModes == 0 || availableCursorModes&want != 0 {
		return true, want, includePersist
	}
	if availableCursorModes&cursorHidden != 0 {
		return true, cursorHidden, includePersist
	}
	if availableCursorModes&cursorEmbedded != 0 {
		return true, cursorEmbedded, includePersist
	}
	return false, 0, includePersist
}

func openh264BitrateBps(bitrateKbps int) int {
	if bitrateKbps <= 0 {
		bitrateKbps = 6000
	}
	bitrateKbps = min(max(bitrateKbps, 300), 40000)
	return bitrateKbps * 1000
}

func discoverVAAPIRenderNodes(glob func(string) ([]string, error), writable func(string) bool) []string {
	matches, err := glob("/dev/dri/renderD*")
	if err != nil || len(matches) == 0 {
		return nil
	}
	type node struct {
		path string
		num  int
	}
	var nodes []node
	for _, p := range matches {
		base := filepath.Base(p)
		suffix, ok := strings.CutPrefix(base, "renderD")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(suffix)
		if err != nil {
			continue
		}
		if writable != nil && !writable(p) {
			continue
		}
		nodes = append(nodes, node{path: p, num: n})
	}
	sort.Slice(nodes, func(i, j int) bool {
		return nodes[i].num < nodes[j].num
	})
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.path
	}
	return out
}

func linuxSoftwareH264EncoderPriority() []string {
	return []string{"x264enc", "openh264enc"}
}

func linuxAllH264GstEncoderPriority() []string {
	return []string{"vah264enc", "vaapih264enc", "nvh264enc", "x264enc", "openh264enc"}
}

func isWaylandHardwareH264GstEncoder(name string) bool {
	switch name {
	case "vah264enc", "vaapih264enc", "nvh264enc":
		return true
	}
	return false
}
