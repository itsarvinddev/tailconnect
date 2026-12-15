package overlay

import (
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type spyDriver struct {
	mu       sync.Mutex
	cmds     []Command
	onStop   func()
	onMouse  func()
	onShape  func(protocol.CursorShapeEvent)
	onBounds func(HUDRect)
}

func (s *spyDriver) Send(cmd Command) {
	s.mu.Lock()
	s.cmds = append(s.cmds, cmd)
	s.mu.Unlock()
}

func (s *spyDriver) SetCallbacks(onStopControl func(), onLocalMouseActive func()) {
	s.mu.Lock()
	s.onStop = onStopControl
	s.onMouse = onLocalMouseActive
	s.mu.Unlock()
}

func (s *spyDriver) SetCursorShapeCallback(onShape func(protocol.CursorShapeEvent)) {
	s.mu.Lock()
	s.onShape = onShape
	s.mu.Unlock()
}

func (s *spyDriver) SetHUDBoundsCallback(onBounds func(HUDRect)) {
	s.mu.Lock()
	s.onBounds = onBounds
	s.mu.Unlock()
}

func (s *spyDriver) Close() error { return nil }

func TestOverlayManagerDualCursorAndHUD(t *testing.T) {
	spy := &spyDriver{}
	mgr := NewManager(spy)
	defer func() { _ = mgr.Close() }()

	base := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)
	now := base
	mgr.now = func() time.Time { return now }

	if mgr.IsLocalMouseActive() {
		t.Fatal("expected local mouse inactive initially")
	}

	// Simulate physical local mouse activity from platform driver callback.
	spy.onMouse()
	if !mgr.IsLocalMouseActive() {
		t.Fatal("expected local mouse active immediately after notification")
	}

	now = base.Add(LocalMouseHoldWindow + 100*time.Millisecond)
	if mgr.IsLocalMouseActive() {
		t.Fatal("expected local mouse activity to expire after hold window")
	}

	// HUD deduplication and Stop callback.
	stopCh := make(chan struct{}, 1)
	mgr.SetStopControlHandler(func() {
		stopCh <- struct{}{}
	})
	mgr.SetRemoteControl(true, []string{"Arvind"}, true)
	mgr.SetRemoteControl(true, []string{"Arvind"}, true) // duplicate -> skipped
	spy.mu.Lock()
	if len(spy.cmds) != 1 || spy.cmds[0].Kind != "hud" || !spy.cmds[0].DirectRemote {
		t.Fatalf("unexpected hud commands: %+v", spy.cmds)
	}
	spy.mu.Unlock()

	mgr.ApplyAnnotation(protocol.AnnotationEvent{
		Kind:    protocol.AnnotationLaser,
		ActorID: "p_1",
		X:       0.4,
		Y:       0.6,
	})
	mgr.UpdateCursor(protocol.RemoteCursorEvent{
		ActorID:   "p_1",
		ActorName: "Arvind",
		X:         0.25,
		Y:         0.75,
		DualMode:  true,
		Visible:   true,
	})

	spy.onStop()
	select {
	case <-stopCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for stop control callback")
	}
}

func TestOverlayManagerRemoteClickHUDPassThroughAndCursorShape(t *testing.T) {
	spy := &spyDriver{}
	mgr := NewManager(spy)
	defer func() { _ = mgr.Close() }()

	mgr.SetRemoteControl(true, []string{"Mac"}, true)
	spy.onBounds(HUDRect{X: 0.40, Y: 0.01, Width: 0.20, Height: 0.04, Visible: true})

	// Click outside HUD does NOT trigger pass-through.
	if mgr.PrepareRemoteClick(0.10, 0.50) {
		t.Fatal("expected click outside HUD not to trigger hud_passthrough")
	}
	// Click inside HUD DOES trigger hud_passthrough so remote users cannot click HUD buttons.
	if !mgr.PrepareRemoteClick(0.50, 0.025) {
		t.Fatal("expected click inside HUD to trigger hud_passthrough")
	}
	spy.mu.Lock()
	lastCmd := spy.cmds[len(spy.cmds)-1]
	spy.mu.Unlock()
	if lastCmd.Kind != "hud_passthrough" || lastCmd.DurationMs <= 0 {
		t.Fatalf("expected hud_passthrough command, got %+v", lastCmd)
	}

	shapeCh := make(chan protocol.CursorShapeEvent, 1)
	mgr.SetCursorShapeHandler(func(ev protocol.CursorShapeEvent) {
		shapeCh <- ev
	})
	spy.onShape(protocol.CursorShapeEvent{Shape: "text"})
	select {
	case got := <-shapeCh:
		if got.Shape != "text" {
			t.Fatalf("expected shape='text', got %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for cursor shape callback")
	}
	if got := mgr.LastCursorShape(); got.Shape != "text" {
		t.Fatalf("LastCursorShape = %+v, want text", got)
	}
}
