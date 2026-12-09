package input

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

type recordingInjector struct {
	mu          sync.Mutex
	events      []protocol.InputEvent
	releaseHits int
}

func (r *recordingInjector) BackendName() string { return "test-recorder" }

func (r *recordingInjector) Inject(_ context.Context, ev protocol.InputEvent) error {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
	return nil
}

func (r *recordingInjector) ReleaseAll(_ context.Context) error {
	r.mu.Lock()
	r.releaseHits++
	r.mu.Unlock()
	return nil
}

func TestPermissionGuardDefaultViewOnlyAndPanicRevoke(t *testing.T) {
	ctx := context.Background()
	guard := NewPermissionGuard()
	rec := &recordingInjector{}
	guarded := NewGuardedInjector(guard, rec)

	ev := protocol.InputEvent{Kind: protocol.InputMouseMove, X: 0.25, Y: 0.75}

	// View-only default denies injection.
	if err := guarded.InjectForPeer(ctx, "p_guest", ev); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("expected ErrPermissionDenied by default, got %v", err)
	}

	// Grant enables injection.
	guard.Grant("p_guest")
	guard.Grant("p_peer2")
	if err := guarded.InjectForPeer(ctx, "p_guest", ev); err != nil {
		t.Fatalf("expected injection to succeed after Grant: %v", err)
	}
	if len(rec.events) != 1 {
		t.Fatalf("expected 1 recorded event, got %d", len(rec.events))
	}

	// PanicRevoke immediately revokes ALL peers and triggers ReleaseAll.
	if err := guard.PanicRevoke(ctx, rec); err != nil {
		t.Fatalf("PanicRevoke failed: %v", err)
	}
	if guard.CanInject("p_guest") || guard.CanInject("p_peer2") {
		t.Fatal("expected all grants cleared after PanicRevoke")
	}
	if rec.releaseHits != 1 {
		t.Fatalf("expected ReleaseAll called once, got %d", rec.releaseHits)
	}
	if guard.PanicCount() != 1 {
		t.Fatalf("expected PanicCount=1, got %d", guard.PanicCount())
	}
	if err := guarded.InjectForPeer(ctx, "p_guest", ev); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("expected ErrPermissionDenied after PanicRevoke, got %v", err)
	}
}
