package remoteunlock

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
)

const guiCaptureRecoveryTimeout = 5 * time.Second

func (m *Manager) WrapCapturer(base capture.Capturer) capture.Capturer {
	gui := &guiCapturer{base: base, manager: m}
	m.mu.Lock()
	m.gui = gui
	m.mu.Unlock()
	return gui
}

func (m *Manager) waitingForDisplay() bool {
	m.mu.Lock()
	gui := m.gui
	m.mu.Unlock()
	return gui != nil && gui.HasSession() && !gui.base.IsRunning()
}

func (m *Manager) selectedDisplayID() string {
	m.mu.Lock()
	gui := m.gui
	m.mu.Unlock()
	if gui == nil {
		return ""
	}
	return gui.state.selectedDisplayID()
}

type captureState struct {
	mu      sync.Mutex
	opts    capture.CaptureOptions
	ctx     context.Context
	cancel  context.CancelFunc
	running bool
}

func (s *captureState) hasSession() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running && s.ctx != nil && s.ctx.Err() == nil
}

func (s *captureState) selectedDisplayID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running || s.ctx == nil || s.ctx.Err() != nil || s.opts.AllowTestPattern || !strings.HasPrefix(s.opts.DisplayID, "cg-") {
		return ""
	}
	return s.opts.DisplayID
}

func (s *captureState) begin(ctx context.Context, opts capture.CaptureOptions) (context.Context, context.CancelFunc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return nil, nil, errors.New("capture already running")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.ctx, s.cancel, s.opts, s.running = runCtx, cancel, opts, true
	return runCtx, cancel, nil
}

func (s *captureState) markNotRunning() {
	s.mu.Lock()
	s.running = false
	s.mu.Unlock()
}

func (s *captureState) activeOptions(ctx context.Context) (capture.CaptureOptions, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running || s.ctx != ctx || ctx.Err() != nil {
		return capture.CaptureOptions{}, false
	}
	return s.opts, true
}

func (s *captureState) cancelActive() {
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *captureState) clear() {
	s.mu.Lock()
	s.running = false
	s.ctx, s.cancel = nil, nil
	s.mu.Unlock()
}

func (s *captureState) setShowCursor(show bool) {
	s.mu.Lock()
	s.opts.ShowCursor = &show
	s.mu.Unlock()
}

func (s *captureState) setTuning(fps, bitrate int) {
	s.mu.Lock()
	s.opts.TargetFPS, s.opts.BitrateKbps = fps, bitrate
	s.mu.Unlock()
}

func (s *captureState) setResolutionTuning(fps, bitrate, w, h int) {
	s.mu.Lock()
	s.opts.TargetFPS, s.opts.BitrateKbps = fps, bitrate
	s.opts.MaxWidth, s.opts.MaxHeight = w, h
	s.mu.Unlock()
}

type guiCapturer struct {
	opMu    sync.Mutex
	state   captureState
	base    capture.Capturer
	manager *Manager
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
func (c *guiCapturer) InvalidateDisplayCache() {
	if impl, ok := c.base.(interface{ InvalidateDisplayCache() }); ok {
		impl.InvalidateDisplayCache()
	}
}
func (c *guiCapturer) ResolveDisplayID(ctx context.Context, id string) (string, error) {
	return capture.ResolveDisplayID(ctx, c.base, id)
}
func (c *guiCapturer) HasSession() bool {
	return c.state.hasSession()
}
func (c *guiCapturer) IsRunning() bool {
	return c.HasSession() && c.base.IsRunning()
}
func (c *guiCapturer) Start(ctx context.Context, opts capture.CaptureOptions) error {
	if deliver := opts.OnVideoFrame; deliver != nil {
		opts.OnVideoFrame = func(frame capture.VideoFrame) {
			if c.manager.allowVideoFrame() {
				deliver(frame)
			}
		}
	}
	if !opts.AllowTestPattern {
		id, err := c.ResolveDisplayID(ctx, opts.DisplayID)
		if err != nil {
			return err
		}
		opts.DisplayID = id
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	runCtx, cancel, err := c.state.begin(ctx, opts)
	if err != nil {
		return err
	}
	if err := c.base.Start(runCtx, opts); err != nil {
		cancel()
		c.state.markNotRunning()
		return err
	}
	if err := runCtx.Err(); err != nil {
		cancel()
		_ = c.base.Stop()
		c.state.markNotRunning()
		return err
	}
	go c.watch(runCtx)
	return nil
}
func (c *guiCapturer) startWithStartupTimeout(parent context.Context, opts capture.CaptureOptions) (context.CancelFunc, error) {
	streamCtx, cancel := context.WithCancel(parent)
	timeout := time.AfterFunc(guiCaptureRecoveryTimeout, cancel)
	err := c.base.Start(streamCtx, opts)
	if !timeout.Stop() || err != nil || streamCtx.Err() != nil {
		cancel()
		_ = c.base.Stop()
		if err == nil {
			err = context.Canceled
		}
		return nil, err
	}
	return cancel, nil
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
			opts, active := c.state.activeOptions(ctx)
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
			if cancel, err := c.startWithStartupTimeout(ctx, opts); err == nil {
				cancelStream = cancel
			}
			c.opMu.Unlock()
		}
	}
}
func (c *guiCapturer) Stop() error {
	c.state.cancelActive()
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.state.clear()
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
	c.state.setShowCursor(show)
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
	c.state.setTuning(fps, bitrate)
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
	c.state.setResolutionTuning(fps, bitrate, w, h)
	return nil
}
func (c *guiCapturer) ScreenRecordingReady(ctx context.Context) (bool, bool) {
	if impl, ok := c.base.(capture.ScreenPermissionProber); ok {
		return impl.ScreenRecordingReady(ctx)
	}
	return false, false
}
