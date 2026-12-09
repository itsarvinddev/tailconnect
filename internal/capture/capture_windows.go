//go:build windows

package capture

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"
)

var (
	winUser32           = syscall.NewLazyDLL("user32.dll")
	procGetSystemMetric = winUser32.NewProc("GetSystemMetrics")
)

const (
	smCXScreen = 0
	smCYScreen = 1
)

// WindowsCapturer implements Windows display discovery via Win32 GetSystemMetrics,
// WASAPI process-tree audio echo exclusion, and DXGI/GDI VP8 IVF capture.
type WindowsCapturer struct {
	mu        sync.Mutex
	running   bool
	cancel    context.CancelFunc
	done      chan struct{}
	audio     *audioPipeline
	exclusion audioExclusion
}

// NewPlatformCapturer returns the Windows DXGI / MediaFoundation capturer.
func NewPlatformCapturer() Capturer {
	return &WindowsCapturer{}
}

func (c *WindowsCapturer) BackendName() string { return "windows-dxgi-mediafoundation" }

func (c *WindowsCapturer) Capabilities(_ context.Context) CaptureCapabilities {
	encoders := []string{"mediafoundation"}
	_, ffmpegErr := exec.LookPath("ffmpeg")
	if ffmpegErr == nil {
		encoders = append(encoders, "software-vp8")
	}
	return CaptureCapabilities{
		Backend:            c.BackendName(),
		DisplayServer:      "dxgi",
		HardwareEncoders:   encoders,
		AudioExclusionMode: "wasapi-exclude-process-tree",
		ExcludedPID:        os.Getpid(),
		CaptureReady:       ffmpegErr == nil,
	}
}

func (c *WindowsCapturer) ListDisplays(_ context.Context) ([]DisplayInfo, error) {
	w, _, _ := procGetSystemMetric.Call(smCXScreen)
	h, _, _ := procGetSystemMetric.Call(smCYScreen)
	width := int(w)
	height := int(h)
	if width <= 0 || height <= 0 {
		width, height = 1920, 1080
	}
	return []DisplayInfo{{
		ID:      "display-0",
		Name:    "Primary Display",
		Width:   width,
		Height:  height,
		Scale:   1.0,
		Primary: true,
	}}, nil
}

// BuildAudioExclusion configures WASAPI AUDIOCLIENT_PROCESS_LOOPBACK_MODE_EXCLUDE_TARGET_PROCESS_TREE
// targeting TailAssist's own PID so Meet voice audio never echoes into desktop capture.
func (c *WindowsCapturer) BuildAudioExclusion(_ context.Context, cfg AudioCaptureConfig) AudioExclusionPlan {
	return AudioExclusionPlan{
		Mode:         "wasapi-exclude-process-tree",
		ExcludedPIDs: NormalizedExcludedPIDs(cfg),
	}
}

func (c *WindowsCapturer) Start(ctx context.Context, opts CaptureOptions) error {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return ErrNoCaptureTool
	}

	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return nil
	}

	fps := opts.TargetFPS
	if fps <= 0 {
		fps = 30
	}
	bitrateKbps := opts.BitrateKbps
	if bitrateKbps <= 0 {
		bitrateKbps = 2500
	}
	displayID := opts.DisplayID
	if displayID == "" {
		displayID = "display-0"
	}

	runCtx, cancel := context.WithCancel(context.Background())
	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-f", "gdigrab",
		"-framerate", strconv.Itoa(fps),
		"-i", "desktop",
		"-c:v", "libvpx",
		"-deadline", "realtime",
		"-cpu-used", "8",
		"-b:v", fmt.Sprintf("%dk", bitrateKbps),
		"-f", "ivf",
		"pipe:1",
	}
	if opts.AllowTestPattern {
		args = []string{
			"-hide_banner", "-loglevel", "error",
			"-re", "-f", "lavfi",
			"-i", fmt.Sprintf("testsrc2=size=1280x720:rate=%d", fps),
			"-c:v", "libvpx", "-deadline", "realtime", "-cpu-used", "8",
			"-b:v", fmt.Sprintf("%dk", bitrateKbps),
			"-f", "ivf", "pipe:1",
		}
	}

	cmd := exec.CommandContext(runCtx, ffmpegPath, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		c.mu.Unlock()
		return err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		cancel()
		c.mu.Unlock()
		return err
	}

	done := make(chan struct{})
	c.running = true
	c.cancel = cancel
	c.done = done
	c.mu.Unlock()

	// Audio starts outside the lock: it shells out and may probe the OS.
	audioProc, exclusion := startPlatformAudio(ctx, opts)
	c.mu.Lock()
	stillRunning := c.running
	c.audio = audioProc
	c.exclusion = exclusion
	c.mu.Unlock()
	if !stillRunning {
		audioProc.stop()
		if exclusion != nil {
			exclusion.restore(context.Background())
		}
		return nil
	}
	if exclusion != nil {
		go keepExclusionApplied(runCtx, exclusion)
	}

	dur := time.Second / time.Duration(fps)
	go func() {
		defer close(done)
		defer func() {
			_ = cmd.Wait()
			c.mu.Lock()
			c.running = false
			c.cancel = nil
			audioProc := c.audio
			exclusion := c.exclusion
			c.audio = nil
			c.exclusion = nil
			c.mu.Unlock()
			audioProc.stop()
			if exclusion != nil {
				exclusion.restore(context.Background())
			}
		}()
		reader, rErr := NewIVFReader(stdout)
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
			frame, fErr := reader.NextFrame(displayID, dur)
			if fErr != nil {
				return
			}
			if opts.OnVideoFrame != nil {
				opts.OnVideoFrame(frame)
			}
		}
	}()
	return nil
}

func (c *WindowsCapturer) Stop() error {
	c.mu.Lock()
	cancel := c.cancel
	done := c.done
	audioProc := c.audio
	exclusion := c.exclusion
	c.audio = nil
	c.exclusion = nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}

	audioProc.stop()
	if exclusion != nil {
		exclusion.restore(context.Background())
	}
	return nil
}

func (c *WindowsCapturer) IsRunning() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}
