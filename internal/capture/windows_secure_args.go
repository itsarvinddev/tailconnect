package capture

import (
	"fmt"
	"slices"
	"strconv"
)

func normalizeWindowsSecureDisplayID(displayID string) string {
	if displayID == "" {
		return "display-0"
	}
	return displayID
}

// The service sends complete BGRA frames. FFmpeg's nobuffer input flag
// discards the first frame while probing rawvideo, even on a one-frame pipe.
// Share the encoder settings but keep device capture options off this path.
func buildWindowsSecureArgs(spec windowsCaptureArgSpec, width, height int) []string {
	if spec.FPS <= 0 || spec.FPS > 30 {
		spec.FPS = 30
	}
	spec.AllowTestPattern = true
	live := buildWindowsCaptureArgs(spec)
	args := []string{"-hide_banner", "-loglevel", "error", "-flags", "low_delay",
		"-f", "rawvideo", "-pixel_format", "bgra", "-video_size", fmt.Sprintf("%dx%d", width, height),
		"-framerate", strconv.Itoa(spec.FPS), "-i", "pipe:0"}
	return append(args, live[slices.Index(live, "-c:v"):]...)
}
