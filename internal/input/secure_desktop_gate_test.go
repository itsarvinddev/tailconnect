package input

import (
	"context"
	"crypto/rand"
	"errors"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type fakeNative struct {
	recordingInjector
	fail     bool
	onInject func()
}

func (n *fakeNative) Probe() (bool, string)               { return true, "" }
func (n *fakeNative) drainWheelAccum() (float64, float64) { return 0, 0 }
func (n *fakeNative) Inject(ctx context.Context, e protocol.InputEvent) error {
	if n.onInject != nil {
		n.onInject()
	}
	if n.fail {
		return errors.New("native injection refused")
	}
	return n.recordingInjector.Inject(ctx, e)
}
func (n *fakeNative) InjectText(ctx context.Context, _ string) error {
	return n.Inject(ctx, protocol.InputEvent{Kind: protocol.InputTypeText})
}

type fakeService struct {
	active   bool
	injected int
	released int
	onInject func()
}

func (s *fakeService) Active() bool { return s.active }
func (s *fakeService) Inject(_ context.Context, ev protocol.InputEvent) error {
	if ev.Kind == protocol.InputReleaseAll {
		// Releasing keys carries no authority and is counted apart.
		s.released++
		return nil
	}
	s.injected++
	if s.onInject != nil {
		s.onInject()
	}
	return nil
}

func TestSecureDesktopInputIsDecidedPerPeer(t *testing.T) {
	guard := NewPermissionGuard()
	guard.SetRemoteUnlock(true)
	guard.Grant("owner-approved")
	guard.GrantDesktopOnly("automatic")
	secure := true
	inj := &fakeService{active: true}
	gi := NewGuardedInjector(guard, &serviceInjector{native: &fakeNative{}, client: inj, secure: func() bool { return secure }})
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
	guard.SetRemoteUnlock(false)
	if err := gi.InjectForPeer(ctx, "owner-approved", key); !errors.Is(err, ErrPermissionDenied) {
		t.Fatal("secure service accepted keys after Remote unlock was turned off")
	}
	// On the ordinary desktop both controllers work as before.
	secure = false
	if err := gi.InjectForPeer(ctx, "automatic", key); err != nil {
		t.Fatalf("automatic controller refused on the ordinary desktop: %v", err)
	}
}

func TestWindowsServiceFallbackRequiresSendingPeer(t *testing.T) {
	for _, ev := range []protocol.InputEvent{
		{Kind: protocol.InputMouseButton, Button: protocol.MouseLeft, Pressed: true},
		{Kind: protocol.InputKeyDown, HIDCode: DefaultPanicHotkey().HIDCode},
		{Kind: protocol.InputTypeText, Text: rand.Text()},
	} {
		for _, transition := range []bool{false, true} {
			g := NewPermissionGuard()
			g.Grant("full")
			g.SetRemoteUnlock(true)
			g.GrantDesktopOnly("ordinary")
			client := &fakeService{active: !transition}
			secure := false
			native := &fakeNative{fail: true, onInject: func() { secure = transition; client.active = true }}
			gi := NewGuardedInjector(g, &serviceInjector{native: native, client: client, secure: func() bool { return secure }})
			if err := gi.InjectForPeer(t.Context(), "ordinary", ev); !errors.Is(err, ErrPermissionDenied) || client.injected != 0 {
				t.Fatal("desktop-only grant borrowed the service lease")
			}
			if err := gi.InjectForPeer(t.Context(), "full", ev); err != nil || client.injected == 0 {
				t.Fatal("authorized privileged dispatch failed")
			}
		}
	}
}

func TestWindowsServiceRechecksEachStroke(t *testing.T) {
	g := NewPermissionGuard()
	g.Grant("full")
	g.SetRemoteUnlock(true)
	client := &fakeService{active: true, onInject: func() { g.Revoke("full"); g.Grant("full") }}
	gi := NewGuardedInjector(g, &serviceInjector{native: &fakeNative{}, client: client, secure: func() bool { return true }})
	if err := gi.InjectForPeer(t.Context(), "full", protocol.InputEvent{Kind: protocol.InputTypeText, Text: rand.Text()}); !errors.Is(err, ErrPermissionDenied) || client.injected != 1 {
		t.Fatal("text continued under a replacement grant")
	}
	// The text stopped part-way, so no key may be left held.
	if client.released != 1 {
		t.Fatalf("interrupted text released keys %d times, want 1", client.released)
	}
}

type scopedTextProbe struct {
	fakeNative
	scoped int
}

func (p *scopedTextProbe) InjectForAuthorizedPeer(_ context.Context, g *PermissionGuard, id string, e, _ protocol.InputEvent) (bool, error) {
	if g == nil && id == "" && e.Kind == protocol.InputTypeText {
		p.scoped++
	}
	return false, ErrPermissionDenied
}

func TestJoinedTextUsesScopedRouteBeforeExpansion(t *testing.T) {
	p := &scopedTextProbe{}
	gi := NewGuardedInjector(NewPermissionGuard(), p)
	if err := gi.InjectMapped(t.Context(), protocol.InputEvent{Kind: protocol.InputTypeText, Text: rand.Text()}); !errors.Is(err, ErrPermissionDenied) || p.scoped != 1 || len(p.events) != 0 {
		t.Fatal("joined text bypassed the scoped backend")
	}
}

func TestJoinedInputNeverUsesWindowsService(t *testing.T) {
	for _, locked := range []bool{false, true} {
		client := &fakeService{active: true}
		native := &fakeNative{fail: true}
		g := NewPermissionGuard()
		g.Grant("unrelated")
		gi := NewGuardedInjector(g, &serviceInjector{native: native, client: client, secure: func() bool { return locked }})
		for _, ev := range []protocol.InputEvent{
			{Kind: protocol.InputMouseMove},
			{Kind: protocol.InputMouseButton, Button: protocol.MouseLeft, Pressed: true},
			{Kind: protocol.InputKeyDown, HIDCode: DefaultPanicHotkey().HIDCode},
			{Kind: protocol.InputTypeText, Text: rand.Text()},
			{Kind: protocol.InputReleaseAll},
		} {
			err := gi.InjectMapped(t.Context(), ev)
			if (ev.Kind != protocol.InputReleaseAll && !errors.Is(err, ErrPermissionDenied)) || client.injected != 0 {
				t.Fatal("joined member reached the privileged backend")
			}
		}
	}
}
