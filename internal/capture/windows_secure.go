//go:build windows

package capture

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/windowsservice"
)

// serviceAwareCapturer preserves native DXGI capture on the regular desktop and
// switches only the video source while Windows is on its protected input desktop.
// The SYSTEM service never runs an encoder, reads audio, or accepts program paths.
type serviceAwareCapturer struct {
	*WindowsCapturer
	lifecycle    sync.Mutex
	gen          uint64
	cancel       context.CancelFunc
	runCtx       context.Context
	monitorDone  chan struct{}
	secure       bool
	secureCancel context.CancelFunc
	secureDone   chan struct{}
	opts         CaptureOptions
}

func newServiceAwareCapturer() Capturer {
	return &serviceAwareCapturer{WindowsCapturer: &WindowsCapturer{showCursor: true}}
}

func (c *serviceAwareCapturer) isStale(gen uint64, ctx context.Context) bool {
	if ctx.Err() != nil {
		return true
	}
	c.lifecycle.Lock()
	stale := c.gen != gen
	c.lifecycle.Unlock()
	return stale
}

func (c *serviceAwareCapturer) Start(ctx context.Context, opts CaptureOptions) error {
	c.lifecycle.Lock()
	if c.cancel != nil {
		c.lifecycle.Unlock()
		return nil
	}
	run, cancel := context.WithCancel(ctx)
	c.gen++
	gen := c.gen
	c.cancel = cancel
	c.runCtx = run
	c.opts = opts
	wantSecure := !opts.AllowTestPattern && windowsservice.NewClient().Active() && windowsservice.NeedsSecureDesktop()
	c.secure = wantSecure
	c.lifecycle.Unlock()

	var e error
	if wantSecure {
		e = c.startSecure(run, gen, opts)
	} else {
		e = c.WindowsCapturer.Start(run, opts)
		if e == nil && c.isStale(gen, run) {
			c.lifecycle.Lock()
			stillStopped := c.cancel == nil
			c.lifecycle.Unlock()
			if stillStopped {
				_ = c.WindowsCapturer.Stop()
			}
			e = context.Canceled
		}
	}
	if e != nil {
		c.lifecycle.Lock()
		if c.gen == gen {
			c.cancel = nil
			c.runCtx = nil
			c.secure = false
			c.monitorDone = nil
		}
		c.lifecycle.Unlock()
		cancel()
		return e
	}

	c.lifecycle.Lock()
	if c.gen != gen || run.Err() != nil {
		c.lifecycle.Unlock()
		cancel()
		return context.Canceled
	}
	monitorDone := make(chan struct{})
	c.monitorDone = monitorDone
	c.lifecycle.Unlock()

	go c.monitor(run, gen, monitorDone)
	return nil
}

func (c *serviceAwareCapturer) monitor(ctx context.Context, gen uint64, done chan struct{}) {
	defer close(done)
	t := time.NewTicker(350 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			c.lifecycle.Lock()
			var secureCancel context.CancelFunc
			var secureDone chan struct{}
			owned := c.gen == gen
			if owned {
				c.cancel = nil
				c.runCtx = nil
				c.secure = false
				secureCancel = c.secureCancel
				secureDone = c.secureDone
				c.secureCancel = nil
				c.secureDone = nil
				if c.monitorDone == done {
					c.monitorDone = nil
				}
			}
			c.lifecycle.Unlock()
			if owned {
				waitSecureStop(secureCancel, secureDone)
				_ = c.WindowsCapturer.Stop()
			}
			return
		case <-t.C:
			c.lifecycle.Lock()
			if ctx.Err() != nil || c.gen != gen {
				c.lifecycle.Unlock()
				return
			}
			opts := c.opts
			wasSecure := c.secure
			secureDone := c.secureDone
			c.lifecycle.Unlock()

			want := !opts.AllowTestPattern && windowsservice.NewClient().Active() && windowsservice.NeedsSecureDesktop()
			if want != wasSecure {
				c.stopActiveBackend(gen)
				if c.isStale(gen, ctx) {
					return
				}
				c.lifecycle.Lock()
				if c.gen != gen || ctx.Err() != nil {
					c.lifecycle.Unlock()
					return
				}
				c.secure = want
				c.lifecycle.Unlock()
				if want {
					_ = c.startSecure(ctx, gen, opts)
				} else {
					if err := c.WindowsCapturer.Start(ctx, opts); err == nil && c.isStale(gen, ctx) {
						c.lifecycle.Lock()
						stillStopped := c.cancel == nil
						c.lifecycle.Unlock()
						if stillStopped {
							_ = c.WindowsCapturer.Stop()
						}
					}
				}
			} else if want {
				exited := secureDone == nil
				if secureDone != nil {
					select {
					case <-secureDone:
						exited = true
					default:
					}
				}
				if exited {
					_ = c.startSecure(ctx, gen, opts)
				}
			} else if !c.WindowsCapturer.IsRunning() {
				if err := c.WindowsCapturer.Start(ctx, opts); err == nil && c.isStale(gen, ctx) {
					c.lifecycle.Lock()
					stillStopped := c.cancel == nil
					c.lifecycle.Unlock()
					if stillStopped {
						_ = c.WindowsCapturer.Stop()
					}
				}
			}
		}
	}
}

func waitSecureStop(cancel context.CancelFunc, done chan struct{}) {
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}

func (c *serviceAwareCapturer) stopActiveBackend(gen uint64) {
	c.lifecycle.Lock()
	var secureCancel context.CancelFunc
	var secureDone chan struct{}
	if c.gen == gen {
		secureCancel = c.secureCancel
		secureDone = c.secureDone
		c.secureCancel = nil
		c.secureDone = nil
	}
	c.lifecycle.Unlock()
	waitSecureStop(secureCancel, secureDone)
	_ = c.WindowsCapturer.Stop()
}

func (c *serviceAwareCapturer) Stop() error {
	c.lifecycle.Lock()
	c.gen++
	cancel := c.cancel
	secureCancel := c.secureCancel
	secureDone := c.secureDone
	monitorDone := c.monitorDone
	c.cancel = nil
	c.runCtx = nil
	c.secure = false
	c.secureCancel = nil
	c.secureDone = nil
	c.monitorDone = nil
	c.lifecycle.Unlock()

	if cancel != nil {
		cancel()
	}
	if secureCancel != nil {
		secureCancel()
	}
	if monitorDone != nil {
		select {
		case <-monitorDone:
		case <-time.After(3 * time.Second):
		}
	}
	if secureDone != nil {
		select {
		case <-secureDone:
		case <-time.After(3 * time.Second):
		}
	}
	_ = c.WindowsCapturer.Stop()
	return nil
}

func (c *serviceAwareCapturer) IsRunning() bool {
	c.lifecycle.Lock()
	secure := c.secure
	secureDone := c.secureDone
	c.lifecycle.Unlock()
	if secure && secureDone != nil {
		select {
		case <-secureDone:
			return false
		default:
			return true
		}
	}
	return c.WindowsCapturer.IsRunning()
}

func (c *serviceAwareCapturer) SetShowCursor(show bool) error {
	c.lifecycle.Lock()
	c.opts.ShowCursor = &show
	secure := c.secure
	c.lifecycle.Unlock()
	if !secure {
		return c.WindowsCapturer.SetShowCursor(show)
	}
	return nil
}

func (c *serviceAwareCapturer) startSecure(ctx context.Context, gen uint64, opts CaptureOptions) error {
	displayID := normalizeWindowsSecureDisplayID(opts.DisplayID)
	client := windowsservice.NewClient()
	w, h := opts.EffectiveMaxBounds()
	if w > 1920 || w <= 0 {
		w = 1920
	}
	if h > 1080 || h <= 0 {
		h = 1080
	}
	w &^= 1
	h &^= 1
	frame, e := client.Capture(ctx, w, h, parseWindowsDisplayIndex(displayID))
	if e != nil {
		return e
	}
	if c.isStale(gen, ctx) {
		return context.Canceled
	}
	path, e := resolveWindowsFFmpeg()
	if e != nil {
		return e
	}
	_, h264, h265, _, _, _ := c.probeRuntime(ctx, path)
	if c.isStale(gen, ctx) {
		return context.Canceled
	}
	codec := normalizeCaptureCodec(opts.Codec)
	if opts.HDR || codec == "h265_hdr" {
		return fmt.Errorf("secure desktop capture supports SDR only")
	}
	useHEVC := codec == "h265"
	useH264 := codec == "h264" || ((codec == "" || codec == "auto") && h264 != "")
	if useH264 && h264 == "" {
		return fmt.Errorf("H.264 encoder unavailable")
	}
	if useHEVC && h265 == "" {
		return fmt.Errorf("HEVC encoder unavailable")
	}
	fps := opts.TargetFPS
	if fps <= 0 || fps > 30 {
		fps = 30
	}
	args := buildWindowsSecureArgs(windowsCaptureArgSpec{FPS: fps, MaxWidth: w, MaxHeight: h, BitrateKbps: opts.BitrateKbps, UseH264: useH264, UseH265: useHEVC, H264Encoder: h264, H265Encoder: h265}, frame.Width, frame.Height)

	run, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(run, path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	stdin, e := cmd.StdinPipe()
	if e != nil {
		cancel()
		return e
	}
	stdout, e := cmd.StdoutPipe()
	if e != nil {
		cancel()
		stdin.Close()
		return e
	}
	cmd.Stderr = io.Discard
	if e = cmd.Start(); e != nil {
		cancel()
		stdin.Close()
		stdout.Close()
		return e
	}
	done := make(chan struct{})
	c.lifecycle.Lock()
	if c.gen != gen || ctx.Err() != nil {
		c.lifecycle.Unlock()
		cancel()
		stdin.Close()
		stdout.Close()
		_ = cmd.Wait()
		return context.Canceled
	}
	prevCancel := c.secureCancel
	prevDone := c.secureDone
	c.secureCancel = cancel
	c.secureDone = done
	c.lifecycle.Unlock()
	if prevCancel != nil || prevDone != nil {
		waitSecureStop(prevCancel, prevDone)
	}

	go func() {
		defer stdin.Close()
		t := time.NewTicker(time.Second / time.Duration(fps))
		defer t.Stop()
		next := frame
		for {
			if _, e := stdin.Write(next.Pixels); e != nil {
				return
			}
			select {
			case <-run.Done():
				return
			case <-t.C:
			}
			nextFrame, captureErr := client.Capture(run, w, h, parseWindowsDisplayIndex(displayID))
			next = nextFrame
			if captureErr != nil || next.Width != frame.Width || next.Height != frame.Height {
				cancel()
				return
			}
		}
	}()
	go func() {
		defer func() {
			c.lifecycle.Lock()
			if c.secureDone == done {
				c.secureCancel = nil
				c.secureDone = nil
			}
			c.lifecycle.Unlock()
			close(done)
		}()
		defer cmd.Wait()
		defer cancel()
		dur := time.Second / time.Duration(fps)
		if useH264 || useHEVC {
			kind := "h264"
			if useHEVC {
				kind = "h265"
			}
			reader := newAnnexBFrameReader(stdout, kind)
			for {
				f, e := reader.NextFrame(displayID, dur)
				if e != nil {
					return
				}
				if opts.OnVideoFrame != nil {
					f.SignInSource = WindowsSecureDesktop
					opts.OnVideoFrame(f)
				}
			}
		}
		reader, e := NewIVFReader(stdout)
		if e != nil {
			return
		}
		for {
			f, e := reader.NextFrame(displayID, dur)
			if e != nil {
				return
			}
			if opts.OnVideoFrame != nil {
				f.SignInSource = WindowsSecureDesktop
				opts.OnVideoFrame(f)
			}
		}
	}()
	return nil
}

// Capabilities describes the currently accessible source. Secure capture can
// continue an already-negotiated HEVC stream, but new protected-desktop sessions
// conservatively negotiate SDR H264 and advertise no audio/HDR capability.
func (c *serviceAwareCapturer) Capabilities(ctx context.Context) CaptureCapabilities {
	caps := c.WindowsCapturer.Capabilities(ctx)
	if !windowsservice.NeedsSecureDesktop() {
		return caps
	}
	caps.Backend = "windows-service-gdi"
	caps.DisplayServer = "win32-secure-desktop"
	caps.HEVCSupported = false
	caps.HDRSupported = false
	caps.AudioReady = false
	caps.AudioBackend = ""
	client := windowsservice.NewClient()
	if !client.Active() {
		caps.CaptureReady = false
		caps.PermissionsHint = "Secure desktop capture requires the optional remote unlock service and a live controller lease."
		return caps
	}
	status, err := client.Status(ctx)
	if err != nil {
		caps.CaptureReady = false
		caps.PermissionsHint = "Secure desktop capture unavailable: " + err.Error()
		return caps
	}
	if !status.Installed || !status.Ready || !status.Active {
		caps.CaptureReady = false
		if status.Hint != "" {
			caps.PermissionsHint = status.Hint
		} else {
			caps.PermissionsHint = "Secure desktop capture requires the optional remote unlock service and a live controller lease."
		}
		return caps
	}
	if caps.CaptureReady {
		caps.PermissionsHint = "Secure desktop SDR video is available through the approved service; audio is unavailable until unlock."
	}
	return caps
}
