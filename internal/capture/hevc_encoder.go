package capture

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ffmpeg -encoders reports build-time encoders for GPUs absent from the host, so probe with a single-frame encode.
func verifyHEVCEncoder(ctx context.Context, ffmpegPath, encoder string) error {
	return verifyHEVCEncoderProfile(ctx, ffmpegPath, encoder, false)
}

func verifyHEVCEncoderProfile(ctx context.Context, ffmpegPath, encoder string, hdr bool) error {
	return verifyHEVCEncoderWithDevice(ctx, ffmpegPath, encoder, "/dev/dri/renderD128", hdr)
}

func verifyHEVCEncoderWithDevice(ctx context.Context, ffmpegPath, encoder, vaapiDevice string, hdr bool) error {
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	args := []string{"-hide_banner", "-loglevel", "error"}
	if encoder == "hevc_vaapi" {
		if strings.TrimSpace(vaapiDevice) == "" {
			vaapiDevice = "/dev/dri/renderD128"
		}
		args = append(args, "-vaapi_device", vaapiDevice)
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
