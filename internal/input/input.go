package input

import (
	"context"
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

var (
	ErrPermissionDenied = errors.New("remote input permission denied (view-only)")
	ErrNotImplemented   = errors.New("platform HID injector not implemented in scaffold")
)

type Injector interface {
	BackendName() string
	Inject(ctx context.Context, ev protocol.InputEvent) error
	ReleaseAll(ctx context.Context) error
}

type ScopedInjector interface {
	InjectForAuthorizedPeer(ctx context.Context, guard *PermissionGuard, peerID string, virtualDesktopEvent, displayEvent protocol.InputEvent) (lockedMove bool, err error)
}

func SecureDesktopEventAllowed(holdsUnlockGrant bool, ev protocol.InputEvent) bool {
	switch ev.Kind {
	case protocol.InputMouseMove, protocol.InputMouseWheel, protocol.InputReleaseAll:
		return true
	case protocol.InputMouseButton:
		return !ev.Pressed || holdsUnlockGrant
	}
	return holdsUnlockGrant
}

type Prober interface {
	Probe() (ready bool, hint string)
}

type UnicodeTextInjector interface {
	InjectText(ctx context.Context, text string) error
}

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

type PermissionGuard struct {
	mu           sync.RWMutex
	granted      map[string]controlGrant
	panics       uint64
	remoteUnlock atomic.Bool
}

type grantScope uint8

const (
	grantDesktopOnly grantScope = iota
	grantOwnDevice
	grantRemoteApproved
	grantOwnerApproved
)

func (s grantScope) authorizesUnlock() bool {
	return s == grantOwnerApproved || s == grantOwnDevice
}

type controlGrant struct {
	withdrawn        chan struct{}
	scope            grantScope
	lastLockedNotice time.Time
}

func (g *PermissionGuard) lockedAllowedLocked(grant controlGrant) bool {
	switch grant.scope {
	case grantOwnerApproved, grantRemoteApproved:
		return true
	case grantOwnDevice:
		return g.remoteUnlock.Load()
	default:
		return false
	}
}

func (g *PermissionGuard) SetRemoteUnlock(enabled bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.remoteUnlock.Swap(enabled) && !enabled {
		for id, grant := range g.granted {
			g.replaceLocked(id, grant)
		}
	}
}

func (g *PermissionGuard) RemoteUnlockEnabled() bool { return g.remoteUnlock.Load() }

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

func NewPermissionGuard() *PermissionGuard {
	return &PermissionGuard{
		granted: make(map[string]controlGrant),
	}
}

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

func (g *PermissionGuard) Grant(peerID string) {
	if peerID == "" {
		return
	}
	g.mu.Lock()
	g.replaceLocked(peerID, controlGrant{scope: grantOwnerApproved})
	g.mu.Unlock()
}

func (g *PermissionGuard) GrantRemoteApproved(peerID string) {
	if peerID == "" {
		return
	}
	g.mu.Lock()
	g.replaceLocked(peerID, controlGrant{scope: grantRemoteApproved})
	g.mu.Unlock()
}

func (g *PermissionGuard) CanUnlock(peerID string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	grant, ok := g.granted[peerID]
	return ok && g.remoteUnlock.Load() && grant.scope.authorizesUnlock()
}

func (g *PermissionGuard) HoldsUnlockGrant(peerID string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	grant, ok := g.granted[peerID]
	return ok && grant.scope.authorizesUnlock()
}

func (g *PermissionGuard) GrantDesktopOnly(peerID string) {
	if peerID == "" {
		return
	}
	g.mu.Lock()
	g.replaceLocked(peerID, controlGrant{scope: grantDesktopOnly})
	g.mu.Unlock()
}

func (g *PermissionGuard) GrantOwnDevice(peerID string) {
	if peerID == "" {
		return
	}
	g.mu.Lock()
	g.replaceLocked(peerID, controlGrant{scope: grantOwnDevice})
	g.mu.Unlock()
}

func (g *PermissionGuard) DropLockedGrants() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, grant := range g.granted {
		if grant.scope != grantDesktopOnly {
			g.replaceLocked(id, controlGrant{scope: grantDesktopOnly})
		}
	}
}

func (g *PermissionGuard) DropLockedGrant(peerID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	grant, ok := g.granted[peerID]
	if !ok || grant.scope == grantDesktopOnly {
		return false
	}
	g.replaceLocked(peerID, controlGrant{scope: grantDesktopOnly})
	return true
}

func (g *PermissionGuard) CanInjectLocked(peerID string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	grant, ok := g.granted[peerID]
	return ok && g.lockedAllowedLocked(grant)
}

func (g *PermissionGuard) Revoke(peerID string) {
	g.mu.Lock()
	if old := g.granted[peerID].withdrawn; old != nil {
		close(old)
	}
	delete(g.granted, peerID)
	g.mu.Unlock()
}

func (g *PermissionGuard) CanInject(peerID string) bool {
	g.mu.RLock()
	_, ok := g.granted[peerID]
	g.mu.RUnlock()
	return ok
}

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

func (g *PermissionGuard) PanicCount() uint64 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.panics
}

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

func (m DisplayMapping) Active() bool {
	return m.VirtualW > 0 && m.VirtualH > 0 && m.TargetW > 0 && m.TargetH > 0
}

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

type GuardedInjector struct {
	guard    *PermissionGuard
	injector Injector

	mapMu   sync.RWMutex
	mapping DisplayMapping
}

func NewGuardedInjector(guard *PermissionGuard, injector Injector) *GuardedInjector {
	return &GuardedInjector{
		guard:    guard,
		injector: injector,
	}
}

func (gi *GuardedInjector) SetDisplayMapping(m DisplayMapping) {
	gi.mapMu.Lock()
	gi.mapping = m
	gi.mapMu.Unlock()
}

func (gi *GuardedInjector) ClearDisplayMapping() {
	gi.SetDisplayMapping(DisplayMapping{})
}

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

func (gi *GuardedInjector) InjectMapped(ctx context.Context, ev protocol.InputEvent) error {
	if err := ev.Validate(); err != nil {
		return err
	}
	if ev.Kind == protocol.InputSecureAttention {
		return ErrPermissionDenied
	}
	if scoped, ok := gi.injector.(ScopedInjector); ok {
		_, err := scoped.InjectForAuthorizedPeer(ctx, nil, "", gi.MapEvent(ev), ev)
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

func (gi *GuardedInjector) InjectForPeer(ctx context.Context, peerID string, ev protocol.InputEvent) error {
	_, err := gi.InjectForPeerWithResult(ctx, peerID, ev)
	return err
}

func (gi *GuardedInjector) InjectForPeerWithResult(ctx context.Context, peerID string, ev protocol.InputEvent) (lockedMove bool, err error) {
	if !gi.guard.CanInject(peerID) || ev.Kind == protocol.InputSecureAttention {
		return false, ErrPermissionDenied
	}
	if scoped, ok := gi.injector.(ScopedInjector); ok {
		if err := ev.Validate(); err != nil {
			return false, err
		}
		return scoped.InjectForAuthorizedPeer(ctx, gi.guard, peerID, gi.MapEvent(ev), ev)
	}
	return false, gi.InjectMapped(ctx, ev)
}
