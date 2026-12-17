//go:build windows

package capture

import (
	"context"
	"encoding/json"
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

// resolveWindowsNativeCaptureHelper discovers the optional native DXGI + Media
// Foundation helper (`tailassist-win-capture.exe`). When present and healthy it
// provides multi-GPU DXGI capture, FP16 HDR->SDR tone-mapping, and live keyframe
// / bitrate control without spawning ffmpeg; when absent, WindowsCapturer falls
// back seamlessly to the existing bundled ffmpeg pipeline.
func resolveWindowsNativeCaptureHelper() string {
	if envPath := strings.TrimSpace(os.Getenv("TAILASSIST_WIN_CAPTURE_BIN")); envPath != "" {
		if info, err := os.Stat(envPath); err == nil && !info.IsDir() {
			return envPath
		}
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TAILASSIST_WIN_NATIVE_CAPTURE")), "0") {
		return ""
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "tailassist-win-capture.exe")
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			return cand
		}
	}
	return ""
}

type winNativeProbeResult struct {
	OK          bool `json:"ok"`
	DXGI        bool `json:"dxgi"`
	MF          bool `json:"mf"`
	GDIFallback bool `json:"gdi_fallback"`
	H264        bool `json:"h264"`
	HEVC        bool `json:"hevc"`
	HEVC10Bit   bool `json:"hevc_10bit"`
	AV1         bool `json:"av1,omitempty"`
	GPUZeroCopy bool `json:"gpu_zero_copy,omitempty"`
	AsyncMFT    bool `json:"async_mft,omitempty"`
}

func probeWindowsNativeHelper(ctx context.Context, helperPath string) (winNativeProbeResult, bool) {
	if helperPath == "" {
		return winNativeProbeResult{}, false
	}
	pCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pCtx, helperPath, "--self-test")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.Output()
	if err != nil {
		return winNativeProbeResult{}, false
	}
	var res winNativeProbeResult
	if err := json.Unmarshal(out, &res); err != nil || !res.OK || !res.MF || (!res.DXGI && !res.GDIFallback) {
		return winNativeProbeResult{}, false
	}
	return res, true
}

// WindowsCapturer implements Windows display discovery via Win32 EnumDisplayMonitors,
// WASAPI process-tree audio echo exclusion metadata, optional native DXGI +
// MediaFoundation helper capture, and GPU DXGI Desktop Duplication (`ddagrab`
// with automatic `gdigrab` fallback) + hardware NVENC/QSV/AMF/MediaFoundation H.264.
type WindowsCapturer struct {
	mu            sync.Mutex
	starting      bool
	running       bool
	gen           uint64
	cancel        context.CancelFunc
	done          chan struct{}
	nativeSession *winNativeBridgeSession
	showCursor    bool
	lastOpts      *CaptureOptions
	probeAt       time.Time
	probePath     string
	hasDDAGrab    bool
	h264Encoder   string
	h265Encoder   string
	nativeHelper  string
	nativeH264    bool
	nativeHEVC    bool
	nativeHEVC10  bool
	nativeAV1     bool
	audioBackend  string
	audioReady    bool
}

// NewPlatformCapturer returns the Windows DXGI / MediaFoundation capturer.
func NewPlatformCapturer() Capturer {
	return newServiceAwareCapturer()
}

func (c *WindowsCapturer) BackendName() string { return "windows-dxgi-mediafoundation" }

func (c *WindowsCapturer) probeRuntime(ctx context.Context, ffmpegPath string) (ddagrab bool, h264Enc string, h265Enc string, h265HDR bool, audioBackend string, audioReady bool) {
	c.mu.Lock()
	if c.probePath == ffmpegPath && !c.probeAt.IsZero() && time.Since(c.probeAt) < winProbeCacheTTL {
		d, e, e5, h10, ab, ar := c.hasDDAGrab, c.h264Encoder, c.h265Encoder, c.nativeHEVC10, c.audioBackend, c.audioReady
		c.mu.Unlock()
		return d, e, e5, h10, ab, ar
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
		h264Enc, h265Enc = selectWindowsEncoders(string(encOut), func(encoder string) bool {
			probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			cmd := exec.CommandContext(probeCtx, ffmpegPath, windowsEncoderProbeArgs(encoder)...)
			cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
			return cmd.Run() == nil
		})
	}
	audioBackend, audioReady = probePlatformAudio(ctx)
	nativePath := resolveWindowsNativeCaptureHelper()
	nativeProbe, nativeOK := probeWindowsNativeHelper(ctx, nativePath)
	if !nativeOK {
		nativePath = ""
	}
	if ctx.Err() != nil {
		return ddagrab, h264Enc, h265Enc, false, audioBackend, audioReady
	}

	c.mu.Lock()
	c.hasDDAGrab = ddagrab
	c.h264Encoder = h264Enc
	c.h265Encoder = h265Enc
	c.nativeHelper = nativePath
	c.nativeH264 = nativeOK && nativeProbe.H264
	c.nativeHEVC = nativeOK && nativeProbe.HEVC
	c.nativeHEVC10 = nativeOK && nativeProbe.HEVC10Bit
	c.nativeAV1 = nativeOK && nativeProbe.AV1
	c.audioBackend = audioBackend
	c.audioReady = audioReady
	c.probePath = ffmpegPath
	c.probeAt = time.Now()
	c.mu.Unlock()
	return ddagrab, h264Enc, h265Enc, nativeOK && nativeProbe.HEVC10Bit, audioBackend, audioReady
}

func (c *WindowsCapturer) Capabilities(ctx context.Context) CaptureCapabilities {
	ffmpegPath, ffmpegErr := resolveWindowsFFmpeg()
	ddagrab, h264Enc, h265Enc, _, audioBackend, audioReady := c.probeRuntime(ctx, ffmpegPath)

	c.mu.Lock()
	nativeReady := c.nativeHelper != "" && c.nativeH264
	nativeHEVC := c.nativeHelper != "" && c.nativeHEVC
	nativeHEVC10 := c.nativeHelper != "" && c.nativeHEVC10
	nativeAV1 := c.nativeHelper != "" && c.nativeAV1
	c.mu.Unlock()

	encoders := []string{}
	if nativeReady {
		encoders = append(encoders, "dxgi_mf_native_h264")
	}
	if nativeHEVC {
		encoders = append(encoders, "dxgi_mf_native_hevc")
	}
	if nativeHEVC10 {
		encoders = append(encoders, "dxgi_mf_native_hevc_10bit")
	}
	if nativeAV1 {
		encoders = append(encoders, "dxgi_mf_native_av1")
	}
	if h264Enc != "" {
		encoders = append(encoders, h264Enc)
	}
	if h265Enc != "" {
		encoders = append(encoders, h265Enc)
	}
	if ffmpegErr == nil {
		encoders = append(encoders, "software-vp8")
	}
	displayServer := "dxgi"
	if !nativeReady && ffmpegErr == nil && !ddagrab {
		displayServer = "gdi"
	}
	hint := ""
	if !nativeReady && ffmpegErr != nil {
		hint = "Install the TailConnect Windows package (includes tailassist-win-capture.exe for DXGI/GDI Media Foundation capture) or place ffmpeg.exe beside tailassist-desktop.exe."
	}
	var exclusionMode string
	var excludedPID int
	if audioReady && isWindowsProcessLoopback(audioBackend) {
		exclusionMode, excludedPID = winLoopbackMode, os.Getpid()
	}
	return CaptureCapabilities{
		Backend:            c.BackendName(),
		DisplayServer:      displayServer,
		HardwareEncoders:   encoders,
		AudioBackend:       audioBackend,
		AudioReady:         audioReady,
		AudioExclusionMode: exclusionMode,
		ExcludedPID:        excludedPID,
		CaptureReady:       nativeReady || ffmpegErr == nil,
		HEVCSupported:      nativeHEVC || h265Enc != "",
		HDRSupported:       nativeHEVC10,
		AV1Supported:       nativeAV1,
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

var (
	winEnumMu     sync.Mutex
	winEnumOnce   sync.Once
	winEnumCB     uintptr
	winEnumResult []DisplayInfo
)

func enumerateWindowsMonitors() []DisplayInfo {
	winEnumOnce.Do(func() {
		winEnumCB = syscall.NewCallback(func(hMonitor, _, _, _ uintptr) uintptr {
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
			idx := len(winEnumResult)
			name := syscall.UTF16ToString(info.Device[:])
			if name == "" {
				name = fmt.Sprintf("Display %d", idx+1)
			}
			winEnumResult = append(winEnumResult, DisplayInfo{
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
	})
	winEnumMu.Lock()
	winEnumResult = nil
	_, _, _ = procEnumDisplayMonitors.Call(0, 0, winEnumCB, 0)
	displays := append([]DisplayInfo(nil), winEnumResult...)
	winEnumResult = nil
	winEnumMu.Unlock()
	return orderWindowsDisplays(displays)
}

// BuildAudioExclusion describes the requested process loopback policy. The
// capabilities probe reports whether the active backend can enforce it.
func (c *WindowsCapturer) BuildAudioExclusion(_ context.Context, cfg AudioCaptureConfig) AudioExclusionPlan {
	return AudioExclusionPlan{
		Mode:         winLoopbackMode,
		ExcludedPIDs: NormalizedExcludedPIDs(cfg),
	}
}

func (c *WindowsCapturer) Start(ctx context.Context, opts CaptureOptions) error {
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

	ffmpegPath, ffmpegErr := resolveWindowsFFmpeg()
	ddagrab, h264Enc, h265Enc, _, _, _ := c.probeRuntime(ctx, ffmpegPath)
	if err := ctx.Err(); err != nil {
		return err
	}

	c.mu.Lock()
	nativeHelper := c.nativeHelper
	nativeH264 := c.nativeH264
	nativeHEVC := c.nativeHEVC
	nativeHEVC10 := c.nativeHEVC10
	c.mu.Unlock()

	reqCodec := normalizeCaptureCodec(opts.Codec)
	wantHDR := opts.HDR || reqCodec == "h265_hdr"
	if wantHDR && (nativeHelper == "" || !nativeHEVC10) {
		return fmt.Errorf("10-bit HDR capture requires a Media Foundation HEVC Main 10 encoder on this Windows host; use SDR or Auto dynamic range")
	}
	useH265 := reqCodec == "h265" || wantHDR
	useNativeHelper := nativeHelper != "" && !opts.AllowTestPattern && reqCodec != "vp8" &&
		((wantHDR && nativeHEVC10) || (useH265 && !wantHDR && nativeHEVC) || (!useH265 && nativeH264))
	if !useNativeHelper && ffmpegErr != nil {
		return ErrNoCaptureTool
	}
	if useH265 && !useNativeHelper && h265Enc == "" {
		return fmt.Errorf("HEVC capture requires a working NVENC, QuickSync, AMF, or MediaFoundation hardware encoder")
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

	var target *DisplayInfo
	if !opts.AllowTestPattern {
		if displays, lErr := c.ListDisplays(ctx); lErr == nil {
			if matched, found := findWindowsDisplay(displays, displayID); found {
				target = &matched
			}
		}
	}
	useH264 := reqCodec == "h264" || ((reqCodec == "" || reqCodec == "auto") && !opts.AllowTestPattern && h264Enc != "")
	maxW, maxH := opts.EffectiveMaxBounds()

	showCursor := opts.ShowCursorEnabled()
	spec := windowsCaptureArgSpec{
		DisplayID:        displayID,
		Target:           target,
		FPS:              fps,
		MaxWidth:         maxW,
		MaxHeight:        maxH,
		BitrateKbps:      bitrateKbps,
		UseH264:          useH264,
		UseH265:          useH265,
		H265Encoder:      h265Enc,
		H264Encoder:      h264Enc,
		UseDDAGrab:       ddagrab && !opts.AllowTestPattern,
		HideCursor:       !showCursor,
		AllowTestPattern: opts.AllowTestPattern,
	}

	c.mu.Lock()
	if c.running || c.gen != gen {
		c.mu.Unlock()
		return nil
	}

	runCtx, cancel := context.WithCancel(context.Background())
	startFFmpeg := func(curSpec windowsCaptureArgSpec) (*exec.Cmd, io.ReadCloser, error) {
		if wantHDR {
			return nil, nil, fmt.Errorf("HDR capture requires the native Windows capture helper")
		}
		if useH265 && h265Enc == "" {
			return nil, nil, fmt.Errorf("HEVC encoder unavailable")
		}
		if useH264 && h264Enc == "" {
			return nil, nil, fmt.Errorf("H.264 encoder unavailable")
		}
		cmd := exec.CommandContext(runCtx, ffmpegPath, buildWindowsCaptureArgs(curSpec)...)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
		stdout, pipeErr := cmd.StdoutPipe()
		if pipeErr != nil {
			return nil, nil, pipeErr
		}
		cmd.Stderr = io.Discard
		if startErr := cmd.Start(); startErr != nil {
			return nil, nil, startErr
		}
		return cmd, stdout, nil
	}

	var (
		nativeSess *winNativeBridgeSession
		cmd        *exec.Cmd
		stdout     io.ReadCloser
		err        error
	)
	if useNativeHelper {
		nativeCodec := "h264"
		switch normalizeCaptureCodec(opts.Codec) {
		case "av1":
			nativeCodec = "av1"
		case "h265", "h265_hdr":
			nativeCodec = "h265"
		default:
			if useH265 {
				nativeCodec = "h265"
			}
		}
		nativeArgs := buildWinNativeCaptureArgs(winNativeCaptureSpec{
			DisplayID:   displayID,
			FPS:         fps,
			BitrateKbps: bitrateKbps,
			MaxWidth:    maxW,
			MaxHeight:   maxH,
			Codec:       nativeCodec,
			HDR:         wantHDR,
			Chroma444:   opts.Chroma444,
			ShowCursor:  showCursor,
		})
		nativeSess, err = startWinNativeBridgeSession(runCtx, nativeHelper, nativeArgs, displayID, func(hc *exec.Cmd) {
			hc.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
		})
		if err != nil {
			useNativeHelper = false
		}
	}
	if !useNativeHelper {
		if ffmpegErr != nil {
			cancel()
			c.mu.Unlock()
			return ErrNoCaptureTool
		}
		cmd, stdout, err = startFFmpeg(spec)
		if err != nil {
			cancel()
			c.mu.Unlock()
			return err
		}
	}

	optsCopy := opts
	sc := showCursor
	optsCopy.ShowCursor = &sc

	done := make(chan struct{})
	c.running = true
	c.cancel = cancel
	c.done = done
	c.nativeSession = nativeSess
	c.showCursor = showCursor
	c.lastOpts = &optsCopy
	c.mu.Unlock()

	audioDone := startCaptureAudio(ctx, runCtx, opts)

	defaultDur := time.Second / time.Duration(fps)
	go func() {
		defer close(done)
		defer func() {
			cancel()
			<-audioDone
			c.mu.Lock()
			if c.done == done {
				c.running = false
				c.cancel = nil
				c.nativeSession = nil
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

		runStream := func(curCmd *exec.Cmd, curStdout io.ReadCloser) (framesEmitted int) {
			// A malformed access unit can stop the reader while FFmpeg is
			// still writing. Terminate before Wait so fallback cannot block.
			defer func() {
				_ = curCmd.Process.Kill()
				_ = curCmd.Wait()
			}()
			if useH264 || useH265 {
				codec := "h264"
				if useH265 {
					codec = "h265"
				}
				reader := newAnnexBFrameReader(curStdout, codec)
				for {
					select {
					case <-runCtx.Done():
						return framesEmitted
					case <-ctx.Done():
						cancel()
						return framesEmitted
					default:
					}
					frame, fErr := reader.NextFrame(displayID, defaultDur)
					if fErr != nil {
						return framesEmitted
					}
					frame.Duration = nextDur()
					framesEmitted++
					if opts.OnVideoFrame != nil {
						opts.OnVideoFrame(frame)
					}
				}
			}
			reader, rErr := NewIVFReader(curStdout)
			if rErr != nil {
				return framesEmitted
			}
			for {
				select {
				case <-runCtx.Done():
					return framesEmitted
				case <-ctx.Done():
					cancel()
					return framesEmitted
				default:
				}
				frame, fErr := reader.NextFrame(displayID, defaultDur)
				if fErr != nil {
					return framesEmitted
				}
				frame.Duration = nextDur()
				framesEmitted++
				if opts.OnVideoFrame != nil {
					opts.OnVideoFrame(frame)
				}
			}
		}

		if nativeSess != nil {
			nativeFrames := 0
			for {
				select {
				case <-runCtx.Done():
					_ = nativeSess.Close()
					return
				case <-ctx.Done():
					cancel()
					_ = nativeSess.Close()
					return
				default:
				}
				frame, fErr := nativeSess.NextFrame()
				if fErr != nil {
					break
				}
				frame.Duration = nextDur()
				nativeFrames++
				if opts.OnVideoFrame != nil {
					opts.OnVideoFrame(frame)
				}
			}
			_ = nativeSess.Close()
			c.mu.Lock()
			if c.nativeSession == nativeSess {
				c.nativeSession = nil
			}
			c.mu.Unlock()
			if nativeFrames > 0 || runCtx.Err() != nil || ctx.Err() != nil || ffmpegErr != nil {
				return
			}
			// Native helper exited with 0 frames: fall back seamlessly to ffmpeg.
			if fbCmd, fbStdout, fbErr := startFFmpeg(spec); fbErr == nil {
				cmd, stdout = fbCmd, fbStdout
			} else {
				return
			}
		}

		frames := runStream(cmd, stdout)
		// If ddagrab exits immediately with 0 frames (e.g. secondary GPU or
		// virtual display adapter not on DXGI adapter 0), automatically fall
		// back to gdigrab bounded to the target monitor's exact desktop rect.
		if frames == 0 && spec.UseDDAGrab && runCtx.Err() == nil && ctx.Err() == nil {
			fbSpec := spec
			fbSpec.UseDDAGrab = false
			if fbCmd, fbStdout, fbErr := startFFmpeg(fbSpec); fbErr == nil {
				runStream(fbCmd, fbStdout)
			}
		}
	}()
	return nil
}

func (c *WindowsCapturer) Stop() error {
	c.mu.Lock()
	c.gen++
	cancel := c.cancel
	done := c.done
	nativeSess := c.nativeSession
	c.nativeSession = nil
	c.mu.Unlock()
	if nativeSess != nil {
		_ = nativeSess.sendControl(winNativeControlCommand{Kind: "stop"})
	}
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}

	return nil
}

func (c *WindowsCapturer) IsRunning() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}

// RequestKeyframe triggers an immediate hardware IDR frame when the native
// DXGI/MediaFoundation capture helper is active.
func (c *WindowsCapturer) RequestKeyframe() error {
	c.mu.Lock()
	sess := c.nativeSession
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.RequestKeyframe()
}

// TuneCapture updates bitrate/FPS live when the native Windows helper is active.
func (c *WindowsCapturer) TuneCapture(bitrateKbps, targetFPS int) error {
	c.mu.Lock()
	sess := c.nativeSession
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.Tune(bitrateKbps, targetFPS)
}

// Tune implements LiveTuner while the native DXGI/MediaFoundation helper is
// running. The ffmpeg fallback cannot retune in place and reports
// ErrNotImplemented so the caller can decide whether to restart it.
func (c *WindowsCapturer) Tune(fps, bitrateKbps int) error {
	c.mu.Lock()
	sess := c.nativeSession
	c.mu.Unlock()
	if sess == nil {
		return ErrNotImplemented
	}
	if fps <= 0 {
		fps = 60
	}
	if fps > 120 {
		fps = 120
	}
	if bitrateKbps <= 0 {
		bitrateKbps = 6000
	}
	if bitrateKbps > 40000 {
		bitrateKbps = 40000
	}
	return sess.Tune(bitrateKbps, fps)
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
	if c.nativeSession != nil {
		sess := c.nativeSession
		c.showCursor = show
		c.mu.Unlock()
		return sess.SetShowCursor(show)
	}
	nextOpts := *c.lastOpts
	sc := show
	nextOpts.ShowCursor = &sc
	c.mu.Unlock()

	_ = c.Stop()
	return c.Start(context.Background(), nextOpts)
}
