// Package input defines TailAssist's HID input injection interface, OS stubs,
// and the host-side PermissionGuard enforcing view-only defaults and instant
// panic revocation.
package input

import (
	"context"
	"errors"
	"sort"
	"sync"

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
	granted map[string]struct{}
	panics  uint64
}

// NewPermissionGuard creates a guard where no remote peers have input control.
func NewPermissionGuard() *PermissionGuard {
	return &PermissionGuard{
		granted: make(map[string]struct{}),
	}
}

// Grant enables remote input control for peerID.
func (g *PermissionGuard) Grant(peerID string) {
	if peerID == "" {
		return
	}
	g.mu.Lock()
	g.granted[peerID] = struct{}{}
	g.mu.Unlock()
}

// Revoke removes remote input control for peerID.
func (g *PermissionGuard) Revoke(peerID string) {
	g.mu.Lock()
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
	return gi.injector.Inject(ctx, gi.MapEvent(ev))
}

// InjectForPeer validates the event, applies active display coordinate mapping,
// and verifies host permission before injecting.
func (gi *GuardedInjector) InjectForPeer(ctx context.Context, peerID string, ev protocol.InputEvent) error {
	if !gi.guard.CanInject(peerID) {
		return ErrPermissionDenied
	}
	return gi.InjectMapped(ctx, ev)
}
