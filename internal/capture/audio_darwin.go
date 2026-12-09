//go:build darwin

package capture

import (
	"context"
	"os/exec"
	"time"
)

// probePlatformAudio reports whether a macOS loopback audio capture driver is
// available via AVFoundation + ffmpeg.
func probePlatformAudio(ctx context.Context) (backend string, ready bool) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "avfoundation-loopback", false
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(cmdCtx, ffmpegPath, "-hide_banner", "-f", "avfoundation", "-list_devices", "true", "-i", "").CombinedOutput()
	index, _ := parseAVFoundationAudioDevice(string(out))
	return "avfoundation-ffmpeg-opus", index != ""
}

// platformAudioSpec resolves an AVFoundation audio device that carries system
// audio. macOS has no built-in loopback input, so a virtual driver such as
// BlackHole must be installed; without one, audio capture is skipped.
func platformAudioSpec(ctx context.Context, cfg AudioCaptureConfig) (audioCommandSpec, audioExclusion, bool) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return audioCommandSpec{}, nil, false
	}

	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// ffmpeg lists devices on stderr and exits non-zero; both are expected.
	cmd := exec.CommandContext(cmdCtx, ffmpegPath, "-hide_banner", "-f", "avfoundation", "-list_devices", "true", "-i", "")
	out, _ := cmd.CombinedOutput()

	index, name := parseAVFoundationAudioDevice(string(out))
	if index == "" {
		return audioCommandSpec{}, nil, false
	}
	spec := ffmpegAudioSpec(ffmpegPath, []string{"-f", "avfoundation", "-i", ":" + index}, cfg, "avfoundation-ffmpeg-opus", name)
	return spec, nil, true
}
