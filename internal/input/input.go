// Package input defines TailAssist's HID input injection interface, OS stubs,
// and the host-side PermissionGuard enforcing view-only defaults and instant
// panic revocation.
package input

import (
	"context"
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

var (
	// ErrPermissionDenied is returned when a peer attempts input without host grant.
	ErrPermissionDenied = errors.New("remote input permission denied (view-only)")
	// ErrNotImplemented indicates the OS HID injector is a Milestone 2 stub.
	ErrNotImplemented = errors.New("platform HID injector not implemented in scaffold")
)

// Injector delivers validated HID pointer/keyboard events to the host OS.
type Injector interface {
	BackendName() string
	Inject(ctx context.Context, ev protocol.InputEvent) error
	ReleaseAll(ctx context.Context) error
}

// Retain both coordinate spaces so a scoped backend can choose between
// the virtual desktop and the captured display at dispatch time.
type scopedInjector interface {
	InjectForAuthorizedPeer(context.Context, *PermissionGuard, string, protocol.InputEvent, protocol.InputEvent) (lockedMove bool, err error)
}

// peerGate lets a backend refuse one peer's event before it is expanded or
// injected, when the event's destination depends on who sent it.
type peerGate interface {
	AllowPeerEvent(guard *PermissionGuard, peerID string, ev protocol.InputEvent) bool
}

// SecureDesktopEventAllowed is the per-peer rule for a privileged desktop
// (Windows lock screen, UAC): anyone in control may move the pointer, scroll
// and release; keys, text and button presses need an unlock-capable grant.
func SecureDesktopEventAllowed(holdsUnlockGrant bool, ev protocol.InputEvent) bool {
	switch ev.Kind {
	case protocol.InputMouseMove, protocol.InputMouseWheel, protocol.InputReleaseAll:
		return true
	case protocol.InputMouseButton:
		return !ev.Pressed || holdsUnlockGrant
	}
	return holdsUnlockGrant
}

// Prober is optionally implemented by OS injectors to report live readiness
// (for example, /dev/uinput access on Linux or Accessibility trust on macOS).
type Prober interface {
	Probe() (ready bool, hint string)
}

// UnicodeTextInjector is optionally implemented by OS injectors that can inject
// arbitrary UTF-8 / dead-key / IME text natively (for example, Windows
// SendInput KEYEVENTF_UNICODE or macOS CGEventKeyboardSetUnicodeString).
type UnicodeTextInjector interface {
	InjectText(ctx context.Context, text string) error
}

// ProbeInjector returns the backend name, readiness boolean, and an actionable
// diagnostic hint if OS input injection is unavailable.
func ProbeInjector(inj Injector) (backend string, ready bool, hint string) {
	if inj == nil {
		return "none", false, "no input injector configured"
	}
	backend = inj.BackendName()
	if p, ok := inj.(Prober); ok {
		ready, hint = p.Probe()
		return backend, ready, hint
	}
	return backend, true, ""
}

// PermissionGuard enforces view-only default access and instant panic cut.
type PermissionGuard struct {
	mu      sync.RWMutex
	granted map[string]controlGrant
	panics  uint64
	// remoteUnlock is the host's Remote unlock switch. It is read at every
	// locked-session decision so turning it off takes effect immediately.
	remoteUnlock atomic.Bool
}

type controlGrant struct {
	withdrawn chan struct{}
	explicit  bool
	// ownDevice marks a peer admitted by a fresh, WhoIs-verified direct
	// remote access request from the host's own login. It authorizes a
	// locked desktop only while the Remote unlock switch is on.
	ownDevice bool
	// noUnlock marks an explicit approval that was not made by the owner at
	// the host or from the owner's own login (a Direct Network or Tailcat
	// administrator, an extra configured login, a data-channel grant). It
	// keeps the pointer-only locked grant but never unlocks.
	noUnlock         bool
	lastLockedNotice time.Time
}

func (g *PermissionGuard) lockedAllowedLocked(grant controlGrant) bool {
	return grant.explicit || (grant.ownDevice && g.remoteUnlock.Load())
}

// SetRemoteUnlock records the host's Remote unlock switch.
func (g *PermissionGuard) SetRemoteUnlock(enabled bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.remoteUnlock.Swap(enabled) && !enabled {
		for id, grant := range g.granted {
			g.replaceLocked(id, grant)
		}
	}
}

// RemoteUnlockEnabled reports the host's Remote unlock switch.
func (g *PermissionGuard) RemoteUnlockEnabled() bool { return g.remoteUnlock.Load() }

// AllowLockedMoveNotice limits reliable feedback to one notification per
// second per explicit grant, with no history retained after revocation.
func (g *PermissionGuard) AllowLockedMoveNotice(peerID string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	grant, ok := g.granted[peerID]
	if !ok || !g.lockedAllowedLocked(grant) || (!grant.lastLockedNotice.IsZero() && now.Sub(grant.lastLockedNotice) < time.Second) {
		return false
	}
	grant.lastLockedNotice = now
	g.granted[peerID] = grant
	return true
}

// NewPermissionGuard creates a guard where no remote peers have input control.
func NewPermissionGuard() *PermissionGuard {
	return &PermissionGuard{
		granted: make(map[string]controlGrant),
	}
}

// GrantDone identifies one continuous grant. Regranting the same peer
// never reopens the channel of a previously authorized command.
func (g *PermissionGuard) GrantDone(peerID string) <-chan struct{} {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.granted[peerID].withdrawn
}

func (g *PermissionGuard) replaceLocked(peerID string, grant controlGrant) {
	if old := g.granted[peerID].withdrawn; old != nil {
		close(old)
	}
	grant.withdrawn = make(chan struct{})
	g.granted[peerID] = grant
}

// Grant records explicit control approval by the host for this peer.
func (g *PermissionGuard) Grant(peerID string) {
	if peerID == "" {
		return
	}
	g.mu.Lock()
	g.replaceLocked(peerID, controlGrant{explicit: true})
	g.mu.Unlock()
}

// GrantRemoteApproved records an explicit approval made by someone other
// than the owner at the host. It behaves like Grant except that it never
// authorizes Remote unlock.
func (g *PermissionGuard) GrantRemoteApproved(peerID string) {
	if peerID == "" {
		return
	}
	g.mu.Lock()
	g.replaceLocked(peerID, controlGrant{explicit: true, noUnlock: true})
	g.mu.Unlock()
}

// CanUnlock reports whether peerID may send keys and clicks to a locked
// desktop now. It needs the Remote unlock switch and either the owner's own
// explicit approval or a verified own device.
func (g *PermissionGuard) CanUnlock(peerID string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	grant, ok := g.granted[peerID]
	return ok && g.remoteUnlock.Load() && ((grant.explicit && !grant.noUnlock) || grant.ownDevice)
}

// HoldsUnlockGrant reports whether peerID holds a grant that authorizes
// Remote unlock whenever the switch is on, whatever the switch says now.
func (g *PermissionGuard) HoldsUnlockGrant(peerID string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	grant, ok := g.granted[peerID]
	return ok && ((grant.explicit && !grant.noUnlock) || grant.ownDevice)
}

// GrantDesktopOnly preserves ordinary trusted-device/automatic session access.
// Automatic approvals must never authorize a locked desktop.
func (g *PermissionGuard) GrantDesktopOnly(peerID string) {
	if peerID == "" {
		return
	}
	g.mu.Lock()
	g.replaceLocked(peerID, controlGrant{})
	g.mu.Unlock()
}

// GrantOwnDevice records ordinary desktop control for a peer admitted by a
// fresh WhoIs-verified direct remote access request from the host's own
// login. It can control a locked desktop only while Remote unlock is on.
func (g *PermissionGuard) GrantOwnDevice(peerID string) {
	if peerID == "" {
		return
	}
	g.mu.Lock()
	g.replaceLocked(peerID, controlGrant{ownDevice: true})
	g.mu.Unlock()
}

// DropLockedGrants ends the locked portion of every grant associated
// with a lost helper lease without interrupting ordinary desktop access.
func (g *PermissionGuard) DropLockedGrants() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, grant := range g.granted {
		if grant.explicit || grant.ownDevice {
			g.replaceLocked(id, controlGrant{})
		}
	}
}

// DropLockedGrant is used during the brief signaling reconnect grace period.
// Do not recreate an ordinary grant that was revoked concurrently.
func (g *PermissionGuard) DropLockedGrant(peerID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	grant, ok := g.granted[peerID]
	if !ok || (!grant.explicit && !grant.ownDevice) {
		return false
	}
	g.replaceLocked(peerID, controlGrant{})
	return true
}

// CanInjectLocked reports whether peerID may control a locked desktop now:
// an explicit host approval, or a verified own device while Remote unlock
// is on.
func (g *PermissionGuard) CanInjectLocked(peerID string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	grant, ok := g.granted[peerID]
	return ok && g.lockedAllowedLocked(grant)
}

// Revoke removes remote input control for peerID.
func (g *PermissionGuard) Revoke(peerID string) {
	g.mu.Lock()
	if old := g.granted[peerID].withdrawn; old != nil {
		close(old)
	}
	delete(g.granted, peerID)
	g.mu.Unlock()
}

// CanInject returns true only if peerID currently holds an active host grant.
func (g *PermissionGuard) CanInject(peerID string) bool {
	g.mu.RLock()
	_, ok := g.granted[peerID]
	g.mu.RUnlock()
	return ok
}

// GrantedPeers returns a sorted snapshot of peer IDs allowed to inject input.
func (g *PermissionGuard) GrantedPeers() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]string, 0, len(g.granted))
	for id := range g.granted {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// PanicRevoke immediately clears all remote input grants and invokes injector.ReleaseAll
// so no remote modifier or mouse button remains stuck.
func (g *PermissionGuard) PanicRevoke(ctx context.Context, injector Injector) error {
	g.mu.Lock()
	for _, grant := range g.granted {
		close(grant.withdrawn)
	}
	clear(g.granted)
	g.panics++
	g.mu.Unlock()

	if injector != nil {
		return injector.ReleaseAll(ctx)
	}
	return nil
}

// PanicCount returns how many times PanicRevoke has been triggered.
func (g *PermissionGuard) PanicCount() uint64 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.panics
}

// DisplayMapping maps normalized pointer coordinates [0.0, 1.0] within a single
// captured display onto normalized [0.0, 1.0] coordinates across the host's
// full virtual desktop bounding box.
type DisplayMapping struct {
	VirtualX int
	VirtualY int
	VirtualW int
	VirtualH int
	TargetX  int
	TargetY  int
	TargetW  int
	TargetH  int
}

// Active reports whether m describes a non-empty sub-region of a virtual desktop.
func (m DisplayMapping) Active() bool {
	return m.VirtualW > 0 && m.VirtualH > 0 && m.TargetW > 0 && m.TargetH > 0
}

// Map transforms display-local normalized coordinates (x, y) into virtual
// desktop normalized coordinates clamped to [0.0, 1.0].
func (m DisplayMapping) Map(x, y float64) (float64, float64) {
	if !m.Active() {
		return clampUnit(x), clampUnit(y)
	}
	absX := float64(m.TargetX) + clampUnit(x)*float64(m.TargetW)
	absY := float64(m.TargetY) + clampUnit(y)*float64(m.TargetH)
	vx := (absX - float64(m.VirtualX)) / float64(m.VirtualW)
	vy := (absY - float64(m.VirtualY)) / float64(m.VirtualH)
	return clampUnit(vx), clampUnit(vy)
}

func clampUnit(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// GuardedInjector wraps an OS Injector with validation, multi-monitor viewport
// coordinate mapping, and PermissionGuard checks.
type GuardedInjector struct {
	guard    *PermissionGuard
	injector Injector

	mapMu   sync.RWMutex
	mapping DisplayMapping
}

// NewGuardedInjector constructs a GuardedInjector.
func NewGuardedInjector(guard *PermissionGuard, injector Injector) *GuardedInjector {
	return &GuardedInjector{
		guard:    guard,
		injector: injector,
	}
}

// SetDisplayMapping configures active-monitor coordinate remapping for
// multi-monitor native capture sessions.
func (gi *GuardedInjector) SetDisplayMapping(m DisplayMapping) {
	gi.mapMu.Lock()
	gi.mapping = m
	gi.mapMu.Unlock()
}

// ClearDisplayMapping restores 1:1 full-desktop coordinate mapping.
func (gi *GuardedInjector) ClearDisplayMapping() {
	gi.SetDisplayMapping(DisplayMapping{})
}

// MapEvent applies the active multi-monitor display coordinate mapping to ev.
func (gi *GuardedInjector) MapEvent(ev protocol.InputEvent) protocol.InputEvent {
	gi.mapMu.RLock()
	mapping := gi.mapping
	gi.mapMu.RUnlock()
	if mapping.Active() {
		switch ev.Kind {
		case protocol.InputMouseMove:
			ev.X, ev.Y = mapping.Map(ev.X, ev.Y)
		case protocol.InputMouseButton:
			if ev.X > 0 || ev.Y > 0 {
				ev.X, ev.Y = mapping.Map(ev.X, ev.Y)
			}
		}
	}
	return ev
}

// InjectMapped validates ev, expands type_text into HID strokes, applies active
// display coordinate mapping, and injects into the OS HID backend. Callers MUST
// enforce authorization before invoking InjectMapped.
func (gi *GuardedInjector) InjectMapped(ctx context.Context, ev protocol.InputEvent) error {
	if err := ev.Validate(); err != nil {
		return err
	}
	// Ctrl+Alt+Del is sent only by the host's secure-desktop service.
	if ev.Kind == protocol.InputSecureAttention {
		return ErrPermissionDenied
	}
	if ev.Kind == protocol.InputReleaseAll {
		return gi.injector.ReleaseAll(ctx)
	}
	if ev.Kind == protocol.InputTypeText {
		if ui, ok := gi.injector.(UnicodeTextInjector); ok {
			return ui.InjectText(ctx, ev.Text)
		}
		for _, stroke := range TextToKeyEvents(ev.Text) {
			if err := gi.injector.Inject(ctx, stroke); err != nil {
				return err
			}
		}
		return nil
	}
	if scoped, ok := gi.injector.(scopedInjector); ok {
		// Joined members have no authority over a locked desktop.
		_, err := scoped.InjectForAuthorizedPeer(ctx, nil, "", gi.MapEvent(ev), ev)
		return err
	}
	return gi.injector.Inject(ctx, gi.MapEvent(ev))
}

// InjectForPeer validates the event, applies active display coordinate mapping,
// and verifies host permission before injecting.
func (gi *GuardedInjector) InjectForPeer(ctx context.Context, peerID string, ev protocol.InputEvent) error {
	_, err := gi.InjectForPeerWithResult(ctx, peerID, ev)
	return err
}

// InjectForPeerWithResult reports the route of this specific successful
// movement. A separate backend probe could race a session change.
func (gi *GuardedInjector) InjectForPeerWithResult(ctx context.Context, peerID string, ev protocol.InputEvent) (lockedMove bool, err error) {
	if !gi.guard.CanInject(peerID) || ev.Kind == protocol.InputSecureAttention {
		return false, ErrPermissionDenied
	}
	// A locked-session backend must verify this particular peer at dispatch.
	// Do not expand bulk text into key strokes before that decision.
	if scoped, ok := gi.injector.(scopedInjector); ok {
		if err := ev.Validate(); err != nil {
			return false, err
		}
		return scoped.InjectForAuthorizedPeer(ctx, gi.guard, peerID, gi.MapEvent(ev), ev)
	}
	if gate, ok := gi.injector.(peerGate); ok && !gate.AllowPeerEvent(gi.guard, peerID, ev) {
		return false, ErrPermissionDenied
	}
	return false, gi.InjectMapped(ctx, ev)
}
