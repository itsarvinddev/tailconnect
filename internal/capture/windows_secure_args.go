package capture

import (
	"fmt"
	"strconv"
)

func normalizeWindowsSecureDisplayID(displayID string) string {
	if displayID == "" {
		return "display-0"
	}
	return displayID
}

// buildWindowsSecureArgs shares the normal codec tuning and substitutes only
// its video source. Copying the tail avoids overlap when append reuses capacity.
func buildWindowsSecureArgs(spec windowsCaptureArgSpec, width, height int) []string {
	spec.AllowTestPattern = true
	spec.UseDDAGrab = false
	args := buildWindowsCaptureArgs(spec)
	for i, a := range args {
		if a == "-re" {
			tail := append([]string(nil), args[i+5:]...)
			args = append(args[:i], "-f", "rawvideo", "-pixel_format", "bgra", "-video_size", fmt.Sprintf("%dx%d", width, height), "-framerate", strconv.Itoa(spec.FPS), "-i", "pipe:0")
			return append(args, tail...)
		}
	}
	return nil
}
