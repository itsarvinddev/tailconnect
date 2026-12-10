//go:build windows

package capture

import (
	"context"
	"os/exec"
	"syscall"
	"time"
)

// probePlatformAudio reports whether a Windows DirectShow loopback audio driver
// is available via ffmpeg.
func probePlatformAudio(ctx context.Context) (backend string, ready bool) {
	ffmpegPath, err := resolveWindowsFFmpeg()
	if err != nil {
		return "dshow-loopback", false
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, ffmpegPath, "-hide_banner", "-f", "dshow", "-list_devices", "true", "-i", "dummy")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, _ := cmd.CombinedOutput()
	name := parseDShowAudioDevice(string(out))
	return "dshow-ffmpeg-opus", name != ""
}

// platformAudioSpec resolves a DirectShow audio device that carries system
// audio. Windows has no built-in loopback input for DirectShow, so a virtual
// driver such as VB-Cable must be installed; without one, audio capture is
// skipped.
func platformAudioSpec(ctx context.Context, cfg AudioCaptureConfig) (audioCommandSpec, audioExclusion, bool) {
	ffmpegPath, err := resolveWindowsFFmpeg()
	if err != nil {
		return audioCommandSpec{}, nil, false
	}

	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// ffmpeg lists devices on stderr and exits non-zero; both are expected.
	cmd := exec.CommandContext(cmdCtx, ffmpegPath, "-hide_banner", "-f", "dshow", "-list_devices", "true", "-i", "dummy")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, _ := cmd.CombinedOutput()

	name := parseDShowAudioDevice(string(out))
	if name == "" {
		return audioCommandSpec{}, nil, false
	}
	spec := ffmpegAudioSpec(ffmpegPath, []string{"-f", "dshow", "-i", `audio="` + name + `"`}, cfg, "dshow-ffmpeg-opus", name)
	return spec, nil, true
}
