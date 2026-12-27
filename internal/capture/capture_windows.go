//go:build windows

package capture

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/itsarvinddev/tailconnect/internal/appname"
	"github.com/itsarvinddev/tailconnect/internal/windowsservice"
)

var (
	winUser32               = syscall.NewLazyDLL("user32.dll")
	procGetSystemMetric     = winUser32.NewProc("GetSystemMetrics")
	procEnumDisplayMonitors = winUser32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW     = winUser32.NewProc("GetMonitorInfoW")
	procSetDPIContext       = winUser32.NewProc("SetProcessDpiAwarenessContext")
	procSetDPIAware         = winUser32.NewProc("SetProcessDPIAware")
)

const (
	smCXScreen         = 0
	smCYScreen         = 1
	monitorInfoPrim    = 1
	cchDeviceNameSize  = 32
	winProbeCacheTTL   = 30 * time.Second
	winSelfTestTimeout = 8 * time.Second
	winFailureBackoff  = 3 * time.Second
	winCaptureFailed   = "This PC could not capture its screen. Restart TailConnect or update the graphics driver, then share again."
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

func resolveWindowsFFmpeg() (string, error) {
	if envPath := strings.TrimSpace(os.Getenv("TAILCONNECT_FFMPEG_PATH")); envPath != "" {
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
			filepath.Join("TailConnect", "ffmpeg.exe"),
			filepath.Join("TailConnect", "bin", "ffmpeg.exe"),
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

func resolveWindowsNativeCaptureHelper() string {
	if envPath := strings.TrimSpace(os.Getenv("TAILCONNECT_WIN_CAPTURE_BIN")); envPath != "" {
		if info, err := os.Stat(envPath); err == nil && !info.IsDir() {
			return envPath
		}
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TAILCONNECT_WIN_NATIVE_CAPTURE")), "0") {
		return ""
	}
	if exe, err := os.Executable(); err == nil {
		cand := appname.InstalledPath(filepath.Dir(exe), "tailconnect-win-capture.exe")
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
	pCtx, cancel := context.WithTimeout(ctx, winSelfTestTimeout)
	defer cancel()
	cmd := exec.CommandContext(pCtx, helperPath, "--self-test")
	cmd.SysProcAttr = hiddenWindowAttr()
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

type WindowsCapturer struct {
	mu            sync.Mutex
	starting      bool
	running       bool
	gen           uint64
	cancel        context.CancelFunc
	done          chan struct{}
	nativeSession *winNativeBridgeSession
	nativeActive  bool
	tunedKbps     int
	tunedFPS      int
	fallbacks     winNativeFallbacks
	failedAt      time.Time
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

// Windows GetMonitorInfo reports scaled coordinates to a process that is not DPI aware.
func enableProcessDPIAwareness() {
	const perMonitorAwareV2 = ^uintptr(3)
	if procSetDPIContext.Find() == nil {
		if ok, _, _ := procSetDPIContext.Call(perMonitorAwareV2); ok != 0 {
			return
		}
	}
	_, _, _ = procSetDPIAware.Call()
}

func NewPlatformCapturer() Capturer {
	enableProcessDPIAwareness()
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
		fCmd.SysProcAttr = hiddenWindowAttr()
		filtersOut, _ := fCmd.CombinedOutput()
		fCancel()
		ddagrab = supportsWindowsDDAGrab(string(filtersOut))

		eCtx, eCancel := context.WithTimeout(ctx, 2*time.Second)
		eCmd := exec.CommandContext(eCtx, ffmpegPath, "-hide_banner", "-encoders")
		eCmd.SysProcAttr = hiddenWindowAttr()
		encOut, _ := eCmd.CombinedOutput()
		eCancel()
		h264Enc, h265Enc = selectWindowsEncoders(string(encOut), func(encoder string) bool {
			probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			cmd := exec.CommandContext(probeCtx, ffmpegPath, windowsEncoderProbeArgs(encoder)...)
			cmd.SysProcAttr = hiddenWindowAttr()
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
	recentFailure := !c.failedAt.IsZero() && time.Since(c.failedAt) < winNativeFallbackMemory
	c.mu.Unlock()
	now := time.Now()
	nativeHEVC = nativeHEVC && c.fallbacks.usable(winNativeRung{Codec: "h265"}, now)
	nativeHEVC10 = nativeHEVC10 && c.fallbacks.usable(winNativeRung{Codec: "h265", HDR: true}, now)
	nativeAV1 = nativeAV1 && c.fallbacks.usable(winNativeRung{Codec: "av1"}, now)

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
		hint = "Install the TailConnect Windows package (includes the native DXGI/GDI Media Foundation capture helper) or place ffmpeg.exe beside the TailConnect program."
	} else if recentFailure {
		hint = winCaptureFailed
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
		CaptureReady:       (nativeReady || ffmpegErr == nil) && !recentFailure,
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
	nativeAV1 := c.nativeAV1
	c.mu.Unlock()

	reqCodec := normalizeCaptureCodec(opts.Codec)
	wantHDR := opts.HDR || reqCodec == "h265_hdr"
	if wantHDR && (nativeHelper == "" || !nativeHEVC10) {
		return fmt.Errorf("10-bit HDR capture requires a Media Foundation HEVC Main 10 encoder on this Windows host; use SDR or Auto dynamic range")
	}
	useH265 := reqCodec == "h265" || wantHDR
	nativeCodec := "h264"
	switch {
	case wantHDR, useH265 && nativeHEVC:
		nativeCodec = "h265"
	case reqCodec == "av1" && nativeAV1:
		nativeCodec = "av1"
	}
	var rungs []winNativeRung
	if nativeHelper != "" && !opts.AllowTestPattern && reqCodec != "vp8" && (!useH265 || nativeHEVC || wantHDR || h265Enc == "") {
		all := winNativeRungs(nativeCodec, wantHDR, nativeH264)
		rungs = c.fallbacks.filter(all, time.Now())
		if len(rungs) == 0 && ffmpegErr != nil {
			c.fallbacks.forgetH264()
			rungs = c.fallbacks.filter(all, time.Now())
		}
	}
	useNativeHelper := len(rungs) > 0
	if !useNativeHelper && ffmpegErr != nil {
		return ErrNoCaptureTool
	}
	useH265 = useH265 && !wantHDR && !useNativeHelper && h265Enc != ""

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
	singleDisplay := true
	if !opts.AllowTestPattern {
		if displays, lErr := c.ListDisplays(ctx); lErr == nil {
			singleDisplay = len(displays) == 1
			if matched, found := findWindowsDisplay(displays, displayID); found {
				target = &matched
			}
		}
	}
	useH264 := !useH265 && reqCodec != "vp8" && h264Enc != "" && (reqCodec == "h264" || !opts.AllowTestPattern)
	maxW, maxH := opts.EffectiveMaxBounds()

	showCursor := opts.ShowCursorEnabled()
	spec := windowsCaptureArgSpec{
		DisplayID:   displayID,
		Target:      target,
		FPS:         fps,
		MaxWidth:    maxW,
		MaxHeight:   maxH,
		BitrateKbps: bitrateKbps,
		UseH264:     useH264,
		UseH265:     useH265,
		H265Encoder: h265Enc,
		H264Encoder: h264Enc,
		// ddagrab numbers outputs differently from EnumDisplayMonitors, so with several monitors it could share the wrong one.
		UseDDAGrab:       ddagrab && !opts.AllowTestPattern && singleDisplay,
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
		cmd := exec.CommandContext(runCtx, ffmpegPath, buildWindowsCaptureArgs(curSpec)...)
		cmd.SysProcAttr = hiddenWindowAttr()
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
		cmd    *exec.Cmd
		stdout io.ReadCloser
		err    error
	)
	if !useNativeHelper {
		cmd, stdout, err = startFFmpeg(spec)
		if err != nil {
			cancel()
			c.mu.Unlock()
			return err
		}
	}
	helperDisplay := displayID
	if target != nil && target.Name != "" {
		helperDisplay = target.Name
	}
	startNative := func(rung winNativeRung) (*winNativeBridgeSession, error) {
		c.mu.Lock()
		rungSpec := winNativeCaptureSpec{
			DisplayID:   helperDisplay,
			FPS:         cmp.Or(c.tunedFPS, fps),
			BitrateKbps: cmp.Or(c.tunedKbps, bitrateKbps),
			MaxWidth:    maxW,
			MaxHeight:   maxH,
			Codec:       rung.Codec,
			HDR:         rung.HDR,
			Chroma444:   opts.Chroma444 && rung.Codec != "h264",
			ShowCursor:  c.showCursor,
			Software:    rung.Software,
			GDI:         rung.GDI,
		}
		c.mu.Unlock()
		return startWinNativeBridgeSession(runCtx, nativeHelper, buildWinNativeCaptureArgs(rungSpec), displayID, func(hc *exec.Cmd) {
			hc.SysProcAttr = hiddenWindowAttr()
		})
	}

	optsCopy := opts
	sc := showCursor
	optsCopy.ShowCursor = &sc

	done := make(chan struct{})
	c.running = true
	c.cancel = cancel
	c.done = done
	c.nativeSession = nil
	c.nativeActive = useNativeHelper
	c.tunedKbps, c.tunedFPS = 0, 0
	c.showCursor = showCursor
	c.lastOpts = &optsCopy
	c.mu.Unlock()

	audioDone := startCaptureAudio(ctx, runCtx, opts)

	defaultDur := time.Second / time.Duration(fps)
	go func() {
		defer close(done)
		defer context.AfterFunc(ctx, cancel)()
		defer func() {
			cancel()
			<-audioDone
			c.mu.Lock()
			if c.done == done {
				c.running = false
				c.cancel = nil
				c.nativeSession = nil
				c.nativeActive = false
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

		delivered := false
		emit := func(frame VideoFrame) {
			frame.Duration = nextDur()
			if !delivered {
				delivered = true
				c.mu.Lock()
				c.failedAt = time.Time{}
				c.mu.Unlock()
			}
			if opts.OnVideoFrame != nil {
				opts.OnVideoFrame(frame)
			}
		}

		runStream := func(curCmd *exec.Cmd, curStdout io.ReadCloser) (framesEmitted int) {
			defer func() {
				_ = curCmd.Process.Kill()
				_ = curCmd.Wait()
			}()
			watchdog := time.AfterFunc(winNativeFirstFrameTimeout, func() { _ = curCmd.Process.Kill() })
			defer watchdog.Stop()
			if spec.UseH264 || spec.UseH265 {
				codec := "h264"
				if spec.UseH265 {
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
					watchdog.Stop()
					framesEmitted++
					emit(frame)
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
				watchdog.Stop()
				framesEmitted++
				emit(frame)
			}
		}

		if useNativeHelper {
			var paramSets annexBParameterSets
			supervisor := winNativeSupervisor{
				rungs:     rungs,
				fallbacks: &c.fallbacks,
				start:     startNative,
				paused:    windowsservice.NeedsSecureDesktop,
				onSession: func(sess *winNativeBridgeSession) {
					paramSets = annexBParameterSets{}
					c.mu.Lock()
					if c.done == done {
						c.nativeSession = sess
					}
					c.mu.Unlock()
				},
				onFrame: func(frame VideoFrame) {
					paramSets.ensure(&frame)
					emit(frame)
				},
				firstFrame: winNativeFirstFrameTimeout,
				stall:      winNativeStallTimeout,
				healthy:    winNativeHealthyRun,
			}
			supervisor.run(runCtx)
			if runCtx.Err() != nil {
				return
			}
			log.Printf("windows capture: the native helper failed: %s", c.fallbacks.lastReason())
			c.mu.Lock()
			c.nativeActive = false
			c.mu.Unlock()
			delivered = false
			if ffmpegErr == nil {
				if cmd, stdout, err = startFFmpeg(spec); err != nil {
					cmd = nil
				}
			}
		}

		frames := 0
		if cmd != nil {
			frames = runStream(cmd, stdout)
		}
		// ddagrab exits with zero frames for displays not on DXGI adapter 0 (such as secondary GPUs or virtual adapters), so fall back to gdigrab.
		if frames == 0 && cmd != nil && spec.UseDDAGrab && runCtx.Err() == nil {
			fbSpec := spec
			fbSpec.UseDDAGrab = false
			if fbCmd, fbStdout, fbErr := startFFmpeg(fbSpec); fbErr == nil {
				frames = runStream(fbCmd, fbStdout)
			}
		}
		if frames > 0 || runCtx.Err() != nil || windowsservice.NeedsSecureDesktop() {
			return
		}
		c.fallbacks.forgetH264()
		c.mu.Lock()
		c.failedAt = time.Now()
		c.mu.Unlock()
		if opts.OnCaptureFailed != nil {
			opts.OnCaptureFailed(winCaptureFailed)
		}
		sleepContext(runCtx, winFailureBackoff)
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

func (c *WindowsCapturer) RequestKeyframe() error {
	c.mu.Lock()
	sess := c.nativeSession
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.RequestKeyframe()
}

func (c *WindowsCapturer) TuneCapture(bitrateKbps, targetFPS int) error {
	c.mu.Lock()
	c.tunedKbps, c.tunedFPS = max(bitrateKbps, 0), max(targetFPS, 0)
	sess := c.nativeSession
	c.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.Tune(bitrateKbps, targetFPS)
}

func (c *WindowsCapturer) Tune(fps, bitrateKbps int) error {
	c.mu.Lock()
	active := c.nativeActive
	c.mu.Unlock()
	if !active {
		return ErrNotImplemented
	}
	if fps <= 0 {
		fps = 60
	}
	if bitrateKbps <= 0 {
		bitrateKbps = 6000
	}
	return c.TuneCapture(min(bitrateKbps, 40000), min(fps, 120))
}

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
	if c.nativeActive {
		sess := c.nativeSession
		c.showCursor = show
		c.mu.Unlock()
		if sess == nil {
			return nil
		}
		return sess.SetShowCursor(show)
	}
	nextOpts := *c.lastOpts
	sc := show
	nextOpts.ShowCursor = &sc
	c.mu.Unlock()

	_ = c.Stop()
	return c.Start(context.Background(), nextOpts)
}
