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

// audioCommandSpec describes a subprocess that writes an Ogg/Opus byte stream
// to stdout (e.g. GStreamer pipewiresrc on Linux or ffmpeg on X11/macOS/Windows).
type audioCommandSpec struct {
	binPath string
	args    []string
	backend string
	source  string
}

// audioPipeline runs a dedicated subprocess that captures system audio, encodes
// it to Opus inside Ogg, and hands complete Opus packets to opts.OnAudioFrame.
//
// It is intentionally separate from the video process: audio must keep flowing
// (and must never block video) even if the video encoder is restarted, and a
// failure to start audio must never fail screen capture.
type audioPipeline struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	done   chan struct{}
}

// ffmpegAudioSpec builds an ffmpeg Ogg/Opus encoding command from platform input
// flags (`-f <demuxer> -i <src>`).
func ffmpegAudioSpec(ffmpegPath string, input []string, cfg AudioCaptureConfig, backend, source string) audioCommandSpec {
	sampleRate := cfg.SampleRateHz
	if sampleRate <= 0 {
		sampleRate = 48000
	}
	channels := cfg.Channels
	if channels <= 0 {
		channels = 2
	}

	args := make([]string, 0, len(input)+18)
	args = append(args, "-hide_banner", "-loglevel", "error")
	args = append(args, input...)
	args = append(args,
		"-vn",
		"-c:a", "libopus",
		"-b:a", strconv.Itoa(audioBitrateKbps)+"k",
		"-ar", strconv.Itoa(sampleRate),
		"-ac", strconv.Itoa(channels),
		"-application", "audio",
		"-frame_duration", "20",
		"-flush_packets", "1",
		"-f", "ogg",
		"pipe:1",
	)
	return audioCommandSpec{
		binPath: ffmpegPath,
		args:    args,
		backend: backend,
		source:  source,
	}
}

// startAudioPipeline launches ffmpeg with the given input arguments and begins
// emitting Opus frames. input must contain the complete `-f <demuxer> -i <src>`
// portion of the command line.
func startAudioPipeline(ctx context.Context, opts CaptureOptions, input []string) (*audioPipeline, error) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, ErrNoCaptureTool
	}
	spec := ffmpegAudioSpec(ffmpegPath, input, opts.Audio, "ffmpeg-opus", "")
	return startAudioCommand(ctx, spec, opts)
}

// startAudioCommand launches any Ogg/Opus-emitting subprocess and feeds Opus
// packets to opts.OnAudioFrame.
func startAudioCommand(ctx context.Context, spec audioCommandSpec, opts CaptureOptions) (*audioPipeline, error) {
	if spec.binPath == "" {
		return nil, ErrNoCaptureTool
	}

	runCtx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(runCtx, spec.binPath, spec.args...)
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
// encoder failure must never break screen capture.
func startPlatformAudio(ctx context.Context, opts CaptureOptions) (*audioPipeline, audioExclusion) {
	if !opts.Audio.Enabled || opts.OnAudioFrame == nil {
		return nil, nil
	}
	spec, exclusion, ok := platformAudioSpec(ctx, opts.Audio)
	if !ok {
		return nil, nil
	}
	pipeline, err := startAudioCommand(ctx, spec, opts)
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
