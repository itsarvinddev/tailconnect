package signaling

import (
	"context"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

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

type signInGate struct {
	input.Injector
	server     *Server
	controller nativeSignIn
	mu         sync.Mutex
	lastFrame  time.Time
	frameGrant <-chan struct{}
}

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

func (g *signInGate) allowFrame(roomID string, pattern bool, source capture.SignInSource) bool {
	if g == nil {
		return true
	}
	state := g.controller.consoleState(context.Background(), true)
	if state != consoleLocked || pattern {
		g.clearFrame()
		return source != capture.WindowsSecureDesktop && (state == consoleDesktop || pattern)
	}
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
	return prefix + "-control-unavailable", false, "Control is paused while this computer is locked or showing its sign-in screen. Unlock it here, or turn on Remote unlock in Settings."
}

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
