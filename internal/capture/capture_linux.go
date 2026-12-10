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
	mu            sync.Mutex
	running       bool
	cancel        context.CancelFunc
	cmd           *exec.Cmd
	done          chan struct{}
	portal        *waylandPortalSession
	restoreToken  string
	lastDisplayID string
	showCursor    bool
	lastOpts      *CaptureOptions
	audio         *audioPipeline
	exclusion     audioExclusion
}

// NewPlatformCapturer returns the Linux PipeWire/X11/VAAPI capturer.
func NewPlatformCapturer() Capturer {
	return &LinuxCapturer{
		restoreToken: loadWaylandRestoreToken(),
		showCursor:   true,
	}
}

func (c *LinuxCapturer) BackendName() string { return "linux-pipewire-vaapi" }

// Capabilities inspects the host Linux display server, hardware render nodes,
// and PipeWire availability.
func (c *LinuxCapturer) Capabilities(ctx context.Context) CaptureCapabilities {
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
	_, waylandReady := waylandPipeWireReady()
	if ffmpegErr == nil || waylandReady {
		encoders = append(encoders, "software-vp8")
	}

	captureReady := ffmpegErr == nil
	hint := ""
	switch {
	case displayServer == "wayland" && waylandReady:
		captureReady = true
		hint = "Wayland ScreenCast Portal + PipeWire capture ready."
	case displayServer == "wayland" && !waylandReady:
		captureReady = ffmpegErr == nil
		hint = "Install gstreamer1.0-pipewire, gstreamer1.0-plugins-good, and gstreamer1.0-libav for native Wayland capture (or use browser Share Screen)."
	case ffmpegErr != nil:
		hint = "Install ffmpeg (and PipeWire/VAAPI drivers) to enable live Linux screen capture."
	case displayServer == "headless":
		hint = "No active X11/Wayland session detected; headless VP8 diagnostic stream is available."
	}

	audioBackend, audioReady := probePlatformAudio(ctx)

	return CaptureCapabilities{
		Backend:            c.BackendName(),
		DisplayServer:      displayServer,
		HardwareEncoders:   encoders,
		AudioBackend:       audioBackend,
		AudioReady:         audioReady,
		AudioExclusionMode: "pipewire-node-exclude",
		ExcludedPID:        os.Getpid(),
		CaptureReady:       captureReady,
		PermissionsHint:    hint,
	}
}

// ListDisplays enumerates active displays via GNOME Mutter DisplayConfig (on
// Wayland), xrandr, or DRM sysfs, falling back cleanly to a virtual 1080p
// display on headless Linux servers.
func (c *LinuxCapturer) ListDisplays(ctx context.Context) ([]DisplayInfo, error) {
	if strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "" {
		if displays, err := listMutterDisplays(ctx); err == nil && len(displays) > 0 {
			return displays, nil
		}
	}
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

// Start launches a realtime VP8 IVF capture pipeline:
//   - On Wayland (WAYLAND_DISPLAY set, !AllowTestPattern): negotiates an XDG
//     Desktop Portal ScreenCast session over D-Bus and streams PipeWire frames
//     through gst-launch-1.0 (pipewiresrc -> vp8enc -> avmux_ivf -> stdout).
//   - On X11 (DISPLAY set): streams x11grab through ffmpeg libvpx IVF.
//   - On headless hosts with AllowTestPattern=true: streams a low-CPU smptebars
//     VP8 diagnostic signal.
func (c *LinuxCapturer) Start(ctx context.Context, opts CaptureOptions) error {
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return nil
	}
	prevRestoreToken := c.restoreToken
	if prevRestoreToken == "" {
		prevRestoreToken = loadWaylandRestoreToken()
	}
	prevDisplayID := c.lastDisplayID
	showCursor := opts.ShowCursorEnabled()
	c.mu.Unlock()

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
	if opts.ResetPortalToken || (prevDisplayID != "" && prevDisplayID != displayID) {
		prevRestoreToken = ""
		if opts.ResetPortalToken {
			saveWaylandRestoreToken("")
		}
	}

	waylandDisplay := strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY"))
	x11Display := strings.TrimSpace(os.Getenv("DISPLAY"))

	var (
		binPath       string
		args          []string
		extraFiles    []*os.File
		portalSession *waylandPortalSession
		activeCodec   = "vp8"
	)

	reqCodec := strings.ToLower(strings.TrimSpace(opts.Codec))
	if waylandDisplay != "" && !opts.AllowTestPattern {
		gstPath, ok := waylandPipeWireReady()
		if !ok {
			return errors.New("Wayland capture requires gst-launch-1.0 with pipewiresrc, vp8enc, and avmux_ivf (or use Share Screen in the browser)")
		}
		var (
			ps   *waylandPortalSession
			pErr error
		)
		// Prefer zero-dialog GNOME Mutter direct full-screen ScreenCast first so
		// direct remote access shares full screen immediately without popping up
		// the Wayland "Share Screen" chooser. Fall back to XDG Desktop Portal on
		// non-GNOME compositors (KDE, Sway, Hyprland) or restricted sandboxes.
		if !opts.ResetPortalToken {
			ps, pErr = openMutterScreenCast(ctx, displayID, showCursor)
		}
		if ps == nil {
			ps, pErr = openWaylandScreenCastPortal(ctx, prevRestoreToken, showCursor)
			if pErr != nil && prevRestoreToken != "" && !strings.Contains(strings.ToLower(pErr.Error()), "cancelled") {
				// Saved restore token became invalid (e.g. monitor layout changed); clear and retry once cleanly.
				saveWaylandRestoreToken("")
				ps, pErr = openWaylandScreenCastPortal(ctx, "", showCursor)
			}
		}
		if pErr != nil {
			return pErr
		}
		portalSession = ps
		binPath = gstPath
		pipewireFD := -1
		if ps.pwFile != nil {
			// cmd.ExtraFiles[0] is inherited by the child process as file descriptor 3.
			pipewireFD = 3
			extraFiles = []*os.File{ps.pwFile}
		}
		// Prefer H.264 (hardware VAAPI/NVENC or ultrafast zerolatency x264enc)
		// because browsers & Apple Silicon WKWebView decode H.264 on dedicated
		// hardware silicon with minimal latency; fall back to VP8 otherwise.
		if gstH264, _ := waylandH264GstEncoder(); gstH264 != "" && (reqCodec == "h264" || reqCodec == "" || reqCodec == "auto") {
			activeCodec = "h264"
			args = buildWaylandH264GstArgs(ps.nodeID, pipewireFD, fps, bitrateKbps, gstH264, ps.width, ps.height)
		} else {
			activeCodec = "vp8"
			args = buildWaylandGstArgs(ps.nodeID, pipewireFD, fps, bitrateKbps, ps.width, ps.height)
		}
	} else {
		ffmpegPath, err := exec.LookPath("ffmpeg")
		if err != nil {
			return ErrNoCaptureTool
		}
		if x11Display == "" && !opts.AllowTestPattern {
			return errors.New("no active DISPLAY for X11 capture (pass allow_test_pattern=true for headless VP8 stream)")
		}
		var targetDisplay *DisplayInfo
		if x11Display != "" && !opts.AllowTestPattern {
			if displays, lErr := c.ListDisplays(ctx); lErr == nil {
				if matched, found := FindDisplayByID(displays, displayID); found {
					targetDisplay = &matched
				}
			}
		}
		hwEnc := detectLinuxH264FFmpegEncoder()
		if reqCodec == "h264" || ((reqCodec == "" || reqCodec == "auto") && !opts.AllowTestPattern && (hwEnc == "h264_vaapi" || hwEnc == "h264_nvenc")) {
			if hwEnc == "" {
				hwEnc = "libx264"
			}
			activeCodec = "h264"
			args = buildLinuxH264FFmpegArgs(x11Display, targetDisplay, fps, bitrateKbps, hwEnc, opts.AllowTestPattern, showCursor)
		} else {
			activeCodec = "vp8"
			args = buildLinuxFFmpegArgs(x11Display, targetDisplay, fps, bitrateKbps, opts.AllowTestPattern, showCursor)
		}
		binPath = ffmpegPath
	}

	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		portalSession.Close()
		return nil
	}

	runCtx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(runCtx, binPath, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if len(extraFiles) > 0 {
		cmd.ExtraFiles = extraFiles
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		c.mu.Unlock()
		portalSession.Close()
		return fmt.Errorf("capture stdout pipe: %w", err)
	}
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		cancel()
		c.mu.Unlock()
		portalSession.Close()
		return fmt.Errorf("start capture pipeline: %w", err)
	}
	// Parent no longer needs its copy of the PipeWire remote FD once inherited by gst-launch-1.0.
	if portalSession != nil {
		if portalSession.pwFile != nil {
			_ = portalSession.pwFile.Close()
			portalSession.pwFile = nil
		}
		if portalSession.restoreToken != "" {
			c.restoreToken = portalSession.restoreToken
			saveWaylandRestoreToken(portalSession.restoreToken)
		}
	}

	optsCopy := opts
	optsCopy.ResetPortalToken = false
	sc := showCursor
	optsCopy.ShowCursor = &sc

	done := make(chan struct{})
	c.running = true
	c.cancel = cancel
	c.cmd = cmd
	c.done = done
	c.portal = portalSession
	c.lastDisplayID = displayID
	c.showCursor = showCursor
	c.lastOpts = &optsCopy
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
			portal := c.portal
			audioProc := c.audio
			exclusion := c.exclusion
			c.portal = nil
			c.audio = nil
			c.exclusion = nil
			c.mu.Unlock()
			portal.Close()
			audioProc.stop()
			if exclusion != nil {
				exclusion.restore(context.Background())
			}
		}()

		if activeCodec == "h264" {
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
				frame, fErr := reader.NextFrame(displayID, frameDuration)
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
	portal := c.portal
	audioProc := c.audio
	exclusion := c.exclusion
	c.portal = nil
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

	portal.Close()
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

// SetShowCursor updates whether the Linux host OS cursor is embedded in the
// captured video stream. When capture is already running with a different
// cursor mode, it seamlessly restarts using the persisted Wayland restore token
// (zero picker dialog) or X11 -draw_mouse flag.
func (c *LinuxCapturer) SetShowCursor(show bool) error {
	c.mu.Lock()
	if !c.running || c.lastOpts == nil {
		c.showCursor = show
		c.mu.Unlock()
		return nil
	}
	if c.showCursor == show {
		c.mu.Unlock()
		return nil
	}
	// On Wayland, only restart automatically when using zero-dialog Mutter or a
	// saved restore_token so toggling cursor visibility never interrupts the host
	// with a picker dialog.
	isMutter := c.portal != nil && c.portal.isMutter
	if strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "" && !c.lastOpts.AllowTestPattern && !isMutter && strings.TrimSpace(c.restoreToken) == "" {
		c.showCursor = show
		c.mu.Unlock()
		return nil
	}
	nextOpts := *c.lastOpts
	sc := show
	nextOpts.ShowCursor = &sc
	nextOpts.ResetPortalToken = false
	c.mu.Unlock()

	_ = c.Stop()
	return c.Start(context.Background(), nextOpts)
}

func buildLinuxFFmpegArgs(x11Display string, target *DisplayInfo, fps, bitrateKbps int, allowTestPattern, showCursor bool) []string {
	var args []string
	if x11Display != "" && !allowTestPattern {
		inputSpec := x11Display
		drawMouse := "1"
		if !showCursor {
			drawMouse = "0"
		}
		args = append(args,
			"-hide_banner", "-loglevel", "error",
			"-f", "x11grab",
			"-draw_mouse", drawMouse,
			"-framerate", strconv.Itoa(fps),
		)
		if target != nil && target.Width > 0 && target.Height > 0 {
			args = append(args, "-video_size", fmt.Sprintf("%dx%d", target.Width, target.Height))
			inputSpec = fmt.Sprintf("%s+%d,%d", x11Display, target.X, target.Y)
		}
		args = append(args, "-i", inputSpec)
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

func detectLinuxH264FFmpegEncoder() string {
	if f, err := os.OpenFile("/dev/dri/renderD128", os.O_RDWR, 0); err == nil {
		_ = f.Close()
		return "h264_vaapi"
	}
	if _, err := os.Stat("/dev/nvidia0"); err == nil {
		return "h264_nvenc"
	}
	return "libx264"
}

func buildLinuxH264FFmpegArgs(x11Display string, target *DisplayInfo, fps, bitrateKbps int, encoder string, allowTestPattern, showCursor bool) []string {
	args := []string{"-hide_banner", "-loglevel", "error"}
	if encoder == "h264_vaapi" {
		args = append(args, "-vaapi_device", "/dev/dri/renderD128")
	}
	if x11Display != "" && !allowTestPattern {
		inputSpec := x11Display
		drawMouse := "1"
		if !showCursor {
			drawMouse = "0"
		}
		args = append(args, "-f", "x11grab", "-draw_mouse", drawMouse, "-framerate", strconv.Itoa(fps))
		if target != nil && target.Width > 0 && target.Height > 0 {
			args = append(args, "-video_size", fmt.Sprintf("%dx%d", target.Width, target.Height))
			inputSpec = fmt.Sprintf("%s+%d,%d", x11Display, target.X, target.Y)
		}
		args = append(args, "-i", inputSpec)
	} else {
		patternFPS := fps
		if patternFPS > 15 {
			patternFPS = 15
		}
		args = append(args,
			"-re", "-f", "lavfi",
			"-i", fmt.Sprintf("smptebars=size=960x540:rate=%d", patternFPS),
		)
	}

	switch encoder {
	case "h264_vaapi":
		args = append(args,
			"-vf", "format=nv12,hwupload",
			"-c:v", "h264_vaapi",
			"-profile:v", "constrained_baseline",
		)
	case "h264_nvenc":
		args = append(args,
			"-c:v", "h264_nvenc",
			"-preset", "p1",
			"-tune", "ull",
			"-profile:v", "baseline",
		)
	default:
		args = append(args,
			"-c:v", "libx264",
			"-preset", "ultrafast",
			"-tune", "zerolatency",
			"-profile:v", "baseline",
			"-pix_fmt", "yuv420p",
		)
	}
	args = append(args,
		"-b:v", fmt.Sprintf("%dk", bitrateKbps),
		"-g", strconv.Itoa(fps*2),
		"-f", "h264",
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
	nextX := 0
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
			X:       nextX,
			Y:       0,
			Width:   w,
			Height:  h,
			Scale:   1.0,
			Primary: idx == 0,
		})
		nextX += w
		idx++
	}
	return out
}
