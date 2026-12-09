//go:build darwin

package capture

import (
	"context"
	"os/exec"
	"time"
)

// platformAudioInput resolves an AVFoundation audio device that carries system
// audio. macOS has no built-in loopback input, so a virtual driver such as
// BlackHole must be installed; without one, audio capture is skipped.
func platformAudioInput(ctx context.Context, _ AudioCaptureConfig) (args []string, source string, exclusion audioExclusion, ok bool) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, "", nil, false
	}

	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// ffmpeg lists devices on stderr and exits non-zero; both are expected.
	cmd := exec.CommandContext(cmdCtx, ffmpegPath, "-hide_banner", "-f", "avfoundation", "-list_devices", "true", "-i", "")
	out, _ := cmd.CombinedOutput()

	index, name := parseAVFoundationAudioDevice(string(out))
	if index == "" {
		return nil, "", nil, false
	}
	return []string{"-f", "avfoundation", "-i", ":" + index}, name, nil, true
}
