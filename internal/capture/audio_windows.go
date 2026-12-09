//go:build windows

package capture

import (
	"context"
	"os/exec"
	"time"
)

// platformAudioInput resolves a DirectShow audio device that carries system
// audio. Windows has no built-in loopback input for DirectShow, so a virtual
// driver such as VB-Cable must be installed; without one, audio capture is
// skipped.
func platformAudioInput(ctx context.Context, _ AudioCaptureConfig) (args []string, source string, exclusion audioExclusion, ok bool) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, "", nil, false
	}

	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// ffmpeg lists devices on stderr and exits non-zero; both are expected.
	cmd := exec.CommandContext(cmdCtx, ffmpegPath, "-hide_banner", "-f", "dshow", "-list_devices", "true", "-i", "dummy")
	out, _ := cmd.CombinedOutput()

	name := parseDShowAudioDevice(string(out))
	if name == "" {
		return nil, "", nil, false
	}
	return []string{"-f", "dshow", "-i", `audio="` + name + `"`}, name, nil, true
}
