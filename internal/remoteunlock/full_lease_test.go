package remoteunlock

import (
	"context"
	"crypto/rand"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

// Generate printable, unshifted input without retaining a text sample.
func sampleLetters(n int) string {
	buf := make([]byte, n)
	rand.Read(buf)
	for i, b := range buf {
		buf[i] = 'a' + b%26
	}
	return string(buf)
}

func sampleKey() uint16 { return input.TextToKeyEvents(sampleLetters(1))[0].HIDCode }
func sampleModifier() uint16 {
	return input.TextToKeyEvents(strings.ToUpper(sampleLetters(1)))[0].HIDCode
}

type fakeLockedCapture struct {
	mu   sync.Mutex
	ttls []int
}

func (f *fakeLockedCapture) SetLockedCapture(_ context.Context, ttl int) error {
	f.mu.Lock()
	f.ttls = append(f.ttls, ttl)
	f.mu.Unlock()
	return nil
}
func (f *fakeLockedCapture) calls() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.ttls...)
}

func (b *fakeBridge) inputs() []request {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []request
	for _, r := range b.requests {
		if r.Operation == "input" {
			out = append(out, r)
		}
	}
	return out
}
func (b *fakeBridge) setStatus(s Status) {
	b.mu.Lock()
	b.status = s
	b.mu.Unlock()
}

func newFullManager(t *testing.T) (*Manager, *fakeBridge, *fakeLockedCapture) {
	t.Helper()
	b := &fakeBridge{status: lockedStatus()}
	lc := &fakeLockedCapture{}
	m := newTestManager(b)
	m.lcSetter = lc
	t.Cleanup(func() { _ = m.Close() })
	if err := m.AcquireMode(t.Context(), ModeFull); err != nil {
		t.Fatal(err)
	}
	m.Status(t.Context())
	return m, b, lc
}

func ownDeviceGuard(peer string, enabled bool) *input.PermissionGuard {
	g := input.NewPermissionGuard()
	g.SetRemoteUnlock(enabled)
	g.GrantOwnDevice(peer)
	return g
}

func TestFullLeaseRequestsModeAndReportsIt(t *testing.T) {
	m, b, _ := newFullManager(t)
	b.mu.Lock()
	acquire := b.requests[0]
	b.mu.Unlock()
	if acquire.Operation != "acquire" || acquire.Mode != ModeFull {
		t.Fatal("acquire did not ask for a full lease")
	}
	if m.LeaseMode() != ModeFull || m.Status(t.Context()).LeaseMode != ModeFull {
		t.Fatal("full lease mode not reported")
	}
	if got := m.WrapInjector(&fakeInjector{}).BackendName(); got != "darwin-locked-full" {
		t.Fatalf("backend %q", got)
	}
	// A pointer decision cannot reuse a full lease.
	if err := m.Acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if m.LeaseMode() != ModePointer || !reflect.DeepEqual(b.ops()[len(b.ops())-2:], []string{"revoke", "acquire"}) {
		t.Fatalf("mode change did not revoke and reacquire: %v", b.ops())
	}
	b.mu.Lock()
	last := b.requests[len(b.requests)-1]
	b.mu.Unlock()
	if last.Mode != "" {
		t.Fatal("pointer acquire must omit mode")
	}
}

func TestFullLeaseRejectsMismatchedReplyMode(t *testing.T) {
	b := &fakeBridge{status: lockedStatus(), mode: ModePointer}
	m := newTestManager(b)
	defer m.Close()
	if err := m.AcquireMode(t.Context(), ModeFull); err == nil || m.Active() {
		t.Fatal("accepted a pointer lease for a full request")
	}
	if err := m.AcquireMode(t.Context(), "admin"); err == nil {
		t.Fatal("accepted unknown mode")
	}
}

func TestFullLeaseMapsEventsToHelperShapes(t *testing.T) {
	m, b, _ := newFullManager(t)
	guard := ownDeviceGuard("owner", true)
	guarded := input.NewGuardedInjector(guard, m.WrapInjector(&fakeInjector{}))
	ctx := t.Context()
	modifier, key := sampleModifier(), sampleKey()
	modCode, _ := input.HIDToDarwinKeyCode(modifier)
	keyCode, _ := input.HIDToDarwinKeyCode(key)
	held := modifierKeyFlag(modCode)
	if held == 0 {
		t.Fatal("missing modifier mapping")
	}
	events := []protocol.InputEvent{
		{Kind: protocol.InputMouseMove, X: .25, Y: .5},
		{Kind: protocol.InputMouseButton, Button: protocol.MouseLeft, Pressed: true},
		{Kind: protocol.InputMouseWheel, DeltaY: -20000, DeltaX: 3},
		{Kind: protocol.InputKeyDown, HIDCode: modifier},
		{Kind: protocol.InputKeyDown, HIDCode: key, Modifiers: protocol.DecodeModifiers(protocol.BinModMeta)},
		{Kind: protocol.InputKeyUp, HIDCode: key},
		{Kind: protocol.InputReleaseAll},
	}
	for _, ev := range events {
		if err := guarded.InjectForPeer(ctx, "owner", ev); err != nil {
			t.Fatal("authorized input was refused")
		}
	}
	want := []map[string]any{
		{"kind": "mouse_move", "x": .25, "y": .5},
		{"kind": "mouse_button", "x": .25, "y": .5, "button": "left", "pressed": true, "clicks": 1},
		{"kind": "mouse_wheel", "x": .25, "y": .5, "delta_x": 3.0, "delta_y": -10000.0},
		{"kind": "key_down", "keycode": int(modCode), "flags": held},
		{"kind": "key_down", "keycode": int(keyCode), "flags": held | cgFlagCommand},
		{"kind": "key_up", "keycode": int(keyCode), "flags": held},
		{"kind": "release_all"},
	}
	got := b.inputs()
	if len(got) != len(want) {
		t.Fatalf("sent %d events, want %d", len(got), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(got[i].Event, want[i]) {
			t.Fatal("helper event mapping mismatch")
		}
		pointer := i < 3
		if (got[i].DisplayID == "cg-1-0") != pointer || (!pointer && got[i].DisplayID != "") {
			t.Fatal("incorrect display selection")
		}
	}
	// Back and forward are not locked-session buttons.
	before := len(b.inputs())
	for _, button := range []protocol.MouseButton{protocol.MouseBack, protocol.MouseForward} {
		ev := protocol.InputEvent{Kind: protocol.InputMouseButton, Button: button, Pressed: true}
		if err := guarded.InjectForPeer(ctx, "owner", ev); !errors.Is(err, input.ErrPermissionDenied) {
			t.Fatal("unsupported button accepted while locked")
		}
	}
	if len(b.inputs()) != before {
		t.Fatal("refused button reached the helper")
	}
	// The released shift no longer contributes flags.
	if err := guarded.InjectForPeer(ctx, "owner", protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: sampleKey()}); err != nil {
		t.Fatal(err)
	}
	if last := b.inputs()[len(b.inputs())-1]; last.Event["flags"] != 0 {
		t.Fatal("release_all kept modifier state")
	}
}

func TestFullLeaseTypeTextSplitsAndRechecksSwitch(t *testing.T) {
	m, b, _ := newFullManager(t)
	guard := ownDeviceGuard("owner", true)
	guarded := input.NewGuardedInjector(guard, m.WrapInjector(&fakeInjector{}))
	if err := guarded.InjectForPeer(t.Context(), "owner", protocol.InputEvent{Kind: protocol.InputTypeText, Text: sampleLetters(1) + strings.ToUpper(sampleLetters(1))}); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, r := range b.inputs() {
		kinds = append(kinds, r.Event["kind"].(string))
		if r.Event["kind"] == "type_text" || r.Event["text"] != nil {
			t.Fatal("text reached the helper")
		}
	}
	if !reflect.DeepEqual(kinds, []string{"key_down", "key_up", "key_down", "key_down", "key_up", "key_up"}) {
		t.Fatal("incorrect text expansion")
	}
	// Turning the switch off between strokes stops the rest of the text.
	b.mu.Lock()
	b.requests = nil
	b.onInput = func(*fakeBridge) { guard.SetRemoteUnlock(false) }
	b.mu.Unlock()
	err := guarded.InjectForPeer(t.Context(), "owner", protocol.InputEvent{Kind: protocol.InputTypeText, Text: sampleLetters(3)})
	got := b.inputs()
	if !errors.Is(err, input.ErrPermissionDenied) || len(got) != 2 ||
		got[0].Event["kind"] != "key_down" || got[1].Event["kind"] != "release_all" {
		t.Fatal("switch-off did not stop typing and release the held key")
	}
}

// Text sent to the lock screen can be the account password. If the Mac
// unlocks part-way, the rest must not be typed into the desktop.
func TestFullLeaseTextNeverContinuesOnDesktop(t *testing.T) {
	m, b, _ := newFullManager(t)
	guard := ownDeviceGuard("owner", true)
	base := &fakeInjector{}
	guarded := input.NewGuardedInjector(guard, m.WrapInjector(base))
	desktop := Status{ConsoleSession: "desktop", LockStateKnown: true, Signed: true, Connected: true, InputReady: true, LeaseActive: true}
	strokes := 0
	b.mu.Lock()
	b.onInput = func(b *fakeBridge) {
		if strokes++; strokes == 3 {
			b.status = desktop
			b.inputErr = lockedControlUnavailable
		}
	}
	b.mu.Unlock()
	err := guarded.InjectForPeer(t.Context(), "owner", protocol.InputEvent{Kind: protocol.InputTypeText, Text: sampleLetters(4)})
	if !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatalf("text across the unlock: %v", err)
	}
	if base.events != 0 {
		t.Fatalf("%d strokes of locked-screen text reached the desktop", base.events)
	}
	got := b.inputs()
	if last := got[len(got)-1]; last.Event["kind"] != "release_all" {
		t.Fatal("no cleanup after the refused stroke")
	}
}

// A modifier held when the Mac unlocks must not colour the first key after
// it locks again, and a refused release must not leave the helper holding.
func TestFullLeaseForgetsModifiersAndReleasesOnRefusal(t *testing.T) {
	m, b, _ := newFullManager(t)
	guard := ownDeviceGuard("owner", true)
	base := &fakeInjector{}
	guarded := input.NewGuardedInjector(guard, m.WrapInjector(base))
	ctx := t.Context()
	shift := protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: sampleModifier()}
	if err := guarded.InjectForPeer(ctx, "owner", shift); err != nil {
		t.Fatal(err)
	}
	// Still locked, but the helper refuses (a display change, for example).
	b.mu.Lock()
	b.inputErr = lockedControlUnavailable
	b.mu.Unlock()
	err := guarded.InjectForPeer(ctx, "owner", protocol.InputEvent{Kind: protocol.InputKeyUp, HIDCode: sampleModifier()})
	got := b.inputs()
	if !errors.Is(err, input.ErrPermissionDenied) || got[len(got)-1].Event["kind"] != "release_all" || base.events != 0 {
		t.Fatal("refused release left the helper holding")
	}
	// Unlock while Shift is down, release it on the desktop, lock again.
	b.mu.Lock()
	b.inputErr = ""
	b.mu.Unlock()
	if err := guarded.InjectForPeer(ctx, "owner", shift); err != nil {
		t.Fatal(err)
	}
	desktop := Status{ConsoleSession: "desktop", LockStateKnown: true, Signed: true, Connected: true, InputReady: true, LeaseActive: true}
	b.setStatus(desktop)
	m.Status(ctx)
	if err := guarded.InjectForPeer(ctx, "owner", protocol.InputEvent{Kind: protocol.InputKeyUp, HIDCode: sampleModifier()}); err != nil || base.events != 1 {
		t.Fatalf("desktop key-up: %v, base=%d", err, base.events)
	}
	b.setStatus(lockedStatus())
	m.Status(ctx)
	if err := guarded.InjectForPeer(ctx, "owner", protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: sampleKey()}); err != nil {
		t.Fatal(err)
	}
	got = b.inputs()
	if last := got[len(got)-1]; last.Event["kind"] != "key_down" || last.Event["flags"] != 0 {
		t.Fatal("stale modifier after relock")
	}
}

type orderedCapture struct {
	b    *fakeBridge
	mu   sync.Mutex
	fail int
	seen []string
}

func (c *orderedCapture) SetLockedCapture(_ context.Context, ttl int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	last := ""
	if ops := c.b.ops(); len(ops) > 0 {
		last = ops[len(ops)-1]
	}
	c.seen = append(c.seen, last+":"+map[bool]string{true: "clear", false: "grant"}[ttl == 0])
	if c.fail > 0 {
		c.fail--
		return errors.New("reply lost")
	}
	return nil
}

// The helper revoke goes first and is never skipped, and a grant whose
// reply was lost is still cleared (twice: it may arrive late).
func TestRevokeOrderAndLostCaptureAcknowledgement(t *testing.T) {
	old := lockedCaptureReclear
	lockedCaptureReclear = 20 * time.Millisecond
	t.Cleanup(func() { lockedCaptureReclear = old })
	b := &fakeBridge{status: lockedStatus()}
	lc := &orderedCapture{b: b, fail: 1}
	m := newTestManager(b)
	m.lcSetter = lc
	t.Cleanup(func() { _ = m.Close() })
	if err := m.AcquireMode(t.Context(), ModeFull); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	_ = m.Revoke(cancelled)
	if ops := b.ops(); ops[len(ops)-1] != "revoke" {
		t.Fatalf("helper revoke skipped for an expired caller: %v", ops)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		lc.mu.Lock()
		seen := append([]string(nil), lc.seen...)
		lc.mu.Unlock()
		if len(seen) == 3 {
			if !reflect.DeepEqual(seen, []string{"acquire:grant", "revoke:clear", "revoke:clear"}) {
				t.Fatalf("capture calls %v", seen)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("capture calls %v", seen)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestLockedGrantKinds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		grant   func(*input.PermissionGuard)
		enabled bool
		allowed bool
	}{
		{"own device on", func(g *input.PermissionGuard) { g.GrantOwnDevice("peer") }, true, true},
		{"own device off", func(g *input.PermissionGuard) { g.GrantOwnDevice("peer") }, false, false},
		{"explicit on", func(g *input.PermissionGuard) { g.Grant("peer") }, true, true},
		// A full lease left over from before a switch-off serves nobody.
		{"explicit off", func(g *input.PermissionGuard) { g.Grant("peer") }, false, false},
		{"approved by a remote administrator", func(g *input.PermissionGuard) { g.GrantRemoteApproved("peer") }, true, false},
		{"automatic on", func(g *input.PermissionGuard) { g.GrantDesktopOnly("peer") }, true, false},
		{"own device reconnect grace", func(g *input.PermissionGuard) { g.GrantOwnDevice("peer"); g.DropLockedGrant("peer") }, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, b, _ := newFullManager(t)
			base := &fakeInjector{}
			g := input.NewPermissionGuard()
			g.SetRemoteUnlock(tc.enabled)
			tc.grant(g)
			guarded := input.NewGuardedInjector(g, m.WrapInjector(base))
			key := protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: sampleKey()}
			err := guarded.InjectForPeer(t.Context(), "peer", key)
			if tc.allowed != (err == nil) || base.events != 0 {
				t.Fatalf("allowed=%v err=%v base=%d", tc.allowed, err, base.events)
			}
			if !tc.allowed && len(b.inputs()) != 0 {
				t.Fatal("refused key reached the helper")
			}
		})
	}
}

func TestPointerLeaseStillRefusesFullEvents(t *testing.T) {
	b := &fakeBridge{status: lockedStatus()}
	m := newTestManager(b)
	defer m.Close()
	if err := m.Acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	m.Status(t.Context())
	guard := ownDeviceGuard("peer", true)
	guard.Grant("peer")
	guarded := input.NewGuardedInjector(guard, m.WrapInjector(&fakeInjector{}))
	for _, ev := range []protocol.InputEvent{
		{Kind: protocol.InputMouseButton, Button: protocol.MouseLeft, Pressed: true},
		{Kind: protocol.InputMouseWheel, DeltaY: 1},
		{Kind: protocol.InputKeyDown, HIDCode: sampleKey()},
		{Kind: protocol.InputKeyUp, HIDCode: sampleKey()},
		{Kind: protocol.InputTypeText, Text: sampleLetters(1)},
	} {
		if err := guarded.InjectForPeer(t.Context(), "peer", ev); !errors.Is(err, input.ErrPermissionDenied) {
			t.Fatal("pointer lease accepted a forbidden event")
		}
	}
	if len(b.inputs()) != 0 || m.WrapInjector(&fakeInjector{}).BackendName() != "darwin-locked-pointer" {
		t.Fatal("pointer lease leaked a full event or changed route name")
	}
}

func TestUnlockTransitionDropsRefusedEvent(t *testing.T) {
	key := sampleKey()
	m, b, _ := newFullManager(t)
	guard := ownDeviceGuard("owner", true)
	base := &fakeInjector{}
	wrapped := m.WrapInjector(base)
	guarded := input.NewGuardedInjector(guard, wrapped)
	ctx := t.Context()
	desktop := Status{ConsoleSession: "desktop", LockStateKnown: true, Signed: true, Connected: true, InputReady: true, LeaseActive: true}
	// The desktop changes while the helper decides the event.
	b.mu.Lock()
	b.onInput = func(b *fakeBridge) {
		b.status = desktop
		b.inputErr = lockedControlUnavailable
	}
	b.mu.Unlock()
	if err := guarded.InjectForPeer(ctx, "owner", protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: key}); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatal("refused event was accepted")
	}
	if base.events != 0 {
		t.Fatal("refused event reached the ordinary route")
	}
	b.mu.Lock()
	b.onInput = nil
	b.mu.Unlock()
	before := len(b.inputs())
	if err := guarded.InjectForPeer(ctx, "owner", protocol.InputEvent{Kind: protocol.InputKeyUp, HIDCode: key}); err != nil {
		t.Fatal(err)
	}
	if base.events != 1 || len(b.inputs()) != before {
		t.Fatal("route stuck on the helper after unlock")
	}
	if !guard.CanInject("owner") || !m.Active() || wrapped.BackendName() != "base" {
		t.Fatal("unlock revoked control or the lease")
	}
	// The Mac locks again: ordinary held keys are released and the helper
	// route resumes.
	b.mu.Lock()
	b.status = lockedStatus()
	b.inputErr = ""
	b.mu.Unlock()
	m.Status(ctx)
	if err := guarded.InjectForPeer(ctx, "owner", protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: sampleKey()}); err != nil {
		t.Fatal(err)
	}
	if base.releases != 1 || len(b.inputs()) != before+1 {
		t.Fatalf("re-lock did not release ordinary keys (releases=%d)", base.releases)
	}
}

func TestLockedCaptureRenewedAndCleared(t *testing.T) {
	old := lockedCaptureEvery
	t.Cleanup(func() { lockedCaptureEvery = old })
	lockedCaptureEvery = 20 * time.Millisecond

	m, _, lc := newFullManager(t)
	if got := lc.calls(); len(got) == 0 || got[0] != lockedCaptureTTLMS {
		t.Fatal("full acquire did not allow locked capture")
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(lc.calls()) < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(lc.calls()) < 3 {
		t.Fatal("locked capture not renewed")
	}
	if err := m.Revoke(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls := lc.calls()
	if calls[len(calls)-1] != 0 {
		t.Fatalf("revoke did not clear locked capture: %v", calls)
	}
	time.Sleep(60 * time.Millisecond)
	if after := lc.calls(); len(after) != len(calls) {
		t.Fatalf("renewal continued after revoke: %v", after)
	}

	// Loss of the lease (helper disconnect) also clears it.
	m2, _, lc2 := newFullManager(t)
	m2.handleBridgeDisconnect()
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if c := lc2.calls(); c[len(c)-1] == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if c := lc2.calls(); c[len(c)-1] != 0 {
		t.Fatalf("lease loss did not clear locked capture: %v", c)
	}

	// A pointer lease never allows locked capture; shutdown clears a full one.
	b3 := &fakeBridge{status: lockedStatus()}
	lc3 := &fakeLockedCapture{}
	m3 := newTestManager(b3)
	m3.lcSetter = lc3
	if err := m3.Acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(lc3.calls()) != 0 {
		t.Fatal("pointer lease allowed locked capture")
	}
	if err := m3.AcquireMode(t.Context(), ModeFull); err != nil {
		t.Fatal(err)
	}
	_ = m3.Close()
	if c := lc3.calls(); !reflect.DeepEqual(c, []int{lockedCaptureTTLMS, 0}) {
		t.Fatalf("shutdown did not clear locked capture: %v", c)
	}
}

func TestFullLeaseWakesSleepingDisplay(t *testing.T) {
	m, b, _ := newFullManager(t)
	asleep := lockedStatus()
	asleep.Displays = nil
	b.setStatus(asleep)
	m.Status(t.Context())
	wrapped := m.WrapInjector(&fakeInjector{})
	if _, ready, _ := input.ProbeInjector(wrapped); !ready {
		t.Fatal("full lease reported not ready while the display sleeps, so viewers withhold keys")
	}
	before := len(b.inputs())
	move := protocol.InputEvent{Kind: protocol.InputMouseMove, X: 0.5, Y: 0.5}
	for range 3 {
		if err := m.Inject(t.Context(), move); !errors.Is(err, input.ErrPermissionDenied) {
			t.Fatalf("pointer event without a display: %v", err)
		}
	}
	got := b.inputs()[before:]
	if len(got) != 1 || got[0].Event["kind"] != "release_all" || got[0].DisplayID != "" {
		t.Fatal("expected a single display-free wake request")
	}
	// Keys need no display.
	if err := m.Inject(t.Context(), protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: sampleKey()}); err != nil {
		t.Fatal(err)
	}
	// Two awake displays with none selected are ambiguous, not asleep: the
	// pointer event is refused without a wake (which would release the key).
	two := lockedStatus()
	two.Displays = append(two.Displays, two.Displays[0])
	two.Displays[1].ID = "cg-2-0"
	b.setStatus(two)
	m.Status(t.Context())
	m.mu.Lock()
	m.wokeAt = time.Time{}
	m.mu.Unlock()
	before = len(b.inputs())
	if err := m.Inject(t.Context(), move); !errors.Is(err, input.ErrPermissionDenied) || len(b.inputs()) != before {
		t.Fatalf("ambiguous displays triggered a wake: %v", err)
	}
	// A pointer lease never wakes and stays not ready.
	if err := m.AcquireMode(t.Context(), ModePointer); err != nil {
		t.Fatal(err)
	}
	b.setStatus(asleep)
	m.Status(t.Context())
	before = len(b.inputs())
	if err := m.Inject(t.Context(), move); !errors.Is(err, input.ErrPermissionDenied) || len(b.inputs()) != before {
		t.Fatalf("pointer lease forwarded input without a display: %v", err)
	}
	if _, ready, _ := input.ProbeInjector(wrapped); ready {
		t.Fatal("pointer lease reported ready without a display")
	}
}

func TestLockedCaptureBlockedWhileOnlookersWatch(t *testing.T) {
	b := &fakeBridge{status: lockedStatus()}
	lc := &fakeLockedCapture{}
	m := newTestManager(b)
	m.lcSetter = lc
	t.Cleanup(func() { _ = m.Close() })
	m.SetLockedCaptureBlocked(t.Context(), true)
	if err := m.AcquireMode(t.Context(), ModeFull); err != nil {
		t.Fatal(err)
	}
	if got := lc.calls(); len(got) != 0 {
		t.Fatal("blocked lease opened capture")
	}
	m.Status(t.Context())
	if err := m.Inject(t.Context(), protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: sampleKey()}); err != nil {
		t.Fatalf("blocking capture must not block input: %v", err)
	}
	m.SetLockedCaptureBlocked(t.Context(), false)
	m.SetLockedCaptureBlocked(t.Context(), true)
	if got := lc.calls(); !reflect.DeepEqual(got, []int{lockedCaptureTTLMS, 0}) {
		t.Fatalf("capture calls %v", got)
	}
}

// A renewal has to confirm the mode of the lease it renews.
func TestRenewMustConfirmLeaseMode(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		kept       bool
	}{{"confirmed", ModeFull, true}, {"omitted", "", false}, {"pointer", ModePointer, false}} {
		t.Run(tc.name, func(t *testing.T) {
			b := &fakeBridge{status: lockedStatus(), ttl: 1000, renewMode: &tc.mode}
			m := newTestManager(b)
			m.lcSetter = &fakeLockedCapture{}
			t.Cleanup(func() { _ = m.Close() })
			if err := m.AcquireMode(t.Context(), ModeFull); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(3 * time.Second)
			for !reflect.DeepEqual(b.ops()[len(b.ops())-1:], []string{"renew"}) {
				if time.Now().After(deadline) {
					t.Fatal("no renewal")
				}
				time.Sleep(5 * time.Millisecond)
			}
			time.Sleep(30 * time.Millisecond)
			if got := m.LeaseMode() == ModeFull; got != tc.kept {
				t.Fatalf("lease kept = %v", got)
			}
			if m.Lost() == tc.kept {
				t.Fatalf("lost = %v", m.Lost())
			}
		})
	}
}

// A permission checked against one lease mode never uses a lease of another.
func TestEventIsBoundToTheCheckedLeaseMode(t *testing.T) {
	m, b, _ := newFullManager(t)
	before := len(b.inputs())
	move := protocol.InputEvent{Kind: protocol.InputMouseMove, X: 0.5, Y: 0.5}
	if err := m.injectAs(t.Context(), move, ModePointer, nil); !errors.Is(err, ErrNoLease) || len(b.inputs()) != before {
		t.Fatalf("a pointer-only decision used the full lease: %v", err)
	}
	if err := m.injectAs(t.Context(), move, ModeFull, nil); err != nil || len(b.inputs()) != before+1 {
		t.Fatalf("matching mode refused: %v", err)
	}
}

// Only a release that failed needs the helper to let go. A refused move,
// wheel or press holds nothing new and must not drop what is being typed.
func TestOnlyFailedReleasesReleaseTheHelper(t *testing.T) {
	m, b, _ := newFullManager(t)
	guard := ownDeviceGuard("owner", true)
	guarded := input.NewGuardedInjector(guard, m.WrapInjector(&fakeInjector{}))
	ctx := t.Context()
	lastKind := func() any { got := b.inputs(); return got[len(got)-1].Event["kind"] }
	refuse := func(on bool) {
		b.mu.Lock()
		b.inputErr = map[bool]string{true: lockedControlUnavailable}[on]
		b.mu.Unlock()
	}
	refuse(true)
	for _, ev := range []protocol.InputEvent{
		{Kind: protocol.InputMouseMove, X: 0.5, Y: 0.5},
		{Kind: protocol.InputMouseWheel, DeltaY: 1},
		{Kind: protocol.InputKeyDown, HIDCode: sampleKey()},
		{Kind: protocol.InputMouseButton, Button: protocol.MouseLeft, Pressed: true, X: 0.5, Y: 0.5},
	} {
		if err := guarded.InjectForPeer(ctx, "owner", ev); !errors.Is(err, input.ErrPermissionDenied) {
			t.Fatal("authorized input was refused")
		}
		if lastKind() == "release_all" {
			t.Fatal("refusal released unrelated held input")
		}
	}
	if err := guarded.InjectForPeer(ctx, "owner", protocol.InputEvent{Kind: protocol.InputKeyUp, HIDCode: sampleKey()}); !errors.Is(err, input.ErrPermissionDenied) || lastKind() != "release_all" {
		t.Fatalf("a refused key release left the key down: %v", err)
	}
	refuse(false)
	// The selected display is gone while another is awake: the button
	// release is refused here, before the helper sees it.
	two := lockedStatus()
	two.Displays = append(two.Displays, two.Displays[0])
	two.Displays[1].ID = "cg-2-0"
	b.setStatus(two)
	m.Status(ctx)
	before := len(b.inputs())
	up := protocol.InputEvent{Kind: protocol.InputMouseButton, Button: protocol.MouseLeft, X: 0.5, Y: 0.5}
	if err := guarded.InjectForPeer(ctx, "owner", up); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatalf("button release without a display: %v", err)
	}
	if got := b.inputs()[before:]; len(got) != 1 || got[0].Event["kind"] != "release_all" {
		t.Fatal("a locally refused button release left the button down")
	}
}

// Modifiers held when the console unlocks are not carried into the next
// lock, even if nothing was typed on the desktop in between.
func TestUnlockForgetsHeldModifiers(t *testing.T) {
	m, b, _ := newFullManager(t)
	ctx := t.Context()
	if err := m.Inject(ctx, protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: sampleModifier()}); err != nil {
		t.Fatal(err)
	}
	b.setStatus(Status{ConsoleSession: "desktop", LockStateKnown: true, Signed: true, Connected: true, InputReady: true, LeaseActive: true})
	m.Status(ctx)
	b.setStatus(lockedStatus())
	m.Status(ctx)
	if err := m.Inject(ctx, protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: sampleKey()}); err != nil {
		t.Fatal(err)
	}
	got := b.inputs()
	if last := got[len(got)-1]; last.Event["flags"] != 0 {
		t.Fatal("stale modifier after relock")
	}
}

// An expired lease counts as lost, and a wake is sent only to a locked
// session with no awake display.
func TestLostOnExpiryAndWakeOnlyWhenAsleep(t *testing.T) {
	m, b, _ := newFullManager(t)
	ctx := t.Context()
	before := len(b.inputs())
	m.Wake(ctx)
	if len(b.inputs()) != before {
		t.Fatal("woke an awake display, releasing held input")
	}
	asleep := lockedStatus()
	asleep.Displays = nil
	b.setStatus(asleep)
	m.Wake(ctx)
	if got := b.inputs()[before:]; len(got) != 1 || got[0].Event["kind"] != "release_all" {
		t.Fatal("sleeping display not woken")
	}
	if m.Lost() {
		t.Fatal("live lease reported lost")
	}
	m.mu.Lock()
	m.expires = time.Now().Add(-time.Second)
	m.mu.Unlock()
	if !m.Lost() {
		t.Fatal("expired lease not reported lost")
	}
}

// A clear that the capture bridge did not acknowledge is repeated while the
// lease stays, and nothing is sent once it has been acknowledged.
func TestUnacknowledgedCaptureClearIsRetried(t *testing.T) {
	old := lockedCaptureEvery
	lockedCaptureEvery = 20 * time.Millisecond
	t.Cleanup(func() { lockedCaptureEvery = old })
	b := &fakeBridge{status: lockedStatus()}
	lc := &orderedCapture{b: b}
	m := newTestManager(b)
	m.lcSetter = lc
	t.Cleanup(func() { _ = m.Close() })
	if err := m.AcquireMode(t.Context(), ModeFull); err != nil {
		t.Fatal(err)
	}
	lc.mu.Lock()
	lc.fail = 1
	lc.mu.Unlock()
	m.SetLockedCaptureBlocked(t.Context(), true)
	time.Sleep(200 * time.Millisecond)
	lc.mu.Lock()
	seen := append([]string(nil), lc.seen...)
	lc.mu.Unlock()
	clears, grantsAfter := 0, 0
	for _, call := range seen {
		switch {
		case strings.HasSuffix(call, ":clear"):
			clears++
		case clears > 0:
			grantsAfter++
		}
	}
	if clears != 2 || grantsAfter != 0 {
		t.Fatalf("capture calls %v", seen)
	}
}

// When the lease ends, the renew loop that would repeat a failed clear ends
// with it. A clear the bridge did not acknowledge must still be repeated, or
// ordinary screen sharing stays black until the next locked lease.
func TestCaptureClearFailedAtLeaseEndIsRepeatedUntilAcknowledged(t *testing.T) {
	old := lockedCaptureReclear
	lockedCaptureReclear = 10 * time.Millisecond
	t.Cleanup(func() { lockedCaptureReclear = old })
	b := &fakeBridge{status: lockedStatus()}
	lc := &orderedCapture{b: b}
	m := newTestManager(b)
	m.lcSetter = lc
	t.Cleanup(func() { _ = m.Close() })
	if err := m.AcquireMode(t.Context(), ModeFull); err != nil {
		t.Fatal(err)
	}
	if !m.allowVideoFrame() {
		t.Fatal("fixture: frames should flow under the live full lease")
	}
	lc.mu.Lock()
	lc.fail = 2
	lc.mu.Unlock()
	_ = m.Revoke(t.Context())
	if m.allowVideoFrame() {
		t.Fatal("frames flowed while the clear was unacknowledged")
	}
	deadline := time.Now().Add(2 * time.Second)
	for !m.allowVideoFrame() {
		if time.Now().After(deadline) {
			lc.mu.Lock()
			defer lc.mu.Unlock()
			t.Fatalf("video stayed withheld after the lease ended; capture calls %v", lc.seen)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestFreshDeviceCannotReviveExpiredGrants(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		m, _, _ := newFullManager(t)
		g := ownDeviceGuard("first", true)
		g.Grant("explicit")
		m.BindGuard(g)
		if disconnect {
			m.handleBridgeDisconnect()
		} else {
			m.mu.Lock()
			m.expires = time.Now().Add(-time.Second)
			m.mu.Unlock()
		}
		if !m.Lost() {
			t.Fatal("loss not observed")
		}
		if err := m.Revoke(t.Context()); err != nil {
			t.Fatal(err)
		}
		g.GrantOwnDevice("second")
		if err := m.AcquireMode(t.Context(), ModeFull); err != nil {
			t.Fatal(err)
		}
		if !g.CanUnlock("second") {
			t.Fatal("fresh authorization failed")
		}
		g.Revoke("second")
		for _, id := range []string{"first", "explicit"} {
			if g.CanInjectLocked(id) || !g.CanInject(id) {
				t.Fatal("fresh lease revived expired authority or interrupted ordinary access")
			}
		}
	}
}
