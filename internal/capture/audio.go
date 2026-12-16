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
	// Optional raw PCM producer, connected directly to the encoder by an
	// anonymous OS pipe. Both processes share the capture lifetime.
	pcmSource func(context.Context) *exec.Cmd
	// Optional process attributes, e.g. to keep a Windows console hidden.
	sysProcAttr *syscall.SysProcAttr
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
		"-frame_duration", "20",
		"-flush_packets", "1",
		"-f", "ogg",
		"-page_duration", "20000", // one 20 ms Opus frame per page, in microseconds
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
		// Each child inherits only its own end. Close both parent handles
		// after Start (also on failure) so EOF always reaches the encoder.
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

	// A cold encoder launch can take seconds on Windows. Start it before
	// opening loopback to avoid queuing that much stale audio.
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
		defer cancel() // stop both children before Wait, including on a parse error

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

// startCaptureAudio owns the pipeline and exclusion for one video capture
// generation. Keep the probe context alive until the encoder exits or capture
// stops, including on platforms without a playback exclusion to maintain.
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

		p, exclusion := startPlatformAudio(audioCtx, opts)
		if p != nil {
			p.runUntilStopped(audioCtx, exclusion)
		}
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
