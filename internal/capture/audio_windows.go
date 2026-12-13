//go:build windows

package capture

import (
	"context"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

const (
	winLoopbackBackend = "wasapi-process-loopback-ffmpeg-opus"
	winLoopbackMode    = "wasapi-exclude-process-tree"
)

func windowsAudioCommand(ctx context.Context, path string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return cmd
}

func probePlatformAudio(ctx context.Context) (backend string, ready bool) {
	spec, _, ok := platformAudioSpec(ctx, AudioCaptureConfig{})
	if !ok {
		return "dshow-loopback", false
	}
	return spec.backend, true
}

// Process loopback can omit one process and all its descendants. Zero requests
// the full render mix (the silent helper excludes only itself).
func windowsLoopbackSpec(ffmpeg, helper string, cfg AudioCaptureConfig) (audioCommandSpec, bool) {
	pids := NormalizedExcludedPIDs(cfg)
	if len(pids) > 1 {
		return audioCommandSpec{}, false
	}
	pid := 0
	if len(pids) == 1 {
		pid = pids[0]
		if uint64(pid) > 1<<32-1 {
			return audioCommandSpec{}, false
		}
	}
	spec := ffmpegAudioSpec(ffmpeg, []string{
		"-f", "s16le", "-ar", "48000", "-ac", "2",
		"-probesize", "32", "-analyzeduration", "0", "-i", "pipe:0",
	}, cfg, winLoopbackBackend, "system-render")
	spec.pcmSource = func(ctx context.Context) *exec.Cmd {
		return windowsAudioCommand(ctx, helper, "--audio-loopback", strconv.Itoa(pid))
	}
	return spec, true
}

// Prefer WASAPI render loopback without a third-party input driver. The probe
// only initializes the interface. It never starts a stream or reads samples.
func platformAudioSpec(ctx context.Context, cfg AudioCaptureConfig) (audioCommandSpec, audioExclusion, bool) {
	ffmpegPath, err := resolveWindowsFFmpeg()
	if err != nil {
		return audioCommandSpec{}, nil, false
	}
	if helper := resolveWindowsNativeCaptureHelper(); helper != "" {
		checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := windowsAudioCommand(checkCtx, helper, "--probe-audio").Run()
		cancel()
		if err == nil {
			spec, ok := windowsLoopbackSpec(ffmpegPath, helper, cfg)
			return spec, nil, ok
		}
	}

	// Older Windows releases and packages may only have a virtual DirectShow
	// loopback driver. Never select a generic recording input or silently
	// ignore an explicit process list.
	if len(cfg.ExcludeProcessIDs) != 0 {
		return audioCommandSpec{}, nil, false
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := windowsAudioCommand(cmdCtx, ffmpegPath, "-hide_banner", "-f", "dshow", "-list_devices", "true", "-i", "dummy")
	out, _ := cmd.CombinedOutput() // FFmpeg reports devices on stderr and exits non-zero.
	name := parseDShowAudioDevice(string(out))
	if name == "" {
		return audioCommandSpec{}, nil, false
	}
	// os/exec already quotes a device name containing spaces.
	spec := ffmpegAudioSpec(ffmpegPath, []string{"-f", "dshow", "-i", "audio=" + name}, cfg, "dshow-ffmpeg-opus", name)
	return spec, nil, true
}
