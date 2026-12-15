package remoteunlock

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type fakeCapturer struct {
	mu         sync.Mutex
	starts     []capture.CaptureOptions
	stops      int
	running    bool
	tunes      int
	resizes    int
	keyframes  int
	cursors    []bool
	startErr   error
	controlErr error
	startFn    func(context.Context, int) error
}

func (c *fakeCapturer) BackendName() string { return "ordinary" }
func (c *fakeCapturer) Capabilities(context.Context) capture.CaptureCapabilities {
	return capture.CaptureCapabilities{Backend: "ordinary", CaptureReady: true, HEVCSupported: true, HDRSupported: true, AudioReady: true}
}
func (c *fakeCapturer) ListDisplays(context.Context) ([]capture.DisplayInfo, error) {
	return []capture.DisplayInfo{{ID: "42", X: -3840, Width: 3840, Height: 2160}}, nil
}
func (c *fakeCapturer) BuildAudioExclusion(context.Context, capture.AudioCaptureConfig) capture.AudioExclusionPlan {
	return capture.AudioExclusionPlan{Mode: "existing"}
}
func (c *fakeCapturer) Start(ctx context.Context, o capture.CaptureOptions) error {
	c.mu.Lock()
	c.starts = append(c.starts, o)
	attempt, fn, err := len(c.starts), c.startFn, c.startErr
	c.mu.Unlock()
	if err == nil && fn != nil {
		err = fn(ctx, attempt)
	}
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.running = true
	c.mu.Unlock()
	return nil
}
func (c *fakeCapturer) Stop() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stops++
	c.running = false
	return nil
}
func (c *fakeCapturer) IsRunning() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.running }
func (c *fakeCapturer) Tune(fps, bitrate int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tunes++
	return c.controlErr
}
func (c *fakeCapturer) TuneWithResolution(fps, bitrate, w, h int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resizes++
	return c.controlErr
}
func (c *fakeCapturer) RequestKeyframe() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keyframes++
	return c.controlErr
}
func (c *fakeCapturer) SetShowCursor(show bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cursors = append(c.cursors, show)
	return c.controlErr
}
func (c *fakeCapturer) ScreenRecordingReady(context.Context) (bool, bool) { return true, true }
func waitFor(t *testing.T, description string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(description)
}

func TestCaptureTransitionsPreserveGUIOptionsAndTuning(t *testing.T) {
	b := &fakeBridge{status: Status{LockStateKnown: true, Supported: true, InputReady: true, Connected: true}}
	m := newTestManager(b)
	defer m.Close()
	base := &fakeCapturer{}
	wrapped := m.WrapCapturer(base)
	defer wrapped.Stop()
	ctx := context.Background()
	var delivered atomic.Int32
	opts := capture.CaptureOptions{DisplayID: "42", Codec: "h265_hdr", HDR: true, TargetFPS: 60, Audio: capture.AudioCaptureConfig{Enabled: true, ExcludeSelfAudio: true, ExcludeProcessIDs: []int{100, 200}}, OnVideoFrame: func(capture.VideoFrame) { delivered.Add(1) }}
	if err := wrapped.Start(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.status.Locked = true
	b.mu.Unlock()
	m.Status(ctx)
	if wrapped.BackendName() != "ordinary" || !wrapped.IsRunning() {
		t.Fatal("lock transition replaced a healthy GUI stream")
	}
	if err := wrapped.(capture.LiveTuner).Tune(30, 8000); err != nil {
		t.Fatal(err)
	}
	if err := wrapped.(capture.ResolutionTuner).TuneWithResolution(24, 6000, 2560, 1440); err != nil {
		t.Fatal(err)
	}
	if err := wrapped.(capture.CursorVisibilitySetter).SetShowCursor(false); err != nil {
		t.Fatal(err)
	}
	if err := wrapped.(capture.KeyframeRequester).RequestKeyframe(); err != nil {
		t.Fatal(err)
	}
	caps := wrapped.Capabilities(ctx)
	if !caps.CaptureReady || !caps.HEVCSupported || !caps.HDRSupported || !caps.AudioReady {
		t.Fatalf("GUI capabilities changed on lock: %+v", caps)
	}
	displays, err := wrapped.ListDisplays(ctx)
	if err != nil || len(displays) != 1 || displays[0].ID != "42" || displays[0].X != -3840 {
		t.Fatalf("GUI display selection changed on lock: %#v %v", displays, err)
	}
	if plan := wrapped.BuildAudioExclusion(ctx, opts.Audio); plan.Mode != "existing" {
		t.Fatalf("GUI audio exclusion changed: %+v", plan)
	}
	if ready, known := wrapped.(capture.ScreenPermissionProber).ScreenRecordingReady(ctx); !ready || !known {
		t.Fatal("GUI permission probe was not forwarded")
	}
	base.mu.Lock()
	base.running = false // Model an OS-terminated ScreenCaptureKit stream.
	base.mu.Unlock()
	if wrapped.IsRunning() {
		t.Fatal("wrapper hid the failed GUI stream")
	}
	waitFor(t, "GUI stream did not recover", func() bool {
		base.mu.Lock()
		defer base.mu.Unlock()
		return len(base.starts) == 2 && base.running
	})
	base.mu.Lock()
	restored := base.starts[1]
	tunes, resizes, keyframes, cursors := base.tunes, base.resizes, base.keyframes, append([]bool(nil), base.cursors...)
	base.mu.Unlock()
	if restored.DisplayID != opts.DisplayID || restored.Codec != opts.Codec || !restored.HDR || !reflect.DeepEqual(restored.Audio, opts.Audio) || restored.TargetFPS != 24 || restored.BitrateKbps != 6000 || restored.MaxWidth != 2560 || restored.MaxHeight != 1440 || restored.ShowCursor == nil || *restored.ShowCursor {
		t.Fatalf("GUI recovery lost stream options: %#v", restored)
	}
	restored.OnVideoFrame(capture.VideoFrame{})
	if delivered.Load() != 1 || tunes != 1 || resizes != 1 || keyframes != 1 || !reflect.DeepEqual(cursors, []bool{false}) {
		t.Fatal("GUI callback or controls were not retained")
	}
	b.mu.Lock()
	b.status.Locked = false
	b.mu.Unlock()
	m.Status(ctx)
	if wrapped.BackendName() != "ordinary" || !wrapped.IsRunning() {
		t.Fatal("unlock replaced the recovered GUI stream")
	}
	for _, op := range b.ops() {
		if op == "capture_start" || op == "capture_stop" || op == "keyframe" {
			t.Fatalf("GUI capture reached privileged daemon: %s", op)
		}
	}
}

func TestViewOnlyAndRevokedCaptureNeverAcquireInputAuthority(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		t.Run(map[bool]string{false: "view-only", true: "revoked"}[revoked], func(t *testing.T) {
			b := &fakeBridge{status: Status{LockStateKnown: true, Locked: true}}
			m := newTestManager(b)
			defer m.Close()
			if revoked {
				if err := m.Acquire(context.Background()); err != nil {
					t.Fatal(err)
				}
				if err := m.Revoke(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			before := len(b.ops())
			wrapped := m.WrapCapturer(&fakeCapturer{})
			defer wrapped.Stop()
			if err := wrapped.Start(context.Background(), capture.CaptureOptions{}); err != nil {
				t.Fatal(err)
			}
			if !wrapped.IsRunning() || wrapped.BackendName() != "ordinary" || m.Active() {
				t.Fatal("locked view-only capture depended on privileged input")
			}
			if got := b.ops()[before:]; len(got) != 0 {
				t.Fatalf("GUI startup invoked privileged operations: %v", got)
			}
		})
	}
}

func TestCaptureStopCancelsBlockedRecoveryAndPreventsRestart(t *testing.T) {
	recovering := make(chan struct{})
	base := &fakeCapturer{startFn: func(ctx context.Context, attempt int) error {
		if attempt == 1 {
			return nil
		}
		close(recovering)
		<-ctx.Done()
		return ctx.Err()
	}}
	wrapped := (&Manager{}).WrapCapturer(base)
	defer wrapped.Stop()
	if err := wrapped.Start(context.Background(), capture.CaptureOptions{}); err != nil {
		t.Fatal(err)
	}
	base.mu.Lock()
	base.running = false
	base.mu.Unlock()
	select {
	case <-recovering:
	case <-time.After(3 * time.Second):
		t.Fatal("GUI recovery was not attempted")
	}
	done := make(chan error, 1)
	go func() { done <- wrapped.Stop() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop did not cancel an in-flight native startup")
	}
	if wrapped.IsRunning() {
		t.Fatal("stopped GUI capture remained running")
	}
	time.Sleep(1100 * time.Millisecond)
	base.mu.Lock()
	defer base.mu.Unlock()
	if len(base.starts) != 2 || base.running {
		t.Fatal("stopped capture restarted in the background")
	}
}

func TestCaptureInitialFailureAndControlErrorsRemainVisible(t *testing.T) {
	failure := errors.New("native capture failed")
	base := &fakeCapturer{startErr: failure, controlErr: failure}
	wrapped := (&Manager{}).WrapCapturer(base)
	defer wrapped.Stop()
	if err := wrapped.Start(context.Background(), capture.CaptureOptions{}); !errors.Is(err, failure) || wrapped.IsRunning() {
		t.Fatalf("initial GUI failure was hidden: %v", err)
	}
	for _, err := range []error{
		wrapped.(capture.LiveTuner).Tune(30, 2000),
		wrapped.(capture.ResolutionTuner).TuneWithResolution(30, 2000, 1280, 720),
		wrapped.(capture.CursorVisibilitySetter).SetShowCursor(false),
		wrapped.(capture.KeyframeRequester).RequestKeyframe(),
	} {
		if !errors.Is(err, failure) {
			t.Fatalf("native control error was hidden: %v", err)
		}
	}
}

func TestCaptureRecoveryStartupIsBounded(t *testing.T) {
	bounded := make(chan error, 1)
	base := &fakeCapturer{startFn: func(ctx context.Context, attempt int) error {
		if attempt == 1 {
			return nil
		}
		<-ctx.Done()
		if attempt == 2 {
			bounded <- ctx.Err()
		}
		return ctx.Err()
	}}
	wrapped := (&Manager{}).WrapCapturer(base)
	defer wrapped.Stop()
	if err := wrapped.Start(context.Background(), capture.CaptureOptions{}); err != nil {
		t.Fatal(err)
	}
	base.mu.Lock()
	base.running = false
	base.mu.Unlock()
	select {
	case err := <-bounded:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected native startup cancellation: %v", err)
		}
	case <-time.After(guiCaptureRecoveryTimeout + 3*time.Second):
		t.Fatal("native recovery startup remained blocked past its bound")
	}
	if wrapped.IsRunning() {
		t.Fatal("timed-out recovery advertised a running stream")
	}
}

func TestUnknownLockStateKeepsCaptureSeparateAndBlocksInput(t *testing.T) {
	b := &fakeBridge{status: Status{Supported: true, Locked: true, LockStateKnown: false, Connected: true}}
	m := newTestManager(b)
	defer m.Close()
	if err := m.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.Status(context.Background())
	base := &fakeCapturer{}
	wrapped := m.WrapCapturer(base)
	defer wrapped.Stop()
	if err := wrapped.Start(context.Background(), capture.CaptureOptions{Codec: "h265_hdr", HDR: true, Audio: capture.AudioCaptureConfig{Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	if wrapped.BackendName() != "ordinary" || !wrapped.IsRunning() {
		t.Fatal("unknown helper state disabled GUI capture")
	}
	injector := &fakeInjector{}
	if err := m.WrapInjector(injector).Inject(context.Background(), protocol.InputEvent{Kind: protocol.InputMouseMove, X: 0.5, Y: 0.5}); !errors.Is(err, ErrNoLease) || injector.events != 0 {
		t.Fatal("unknown lock state allowed ordinary input")
	}
	for _, op := range b.ops() {
		if op == "capture_start" || op == "input" {
			t.Fatalf("unknown state used privileged operation %s", op)
		}
	}
}

func TestUnlockedInputAlwaysUsesExistingInjector(t *testing.T) {
	b := &fakeBridge{status: Status{ConsoleSession: "desktop", LockStateKnown: true, Locked: false, InputReady: true, Connected: true}}
	m := newTestManager(b)
	defer m.Close()
	if err := m.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.Status(context.Background())
	if got := m.WrapInjector(&fakeInjector{}).BackendName(); got != "base" {
		t.Fatalf("unlocked input moved to privileged helper: %s", got)
	}
}

func TestVideoWaitsForAcknowledgedClear(t *testing.T) {
	b := &fakeBridge{status: lockedStatus()}
	m := newTestManager(b)
	defer m.Close()
	lc := &orderedCapture{b: b}
	m.lcSetter = lc
	base := &fakeCapturer{}
	wrapped := m.WrapCapturer(base)
	defer wrapped.Stop()
	var delivered atomic.Int32
	if err := wrapped.Start(t.Context(), capture.CaptureOptions{DisplayID: "42", OnVideoFrame: func(capture.VideoFrame) { delivered.Add(1) }}); err != nil {
		t.Fatal(err)
	}
	if err := m.AcquireMode(t.Context(), ModeFull); err != nil {
		t.Fatal(err)
	}
	send := base.starts[0].OnVideoFrame
	send(capture.VideoFrame{})
	lc.mu.Lock()
	lc.fail = 1
	lc.mu.Unlock()
	m.SetLockedCaptureBlocked(t.Context(), true)
	send(capture.VideoFrame{})
	if delivered.Load() != 1 || !m.Active() {
		t.Fatal("failed clear did not stop video independently of input")
	}
	m.mu.Lock()
	gen := m.lcGen
	m.mu.Unlock()
	m.sendLockedCapture(t.Context(), gen)
	send(capture.VideoFrame{})
	if delivered.Load() != 2 {
		t.Fatal("ordinary video failed to resume after acknowledged clear")
	}
}

func TestCaptureWindowBoundedByHelperExpiry(t *testing.T) {
	m, _, lc := newFullManager(t)
	m.mu.Lock()
	m.expires = time.Now().Add(3 * time.Second)
	gen := m.lcGen
	m.mu.Unlock()
	m.sendLockedCapture(t.Context(), gen)
	calls := lc.calls()
	if ttl := calls[len(calls)-1]; ttl <= 0 || ttl > 3000 {
		t.Fatal("capture window exceeded remaining helper lifetime")
	}
	m.mu.Lock()
	m.expires = time.Now().Add(-time.Second)
	m.mu.Unlock()
	if m.allowVideoFrame() {
		t.Fatal("video allowed after native expiry")
	}
	m.sendLockedCapture(t.Context(), gen)
	for _, ttl := range lc.calls()[len(calls):] {
		if ttl > 0 {
			t.Fatal("renewed expired capture window")
		}
	}
}
