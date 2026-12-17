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
	winLoopbackMode   = "wasapi-exclude-process-tree"
	winCreateNoWindow = 0x08000000
)

func hiddenWindowAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: winCreateNoWindow}
}

func windowsAudioCommand(ctx context.Context, path string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.SysProcAttr = hiddenWindowAttr()
	return cmd
}

func probePlatformAudio(ctx context.Context) (backend string, ready bool) {
	spec, _, ok := platformAudioSpec(ctx, AudioCaptureConfig{})
	if !ok {
		return "dshow-loopback", false
	}
	return spec.backend, true
}

func windowsNativeOpusSpec(helper string, cfg AudioCaptureConfig) (audioCommandSpec, bool) {
	args, ok := windowsNativeOpusArgs(cfg)
	if !ok {
		return audioCommandSpec{}, false
	}
	return audioCommandSpec{
		binPath:     helper,
		args:        args,
		backend:     winNativeOpusBackend,
		source:      "system-render",
		sysProcAttr: hiddenWindowAttr(),
	}, true
}

func windowsLoopbackSpec(ffmpeg, helper string, cfg AudioCaptureConfig) (audioCommandSpec, bool) {
	pid, ok := windowsLoopbackPID(cfg)
	if !ok {
		return audioCommandSpec{}, false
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

func probeHelper(ctx context.Context, helper, arg string) bool {
	checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return windowsAudioCommand(checkCtx, helper, arg).Run() == nil
}

func platformAudioSpec(ctx context.Context, cfg AudioCaptureConfig) (audioCommandSpec, audioExclusion, bool) {
	helper := resolveWindowsNativeCaptureHelper()
	if helper != "" && probeHelper(ctx, helper, "--probe-opus") {
		spec, ok := windowsNativeOpusSpec(helper, cfg)
		return spec, nil, ok
	}
	ffmpegPath, err := resolveWindowsFFmpeg()
	if err != nil {
		return audioCommandSpec{}, nil, false
	}
	if helper != "" && probeHelper(ctx, helper, "--probe-audio") {
		spec, ok := windowsLoopbackSpec(ffmpegPath, helper, cfg)
		return spec, nil, ok
	}

	if len(cfg.ExcludeProcessIDs) != 0 {
		return audioCommandSpec{}, nil, false
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := windowsAudioCommand(cmdCtx, ffmpegPath, "-hide_banner", "-f", "dshow", "-list_devices", "true", "-i", "dummy")
	// FFmpeg dshow -list_devices writes the device table to stderr and exits non-zero.
	out, _ := cmd.CombinedOutput()
	name := parseDShowAudioDevice(string(out))
	if name == "" {
		return audioCommandSpec{}, nil, false
	}
	spec := ffmpegAudioSpec(ffmpegPath, []string{"-f", "dshow", "-i", "audio=" + name}, cfg, "dshow-ffmpeg-opus", name)
	spec.sysProcAttr = hiddenWindowAttr()
	return spec, nil, true
}
