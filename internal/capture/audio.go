package capture

import (
	"context"
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

const (
	audioBitrateKbps         = 96
	defaultAudioSampleRateHz = 48000
	defaultAudioChannels     = 2
	opusFrameDuration        = 20 * time.Millisecond
)

type audioExclusion interface {
	reapply(ctx context.Context)
	restore(ctx context.Context)
}

type audioCommandSpec struct {
	binPath     string
	args        []string
	backend     string
	source      string
	pcmSource   func(context.Context) *exec.Cmd
	sysProcAttr *syscall.SysProcAttr
}

type audioPipeline struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	done   chan struct{}
}

func ffmpegAudioSpec(ffmpegPath string, input []string, cfg AudioCaptureConfig, backend, source string) audioCommandSpec {
	sampleRate := cfg.SampleRateHz
	if sampleRate <= 0 {
		sampleRate = defaultAudioSampleRateHz
	}
	channels := cfg.Channels
	if channels <= 0 {
		channels = defaultAudioChannels
	}

	args := make([]string, 0, len(input)+26)
	args = append(args, "-hide_banner", "-loglevel", "error")
	args = append(args, input...)
	args = append(args,
		"-vn",
		"-c:a", "libopus",
		"-b:a", strconv.Itoa(audioBitrateKbps)+"k",
		"-ar", strconv.Itoa(sampleRate),
		"-ac", strconv.Itoa(channels),
		"-application", "audio",
		"-frame_duration", strconv.FormatInt(opusFrameDuration.Milliseconds(), 10),
		"-flush_packets", "1",
		"-f", "ogg",
		"-page_duration", strconv.FormatInt(opusFrameDuration.Microseconds(), 10),
		"pipe:1",
	)
	return audioCommandSpec{
		binPath: ffmpegPath,
		args:    args,
		backend: backend,
		source:  source,
	}
}

func startAudioPipeline(ctx context.Context, opts CaptureOptions, input []string) (*audioPipeline, error) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, ErrNoCaptureTool
	}
	spec := ffmpegAudioSpec(ffmpegPath, input, opts.Audio, "ffmpeg-opus", "")
	return startAudioCommand(ctx, spec, opts)
}

func startAudioCommand(ctx context.Context, spec audioCommandSpec, opts CaptureOptions) (*audioPipeline, error) {
	if spec.binPath == "" {
		return nil, ErrNoCaptureTool
	}

	runCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(runCtx, spec.binPath, spec.args...)
	cmd.SysProcAttr = spec.sysProcAttr
	var source *exec.Cmd
	if spec.pcmSource != nil {
		input, output, err := os.Pipe()
		if err != nil {
			cancel()
			return nil, err
		}
		defer input.Close()
		defer output.Close()
		source = spec.pcmSource(runCtx)
		source.Stdout = output
		cmd.Stdin = input
		cmd.SysProcAttr = source.SysProcAttr
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	cmd.Stderr = io.Discard

	// Cold encoder launch can take seconds on Windows, so start the encoder before opening loopback to avoid queuing stale audio.
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	if source != nil {
		if err := source.Start(); err != nil {
			cancel()
			_ = cmd.Wait()
			return nil, err
		}
	}

	p := &audioPipeline{cmd: cmd, cancel: cancel, done: make(chan struct{})}

	go func() {
		defer close(p.done)
		defer func() { _ = cmd.Wait() }()
		if source != nil {
			defer func() { _ = source.Wait() }()
		}
		defer cancel()

		reader, rErr := NewOggReader(stdout)
		if rErr != nil {
			return
		}
		for {
			select {
			case <-runCtx.Done():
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
				duration = opusFrameDuration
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

const (
	audioRestartDelay = 2 * time.Second
	audioRestartLimit = 5
)

func superviseAudio(ctx context.Context, delay time.Duration, run func() (started bool)) {
	for failures := 0; failures < audioRestartLimit; failures++ {
		began := time.Now()
		if !run() || ctx.Err() != nil {
			return
		}
		if time.Since(began) > time.Minute {
			failures = 0
		}
		sleepContext(ctx, delay)
		if ctx.Err() != nil {
			return
		}
	}
}

func startCaptureAudio(ctx, runCtx context.Context, opts CaptureOptions) <-chan struct{} {
	done := make(chan struct{})
	if !opts.Audio.Enabled || opts.OnAudioFrame == nil {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		audioCtx, cancel := context.WithCancel(runCtx)
		defer cancel()
		stopWatch := context.AfterFunc(ctx, cancel)
		defer stopWatch()

		superviseAudio(audioCtx, audioRestartDelay, func() bool {
			p, exclusion := startPlatformAudio(audioCtx, opts)
			if p != nil {
				p.runUntilStopped(audioCtx, exclusion)
			}
			return p != nil
		})
	}()
	return done
}

func (p *audioPipeline) runUntilStopped(ctx context.Context, exclusion audioExclusion) {
	var refresh <-chan time.Time
	if exclusion != nil {
		defer exclusion.restore(context.Background())
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		refresh = ticker.C
	}
	defer p.stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.done:
			return
		case <-refresh:
			exclusion.reapply(ctx)
		}
	}
}
