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

// GuardedInjector wraps an OS Injector with validation and PermissionGuard checks.
type GuardedInjector struct {
	guard    *PermissionGuard
	injector Injector
}

// NewGuardedInjector constructs a GuardedInjector.
func NewGuardedInjector(guard *PermissionGuard, injector Injector) *GuardedInjector {
	return &GuardedInjector{
		guard:    guard,
		injector: injector,
	}
}

// InjectForPeer validates the event and verifies host permission before injecting.
func (gi *GuardedInjector) InjectForPeer(ctx context.Context, peerID string, ev protocol.InputEvent) error {
	if !gi.guard.CanInject(peerID) {
		return ErrPermissionDenied
	}
	if err := ev.Validate(); err != nil {
		return err
	}
	if ev.Kind == protocol.InputTypeText {
		for _, stroke := range TextToKeyEvents(ev.Text) {
			if err := gi.injector.Inject(ctx, stroke); err != nil {
				return err
			}
		}
		return nil
	}
	return gi.injector.Inject(ctx, ev)
}
