package signaling

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

type keyframeCountingCapturer struct {
	running   atomic.Bool
	keyframes atomic.Int32
}

func (c *keyframeCountingCapturer) BackendName() string { return "test-keyframe" }
func (c *keyframeCountingCapturer) Capabilities(context.Context) capture.CaptureCapabilities {
	return capture.CaptureCapabilities{Backend: "test-keyframe", CaptureReady: true}
}
func (c *keyframeCountingCapturer) ListDisplays(context.Context) ([]capture.DisplayInfo, error) {
	return nil, nil
}
func (c *keyframeCountingCapturer) BuildAudioExclusion(context.Context, capture.AudioCaptureConfig) capture.AudioExclusionPlan {
	return capture.AudioExclusionPlan{}
}
func (c *keyframeCountingCapturer) Start(context.Context, capture.CaptureOptions) error {
	c.running.Store(true)
	return nil
}
func (c *keyframeCountingCapturer) Stop() error {
	c.running.Store(false)
	return nil
}
func (c *keyframeCountingCapturer) IsRunning() bool { return c.running.Load() }
func (c *keyframeCountingCapturer) RequestKeyframe() error {
	c.keyframes.Add(1)
	return nil
}

type noopTestInjector struct{}

func (noopTestInjector) BackendName() string                               { return "noop" }
func (noopTestInjector) Inject(context.Context, protocol.InputEvent) error { return nil }
func (noopTestInjector) ReleaseAll(context.Context) error                  { return nil }

func TestPostScrollStaticFrameRefinementDebounceAndCooldown(t *testing.T) {
	capMock := &keyframeCountingCapturer{}
	capMock.running.Store(true)

	guard := input.NewPermissionGuard()

	srv := NewServer(ServerConfig{
		Manager:    NewManager(ManagerConfig{}),
		InputGuard: guard,
		Injector:   noopTestInjector{},
		Capturer:   capMock,
	})
	defer func() { _ = srv.Close() }()

	rid, id := approvedController(t, srv)
	guard.Grant(id)
	srv.staticRefineDelay = 45 * time.Millisecond
	srv.staticRefineCooldown = 140 * time.Millisecond

	ctx := context.Background()

	for range 5 {
		if err := srv.handlePeerInputEvent(ctx, rid, id, protocol.InputEvent{
			Kind:   protocol.InputMouseWheel,
			DeltaY: -120,
		}); err != nil {
			t.Fatalf("handlePeerInputEvent wheel failed: %v", err)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := capMock.keyframes.Load(); got != 0 {
		t.Fatalf("expected 0 keyframes during continuous scroll, got %d", got)
	}

	time.Sleep(75 * time.Millisecond)
	if got := capMock.keyframes.Load(); got != 1 {
		t.Fatalf("expected 1 static refinement keyframe after scroll settles, got %d", got)
	}

	if err := srv.handlePeerInputEvent(ctx, rid, id, protocol.InputEvent{
		Kind:    protocol.InputKeyDown,
		HIDCode: input.DefaultPanicHotkey().HIDCode,
	}); err != nil {
		t.Fatalf("handlePeerInputEvent key failed: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	if got := capMock.keyframes.Load(); got != 1 {
		t.Fatalf("expected cooldown to suppress keyframe spam, got %d", got)
	}

	time.Sleep(100 * time.Millisecond)
	if err := srv.handlePeerInputEvent(ctx, rid, id, protocol.InputEvent{
		Kind:    protocol.InputMouseButton,
		Button:  protocol.MouseLeft,
		Pressed: false,
		X:       0.5,
		Y:       0.5,
	}); err != nil {
		t.Fatalf("handlePeerInputEvent mouse release failed: %v", err)
	}
	time.Sleep(75 * time.Millisecond)
	if got := capMock.keyframes.Load(); got != 2 {
		t.Fatalf("expected 2nd refinement keyframe after cooldown, got %d", got)
	}

	capMock.running.Store(false)
	time.Sleep(150 * time.Millisecond)
	if err := srv.handlePeerInputEvent(ctx, rid, id, protocol.InputEvent{
		Kind:   protocol.InputMouseWheel,
		DeltaY: 60,
	}); err != nil {
		t.Fatalf("handlePeerInputEvent wheel when stopped failed: %v", err)
	}
	time.Sleep(75 * time.Millisecond)
	if got := capMock.keyframes.Load(); got != 2 {
		t.Fatalf("expected no refinement keyframe when capturer stopped, got %d", got)
	}
}

func TestViewerResumeRequestsFreshScreenFrame(t *testing.T) {
	capturer := &keyframeCountingCapturer{}
	capturer.running.Store(true)
	s := NewServer(ServerConfig{Manager: NewManager(ManagerConfig{}), Capturer: capturer, EnableRTC: true, InputGuard: input.NewPermissionGuard(), Injector: noopTestInjector{}})
	defer s.Close()
	room, peer := approvedController(t, s)
	addViewer(t, s, room, peer)
	for range 3 {
		if err := s.rtc.Router().Route(t.Context(), room, peer, rtc.ChannelControl, []byte(`{"kind":"keyframe_request"}`)); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(time.Second)
	for capturer.keyframes.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := capturer.keyframes.Load(); got != 1 {
		t.Fatalf("got %d keyframe requests", got)
	}
}
