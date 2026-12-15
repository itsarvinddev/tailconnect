package remoteunlock

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type fixtureMacCapture struct {
	fakeCapturer
	primary string
}

func (f *fixtureMacCapture) ResolveDisplayID(_ context.Context, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id == "display-0" {
		return f.primary, nil
	}
	if id != f.primary {
		return "", errors.New("missing display")
	}
	return id, nil
}

func TestMacDisplayRecoveryPinsSelectionAndSuspendsInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &Manager{}
		const selected = "cg-10-45"
		base := &fixtureMacCapture{primary: selected}
		base.startFn = func(_ context.Context, attempt int) error {
			base.mu.Lock()
			defer base.mu.Unlock()
			if base.starts[attempt-1].DisplayID != selected {
				t.Errorf("capture followed the new primary")
			}
			if base.primary != selected {
				return errors.New("selected display unavailable")
			}
			return nil
		}
		gui := m.WrapCapturer(base)
		defer gui.Stop()
		ctx := t.Context()
		if err := gui.Start(ctx, capture.CaptureOptions{DisplayID: "display-0"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		sink := &fakeInjector{}
		injector := m.WrapInjector(sink)
		move := protocol.InputEvent{Kind: protocol.InputMouseMove, X: .25, Y: .5}
		if err := injector.Inject(ctx, move); err != nil {
			t.Fatal(err)
		}
		base.mu.Lock()
		base.primary = "cg-98-77"
		base.mu.Unlock()
		_ = base.Stop()
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		if gui.IsRunning() || !capture.HasSession(gui) || len(base.starts) != 2 {
			t.Fatal("missing display did not report a pending reconnect")
		}
		if err := injector.Inject(ctx, move); !errors.Is(err, input.ErrPermissionDenied) || sink.events != 1 {
			t.Fatal("ordinary input continued onto an unselected display")
		}
		if err := injector.ReleaseAll(ctx); err != nil || sink.releases != 1 {
			t.Fatal("lost display prevented release")
		}
		base.mu.Lock()
		base.primary = selected
		base.mu.Unlock()
		time.Sleep(time.Second)
		synctest.Wait()
		if !gui.IsRunning() || len(base.starts) != 3 || injector.Inject(ctx, move) != nil || sink.events != 2 {
			t.Fatal("original display and approved GUI session did not recover")
		}
		_ = base.Stop()
		_ = gui.Stop()
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if capture.HasSession(gui) || len(base.starts) != 3 {
			t.Fatal("stopped stream resumed without approval")
		}
	})
}
