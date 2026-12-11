package remoteunlock

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/itsarvinddev/tailassist/internal/capture"
)

const guiCaptureRecoveryTimeout = 5 * time.Second

// WrapCapturer keeps video and audio in the existing GUI capture session. The
// privileged helper handles input only: a launch daemon has no WindowServer
// session and must not replace the application's ScreenCaptureKit stream.
func (m *Manager) WrapCapturer(base capture.Capturer) capture.Capturer {
	return &guiCapturer{base: base}
}

type guiCapturer struct {
	// opMu serializes backend operations. mu is never held across backend calls,
	// so frame callbacks may inspect state and Stop can cancel a stalled restart.
	opMu    sync.Mutex
	mu      sync.Mutex
	base    capture.Capturer
	opts    capture.CaptureOptions
	ctx     context.Context
	cancel  context.CancelFunc
	running bool
}

func (c *guiCapturer) BackendName() string { return c.base.BackendName() }
func (c *guiCapturer) Capabilities(ctx context.Context) capture.CaptureCapabilities {
	return c.base.Capabilities(ctx)
}
func (c *guiCapturer) ListDisplays(ctx context.Context) ([]capture.DisplayInfo, error) {
	return c.base.ListDisplays(ctx)
}
func (c *guiCapturer) BuildAudioExclusion(ctx context.Context, cfg capture.AudioCaptureConfig) capture.AudioExclusionPlan {
	return c.base.BuildAudioExclusion(ctx, cfg)
}
func (c *guiCapturer) IsRunning() bool {
	c.mu.Lock()
	running := c.running && c.ctx != nil && c.ctx.Err() == nil
	c.mu.Unlock()
	return running && c.base.IsRunning()
}
func (c *guiCapturer) Start(ctx context.Context, opts capture.CaptureOptions) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return errors.New("capture already running")
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	c.ctx, c.cancel, c.opts, c.running = runCtx, cancel, opts, true
	c.mu.Unlock()
	if err := c.base.Start(runCtx, opts); err != nil {
		cancel()
		c.mu.Lock()
		c.running = false
		c.mu.Unlock()
		return err
	}
	if err := runCtx.Err(); err != nil {
		cancel()
		_ = c.base.Stop()
		c.mu.Lock()
		c.running = false
		c.mu.Unlock()
		return err
	}
	go c.watch(runCtx)
	return nil
}
func (c *guiCapturer) watch(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var cancelStream context.CancelFunc
	defer func() {
		if cancelStream != nil {
			cancelStream()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.opMu.Lock()
			c.mu.Lock()
			active := c.running && c.ctx == ctx && ctx.Err() == nil
			opts := c.opts
			c.mu.Unlock()
			if !active {
				c.opMu.Unlock()
				return
			}
			if c.base.IsRunning() {
				c.opMu.Unlock()
				continue
			}
			if cancelStream != nil {
				cancelStream()
			}
			_ = c.base.Stop()
			streamCtx, cancel := context.WithCancel(ctx)
			// Bound startup without placing a lifetime deadline on a healthy
			// replacement stream. The parent also cancels immediately on Stop.
			timeout := time.AfterFunc(guiCaptureRecoveryTimeout, cancel)
			err := c.base.Start(streamCtx, opts)
			stopped := timeout.Stop()
			if !stopped || err != nil || streamCtx.Err() != nil {
				cancel()
				_ = c.base.Stop()
			} else {
				cancelStream = cancel
			}
			c.opMu.Unlock()
		}
	}
}
func (c *guiCapturer) Stop() error {
	// Cancellation must happen before waiting for a backend operation, since a
	// recovery Start may be blocked waiting for its first native frame.
	c.mu.Lock()
	cancel := c.cancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	c.running = false
	c.ctx, c.cancel = nil, nil
	c.mu.Unlock()
	return c.base.Stop()
}
func (c *guiCapturer) RequestKeyframe() error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if impl, ok := c.base.(capture.KeyframeRequester); ok {
		return impl.RequestKeyframe()
	}
	return nil
}
func (c *guiCapturer) SetShowCursor(show bool) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if impl, ok := c.base.(capture.CursorVisibilitySetter); ok {
		if err := impl.SetShowCursor(show); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.opts.ShowCursor = &show
	c.mu.Unlock()
	return nil
}
func (c *guiCapturer) Tune(fps, bitrate int) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if impl, ok := c.base.(capture.LiveTuner); ok {
		if err := impl.Tune(fps, bitrate); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.opts.TargetFPS, c.opts.BitrateKbps = fps, bitrate
	c.mu.Unlock()
	return nil
}
func (c *guiCapturer) TuneWithResolution(fps, bitrate, w, h int) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if impl, ok := c.base.(capture.ResolutionTuner); ok {
		if err := impl.TuneWithResolution(fps, bitrate, w, h); err != nil {
			return err
		}
	} else if impl, ok := c.base.(capture.LiveTuner); ok {
		if err := impl.Tune(fps, bitrate); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.opts.TargetFPS, c.opts.BitrateKbps = fps, bitrate
	c.opts.MaxWidth, c.opts.MaxHeight = w, h
	c.mu.Unlock()
	return nil
}
func (c *guiCapturer) ScreenRecordingReady(ctx context.Context) (bool, bool) {
	if impl, ok := c.base.(capture.ScreenPermissionProber); ok {
		return impl.ScreenRecordingReady(ctx)
	}
	return false, false
}
