package capture

import (
	"regexp"
	"strings"
)

var (
	avfoundationAudioDevice = regexp.MustCompile(`\[(\d+)\]\s+([^[]+)$`)
	dshowDeviceName         = regexp.MustCompile(`"([^"]+)"`)
)

var avfoundationLoopbackHints = []string{"blackhole", "soundflower", "loopback", "multi-output"}

var dshowLoopbackHints = []string{"cable output", "virtual-audio-capturer", "loopback", "stereo mix"}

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
