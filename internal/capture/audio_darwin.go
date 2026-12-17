//go:build darwin

package capture

import (
	"context"
	"os/exec"
	"time"
)

func listAVFoundationDevices(ctx context.Context, ffmpegPath string, timeout time.Duration) string {
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// FFmpeg avfoundation -list_devices writes the device table to stderr and exits non-zero.
	out, _ := exec.CommandContext(cmdCtx, ffmpegPath, "-hide_banner", "-f", "avfoundation", "-list_devices", "true", "-i", "").CombinedOutput()
	return string(out)
}

func probePlatformAudio(ctx context.Context) (backend string, ready bool) {
	ffmpegPath, err := resolveDarwinFFmpeg()
	if err != nil {
		return "avfoundation-loopback", false
	}
	index, _ := parseAVFoundationAudioDevice(listAVFoundationDevices(ctx, ffmpegPath, 2*time.Second))
	return "avfoundation-ffmpeg-opus", index != ""
}

func platformAudioSpec(ctx context.Context, cfg AudioCaptureConfig) (audioCommandSpec, audioExclusion, bool) {
	ffmpegPath, err := resolveDarwinFFmpeg()
	if err != nil {
		return audioCommandSpec{}, nil, false
	}
	index, name := parseAVFoundationAudioDevice(listAVFoundationDevices(ctx, ffmpegPath, 5*time.Second))
	if index == "" {
		return audioCommandSpec{}, nil, false
	}
	spec := ffmpegAudioSpec(ffmpegPath, []string{"-f", "avfoundation", "-i", ":" + index}, cfg, "avfoundation-ffmpeg-opus", name)
	return spec, nil, true
}
