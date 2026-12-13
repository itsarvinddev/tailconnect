package input

import (
	"context"
	"errors"
	"testing"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

type gatedInjector struct {
	secure   bool
	injected int
}

func (g *gatedInjector) Inject(context.Context, protocol.InputEvent) error { g.injected++; return nil }
func (g *gatedInjector) ReleaseAll(context.Context) error                  { return nil }
func (g *gatedInjector) BackendName() string                               { return "gated" }
func (g *gatedInjector) AllowPeerEvent(guard *PermissionGuard, peerID string, ev protocol.InputEvent) bool {
	return !g.secure || SecureDesktopEventAllowed(guard.HoldsUnlockGrant(peerID), ev)
}

func TestSecureDesktopInputIsDecidedPerPeer(t *testing.T) {
	guard := NewPermissionGuard()
	guard.Grant("owner-approved")
	guard.GrantDesktopOnly("automatic")
	inj := &gatedInjector{secure: true}
	gi := NewGuardedInjector(guard, inj)
	ctx := context.Background()
	move := protocol.InputEvent{Kind: protocol.InputMouseMove, X: 0.5, Y: 0.5}
	press := protocol.InputEvent{Kind: protocol.InputMouseButton, Button: protocol.MouseLeft, Pressed: true}
	release := protocol.InputEvent{Kind: protocol.InputMouseButton, Button: protocol.MouseLeft}
	key := protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: DefaultPanicHotkey().HIDCode}

	for _, ev := range []protocol.InputEvent{move, release} {
		if err := gi.InjectForPeer(ctx, "automatic", ev); err != nil {
			t.Fatalf("automatic controller refused a harmless event: %v", err)
		}
	}
	for _, ev := range []protocol.InputEvent{press, key} {
		before := inj.injected
		if err := gi.InjectForPeer(ctx, "automatic", ev); !errors.Is(err, ErrPermissionDenied) || inj.injected != before {
			t.Fatalf("automatic controller reached the secure desktop: err=%v", err)
		}
		if err := gi.InjectForPeer(ctx, "owner-approved", ev); err != nil {
			t.Fatalf("owner-approved controller refused: %v", err)
		}
	}
	// On the ordinary desktop both controllers work as before.
	inj.secure = false
	if err := gi.InjectForPeer(ctx, "automatic", key); err != nil {
		t.Fatalf("automatic controller refused on the ordinary desktop: %v", err)
	}
}
