//go:build darwin

package capture

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DarwinCapturer implements macOS display discovery, ScreenCaptureKit per-app
// audio exclusion metadata (exceptingApplications), and AVFoundation/VP8 capture.
type DarwinCapturer struct {
	mu        sync.Mutex
	running   bool
	cancel    context.CancelFunc
	done      chan struct{}
	audio     *audioPipeline
	exclusion audioExclusion
}

// NewPlatformCapturer returns the macOS ScreenCaptureKit / VideoToolbox capturer.
func NewPlatformCapturer() Capturer {
	return &DarwinCapturer{}
}

func (c *DarwinCapturer) BackendName() string { return "darwin-screencapturekit-videotoolbox" }

// resolveDarwinBinary finds a macOS binary on PATH first, then checks standard
// macOS system and Homebrew install locations so GUI .app bundles (whose
// LaunchServices PATH omits /opt/homebrew/bin and sometimes /usr/sbin) still
// discover ffmpeg and system_profiler reliably.
func resolveDarwinBinary(name string, fallbacks ...string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	for _, candidate := range fallbacks {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}

func resolveDarwinFFmpeg() (string, error) {
	return resolveDarwinBinary("ffmpeg", "/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg")
}

func (c *DarwinCapturer) Capabilities(ctx context.Context) CaptureCapabilities {
	encoders := []string{"videotoolbox"}
	_, ffmpegErr := resolveDarwinFFmpeg()
	if ffmpegErr == nil {
		encoders = append(encoders, "software-vp8")
	}
	audioBackend, audioReady := probePlatformAudio(ctx)
	return CaptureCapabilities{
		Backend:            c.BackendName(),
		DisplayServer:      "quartz",
		HardwareEncoders:   encoders,
		AudioBackend:       audioBackend,
		AudioReady:         audioReady,
		AudioExclusionMode: "screencapturekit-excepting-apps",
		ExcludedPID:        os.Getpid(),
		CaptureReady:       ffmpegErr == nil,
		PermissionsHint:    "Grant Screen Recording permission in macOS System Settings -> Privacy & Security.",
	}
}

func (c *DarwinCapturer) ListDisplays(ctx context.Context) ([]DisplayInfo, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	profilerPath, err := resolveDarwinBinary("system_profiler", "/usr/sbin/system_profiler")
	if err == nil {
		if out, runErr := exec.CommandContext(cmdCtx, profilerPath, "SPDisplaysDataType", "-json").Output(); runErr == nil {
			if displays := ParseDarwinDisplaysJSON(out); len(displays) > 0 {
				return displays, nil
			}
		}
	}
	return []DisplayInfo{{
		ID:      "display-0",
		Name:    "Built-in Display",
		Width:   1920,
		Height:  1080,
		Scale:   2.0,
		Primary: true,
	}}, nil
}

// BuildAudioExclusion configures ScreenCaptureKit SCContentFilter exceptingApplications
// to omit TailAssist's own bundle ID and PID from desktop audio capture.
func (c *DarwinCapturer) BuildAudioExclusion(_ context.Context, cfg AudioCaptureConfig) AudioExclusionPlan {
	plan := AudioExclusionPlan{
		Mode:         "screencapturekit-excepting-apps",
		ExcludedPIDs: NormalizedExcludedPIDs(cfg),
	}
	if cfg.ExcludeSelfAudio {
		plan.ExcludedBundles = []string{"dev.tailassist.desktop", "dev.tailassist.agent"}
	}
	return plan
}

func (c *DarwinCapturer) Start(ctx context.Context, opts CaptureOptions) error {
	ffmpegPath, err := resolveDarwinFFmpeg()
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

	screenDevice := resolveAVFoundationScreenIndex(ctx, ffmpegPath, displayID)
	reqCodec := strings.ToLower(strings.TrimSpace(opts.Codec))
	useH264 := reqCodec == "h264" || ((reqCodec == "" || reqCodec == "auto") && !opts.AllowTestPattern)

	runCtx, cancel := context.WithCancel(context.Background())
	args := []string{"-hide_banner", "-loglevel", "error"}
	if opts.AllowTestPattern {
		args = append(args, "-re", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=1280x720:rate=%d", fps))
	} else {
		args = append(args,
			"-f", "avfoundation",
			"-framerate", strconv.Itoa(fps),
			"-capture_cursor", "1",
			"-i", screenDevice+":none",
		)
	}
	if useH264 {
		args = append(args,
			"-c:v", "h264_videotoolbox",
			"-realtime", "true",
			"-profile:v", "baseline",
			"-pix_fmt", "nv12",
			"-b:v", fmt.Sprintf("%dk", bitrateKbps),
			"-g", strconv.Itoa(fps*2),
			"-f", "h264",
			"pipe:1",
		)
	} else {
		args = append(args,
			"-c:v", "libvpx",
			"-deadline", "realtime",
			"-cpu-used", "8",
			"-b:v", fmt.Sprintf("%dk", bitrateKbps),
			"-f", "ivf",
			"pipe:1",
		)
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
		if useH264 {
			reader := NewH264Reader(stdout)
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
		}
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

func (c *DarwinCapturer) Stop() error {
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

func (c *DarwinCapturer) IsRunning() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}

func resolveAVFoundationScreenIndex(ctx context.Context, ffmpegPath, displayID string) string {
	idx := 0
	if suffix, ok := strings.CutPrefix(strings.TrimSpace(displayID), "display-"); ok {
		if parsed, err := strconv.Atoi(suffix); err == nil && parsed >= 0 {
			idx = parsed
		}
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(cmdCtx, ffmpegPath, "-hide_banner", "-f", "avfoundation", "-list_devices", "true", "-i", "").CombinedOutput()
	screens := parseAVFoundationScreenDevices(string(out))
	if idx < len(screens) {
		return screens[idx]
	}
	if len(screens) > 0 {
		return screens[0]
	}
	return "1"
}
