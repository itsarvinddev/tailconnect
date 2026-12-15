package signaling

import (
	"context"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

// Native sign-in uses an existing graphical session and the OS's own sign-in
// screen. Neither platform accepts a password or an unlock command from us.
// macOS has its own signed bridge and a separate pointer-only mode.
type nativeSignIn interface {
	explicitControlController
	consoleState(ctx context.Context, fresh bool) string
	fullLease() bool
	acceptsSource(capture.SignInSource) bool
}

const (
	consoleDesktop    = "desktop"
	consoleLocked     = "locked"
	consoleUnknown    = "unknown"
	maxSignInFrameAge = 2 * time.Second
)

// An image is usable only by the viewer and continuous grant that received it.
// No frame contents, input, or user identifiers are persisted.
type signInGate struct {
	input.Injector
	server     *Server
	controller nativeSignIn
	mu         sync.Mutex
	lastFrame  time.Time
	frameGrant <-chan struct{}
}

// A secure desktop must not be broadcast to other participants or to a
// different room. Check the live roster at delivery, not just at lease renewal.
func (s *Server) privateViewer() (room, peer string) {
	if !s.inputGuard.RemoteUnlockEnabled() || s.localShareCount.Load() != 0 || (s.hub != nil && s.hub.nonOwnerHostConnected()) {
		return "", ""
	}
	for _, r := range s.manager.ListRooms() {
		for _, p := range r.Participants {
			if p.Role == protocol.RoleHost || p.ApprovalState != protocol.ApprovalApproved {
				continue
			}
			if peer != "" || !p.InputGranted || !s.inputGuard.CanUnlock(p.ID) {
				return "", ""
			}
			room, peer = r.ID, p.ID
		}
	}
	return room, peer
}

func (g *signInGate) clearFrame() { g.invalidateFrame(false) }

// Release held keys when sign-in ceases to be visible, even if the viewer
// never sends a key-up. The lease ticker also covers a silent capture stall.
func (g *signInGate) invalidateFrame(onlyExpired bool) {
	g.mu.Lock()
	if g.frameGrant == nil || (onlyExpired && time.Since(g.lastFrame) <= maxSignInFrameAge) {
		g.mu.Unlock()
		return
	}
	g.lastFrame = time.Time{}
	g.frameGrant = nil
	g.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = g.ReleaseAll(ctx)
}

func (g *signInGate) live(grant <-chan struct{}) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return grant != nil && g.frameGrant == grant && time.Since(g.lastFrame) <= maxSignInFrameAge
}

// Both locked-frame delivery and keyboard input require a current private
// lease. A diagnostic pattern, a browser share or a member's stream must never
// be mistaken for evidence that the OS sign-in screen is visible.
func (g *signInGate) allowFrame(roomID string, pattern bool, source capture.SignInSource) bool {
	if g == nil {
		return true
	}
	state := g.controller.consoleState(context.Background(), true)
	if state != consoleLocked || pattern {
		g.clearFrame()
		return source != capture.WindowsSecureDesktop && (state == consoleDesktop || pattern)
	}
	// Only a live native capture of the active console qualifies. This
	// excludes frames from a previous backend during a desktop switch.
	if g.controller.acceptsSource(source) && roomID != "" && g.controller.fullLease() {
		room, peer := g.server.privateViewer()
		if room == roomID && peer != "" {
			grant := g.server.inputGuard.GrantDone(peer)
			if grant != nil && g.server.inputGuard.CanUnlock(peer) {
				g.mu.Lock()
				g.frameGrant, g.lastFrame = grant, time.Now()
				g.mu.Unlock()
				return true
			}
		}
	}
	g.clearFrame()
	return false
}

func (g *signInGate) health(ctx context.Context, backend string, ready bool, hint string) (string, bool, string) {
	if g == nil {
		return backend, ready, hint
	}
	state := g.controller.consoleState(ctx, true)
	if state == consoleDesktop {
		g.clearFrame()
		return backend, ready, hint
	}
	prefix := "linux"
	if _, windows := g.controller.(secureAttentionSender); windows {
		prefix = "windows"
	}
	if state == consoleLocked && g.controller.fullLease() {
		if room, peer := g.server.privateViewer(); peer != "" {
			live := g.live(g.server.inputGuard.GrantDone(peer)) && room == g.server.hostCaptureRoom() && g.server.hostCaptureFor(room)
			return prefix + "-locked-full", ready && live, hint
		}
	}
	return prefix + "-control-unavailable", false, "Sign-in requires a verified local console, Remote unlock and a private, owner-approved session."
}

// This runs for the hosted room and for input arriving from a meeting in
// which this machine is a member. Members have no local owner grant.
func (g *signInGate) InjectForAuthorizedPeer(ctx context.Context, guard *input.PermissionGuard, peer string, ev, original protocol.InputEvent) (bool, error) {
	if ev.Kind == protocol.InputReleaseAll {
		return false, g.ReleaseAll(ctx)
	}
	var grant <-chan struct{}
	if guard != nil {
		grant = guard.GrantDone(peer)
		if grant == nil {
			return false, input.ErrPermissionDenied
		}
	}
	allowed := func() bool {
		state := g.controller.consoleState(ctx, ev.Kind != protocol.InputMouseMove)
		if ctx.Err() != nil || (guard != nil && guard.GrantDone(peer) != grant) {
			return false
		}
		switch state {
		case consoleDesktop:
			g.clearFrame()
			return true
		case consoleLocked:
			if guard == nil || !guard.CanUnlock(peer) || !g.controller.fullLease() || !g.live(grant) || ev.Kind == protocol.InputTypeText {
				return false
			}
			room, only := g.server.privateViewer()
			return peer == only && room != "" && room == g.server.hostCaptureRoom() && g.server.hostCaptureFor(room) && guard.GrantDone(peer) == grant
		}
		return false
	}
	if !allowed() {
		_ = g.ReleaseAll(context.WithoutCancel(ctx))
		return false, input.ErrPermissionDenied
	}
	if scoped, ok := g.Injector.(input.ScopedInjector); ok {
		return scoped.InjectForAuthorizedPeer(ctx, guard, peer, ev, original)
	}
	if ev.Kind == protocol.InputTypeText {
		for _, stroke := range input.TextToKeyEvents(ev.Text) {
			if !allowed() {
				_ = g.ReleaseAll(ctx)
				return false, input.ErrPermissionDenied
			}
			if err := g.Injector.Inject(ctx, stroke); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	return false, g.Injector.Inject(ctx, ev)
}
