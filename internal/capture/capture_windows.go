//go:build windows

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

func (c *WindowsCapturer) Capabilities(ctx context.Context) CaptureCapabilities {
	encoders := []string{"mediafoundation"}
	_, ffmpegErr := exec.LookPath("ffmpeg")
	if ffmpegErr == nil {
		encoders = append(encoders, "software-vp8")
	}
	audioBackend, audioReady := probePlatformAudio(ctx)
	return CaptureCapabilities{
		Backend:            c.BackendName(),
		DisplayServer:      "dxgi",
		HardwareEncoders:   encoders,
		AudioBackend:       audioBackend,
		AudioReady:         audioReady,
		AudioExclusionMode: "wasapi-exclude-process-tree",
		ExcludedPID:        os.Getpid(),
		CaptureReady:       ffmpegErr == nil,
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
	var target *DisplayInfo
	if !opts.AllowTestPattern {
		if displays, lErr := c.ListDisplays(ctx); lErr == nil {
			if matched, found := FindDisplayByID(displays, displayID); found {
				target = &matched
			}
		}
	}
	reqCodec := strings.ToLower(strings.TrimSpace(opts.Codec))
	useH264 := reqCodec == "h264" || ((reqCodec == "" || reqCodec == "auto") && !opts.AllowTestPattern)

	args := []string{"-hide_banner", "-loglevel", "error"}
	if opts.AllowTestPattern {
		args = append(args, "-re", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=1280x720:rate=%d", fps))
	} else {
		args = append(args, "-f", "gdigrab", "-framerate", strconv.Itoa(fps))
		if target != nil && target.Width > 0 && target.Height > 0 {
			args = append(args,
				"-offset_x", strconv.Itoa(target.X),
				"-offset_y", strconv.Itoa(target.Y),
				"-video_size", fmt.Sprintf("%dx%d", target.Width, target.Height),
			)
		}
		args = append(args, "-i", "desktop")
	}
	if useH264 {
		args = append(args,
			"-c:v", "h264_mf",
			"-rate_control", "cbr",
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
