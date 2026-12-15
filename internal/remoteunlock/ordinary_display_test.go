package remoteunlock

import (
	"context"
	"errors"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type pointerDisplaySink struct {
	fakeInjector
	id    string
	last  protocol.InputEvent
	count int
}

func (s *pointerDisplaySink) InjectOnDisplay(_ context.Context, ev protocol.InputEvent, id string) error {
	s.id, s.last = id, ev
	s.count++
	return nil
}

func TestMacDisplayOrdinaryPointerTargetsCapturedDisplay(t *testing.T) {
	const selected = "cg-71-45"
	m := &Manager{}
	base := &fixtureMacCapture{primary: selected}
	gui := m.WrapCapturer(base)
	defer gui.Stop()
	ctx := t.Context()
	if err := gui.Start(ctx, capture.CaptureOptions{DisplayID: "display-0"}); err != nil {
		t.Fatal(err)
	}
	g := input.NewPermissionGuard()
	g.GrantDesktopOnly("approved")
	sink := &pointerDisplaySink{}
	guarded := input.NewGuardedInjector(g, m.WrapInjector(sink))
	guarded.SetDisplayMapping(input.DisplayMapping{VirtualX: -1280, VirtualY: -200, VirtualW: 3008, VirtualH: 1317, TargetX: -1280, TargetY: -200, TargetW: 1280, TargetH: 720})
	move := protocol.InputEvent{Kind: protocol.InputMouseMove, X: .5, Y: .75, DisplayID: "cg-2-42"}
	if mapped := guarded.MapEvent(move); mapped.X == move.X || mapped.Y == move.Y {
		t.Fatal("expected separate whole-desktop and display-local coordinates")
	}
	if err := guarded.InjectForPeer(ctx, "denied", move); !errors.Is(err, input.ErrPermissionDenied) || sink.count != 0 {
		t.Fatal("unapproved pointer reached GUI")
	}
	for _, ev := range []protocol.InputEvent{move, {Kind: protocol.InputMouseButton, Button: protocol.MouseLeft, X: 0, Y: 1}, {Kind: protocol.InputMouseWheel, DeltaY: -5}} {
		if err := guarded.InjectForPeer(ctx, "approved", ev); err != nil {
			t.Fatal(err)
		}
		if sink.id != selected || sink.last.DisplayID != "" || sink.last.X != ev.X || sink.last.Y != ev.Y || sink.last.Kind != ev.Kind {
			t.Fatal("GUI received projected coordinates or the peer's target")
		}
	}
	if err := guarded.InjectMapped(ctx, move); err != nil || sink.id != selected || sink.last.X != move.X || sink.last.Y != move.Y {
		t.Fatal("joined member pointer lost the selected display")
	}
	base.mu.Lock()
	base.primary = "cg-71-46"
	base.running = false
	base.startErr = errors.New("display removed")
	base.mu.Unlock()
	if err := guarded.InjectForPeer(ctx, "approved", move); !errors.Is(err, input.ErrPermissionDenied) || m.selectedDisplayID() != selected || sink.count != 4 || sink.events != 0 {
		t.Fatal("pointer fell through to another display during recovery")
	}
	if err := gui.Stop(); err != nil || m.selectedDisplayID() != "" {
		t.Fatal("stopped share retained a GUI target")
	}
}
