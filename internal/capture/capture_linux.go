//go:build linux

package capture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// LinuxCapturer captures displays on Linux (X11/Wayland/headless test pattern)
// using ffmpeg VP8/VAAPI IVF piping and computes PipeWire node exclusion plans
// so TailAssist's own Meet playback never echoes into desktop audio.
type LinuxCapturer struct {
	mu        sync.Mutex
	running   bool
	cancel    context.CancelFunc
	cmd       *exec.Cmd
	done      chan struct{}
	audio     *audioPipeline
	exclusion audioExclusion
}

// NewPlatformCapturer returns the Linux PipeWire/X11/VAAPI capturer.
func NewPlatformCapturer() Capturer {
	return &LinuxCapturer{}
}

func (c *LinuxCapturer) BackendName() string { return "linux-pipewire-vaapi" }

// Capabilities inspects the host Linux display server, hardware render nodes,
// and PipeWire availability.
func (c *LinuxCapturer) Capabilities(_ context.Context) CaptureCapabilities {
	displayServer := "headless"
	switch {
	case strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "":
		displayServer = "wayland"
	case strings.TrimSpace(os.Getenv("DISPLAY")) != "":
		displayServer = "x11"
	}

	var encoders []string
	if _, err := os.Stat("/dev/dri/renderD128"); err == nil {
		encoders = append(encoders, "vaapi")
	}
	if _, err := os.Stat("/dev/nvidia0"); err == nil {
		encoders = append(encoders, "nvenc")
	}
	_, ffmpegErr := exec.LookPath("ffmpeg")
	if ffmpegErr == nil {
		encoders = append(encoders, "software-vp8")
	}

	hint := ""
	if ffmpegErr != nil {
		hint = "Install ffmpeg (and PipeWire/VAAPI drivers) to enable live Linux screen capture."
	} else if displayServer == "headless" {
		hint = "No active X11/Wayland session detected; headless VP8 diagnostic stream is available."
	}

	return CaptureCapabilities{
		Backend:            c.BackendName(),
		DisplayServer:      displayServer,
		HardwareEncoders:   encoders,
		AudioExclusionMode: "pipewire-node-exclude",
		ExcludedPID:        os.Getpid(),
		CaptureReady:       ffmpegErr == nil,
		PermissionsHint:    hint,
	}
}

// ListDisplays enumerates active displays via xrandr or DRM sysfs, falling back
// cleanly to a virtual 1080p display on headless Linux servers.
func (c *LinuxCapturer) ListDisplays(ctx context.Context) ([]DisplayInfo, error) {
	if strings.TrimSpace(os.Getenv("DISPLAY")) != "" {
		if xrandrPath, err := exec.LookPath("xrandr"); err == nil {
			cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			out, runErr := exec.CommandContext(cmdCtx, xrandrPath, "--query").Output()
			cancel()
			if runErr == nil {
				if displays := ParseXrandrOutput(string(out)); len(displays) > 0 {
					return displays, nil
				}
			}
		}
	}

	if displays := probeDRMDisplays(); len(displays) > 0 {
		return displays, nil
	}

	return []DisplayInfo{{
		ID:      "display-0",
		Name:    "Virtual Display (Headless)",
		Width:   1280,
		Height:  720,
		Scale:   1.0,
		Primary: true,
	}}, nil
}

// BuildAudioExclusion inspects the local PipeWire graph to exclude TailAssist's
// own playback nodes from system audio loopback capture.
func (c *LinuxCapturer) BuildAudioExclusion(ctx context.Context, cfg AudioCaptureConfig) AudioExclusionPlan {
	pids := NormalizedExcludedPIDs(cfg)
	plan := AudioExclusionPlan{
		Mode:         "pipewire-node-exclude",
		ExcludedPIDs: pids,
	}
	if len(pids) == 0 {
		return plan
	}
	if pwCli, err := exec.LookPath("pw-cli"); err == nil {
		cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		out, runErr := exec.CommandContext(cmdCtx, pwCli, "ls", "Node").Output()
		cancel()
		if runErr == nil {
			nodes := ParsePipeWireNodes(string(out))
			plan.ExcludedNodeIDs = FilterExcludedPipeWireNodeIDs(nodes, pids)
		}
	}
	return plan
}

// Start launches an ffmpeg VP8 IVF capture pipeline (x11grab when $DISPLAY is set,
// or low-CPU diagnostic VP8 test pattern when AllowTestPattern is true on headless hosts)
// and streams encoded VP8 VideoFrames into opts.OnVideoFrame.
func (c *LinuxCapturer) Start(ctx context.Context, opts CaptureOptions) error {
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
	if fps > 60 {
		fps = 60
	}
	bitrateKbps := opts.BitrateKbps
	if bitrateKbps <= 0 {
		bitrateKbps = 2500
	}
	displayID := opts.DisplayID
	if displayID == "" {
		displayID = "display-0"
	}

	x11Display := strings.TrimSpace(os.Getenv("DISPLAY"))
	if x11Display == "" && !opts.AllowTestPattern {
		c.mu.Unlock()
		return errors.New("no active DISPLAY for X11 capture (pass allow_test_pattern=true for headless VP8 stream)")
	}

	runCtx, cancel := context.WithCancel(context.Background())
	args := buildLinuxFFmpegArgs(x11Display, fps, bitrateKbps, opts.AllowTestPattern)
	cmd := exec.CommandContext(runCtx, ffmpegPath, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		c.mu.Unlock()
		return fmt.Errorf("ffmpeg stdout pipe: %w", err)
	}
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		cancel()
		c.mu.Unlock()
		return fmt.Errorf("start ffmpeg capture: %w", err)
	}

	done := make(chan struct{})
	c.running = true
	c.cancel = cancel
	c.cmd = cmd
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

	frameDuration := time.Second / time.Duration(fps)
	go func() {
		defer close(done)
		defer func() {
			_ = cmd.Wait()
			c.mu.Lock()
			c.running = false
			c.cancel = nil
			c.cmd = nil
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
			frame, fErr := reader.NextFrame(displayID, frameDuration)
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

// Stop terminates any running screen capture subprocess cleanly, including its
// entire process group so ffmpeg can never linger in the background.
func (c *LinuxCapturer) Stop() error {
	c.mu.Lock()
	cancel := c.cancel
	cmd := c.cmd
	done := c.done
	audioProc := c.audio
	exclusion := c.exclusion
	c.audio = nil
	c.exclusion = nil
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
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

// IsRunning reports whether screen capture is actively streaming frames.
func (c *LinuxCapturer) IsRunning() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}

func buildLinuxFFmpegArgs(x11Display string, fps, bitrateKbps int, allowTestPattern bool) []string {
	var args []string
	if x11Display != "" {
		args = append(args,
			"-hide_banner", "-loglevel", "error",
			"-f", "x11grab",
			"-framerate", strconv.Itoa(fps),
			"-i", x11Display,
		)
	} else if allowTestPattern {
		patternFPS := fps
		if patternFPS > 15 {
			patternFPS = 15
		}
		args = append(args,
			"-hide_banner", "-loglevel", "error",
			"-re",
			"-f", "lavfi",
			"-i", fmt.Sprintf("smptebars=size=960x540:rate=%d", patternFPS),
		)
	}
	args = append(args,
		"-c:v", "libvpx",
		"-threads", "2",
		"-deadline", "realtime",
		"-cpu-used", "12",
		"-lag-in-frames", "0",
		"-error-resilient", "1",
		"-b:v", fmt.Sprintf("%dk", bitrateKbps),
		"-g", strconv.Itoa(fps*2),
		"-f", "ivf",
		"pipe:1",
	)
	return args
}

func probeDRMDisplays() []DisplayInfo {
	matches, err := filepath.Glob("/sys/class/drm/card*-*/status")
	if err != nil || len(matches) == 0 {
		return nil
	}
	var out []DisplayInfo
	idx := 0
	for _, statusPath := range matches {
		rawStatus, err := os.ReadFile(statusPath)
		if err != nil || strings.TrimSpace(string(rawStatus)) != "connected" {
			continue
		}
		dir := filepath.Dir(statusPath)
		name := filepath.Base(dir)
		w, h := 1920, 1080
		if modes, err := os.ReadFile(filepath.Join(dir, "modes")); err == nil {
			first := strings.TrimSpace(strings.Split(string(modes), "\n")[0])
			if parts := strings.Split(first, "x"); len(parts) == 2 {
				if pw, err := strconv.Atoi(parts[0]); err == nil && pw > 0 {
					w = pw
				}
				if ph, err := strconv.Atoi(strings.TrimRight(parts[1], "ip")); err == nil && ph > 0 {
					h = ph
				}
			}
		}
		out = append(out, DisplayInfo{
			ID:      fmt.Sprintf("display-%d", idx),
			Name:    name,
			Width:   w,
			Height:  h,
			Scale:   1.0,
			Primary: idx == 0,
		})
		idx++
	}
	return out
}
