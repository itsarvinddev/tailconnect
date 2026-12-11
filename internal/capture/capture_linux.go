//go:build linux

package capture

import (
	"bufio"
	"context"
	"encoding/binary"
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

const linuxMaxFramedBytes = 8 * 1024 * 1024

// LinuxCapturer captures displays on Linux (X11/Wayland/headless test pattern)
// using ffmpeg VP8/VAAPI IVF piping and computes PipeWire node exclusion plans
// so TailAssist's own Meet playback never echoes into desktop audio.
type LinuxCapturer struct {
	mu            sync.Mutex
	starting      bool
	running       bool
	gen           uint64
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

	stdinMu    sync.Mutex
	stdinPipe  io.WriteCloser
	lastKeyReq time.Time
}

var (
	_ KeyframeRequester = (*LinuxCapturer)(nil)
	_ LiveTuner         = (*LinuxCapturer)(nil)
)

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
	_, hasH264VAAPI, hasHEVCVAAPI := waylandFFmpegVAAPIReady()
	hasH264NVENC, hasHEVCNVENC := linuxFFmpegNVENCReady()
	if hasH264VAAPI {
		encoders = append(encoders, "h264_vaapi")
	}
	if hasHEVCVAAPI {
		encoders = append(encoders, "hevc_vaapi")
	}
	if hasH264NVENC {
		encoders = append(encoders, "h264_nvenc")
	}
	if hasHEVCNVENC {
		encoders = append(encoders, "hevc_nvenc")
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
		HEVCSupported:      (hasHEVCVAAPI && (displayServer != "wayland" || waylandPyGstVideoReady())) || (hasHEVCNVENC && displayServer != "wayland"),
		HDRSupported:       false,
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
	if c.running || c.starting {
		c.mu.Unlock()
		return nil
	}
	c.starting = true
	gen := c.gen
	prevRestoreToken := c.restoreToken
	if prevRestoreToken == "" {
		prevRestoreToken = loadWaylandRestoreToken()
	}
	prevDisplayID := c.lastDisplayID
	showCursor := opts.ShowCursorEnabled()
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.starting = false
		c.mu.Unlock()
	}()

	fps := opts.TargetFPS
	if fps <= 0 {
		fps = 60
	}
	if fps > 120 {
		fps = 120
	}
	bitrateKbps := opts.BitrateKbps
	if bitrateKbps <= 0 {
		bitrateKbps = 6000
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
		binPath          string
		args             []string
		extraFiles       []*os.File
		portalSession    *waylandPortalSession
		activeCodec      = "vp8"
		useCtrlStdin     bool
		useFramedPackets bool
	)

	maxW, maxH := opts.EffectiveMaxBounds()
	reqCodec := normalizeCaptureCodec(opts.Codec)
	wantHDR := opts.HDR || reqCodec == "h265_hdr"
	if wantHDR {
		return errors.New("HDR capture requires a verified 10-bit source and color transform; use SDR HEVC on Linux")
	}
	if waylandDisplay != "" && !opts.AllowTestPattern {
		gstPath, ok := waylandPipeWireReady()
		if !ok {
			return errors.New("Wayland capture requires gst-launch-1.0 with pipewiresrc, vp8enc, and avmux_ivf (or use Share Screen in the browser)")
		}
		pyPath, pyOK := waylandPyGstReady()
		ffVAAPI, _, hasHEVCVAAPI := waylandFFmpegVAAPIReady()
		if reqCodec == "h265" && (!pyOK || !waylandPyGstVideoReady() || !hasHEVCVAAPI) {
			return errors.New("Wayland HEVC capture requires Python GStreamer/GstVideo bindings and a working VA-API HEVC GPU (/dev/dri/renderD128)")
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

		// Primary Wayland HEVC path: GStreamer PipeWire -> NV12 -> hardware
		// ffmpeg VA-API (hevc_vaapi Main BT.709).
		wantVAAPICodec := ""
		if reqCodec == "h265" && pyOK && hasHEVCVAAPI {
			wantVAAPICodec = "h265"
		}

		if wantVAAPICodec != "" {
			activeCodec = wantVAAPICodec
			srcW, srcH := ps.width, ps.height
			if srcW <= 0 || srcH <= 0 {
				if displays, lErr := c.ListDisplays(ctx); lErr == nil {
					if matched, found := FindDisplayByID(displays, displayID); found && matched.Width > 0 && matched.Height > 0 {
						srcW, srcH = matched.Width, matched.Height
					}
				}
			}
			primaryPipe, fallbackPipe, outW, outH := buildWaylandVAAPICapturePipelines(ps.nodeID, pipewireFD, fps, srcW, srcH, maxW, maxH)
			binPath = pyPath
			args = []string{
				"-u", "-c", linuxVAAPIRunnerScript,
				primaryPipe, fallbackPipe,
				ffVAAPI, activeCodec,
				strconv.Itoa(outW), strconv.Itoa(outH),
				strconv.Itoa(fps), strconv.Itoa(bitrateKbps),
			}
			useCtrlStdin = true
			useFramedPackets = false
		} else {
			// Fallback Wayland path: GStreamer DMABuf OpenGL scaling -> x264enc High / vp8enc.
			useGL := waylandGLReady() && ps.width > 0 && ps.height > 0
			var fallbackArgs []string
			if gstH264, _ := waylandH264GstEncoder(); gstH264 != "" && (reqCodec == "h264" || reqCodec == "" || reqCodec == "auto") {
				activeCodec = "h264"
				args = buildWaylandH264GstArgsWithGL(ps.nodeID, pipewireFD, fps, bitrateKbps, gstH264, useGL, ps.width, ps.height, maxW, maxH)
				if useGL {
					fallbackArgs = buildWaylandH264GstArgsWithGL(ps.nodeID, pipewireFD, fps, bitrateKbps, gstH264, false, ps.width, ps.height, maxW, maxH)
				}
			} else {
				activeCodec = "vp8"
				args = buildWaylandGstArgsWithGL(ps.nodeID, pipewireFD, fps, bitrateKbps, useGL, ps.width, ps.height, maxW, maxH)
				if useGL {
					fallbackArgs = buildWaylandGstArgsWithGL(ps.nodeID, pipewireFD, fps, bitrateKbps, false, ps.width, ps.height, maxW, maxH)
				}
			}
			if pyOK {
				binPath = pyPath
				primaryPipe := buildWaylandAppsinkPipelineString(args)
				fallbackPipe := ""
				if len(fallbackArgs) > 0 {
					fallbackPipe = buildWaylandAppsinkPipelineString(fallbackArgs)
				}
				args = []string{"-u", "-c", linuxGstRunnerScript, primaryPipe, fallbackPipe, strconv.Itoa(fps)}
				useCtrlStdin = true
				useFramedPackets = true
			}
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
		_, hasH264VAAPI, hasHEVCVAAPI := waylandFFmpegVAAPIReady()
		hasH264NVENC, hasHEVCNVENC := linuxFFmpegNVENCReady()
		hwEnc := selectLinuxX11H264Encoder(hasH264VAAPI, hasH264NVENC)
		if reqCodec == "h265" {
			var (
				encoder string
				lastErr error
			)
			for _, cand := range selectLinuxX11HEVCCandidates(hasHEVCVAAPI, hasHEVCNVENC) {
				if vErr := verifyHEVCEncoderProfile(ctx, ffmpegPath, cand, false); vErr == nil {
					encoder = cand
					break
				} else {
					lastErr = vErr
				}
			}
			if encoder == "" {
				if lastErr != nil {
					return lastErr
				}
				return errors.New("HEVC capture requires a working VA-API or NVENC hardware encoder")
			}
			activeCodec = "h265"
			args = buildLinuxHEVCFFmpegArgs(x11Display, targetDisplay, fps, bitrateKbps, maxW, maxH, encoder, opts.AllowTestPattern, showCursor)
		} else if reqCodec == "h264" || ((reqCodec == "" || reqCodec == "auto") && !opts.AllowTestPattern && (hwEnc == "h264_vaapi" || hwEnc == "h264_nvenc")) {
			if hwEnc == "" {
				hwEnc = "libx264"
			}
			activeCodec = "h264"
			args = buildLinuxH264FFmpegArgs(x11Display, targetDisplay, fps, bitrateKbps, maxW, maxH, hwEnc, opts.AllowTestPattern, showCursor)
		} else {
			activeCodec = "vp8"
			args = buildLinuxFFmpegArgs(x11Display, targetDisplay, fps, bitrateKbps, opts.AllowTestPattern, showCursor)
		}
		binPath = ffmpegPath
	}

	c.mu.Lock()
	if c.running || c.gen != gen {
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
	var stdinPipe io.WriteCloser
	if useCtrlStdin {
		var stdinErr error
		stdinPipe, stdinErr = cmd.StdinPipe()
		if stdinErr != nil {
			cancel()
			c.mu.Unlock()
			portalSession.Close()
			return fmt.Errorf("capture stdin pipe: %w", stdinErr)
		}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		if stdinPipe != nil {
			_ = stdinPipe.Close()
		}
		cancel()
		c.mu.Unlock()
		portalSession.Close()
		return fmt.Errorf("capture stdout pipe: %w", err)
	}
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		if stdinPipe != nil {
			_ = stdinPipe.Close()
		}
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
	c.stdinMu.Lock()
	c.stdinPipe = stdinPipe
	c.stdinMu.Unlock()
	c.mu.Unlock()

	// Start audio asynchronously tied to runCtx so Stop() cancels probing
	// immediately and done is always closed cleanly without stalling.
	audioDone := make(chan struct{})
	go func() {
		defer close(audioDone)
		audioCtx, audioCancel := context.WithCancel(runCtx)
		defer audioCancel()
		stopWatch := context.AfterFunc(ctx, audioCancel)
		defer stopWatch()

		audioProc, exclusion := startPlatformAudio(audioCtx, opts)
		if audioProc == nil && exclusion == nil {
			return
		}
		c.mu.Lock()
		active := c.running && c.done == done && runCtx.Err() == nil
		if active {
			c.audio = audioProc
			c.exclusion = exclusion
		}
		c.mu.Unlock()
		if !active {
			audioProc.stop()
			if exclusion != nil {
				exclusion.restore(context.Background())
			}
			return
		}
		if exclusion != nil {
			keepExclusionApplied(runCtx, exclusion)
		}
	}()

	frameDuration := time.Second / time.Duration(fps)
	go func() {
		defer close(done)
		defer func() {
			cancel()
			_ = cmd.Wait()
			<-audioDone
			c.mu.Lock()
			var (
				portal    *waylandPortalSession
				audioProc *audioPipeline
				exclusion audioExclusion
				sp        io.WriteCloser
			)
			if c.done == done {
				c.running = false
				c.cancel = nil
				c.cmd = nil
				portal = c.portal
				audioProc = c.audio
				exclusion = c.exclusion
				c.portal = nil
				c.audio = nil
				c.exclusion = nil
				c.stdinMu.Lock()
				sp = c.stdinPipe
				c.stdinPipe = nil
				c.stdinMu.Unlock()
			}
			c.mu.Unlock()
			if sp != nil {
				_ = sp.Close()
			}
			portal.Close()
			audioProc.stop()
			if exclusion != nil {
				exclusion.restore(context.Background())
			}
		}()

		if useFramedPackets {
			// Framed Access Unit protocol ([4B lenBE][8B durNsBE][1B flags])
			// delivers every encoded H.264/VP8 frame with zero 1-frame lookahead lag.
			br := bufio.NewReaderSize(stdout, 256*1024)
			var hdr [13]byte
			for {
				select {
				case <-runCtx.Done():
					return
				case <-ctx.Done():
					cancel()
					return
				default:
				}
				if _, rErr := io.ReadFull(br, hdr[:]); rErr != nil {
					return
				}
				frameLen := binary.BigEndian.Uint32(hdr[0:4])
				durNs := binary.BigEndian.Uint64(hdr[4:12])
				flags := hdr[12]
				if frameLen == 0 || frameLen > linuxMaxFramedBytes {
					return
				}
				payload := make([]byte, frameLen)
				if _, rErr := io.ReadFull(br, payload); rErr != nil {
					return
				}
				dur := time.Duration(durNs)
				if dur <= 0 {
					dur = frameDuration
				}
				if opts.OnVideoFrame != nil {
					opts.OnVideoFrame(VideoFrame{
						DisplayID: displayID,
						Timestamp: time.Now(),
						Duration:  dur,
						KeyFrame:  (flags & 0x01) != 0,
						Codec:     activeCodec,
						Data:      payload,
					})
				}
			}
		}

		if activeCodec == "h264" || activeCodec == "h265" || activeCodec == "h265_hdr" {
			reader := newAnnexBFrameReader(stdout, activeCodec)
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
	c.gen++
	cancel := c.cancel
	cmd := c.cmd
	done := c.done
	portal := c.portal
	audioProc := c.audio
	exclusion := c.exclusion
	c.portal = nil
	c.audio = nil
	c.exclusion = nil
	c.stdinMu.Lock()
	sp := c.stdinPipe
	c.stdinPipe = nil
	c.stdinMu.Unlock()
	c.mu.Unlock()

	if sp != nil {
		_, _ = io.WriteString(sp, "stop\n")
		_ = sp.Close()
	}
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

// RequestKeyframe pushes an upstream GstForceKeyUnit event into the live
// Wayland GStreamer pipeline (rate-limited to >=150ms) so RTCP PLI or viewer
// join produces an immediate IDR keyframe with inline SPS/PPS.
func (c *LinuxCapturer) RequestKeyframe() error {
	c.stdinMu.Lock()
	defer c.stdinMu.Unlock()
	if c.stdinPipe == nil {
		return nil
	}
	now := time.Now()
	if !c.lastKeyReq.IsZero() && now.Sub(c.lastKeyReq) < 150*time.Millisecond {
		return nil
	}
	c.lastKeyReq = now
	_, err := io.WriteString(c.stdinPipe, "keyframe\n")
	return err
}

// Tune updates frame rate and encoder bitrate live in-place inside the running
// Wayland GStreamer pipeline with zero restart or viewer freeze. Returns
// ErrNotImplemented when running via non-interactive ffmpeg/gst-launch.
func (c *LinuxCapturer) Tune(fps, bitrateKbps int) error {
	if fps <= 0 {
		fps = 60
	}
	if fps > 120 {
		fps = 120
	}
	if bitrateKbps <= 0 {
		bitrateKbps = 12000
	}
	if bitrateKbps > 40000 {
		bitrateKbps = 40000
	}
	c.stdinMu.Lock()
	defer c.stdinMu.Unlock()
	if c.stdinPipe == nil {
		return ErrNotImplemented
	}
	_, err := fmt.Fprintf(c.stdinPipe, "tune %d %d\n", fps, bitrateKbps)
	return err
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

var (
	linuxNVENCOne    sync.Once
	linuxNVENCH264OK bool
	linuxNVENCHEVCOK bool
)

// linuxFFmpegNVENCReady probes once whether /dev/nvidia0 and ffmpeg support
// live NVENC H.264 and HEVC encoding.
func linuxFFmpegNVENCReady() (hasH264, hasHEVC bool) {
	linuxNVENCOne.Do(func() {
		if _, err := os.Stat("/dev/nvidia0"); err != nil {
			return
		}
		ff, err := exec.LookPath("ffmpeg")
		if err != nil {
			return
		}
		ctx := context.Background()
		linuxNVENCH264OK = verifyNVENCH264Encoder(ctx, ff) == nil
		linuxNVENCHEVCOK = verifyHEVCEncoderProfile(ctx, ff, "hevc_nvenc", false) == nil
	})
	return linuxNVENCH264OK, linuxNVENCHEVCOK
}

func verifyNVENCH264Encoder(ctx context.Context, ffmpegPath string) error {
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=size=256x144:rate=1", "-frames:v", "1",
		"-pix_fmt", "nv12",
		"-c:v", "h264_nvenc", "-profile:v", "baseline",
		"-f", "null", "-",
	}
	if out, err := exec.CommandContext(probeCtx, ffmpegPath, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("h264_nvenc unavailable: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	return nil
}

func selectLinuxX11H264Encoder(hasH264VAAPI, hasH264NVENC bool) string {
	if hasH264VAAPI {
		return "h264_vaapi"
	}
	if hasH264NVENC {
		return "h264_nvenc"
	}
	return "libx264"
}

func selectLinuxX11HEVCCandidates(hasHEVCVAAPI, hasHEVCNVENC bool) []string {
	var cands []string
	if hasHEVCVAAPI {
		cands = append(cands, "hevc_vaapi")
	}
	if hasHEVCNVENC {
		cands = append(cands, "hevc_nvenc")
	}
	return cands
}

func detectLinuxH264FFmpegEncoder() string {
	_, hasH264VAAPI, _ := waylandFFmpegVAAPIReady()
	hasH264NVENC, _ := linuxFFmpegNVENCReady()
	return selectLinuxX11H264Encoder(hasH264VAAPI, hasH264NVENC)
}

func buildLinuxH264FFmpegArgs(x11Display string, target *DisplayInfo, fps, bitrateKbps, maxW, maxH int, encoder string, allowTestPattern, showCursor bool) []string {
	if maxW <= 0 || maxH <= 0 {
		maxW, maxH = 3840, 2160
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-fflags", "nobuffer", "-flags", "low_delay"}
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

	scaleExpr := fmt.Sprintf("scale=min(%d\\,iw):min(%d\\,ih):force_original_aspect_ratio=decrease:force_divisible_by=2", maxW, maxH)
	switch encoder {
	case "h264_vaapi":
		args = append(args,
			"-vf", scaleExpr+",setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=tv,format=nv12,hwupload",
			"-c:v", "h264_vaapi",
			"-profile:v", "constrained_baseline",
			"-rc_mode", "CBR",
			"-bf", "0",
			"-idr_interval", "0",
		)
	case "h264_nvenc":
		args = append(args,
			"-vf", scaleExpr+",setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=tv",
			"-c:v", "h264_nvenc",
			"-preset", "p1",
			"-tune", "ull",
			"-zerolatency", "1",
			"-bf", "0",
			"-profile:v", "baseline",
			"-pix_fmt", "nv12",
		)
	default:
		args = append(args,
			"-vf", scaleExpr+",setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=tv",
			"-c:v", "libx264",
			"-preset", "ultrafast",
			"-tune", "zerolatency",
			"-bf", "0",
			"-profile:v", "baseline",
			"-pix_fmt", "yuv420p",
			"-x264-params", "sliced-threads=0:repeat-headers=1:qpmax=28",
		)
	}
	maxRate := int(float64(bitrateKbps) * 1.35)
	bufSize := bitrateKbps / 2
	if bufSize < 500 {
		bufSize = 500
	}
	args = append(args,
		"-b:v", fmt.Sprintf("%dk", bitrateKbps),
		"-maxrate", fmt.Sprintf("%dk", maxRate),
		"-bufsize", fmt.Sprintf("%dk", bufSize),
		"-g", strconv.Itoa(min(max(fps, 30), 60)),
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

// buildLinuxHEVCFFmpegArgs builds hardware HEVC Main (BT.709) ffmpeg arguments
// for Linux X11.
func buildLinuxHEVCFFmpegArgs(x11Display string, target *DisplayInfo, fps, bitrateKbps, maxW, maxH int, encoder string, allowTestPattern, showCursor bool) []string {
	if maxW <= 0 || maxH <= 0 {
		maxW, maxH = 3840, 2160
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-fflags", "nobuffer", "-flags", "low_delay"}
	if encoder == "hevc_vaapi" {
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

	scaleExpr := fmt.Sprintf("scale=min(%d\\,iw):min(%d\\,ih):force_original_aspect_ratio=decrease:force_divisible_by=2", maxW, maxH)
	if encoder == "hevc_vaapi" {
		args = append(args,
			"-vf", scaleExpr+",setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=tv,format=nv12,hwupload",
			"-c:v", "hevc_vaapi",
			"-profile:v", "main",
			"-rc_mode", "CBR",
			"-bf", "0",
			"-idr_interval", "0",
			"-aud", "1",
		)
	} else {
		args = append(args,
			"-vf", scaleExpr+",setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=tv",
			"-c:v", encoder,
			"-preset", "p1",
			"-tune", "ull",
			"-zerolatency", "1",
			"-bf", "0",
			"-profile:v", "main",
			"-pix_fmt", "nv12",
		)
	}
	maxRate := int(float64(bitrateKbps) * 1.35)
	bufSize := bitrateKbps / 2
	if bufSize < 500 {
		bufSize = 500
	}
	args = append(args,
		"-b:v", fmt.Sprintf("%dk", bitrateKbps),
		"-maxrate", fmt.Sprintf("%dk", maxRate),
		"-bufsize", fmt.Sprintf("%dk", bufSize),
		"-g", strconv.Itoa(min(max(fps, 30), 60)),
		"-f", "hevc",
		"pipe:1",
	)
	return args
}
