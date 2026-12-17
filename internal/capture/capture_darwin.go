//go:build darwin

package capture

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	darwinProbeCacheTTL     = 30 * time.Second
	darwinMaxSocketFrameLen = 8 * 1024 * 1024
)

// DarwinCapturer implements macOS display discovery, ScreenCaptureKit per-app
// audio exclusion metadata (exceptingApplications), and native hardware
// ScreenCaptureKit + VideoToolbox H.264 capture (with an AVFoundation/ffmpeg
// fallback when running standalone outside TailConnect.app).
type DarwinCapturer struct {
	mu             sync.Mutex
	starting       bool
	running        bool
	gen            uint64
	cancel         context.CancelFunc
	streamConn     net.Conn
	done           chan struct{}
	usingNative    bool
	nativeProbeMu  sync.Mutex
	nativeAt       time.Time
	nativeSnapshot macDisplaySnapshot
	displaysAt     time.Time
	displays       []DisplayInfo
	audioProbeAt   time.Time
	audioBackend   string
	audioReady     bool
	screenProbeAt  time.Time
	screenReady    bool
	screenKnown    bool
}

// NewPlatformCapturer returns the macOS ScreenCaptureKit / VideoToolbox capturer.
func NewPlatformCapturer() Capturer {
	return &DarwinCapturer{}
}

func (c *DarwinCapturer) BackendName() string { return "darwin-screencapturekit-videotoolbox" }

func darwinCaptureSockPath() string {
	if p := strings.TrimSpace(os.Getenv("TAILASSIST_DARWIN_CAPTURE_SOCK")); p != "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cand := filepath.Join(home, "Library", "Caches", "TailAssist", "capture.sock")
		if _, statErr := os.Stat(cand); statErr == nil {
			return cand
		}
	}
	return ""
}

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

func (c *DarwinCapturer) cachedAudioProbe(ctx context.Context) (string, bool) {
	c.mu.Lock()
	if !c.audioProbeAt.IsZero() && time.Since(c.audioProbeAt) < darwinProbeCacheTTL {
		backend, ready := c.audioBackend, c.audioReady
		c.mu.Unlock()
		return backend, ready
	}
	c.mu.Unlock()

	backend, ready := probePlatformAudio(ctx)
	c.mu.Lock()
	c.audioBackend = backend
	c.audioReady = ready
	c.audioProbeAt = time.Now()
	c.mu.Unlock()
	return backend, ready
}

func (c *DarwinCapturer) Capabilities(ctx context.Context) CaptureCapabilities {
	encoders := []string{"videotoolbox", "hevc_videotoolbox"}
	socket := darwinCaptureSockPath()
	var state string
	hint := "Grant Screen Recording permission in macOS System Settings -> Privacy & Security."
	ready := false
	if socket != "" {
		snapshot := c.macDisplays(ctx, socket)
		state, hint = snapshot.State, snapshot.hint()
		ready = state == "ready"
	}
	hdrSupported := ready && darwinHDRSourceSupported()
	if hdrSupported {
		encoders = append(encoders, "hevc_videotoolbox_hdr10")
	}
	_, ffmpegErr := resolveDarwinFFmpeg()
	if ffmpegErr == nil {
		encoders = append(encoders, "software-vp8")
	}
	audioBackend := "screencapturekit-audiotoolbox-opus"
	audioReady := ready
	if socket == "" {
		displays, _ := c.ListDisplays(ctx)
		ready = ffmpegErr == nil && len(displays) > 0
		if len(displays) == 0 {
			hint = "No display detected. Open the lid or connect a monitor."
		}
		audioBackend, audioReady = c.cachedAudioProbe(ctx)
	}
	return CaptureCapabilities{
		Backend:            c.BackendName(),
		DisplayServer:      "quartz",
		HardwareEncoders:   encoders,
		AudioBackend:       audioBackend,
		AudioReady:         audioReady,
		AudioExclusionMode: "screencapturekit-excepting-apps",
		ExcludedPID:        os.Getpid(),
		MacDisplayState:    state,
		CaptureReady:       ready,
		HEVCSupported:      ready,
		HDRSupported:       hdrSupported,
		Chroma444Supported: ready,
		PermissionsHint:    hint,
	}
}

// ScreenRecordingReady checks CGPreflightScreenCaptureAccess() in-process via
// TailConnect.app's capture.sock (1s cache so toggling permission reflects immediately).
func (c *DarwinCapturer) ScreenRecordingReady(_ context.Context) (bool, bool) {
	c.mu.Lock()
	if !c.screenProbeAt.IsZero() && time.Since(c.screenProbeAt) < 1*time.Second {
		ready, known := c.screenReady, c.screenKnown
		c.mu.Unlock()
		return ready, known
	}
	c.mu.Unlock()

	sockPath := darwinCaptureSockPath()
	if sockPath == "" {
		return false, false
	}
	conn, err := net.DialTimeout("unix", sockPath, 400*time.Millisecond)
	if err != nil {
		return false, false
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(800 * time.Millisecond))
	if _, err := conn.Write([]byte("{\"kind\":\"probe_screen\"}\n")); err != nil {
		return false, false
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return false, false
	}
	ready := strings.Contains(line, `"screen_ready":true`)
	c.mu.Lock()
	c.screenReady = ready
	c.screenKnown = true
	c.screenProbeAt = time.Now()
	c.mu.Unlock()
	return ready, true
}

// Coalesce concurrent readiness and display-list probes. Keep this lock
// separate from the hot encoder and Stop path.
func (c *DarwinCapturer) macDisplays(ctx context.Context, socket string) macDisplaySnapshot {
	c.nativeProbeMu.Lock()
	defer c.nativeProbeMu.Unlock()
	ttl := time.Second
	if c.nativeSnapshot.State == "ready" && len(c.nativeSnapshot.Displays) > 0 {
		ttl = 5 * time.Second
	}
	if time.Since(c.nativeAt) >= ttl {
		snapshot := queryMacDisplays(ctx, socket)
		if ctx.Err() != nil {
			return snapshot
		}
		c.nativeSnapshot = snapshot
		c.nativeAt = time.Now()
	}
	return c.nativeSnapshot
}

func (c *DarwinCapturer) ResolveDisplayID(ctx context.Context, id string) (string, error) {
	if socket := darwinCaptureSockPath(); socket != "" {
		return c.macDisplays(ctx, socket).resolve(id)
	}
	if strings.HasPrefix(id, "cg-") {
		return "", fmt.Errorf("native macOS capture bridge is required to identify the selected display")
	}
	return id, nil
}

// InvalidateDisplayCache clears the cached display list so the next
// ListDisplays call queries fresh display topology immediately.
func (c *DarwinCapturer) InvalidateDisplayCache() {
	c.nativeProbeMu.Lock()
	c.nativeAt = time.Time{}
	c.nativeProbeMu.Unlock()
	c.mu.Lock()
	c.displaysAt = time.Time{}
	c.displays = nil
	c.mu.Unlock()
}

func (c *DarwinCapturer) ListDisplays(ctx context.Context) ([]DisplayInfo, error) {
	if socket := darwinCaptureSockPath(); socket != "" {
		snapshot := c.macDisplays(ctx, socket)
		if hint := snapshot.hint(); hint != "" {
			return nil, fmt.Errorf("%s", hint)
		}
		return append([]DisplayInfo(nil), snapshot.Displays...), nil
	}
	c.mu.Lock()
	if len(c.displays) > 0 && time.Since(c.displaysAt) < darwinProbeCacheTTL {
		out := append([]DisplayInfo(nil), c.displays...)
		c.mu.Unlock()
		return out, nil
	}
	c.mu.Unlock()

	cmdCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	profilerPath, err := resolveDarwinBinary("system_profiler", "/usr/sbin/system_profiler")
	if err == nil {
		if out, runErr := exec.CommandContext(cmdCtx, profilerPath, "SPDisplaysDataType", "-json").Output(); runErr == nil {
			if displays := ParseDarwinDisplaysJSON(out); len(displays) > 0 {
				c.mu.Lock()
				c.displays = append([]DisplayInfo(nil), displays...)
				c.displaysAt = time.Now()
				c.mu.Unlock()
				return displays, nil
			}
		}
	}
	return nil, fmt.Errorf("no macOS display available")
}

// BuildAudioExclusion configures ScreenCaptureKit SCContentFilter exceptingApplications
// to omit TailConnect's own bundle ID and PID from desktop audio capture.
func (c *DarwinCapturer) BuildAudioExclusion(_ context.Context, cfg AudioCaptureConfig) AudioExclusionPlan {
	plan := AudioExclusionPlan{
		Mode:         "screencapturekit-excepting-apps",
		ExcludedPIDs: NormalizedExcludedPIDs(cfg),
	}
	if cfg.ExcludeSelfAudio {
		plan.ExcludedBundles = []string{"dev.itsarvind.tailassist", "dev.tailassist.desktop", "dev.tailassist.agent"}
	}
	return plan
}

// RequestKeyframe asks the native ScreenCaptureKit + VideoToolbox encoder for
// an immediate hardware IDR keyframe (triggered on viewer join or RTCP PLI).
func (c *DarwinCapturer) RequestKeyframe() error {
	c.mu.Lock()
	active := c.running && c.usingNative
	c.mu.Unlock()
	if !active {
		return nil
	}
	sockPath := darwinCaptureSockPath()
	if sockPath == "" {
		return nil
	}
	conn, err := net.DialTimeout("unix", sockPath, 300*time.Millisecond)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
	_, err = conn.Write([]byte("{\"kind\":\"keyframe\"}\n"))
	return err
}

// SetLockedCapture allows (ttlMS > 0) or blocks again (ttlMS 0) capture of
// this app's own locked console session through the native GUI bridge. The
// display snapshot is refreshed because its state depends on this permission.
func (c *DarwinCapturer) SetLockedCapture(ctx context.Context, ttlMS int) error {
	err := sendMacLockedCapture(ctx, darwinCaptureSockPath(), ttlMS)
	c.InvalidateDisplayCache()
	return err
}

// SetShowCursor updates SCStreamConfiguration.showsCursor live in-place over
// capture.sock without interrupting the active VideoToolbox stream.
func (c *DarwinCapturer) SetShowCursor(show bool) error {
	c.mu.Lock()
	active := c.running && c.usingNative
	c.mu.Unlock()
	if !active {
		return nil
	}
	sockPath := darwinCaptureSockPath()
	if sockPath == "" {
		return nil
	}
	conn, err := net.DialTimeout("unix", sockPath, 300*time.Millisecond)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
	msg := "{\"kind\":\"set_cursor_visible\",\"show_cursor\":false}\n"
	if show {
		msg = "{\"kind\":\"set_cursor_visible\",\"show_cursor\":true}\n"
	}
	_, err = conn.Write([]byte(msg))
	return err
}

// Tune adjusts ScreenCaptureKit frame rate and VideoToolbox bitrate live
// in-place over capture.sock with zero stream teardown or viewer freeze.
func (c *DarwinCapturer) Tune(fps, bitrateKbps int) error {
	return c.TuneWithResolution(fps, bitrateKbps, 0, 0)
}

// TuneWithResolution adjusts ScreenCaptureKit FPS, VideoToolbox bitrate (up to
// 40 Mbps), and maximum resolution bounds live in-place over capture.sock.
func (c *DarwinCapturer) TuneWithResolution(fps, bitrateKbps, maxWidth, maxHeight int) error {
	c.mu.Lock()
	active := c.running && c.usingNative
	c.mu.Unlock()
	if !active {
		return ErrNotImplemented
	}
	sockPath := darwinCaptureSockPath()
	if sockPath == "" {
		return ErrNotImplemented
	}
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
	conn, err := net.DialTimeout("unix", sockPath, 300*time.Millisecond)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
	var msg string
	if maxWidth > 0 && maxHeight > 0 {
		msg = fmt.Sprintf("{\"kind\":\"tune\",\"fps\":%d,\"bitrate_kbps\":%d,\"max_width\":%d,\"max_height\":%d}\n", fps, bitrateKbps, maxWidth, maxHeight)
	} else {
		msg = fmt.Sprintf("{\"kind\":\"tune\",\"fps\":%d,\"bitrate_kbps\":%d}\n", fps, bitrateKbps)
	}
	_, err = conn.Write([]byte(msg))
	return err
}

func (c *DarwinCapturer) startNativeScreenKit(
	ctx context.Context,
	sockPath string,
	displayID string,
	fps int,
	bitrateKbps int,
	gen uint64,
	opts CaptureOptions,
) (bool, error) {
	conn, err := net.DialTimeout("unix", sockPath, 800*time.Millisecond)
	if err != nil {
		return false, nil
	}
	maxW, maxH := opts.EffectiveMaxBounds()
	normCodec := normalizeCaptureCodec(opts.Codec)
	wantHDR := opts.HDR || normCodec == "h265_hdr"
	reqBytes, err := json.Marshal(struct {
		Kind             string `json:"kind"`
		Codec            string `json:"codec"`
		HDR              bool   `json:"hdr"`
		Chroma444        bool   `json:"chroma_444,omitempty"`
		DisplayID        string `json:"display_id"`
		FPS              int    `json:"fps"`
		MaxWidth         int    `json:"max_width"`
		MaxHeight        int    `json:"max_height"`
		BitrateKbps      int    `json:"bitrate_kbps"`
		AudioEnabled     bool   `json:"audio_enabled"`
		ExcludeSelfAudio bool   `json:"exclude_self_audio"`
		ShowCursor       bool   `json:"show_cursor"`
		FrameTiming      bool   `json:"frame_timing"`
	}{
		Kind:             "start",
		Codec:            normCodec,
		HDR:              wantHDR,
		Chroma444:        opts.Chroma444,
		DisplayID:        displayID,
		FPS:              fps,
		MaxWidth:         maxW,
		MaxHeight:        maxH,
		BitrateKbps:      bitrateKbps,
		AudioEnabled:     opts.Audio.Enabled,
		ExcludeSelfAudio: opts.Audio.ExcludeSelfAudio,
		ShowCursor:       opts.ShowCursorEnabled(),
		FrameTiming:      true,
	})
	if err != nil {
		_ = conn.Close()
		return false, err
	}
	reqBytes = append(reqBytes, '\n')
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := conn.Write(reqBytes); err != nil {
		_ = conn.Close()
		return false, nil
	}
	br := bufio.NewReaderSize(conn, 256*1024)
	headerLine, err := br.ReadBytes('\n')
	if err != nil {
		_ = conn.Close()
		return false, nil
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Codec string `json:"codec"`
		HDR   bool   `json:"hdr"`
		Audio bool   `json:"audio"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(headerLine, &resp); err != nil || !resp.OK {
		_ = conn.Close()
		if resp.Error != "" {
			return false, fmt.Errorf("ScreenCaptureKit start failed: %s", resp.Error)
		}
		return false, nil
	}
	activeCodec := "h264"
	switch resp.Codec {
	case "h265_hdr":
		activeCodec = "h265_hdr"
	case "h265":
		activeCodec = "h265"
	}
	if (normCodec == "h265" || normCodec == "h265_hdr") && activeCodec != "h265" && activeCodec != "h265_hdr" {
		_ = conn.Close()
		return false, fmt.Errorf("native capture helper does not support HEVC; update TailConnect.app")
	}
	if wantHDR && (!resp.HDR || activeCodec != "h265_hdr") {
		_ = conn.Close()
		return false, fmt.Errorf("native HDR capture requires macOS 15+ and a Main10 hardware encoder")
	}
	// Clear handshake deadline for live streaming.
	_ = conn.SetDeadline(time.Time{})

	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	c.mu.Lock()
	if c.running || c.gen != gen {
		alreadyRunning := c.running
		c.mu.Unlock()
		cancel()
		_ = conn.Close()
		if !alreadyRunning {
			if ctrl, err := net.DialTimeout("unix", sockPath, 300*time.Millisecond); err == nil {
				_ = ctrl.SetDeadline(time.Now().Add(500 * time.Millisecond))
				_, _ = ctrl.Write([]byte("{\"kind\":\"stop\"}\n"))
				_ = ctrl.Close()
			}
		}
		return true, nil
	}
	c.running = true
	c.usingNative = true
	c.cancel = cancel
	c.streamConn = conn
	c.done = done
	c.mu.Unlock()

	// Only fall back to BlackHole/ffmpeg audio if ScreenCaptureKit did not
	// enable native in-process Opus system audio. Launch asynchronously tied
	// to runCtx so Stop() never stalls on audio probing and done always closes.
	var audioDone <-chan struct{}
	if !resp.Audio && opts.Audio.Enabled {
		audioDone = startCaptureAudio(ctx, runCtx, opts)
	}

	go func() {
		defer close(done)
		defer func() {
			cancel()
			_ = conn.Close()
			if audioDone != nil {
				<-audioDone
			}
			c.mu.Lock()
			if c.done == done {
				c.running = false
				c.usingNative = false
				c.cancel = nil
				c.streamConn = nil
			}
			c.mu.Unlock()
		}()

		var hdr [macFrameHeaderSize]byte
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
			head := parseMacFrameHeader(hdr)
			frameLen, flags := head.Len, head.Flags
			if frameLen == 0 || frameLen > darwinMaxSocketFrameLen {
				return
			}
			payload := make([]byte, frameLen)
			if _, rErr := io.ReadFull(br, payload); rErr != nil {
				return
			}
			dur := head.Duration
			if (flags & macFrameFlagAudio) != 0 {
				if dur <= 0 {
					dur = 20 * time.Millisecond
				}
				if opts.OnAudioFrame != nil {
					opts.OnAudioFrame(AudioFrame{
						Timestamp: time.Now(),
						Duration:  dur,
						Data:      payload,
					})
				}
				continue
			}
			if dur <= 0 {
				dur = time.Second / time.Duration(fps)
			}
			if opts.OnVideoFrame != nil {
				opts.OnVideoFrame(VideoFrame{
					DisplayID: displayID,
					Timestamp: time.Now(),
					Duration:  dur,
					KeyFrame:  (flags & macFrameFlagKey) != 0,
					Codec:     activeCodec,
					Data:      payload,

					EncodeLatency: head.EncodeLatency,
				})
			}
		}
	}()

	return true, nil
}

func (c *DarwinCapturer) Start(ctx context.Context, opts CaptureOptions) error {
	// Check c.running/c.starting before contacting capture.sock so a duplicate
	// or re-entrant Start() never sends {"kind":"start"} and destroys the live
	// native ScreenCaptureKit session.
	c.mu.Lock()
	if c.running || c.starting {
		c.mu.Unlock()
		return nil
	}
	c.starting = true
	gen := c.gen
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

	reqCodec := normalizeCaptureCodec(opts.Codec)
	wantHDR := opts.HDR || reqCodec == "h265_hdr"
	useH264 := reqCodec == "h264" || ((reqCodec == "" || reqCodec == "auto") && !opts.AllowTestPattern)

	// Primary path: native in-process ScreenCaptureKit + Apple Silicon hardware
	// VideoToolbox inside TailConnect.app (zero ffmpeg overhead, true 8/10-bit GPU
	// capture, instant PLI IDR keyframes, proper 60/120fps pacing up to 4K Retina HDR).
	useH265 := reqCodec == "h265" || reqCodec == "h265_hdr" || wantHDR
	socket := darwinCaptureSockPath()
	if socket != "" && !opts.AllowTestPattern {
		snapshot := c.macDisplays(ctx, socket)
		selected, err := snapshot.resolve(displayID)
		if err != nil {
			return err
		}
		displayID = selected
		if useH264 || useH265 {
			// The native bridge owns permission and display identity. An
			// AVFoundation index cannot safely replace a failed selection.
			started, err := c.startNativeScreenKit(ctx, socket, displayID, fps, bitrateKbps, gen, opts)
			if !started {
				c.InvalidateDisplayCache()
				if err == nil {
					return fmt.Errorf("native macOS capture bridge is unavailable")
				}
			}
			return err
		}
		if !snapshot.onlyPrimary(displayID) {
			return fmt.Errorf("select H.264 or HEVC to capture a specific macOS display")
		}
	} else if !opts.AllowTestPattern && strings.HasPrefix(displayID, "cg-") {
		return fmt.Errorf("native macOS capture bridge is required to identify the selected display")
	}
	if opts.RequireNative {
		return fmt.Errorf("native macOS capture bridge is required for the requested session")
	}

	if wantHDR {
		return fmt.Errorf("HDR capture requires the native macOS 15+ ScreenCaptureKit helper")
	}
	ffmpegPath, err := resolveDarwinFFmpeg()
	if err != nil {
		return ErrNoCaptureTool
	}

	// Device discovery may start a subprocess. Never block Stop on it or
	// enumerate real displays for a synthetic source.
	var screenDevice string
	if !opts.AllowTestPattern {
		screenDevice = resolveAVFoundationScreenIndex(ctx, ffmpegPath, displayID)
		if screenDevice == "" {
			return fmt.Errorf("selected macOS display cannot be identified by AVFoundation")
		}
	}

	c.mu.Lock()
	if c.running || c.gen != gen {
		c.mu.Unlock()
		return nil
	}

	maxW, maxH := opts.EffectiveMaxBounds()
	runCtx, cancel := context.WithCancel(context.Background())
	args := []string{"-hide_banner", "-loglevel", "error", "-fflags", "nobuffer", "-flags", "low_delay"}
	if opts.AllowTestPattern {
		args = append(args, "-re", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=1280x720:rate=%d", fps))
	} else {
		captureCursor := "1"
		if !opts.ShowCursorEnabled() {
			captureCursor = "0"
		}
		args = append(args,
			"-f", "avfoundation",
			"-pixel_format", "nv12",
			"-framerate", strconv.Itoa(fps),
			"-capture_cursor", captureCursor,
			"-i", screenDevice+":none",
			"-fps_mode", "cfr",
			"-vf", fmt.Sprintf("fps=%d,scale=min(%d\\,iw):min(%d\\,ih):force_original_aspect_ratio=decrease:force_divisible_by=2", fps, maxW, maxH),
		)
	}
	if useH264 || useH265 {
		encoder, profile, format, pixFmt := "h264_videotoolbox", "baseline", "h264", "nv12"
		if useH265 {
			encoder, profile, format = "hevc_videotoolbox", "main", "hevc"
		}
		maxRate := int(float64(bitrateKbps) * 1.35)
		bufSize := bitrateKbps / 2
		if bufSize < 500 {
			bufSize = 500
		}
		args = append(args,
			"-c:v", encoder,
			"-realtime", "true",
			"-prio_speed", "1",
			"-allow_sw", "0",
			"-bf", "0",
			"-profile:v", profile,
			"-pix_fmt", pixFmt,
			"-b:v", fmt.Sprintf("%dk", bitrateKbps),
			"-maxrate", fmt.Sprintf("%dk", maxRate),
			"-bufsize", fmt.Sprintf("%dk", bufSize),
			"-g", strconv.Itoa(fps),
			"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709",
			"-f", format, "pipe:1",
		)
	} else {
		args = appendVP8Output(args, fps, bitrateKbps, 8)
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
	c.usingNative = false
	c.cancel = cancel
	c.done = done
	c.mu.Unlock()

	// The explicit software VP8 path uses AVFoundation, which reports
	// positional indices. End it if the sole verified output, permission
	// or GUI session changes. The native encoder has its own session checks.
	if socket != "" && !opts.AllowTestPattern {
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					cancel()
					return
				case <-runCtx.Done():
					return
				case <-ticker.C:
					if !c.macDisplays(runCtx, socket).onlyPrimary(displayID) {
						cancel()
						return
					}
				}
			}
		}()
	}

	audioDone := startCaptureAudio(ctx, runCtx, opts)

	defaultDur := time.Second / time.Duration(fps)
	go func() {
		defer close(done)
		defer func() {
			cancel()
			_ = cmd.Wait()
			<-audioDone
			c.mu.Lock()
			if c.done == done {
				c.running = false
				c.cancel = nil
			}
			c.mu.Unlock()
		}()

		var lastFrameAt time.Time
		nextDur := func() time.Duration {
			now := time.Now()
			if lastFrameAt.IsZero() {
				lastFrameAt = now
				return defaultDur
			}
			d := now.Sub(lastFrameAt)
			lastFrameAt = now
			if d < 5*time.Millisecond {
				return 5 * time.Millisecond
			}
			if d > 250*time.Millisecond {
				return 250 * time.Millisecond
			}
			return d
		}

		if useH264 || useH265 {
			codec := "h264"
			if useH265 {
				codec = "h265"
			}
			reader := newAnnexBFrameReader(stdout, codec)
			for {
				select {
				case <-runCtx.Done():
					return
				case <-ctx.Done():
					cancel()
					return
				default:
				}
				frame, fErr := reader.NextFrame(displayID, defaultDur)
				if fErr != nil {
					return
				}
				frame.Duration = nextDur()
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
			frame, fErr := reader.NextFrame(displayID, defaultDur)
			if fErr != nil {
				return
			}
			frame.Duration = nextDur()
			if opts.OnVideoFrame != nil {
				opts.OnVideoFrame(frame)
			}
		}
	}()
	return nil
}

func (c *DarwinCapturer) Stop() error {
	c.mu.Lock()
	c.gen++
	cancel := c.cancel
	conn := c.streamConn
	usingNative := c.usingNative
	done := c.done
	c.streamConn = nil
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
	if usingNative {
		if sockPath := darwinCaptureSockPath(); sockPath != "" {
			if ctrl, err := net.DialTimeout("unix", sockPath, 300*time.Millisecond); err == nil {
				_ = ctrl.SetDeadline(time.Now().Add(500 * time.Millisecond))
				_, _ = ctrl.Write([]byte("{\"kind\":\"stop\"}\n"))
				_ = ctrl.Close()
			}
		}
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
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
		parsed, err := strconv.Atoi(suffix)
		if err != nil || parsed < 0 {
			return ""
		}
		idx = parsed
	} else if displayID != "primary" && !strings.HasPrefix(displayID, "cg-") {
		return ""
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(cmdCtx, ffmpegPath, "-hide_banner", "-f", "avfoundation", "-list_devices", "true", "-i", "").CombinedOutput()
	screens := parseAVFoundationScreenDevices(string(out))
	if strings.HasPrefix(displayID, "cg-") && len(screens) != 1 {
		return ""
	}
	if idx < len(screens) {
		return screens[idx]
	}
	return ""
}

var darwinHDRProbeOnce sync.Once
var darwinHDRProbeOK bool

// HDR output was introduced in ScreenCaptureKit on macOS 15. A socket alone
// does not establish the OS can produce a genuine HDR source buffer.
func darwinHDRSourceSupported() bool {
	darwinHDRProbeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		output, err := exec.CommandContext(ctx, "/usr/bin/sw_vers", "-productVersion").Output()
		if err != nil {
			return
		}
		major, err := strconv.Atoi(strings.SplitN(strings.TrimSpace(string(output)), ".", 2)[0])
		darwinHDRProbeOK = err == nil && major >= 15
	})
	return darwinHDRProbeOK
}
