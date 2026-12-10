//go:build windows

package capture

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	winUser32               = syscall.NewLazyDLL("user32.dll")
	procGetSystemMetric     = winUser32.NewProc("GetSystemMetrics")
	procEnumDisplayMonitors = winUser32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW     = winUser32.NewProc("GetMonitorInfoW")
)

const (
	smCXScreen        = 0
	smCYScreen        = 1
	monitorInfoPrim   = 1
	cchDeviceNameSize = 32
	winProbeCacheTTL  = 30 * time.Second
)

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type winMonitorInfoEx struct {
	Size    uint32
	Monitor winRect
	Work    winRect
	Flags   uint32
	Device  [cchDeviceNameSize]uint16
}

// resolveWindowsFFmpeg discovers bundled ffmpeg.exe beside tailassist-desktop.exe
// first (zero-setup installer bundle), then per-user LocalAppData locations, then PATH.
func resolveWindowsFFmpeg() (string, error) {
	if envPath := strings.TrimSpace(os.Getenv("TAILASSIST_FFMPEG_PATH")); envPath != "" {
		if info, err := os.Stat(envPath); err == nil && !info.IsDir() {
			return envPath, nil
		}
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, rel := range []string{"ffmpeg.exe", filepath.Join("bin", "ffmpeg.exe")} {
			cand := filepath.Join(dir, rel)
			if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
				return cand, nil
			}
		}
	}
	if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
		for _, rel := range []string{
			filepath.Join("TailAssist", "ffmpeg.exe"),
			filepath.Join("TailAssist", "bin", "ffmpeg.exe"),
		} {
			cand := filepath.Join(localAppData, rel)
			if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
				return cand, nil
			}
		}
	}
	return exec.LookPath("ffmpeg")
}

// WindowsCapturer implements Windows display discovery via Win32 EnumDisplayMonitors,
// WASAPI process-tree audio echo exclusion metadata, and GPU DXGI Desktop Duplication
// (`ddagrab` with automatic `gdigrab` fallback) + hardware NVENC/QSV/AMF/MediaFoundation H.264.
type WindowsCapturer struct {
	mu           sync.Mutex
	running      bool
	cancel       context.CancelFunc
	done         chan struct{}
	audio        *audioPipeline
	exclusion    audioExclusion
	showCursor   bool
	lastOpts     *CaptureOptions
	probeAt      time.Time
	hasDDAGrab   bool
	h264Encoder  string
	h265Encoder  string
	h265HDRReady bool
	audioBackend string
	audioReady   bool
}

// NewPlatformCapturer returns the Windows DXGI / MediaFoundation capturer.
func NewPlatformCapturer() Capturer {
	return &WindowsCapturer{showCursor: true}
}

func (c *WindowsCapturer) BackendName() string { return "windows-dxgi-mediafoundation" }

func (c *WindowsCapturer) probeRuntime(ctx context.Context, ffmpegPath string) (ddagrab bool, h264Enc string, h265Enc string, h265HDR bool, audioBackend string, audioReady bool) {
	c.mu.Lock()
	if !c.probeAt.IsZero() && time.Since(c.probeAt) < winProbeCacheTTL {
		d, e, e5, hdr, ab, ar := c.hasDDAGrab, c.h264Encoder, c.h265Encoder, c.h265HDRReady, c.audioBackend, c.audioReady
		c.mu.Unlock()
		return d, e, e5, hdr, ab, ar
	}
	c.mu.Unlock()

	if ffmpegPath != "" {
		fCtx, fCancel := context.WithTimeout(ctx, 2*time.Second)
		fCmd := exec.CommandContext(fCtx, ffmpegPath, "-hide_banner", "-filters")
		fCmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
		filtersOut, _ := fCmd.CombinedOutput()
		fCancel()
		ddagrab = supportsWindowsDDAGrab(string(filtersOut))

		eCtx, eCancel := context.WithTimeout(ctx, 2*time.Second)
		eCmd := exec.CommandContext(eCtx, ffmpegPath, "-hide_banner", "-encoders")
		eCmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
		encOut, _ := eCmd.CombinedOutput()
		eCancel()
		encStr := string(encOut)
		h264Enc = selectWindowsH264Encoder(encStr)
		for _, cand := range selectWindowsHEVCEncoders(encStr) {
			if verifyHEVCEncoderProfile(ctx, ffmpegPath, cand, false) == nil {
				h265Enc = cand
				h265HDR = ddagrab && verifyHEVCEncoderProfile(ctx, ffmpegPath, cand, true) == nil
				break
			}
		}
	} else {
		h264Enc = "h264_mf"
	}
	audioBackend, audioReady = probePlatformAudio(ctx)

	c.mu.Lock()
	c.hasDDAGrab = ddagrab
	c.h264Encoder = h264Enc
	c.h265Encoder = h265Enc
	c.h265HDRReady = h265HDR
	c.audioBackend = audioBackend
	c.audioReady = audioReady
	c.probeAt = time.Now()
	c.mu.Unlock()
	return ddagrab, h264Enc, h265Enc, h265HDR, audioBackend, audioReady
}

func (c *WindowsCapturer) Capabilities(ctx context.Context) CaptureCapabilities {
	ffmpegPath, ffmpegErr := resolveWindowsFFmpeg()
	ddagrab, h264Enc, h265Enc, h265HDR, audioBackend, audioReady := c.probeRuntime(ctx, ffmpegPath)

	encoders := []string{}
	if h264Enc != "" {
		encoders = append(encoders, h264Enc)
	}
	if h265Enc != "" {
		encoders = append(encoders, h265Enc)
		if h265HDR {
			encoders = append(encoders, h265Enc+"_hdr10")
		}
	}
	if ffmpegErr == nil {
		encoders = append(encoders, "software-vp8")
	}
	displayServer := "dxgi"
	if ffmpegErr == nil && !ddagrab {
		displayServer = "gdi"
	}
	hint := ""
	if ffmpegErr != nil {
		hint = "Install the TailAssist Windows package (includes bundled ffmpeg.exe for DXGI capture) or place ffmpeg.exe beside tailassist-desktop.exe."
	}
	return CaptureCapabilities{
		Backend:            c.BackendName(),
		DisplayServer:      displayServer,
		HardwareEncoders:   encoders,
		AudioBackend:       audioBackend,
		AudioReady:         audioReady,
		AudioExclusionMode: "wasapi-exclude-process-tree",
		ExcludedPID:        os.Getpid(),
		CaptureReady:       ffmpegErr == nil,
		HEVCSupported:      h265Enc != "",
		HDRSupported:       h265HDR,
		PermissionsHint:    hint,
	}
}

func (c *WindowsCapturer) ListDisplays(_ context.Context) ([]DisplayInfo, error) {
	if displays := enumerateWindowsMonitors(); len(displays) > 0 {
		return displays, nil
	}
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

func enumerateWindowsMonitors() []DisplayInfo {
	var displays []DisplayInfo
	cb := syscall.NewCallback(func(hMonitor, _, _, _ uintptr) uintptr {
		var info winMonitorInfoEx
		info.Size = uint32(unsafe.Sizeof(info))
		ok, _, _ := procGetMonitorInfoW.Call(hMonitor, uintptr(unsafe.Pointer(&info)))
		if ok == 0 {
			return 1
		}
		w := int(info.Monitor.Right - info.Monitor.Left)
		h := int(info.Monitor.Bottom - info.Monitor.Top)
		if w <= 0 || h <= 0 {
			return 1
		}
		idx := len(displays)
		name := syscall.UTF16ToString(info.Device[:])
		if name == "" {
			name = fmt.Sprintf("Display %d", idx+1)
		}
		displays = append(displays, DisplayInfo{
			ID:      fmt.Sprintf("display-%d", idx),
			Name:    name,
			X:       int(info.Monitor.Left),
			Y:       int(info.Monitor.Top),
			Width:   w,
			Height:  h,
			Scale:   1.0,
			Primary: (info.Flags & monitorInfoPrim) != 0,
		})
		return 1
	})
	_, _, _ = procEnumDisplayMonitors.Call(0, 0, cb, 0)
	return displays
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
	ffmpegPath, err := resolveWindowsFFmpeg()
	if err != nil {
		return ErrNoCaptureTool
	}

	ddagrab, h264Enc, h265Enc, h265HDR, _, _ := c.probeRuntime(ctx, ffmpegPath)
	reqCodec := normalizeCaptureCodec(opts.Codec)
	wantHDR := opts.HDR || reqCodec == "h265_hdr"
	useH265 := reqCodec == "h265" || reqCodec == "h265_hdr" || wantHDR
	if useH265 && h265Enc == "" {
		return fmt.Errorf("HEVC capture requires a working NVENC, QuickSync, AMF, or MediaFoundation hardware encoder")
	}
	useHDR := useH265 && wantHDR && h265HDR && ddagrab && !opts.AllowTestPattern

	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return nil
	}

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

	runCtx, cancel := context.WithCancel(context.Background())
	var target *DisplayInfo
	if !opts.AllowTestPattern {
		if displays, lErr := c.ListDisplays(ctx); lErr == nil {
			if matched, found := FindDisplayByID(displays, displayID); found {
				target = &matched
			}
		}
	}
	useH264 := reqCodec == "h264" || ((reqCodec == "" || reqCodec == "auto") && !opts.AllowTestPattern)
	maxW, maxH := opts.EffectiveMaxBounds()

	showCursor := opts.ShowCursorEnabled()
	args := buildWindowsCaptureArgs(windowsCaptureArgSpec{
		DisplayID:        displayID,
		Target:           target,
		FPS:              fps,
		MaxWidth:         maxW,
		MaxHeight:        maxH,
		BitrateKbps:      bitrateKbps,
		UseH264:          useH264,
		UseH265:          useH265,
		HDR:              useHDR,
		H265Encoder:      h265Enc,
		H264Encoder:      h264Enc,
		UseDDAGrab:       ddagrab && !opts.AllowTestPattern,
		HideCursor:       !showCursor,
		AllowTestPattern: opts.AllowTestPattern,
	})

	cmd := exec.CommandContext(runCtx, ffmpegPath, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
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

	optsCopy := opts
	sc := showCursor
	optsCopy.ShowCursor = &sc

	done := make(chan struct{})
	c.running = true
	c.cancel = cancel
	c.done = done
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

	defaultDur := time.Second / time.Duration(fps)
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
				if useHDR {
					codec = "h265_hdr"
				}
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

// SetShowCursor updates whether the Windows host OS cursor is drawn into the
// captured video stream (ddagrab/gdigrab draw_mouse=0 vs draw_mouse=1).
func (c *WindowsCapturer) SetShowCursor(show bool) error {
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
	nextOpts := *c.lastOpts
	sc := show
	nextOpts.ShowCursor = &sc
	c.mu.Unlock()

	_ = c.Stop()
	return c.Start(context.Background(), nextOpts)
}
