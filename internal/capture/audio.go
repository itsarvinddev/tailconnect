package capture

import (
	"context"
	"io"
	"os/exec"
	"strconv"
	"time"
)

// audioBitrateKbps is the Opus target for desktop audio.
const audioBitrateKbps = 96

// audioExclusion is an optional platform hook that keeps the host's own
// playback (Meet voices) out of the captured desktop audio.
type audioExclusion interface {
	// reapply re-runs the exclusion for playback streams created since start.
	reapply(ctx context.Context)
	// restore undoes everything the exclusion changed.
	restore(ctx context.Context)
}

// audioPipeline runs a second ffmpeg process that captures system audio, encodes
// it to Opus, and hands complete Opus packets to opts.OnAudioFrame.
//
// It is intentionally separate from the video process: audio must keep flowing
// (and must never block video) even if the video encoder is restarted, and a
// failure to start audio must never fail screen capture.
type audioPipeline struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	done   chan struct{}
}

// startAudioPipeline launches ffmpeg with the given input arguments and begins
// emitting Opus frames. input must contain the complete `-f <demuxer> -i <src>`
// portion of the command line.
func startAudioPipeline(ctx context.Context, opts CaptureOptions, input []string) (*audioPipeline, error) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, ErrNoCaptureTool
	}

	runCtx, cancel := context.WithCancel(context.Background())
	args := make([]string, 0, len(input)+16)
	args = append(args, "-hide_banner", "-loglevel", "error")
	args = append(args, input...)
	sampleRate := opts.Audio.SampleRateHz
	if sampleRate <= 0 {
		sampleRate = 48000
	}
	channels := opts.Audio.Channels
	if channels <= 0 {
		channels = 2
	}

	args = append(args,
		"-vn",
		"-c:a", "libopus",
		"-b:a", "96k",
		"-ar", strconv.Itoa(sampleRate),
		"-ac", strconv.Itoa(channels),
		"-application", "audio",
		"-frame_duration", "20",
		"-flush_packets", "1",
		"-f", "ogg",
		"pipe:1",
	)

	cmd := exec.CommandContext(runCtx, ffmpegPath, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}

	p := &audioPipeline{cmd: cmd, cancel: cancel, done: make(chan struct{})}

	go func() {
		defer close(p.done)
		defer func() { _ = cmd.Wait() }()

		reader, rErr := NewOggReader(stdout)
		if rErr != nil {
			return
		}
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ctx.Done():
				cancel()
				return
			default:
			}

			pkt, pErr := reader.NextPacket()
			if pErr != nil {
				return
			}
			if IsOpusHeaderPacket(pkt) || opts.OnAudioFrame == nil {
				continue
			}
			duration := OpusPacketDuration(pkt)
			if duration <= 0 {
				duration = 20 * time.Millisecond
			}
			opts.OnAudioFrame(AudioFrame{
				Timestamp: time.Now(),
				Duration:  duration,
				Data:      pkt,
			})
		}
	}()

	return p, nil
}

// stop terminates the audio process and waits briefly for the reader to exit.
func (p *audioPipeline) stop() {
	if p == nil {
		return
	}
	p.cancel()
	if p.cmd != nil && p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
	}
}

// startPlatformAudio resolves the OS audio source and starts the pipeline.
// Audio is best-effort: a missing device, a missing loopback driver, or an
// ffmpeg failure must never break screen capture.
func startPlatformAudio(ctx context.Context, opts CaptureOptions) (*audioPipeline, audioExclusion) {
	if !opts.Audio.Enabled || opts.OnAudioFrame == nil {
		return nil, nil
	}
	inputArgs, _, exclusion, ok := platformAudioInput(ctx, opts.Audio)
	if !ok {
		return nil, nil
	}
	pipeline, err := startAudioPipeline(ctx, opts, inputArgs)
	if err != nil {
		if exclusion != nil {
			exclusion.restore(context.Background())
		}
		return nil, nil
	}
	return pipeline, exclusion
}

// keepExclusionApplied re-applies the exclusion so playback streams created
// after capture started are moved out of the captured audio too.
func keepExclusionApplied(ctx context.Context, exclusion audioExclusion) {
	if exclusion == nil {
		return
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			exclusion.reapply(ctx)
		}
	}
}
