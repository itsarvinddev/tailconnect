package capture

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// verifyHEVCEncoder checks actual device initialization rather than trusting
// ffmpeg's build-time encoder list (which includes GPUs absent from the host).
// It runs only on an explicit HEVC start, before the live stream is replaced.
func verifyHEVCEncoder(ctx context.Context, ffmpegPath, encoder string) error {
	return verifyHEVCEncoderProfile(ctx, ffmpegPath, encoder, false)
}

// verifyHEVCEncoderProfile probes actual hardware HEVC initialization for
// either 8-bit Main (hdr=false) or 10-bit Main10 PQ (hdr=true).
func verifyHEVCEncoderProfile(ctx context.Context, ffmpegPath, encoder string, hdr bool) error {
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	args := []string{"-hide_banner", "-loglevel", "error"}
	if encoder == "hevc_vaapi" {
		args = append(args, "-vaapi_device", "/dev/dri/renderD128")
	}
	args = append(args, "-f", "lavfi", "-i", "color=size=256x144:rate=1", "-frames:v", "1")
	if encoder == "hevc_vaapi" {
		if hdr {
			args = append(args, "-vf", "format=p010,hwupload")
		} else {
			args = append(args, "-vf", "format=nv12,hwupload")
		}
	} else if hdr {
		args = append(args, "-pix_fmt", "p010le")
	}
	args = append(args, "-c:v", encoder)
	if hdr {
		args = append(args, "-profile:v", "main10")
	}
	args = append(args, "-f", "null", "-")
	if out, err := exec.CommandContext(probeCtx, ffmpegPath, args...).CombinedOutput(); err != nil {
		message := strings.TrimSpace(string(out))
		if len(message) > 512 {
			message = message[:512]
		}
		return fmt.Errorf("HEVC hardware encoder %s is unavailable: %s (%w)", encoder, message, err)
	}
	return nil
}
