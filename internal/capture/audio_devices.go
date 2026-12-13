package capture

import (
	"regexp"
	"strings"
)

var (
	// Matches the "[N] Device Name" entries ffmpeg prints for AVFoundation.
	avfoundationAudioDevice = regexp.MustCompile(`\[(\d+)\]\s+([^[]+)$`)
	// Matches the quoted device names ffmpeg prints for DirectShow.
	dshowDeviceName = regexp.MustCompile(`"([^"]+)"`)
)

// avfoundationLoopbackHints matches the virtual devices macOS needs for
// system-audio capture: macOS has no built-in loopback input, so a driver such
// as BlackHole or Soundflower must be installed.
var avfoundationLoopbackHints = []string{"blackhole", "soundflower", "loopback", "multi-output"}

// dshowLoopbackHints matches the virtual devices Windows needs for system-audio
// capture: DirectShow has no built-in loopback input, so a driver such as
// VB-Cable or the "virtual-audio-capturer" filter must be installed.
var dshowLoopbackHints = []string{"cable output", "virtual-audio-capturer", "loopback", "stereo mix"}

// parseAVFoundationAudioDevice scans `ffmpeg -f avfoundation -list_devices true`
// output for an audio device whose name looks like a loopback driver and returns
// its index and name. Every line carries an ffmpeg log prefix, so the parser
// looks for the `[N] Name` entry anywhere on the line.
func parseAVFoundationAudioDevice(output string) (index string, name string) {
	inAudio := false
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.Contains(trimmed, "AVFoundation audio devices"):
			inAudio = true
			continue
		case strings.Contains(trimmed, "AVFoundation video devices"):
			inAudio = false
			continue
		}
		if !inAudio {
			continue
		}
		match := avfoundationAudioDevice.FindStringSubmatch(trimmed)
		if match == nil {
			continue
		}
		candidate := strings.TrimSpace(match[2])
		if matchesAnyHint(candidate, avfoundationLoopbackHints) {
			return match[1], candidate
		}
	}
	return "", ""
}

// parseDShowAudioDevice scans `ffmpeg -f dshow -list_devices true` output for an
// audio device whose name looks like a loopback driver. Device names are quoted
// and listed under a "DirectShow audio devices" section; "Alternative name"
// lines are skipped. Newer versions mark each input with a trailing "(audio)".
func parseDShowAudioDevice(output string) string {
	inAudio := false
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.Contains(trimmed, "DirectShow audio devices"):
			inAudio = true
			continue
		case strings.Contains(trimmed, "DirectShow video devices"):
			inAudio = false
			continue
		}
		if strings.Contains(trimmed, "Alternative name") || strings.HasSuffix(trimmed, "(video)") ||
			(!inAudio && !strings.HasSuffix(trimmed, "(audio)")) {
			continue
		}
		match := dshowDeviceName.FindStringSubmatch(trimmed)
		if match == nil {
			continue
		}
		if !strings.Contains(strings.ToLower(match[1]), "microphone") && matchesAnyHint(match[1], dshowLoopbackHints) {
			return match[1]
		}
	}
	return ""
}

func matchesAnyHint(name string, hints []string) bool {
	lower := strings.ToLower(name)
	for _, hint := range hints {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	return false
}

// parseAVFoundationScreenDevices extracts the AVFoundation video device indices
// corresponding to macOS screens ("Capture screen 0", "Capture screen 1", ...)
// from `ffmpeg -f avfoundation -list_devices true` output.
func parseAVFoundationScreenDevices(output string) []string {
	inVideo := false
	var indices []string
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.Contains(trimmed, "AVFoundation video devices"):
			inVideo = true
			continue
		case strings.Contains(trimmed, "AVFoundation audio devices"):
			inVideo = false
			continue
		}
		if !inVideo {
			continue
		}
		match := avfoundationAudioDevice.FindStringSubmatch(trimmed)
		if match == nil {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(match[2]))
		if strings.Contains(name, "capture screen") {
			indices = append(indices, match[1])
		}
	}
	return indices
}
