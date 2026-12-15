package signaling

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/macunlock"
)

// A local sign-in viewer must never be streamed or driven through this
// desktop's TailConnect session. The gate also covers viewer startup.
type macOwnerViewer struct {
	viewer  macunlock.Viewer
	gate    sync.RWMutex
	ctx     context.Context
	cancel  context.CancelFunc
	last    time.Time
	mu      sync.Mutex
	current *localViewerSession
}

type localViewerSession struct {
	ctx     context.Context
	stop    context.CancelFunc
	done    chan struct{}
	started bool // protected by macOwnerViewer.mu
}

func (v *macOwnerViewer) release(p *localViewerSession) {
	p.stop()
	v.mu.Lock()
	v.current = nil
	v.gate.Unlock()
	close(p.done)
	v.mu.Unlock()
}

// Wait for an in-flight launch or active session on orderly shutdown.
func (v *macOwnerViewer) close() error {
	v.cancel()
	v.mu.Lock()
	p := v.current
	v.mu.Unlock()
	if p != nil {
		select {
		case <-p.done:
		case <-time.After(3 * time.Second):
			return errors.New("timed out stopping the Mac viewer")
		}
	}
	return nil
}

// Keep the gate closed until the listener and both ends of the stream have
// closed, including when shutdown races with a successful start.
func (v *macOwnerViewer) track(p *localViewerSession, session macunlock.Session) {
	stop := context.AfterFunc(p.ctx, session.Stop)
	v.mu.Lock()
	p.started = true
	v.mu.Unlock()
	go func() {
		_ = session.Wait()
		stop()
		v.release(p)
	}()
}

func validViewerWrite(w http.ResponseWriter, r *http.Request) bool {
	// Loopback middleware has already matched Origin against the local Host.
	if r.Method != http.MethodPost || len(r.Header.Values("Origin")) != 1 || strings.TrimSpace(r.Header.Get("Origin")) == "" {
		writeError(w, 403, "origin_rejected", "Open the local dashboard to manage Screen Sharing.")
		return false
	}
	return requireJSONContentType(w, r)
}

func (s *Server) handleMacViewerSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	v := s.macViewer
	if v == nil || v.ctx.Err() != nil {
		writeError(w, 403, "mac_unlock_unavailable", "Use the local Linux desktop application.")
		return
	}
	if r.Method != http.MethodGet {
		if !validViewerWrite(w, r) {
			return
		}
		var q struct {
			Disconnect bool `json:"disconnect"`
		}
		if decodeStrictJSON(http.MaxBytesReader(w, r.Body, 128), &q) != nil || !q.Disconnect || r.URL.RawQuery != "" {
			writeError(w, 400, "invalid_request", "Confirm viewer disconnection.")
			return
		}
	}
	v.mu.Lock()
	p := v.current
	starting := p != nil && !p.started
	v.mu.Unlock()
	if starting && r.Method == http.MethodGet {
		writeError(w, 409, "mac_unlock_busy", "A viewer is starting.")
		return
	}
	if r.Method == http.MethodPost {
		if p != nil {
			p.stop()
			select {
			case <-p.done:
			case <-r.Context().Done():
				return
			case <-time.After(3 * time.Second):
				writeError(w, 409, "mac_unlock_busy", "The viewer is still closing.")
				return
			}
		}
		if s.macViewerBusy() {
			writeError(w, 409, "mac_unlock_busy", "A viewer is starting.")
			return
		}
		p = nil
	}
	writeJSON(w, http.StatusOK, struct {
		Active bool `json:"active"`
	}{p != nil})
}

func (s *Server) macViewerBusy() bool {
	if s.macViewer == nil {
		return false
	}
	if !s.macViewer.gate.TryRLock() {
		return true
	}
	s.macViewer.gate.RUnlock()
	return false
}

// Drain in-flight room and capture starts before checking the session state.
// Neither lock is held during the network check or viewer lifetime.
func (s *Server) reserveMacViewer() *localViewerSession {
	if !s.updateAdmissionMu.TryLock() {
		return nil
	}
	defer s.updateAdmissionMu.Unlock()
	if !s.displayDriverMu.TryLock() {
		return nil
	}
	defer s.displayDriverMu.Unlock()
	v := s.macViewer
	v.mu.Lock()
	defer v.mu.Unlock()
	if s.updateInstalling || s.hasUpdateSessions() || capture.HasSession(s.capturer) ||
		len(s.inputGuard.GrantedPeers()) != 0 || v.ctx.Err() != nil || !v.gate.TryLock() {
		return nil
	}
	if time.Since(v.last) < 2*time.Second {
		v.gate.Unlock()
		return nil
	}
	v.last = time.Now()
	ctx, cancel := context.WithCancel(v.ctx)
	v.current = &localViewerSession{ctx: ctx, stop: cancel, done: make(chan struct{})}
	return v.current
}

func (s *Server) handleMacUnlock(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	v := s.macViewer
	if v == nil || v.ctx.Err() != nil {
		writeError(w, 403, "mac_unlock_unavailable", "Use the local Linux desktop application.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	if r.Method == http.MethodGet {
		status, err := v.viewer.Status(ctx)
		if err != nil {
			macViewerError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, status)
		return
	}
	if !validViewerWrite(w, r) {
		return
	}
	var q struct {
		ID      string `json:"device_id"`
		Approve bool   `json:"approve"`
	}
	if decodeStrictJSON(http.MaxBytesReader(w, r.Body, 512), &q) != nil || !q.Approve || len(q.ID) == 0 || len(q.ID) > 128 || r.URL.RawQuery != "" {
		writeError(w, 400, "invalid_request", "Select and approve a Mac from the device list.")
		return
	}
	p := s.reserveMacViewer()
	if p == nil {
		writeError(w, 409, "mac_unlock_busy", "End rooms, sharing, and any existing sign-in viewer before retrying.")
		return
	}
	stop := context.AfterFunc(p.ctx, cancel)
	session, err := v.viewer.Launch(ctx, q.ID, r.Header.Get("Origin"))
	stop()
	if err != nil || session == nil {
		v.release(p)
		macViewerError(w, err)
		return
	}
	v.track(p, session)
	if ctx.Err() != nil || p.ctx.Err() != nil {
		p.stop()
		macViewerError(w, ctx.Err())
		return
	}
	origin, ticket := session.Address()
	writeJSON(w, http.StatusOK, struct {
		Launched bool   `json:"launched"`
		Origin   string `json:"viewer_origin"`
		Ticket   string `json:"ticket"`
	}{true, origin, ticket})
}

func macViewerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, macunlock.ErrUnavailable):
		writeError(w, 503, "mac_unlock_unavailable", "Connect this computer to system Tailscale.")
	case errors.Is(err, macunlock.ErrIdentity):
		writeError(w, 403, "mac_unlock_identity", "Could not verify this Mac. Refresh the device list.")
	case errors.Is(err, macunlock.ErrViewer):
		writeError(w, 503, "mac_unlock_viewer", "Open the installed Linux desktop build with the embedded Mac client.")
	case errors.Is(err, macunlock.ErrUnreachable):
		writeError(w, 502, "mac_unlock_unreachable", "Check the Mac’s Screen Sharing settings and Tailscale connection.")
	case errors.Is(err, macunlock.ErrUnsupported):
		writeError(w, 409, "mac_unlock_unsupported", "Use Apple account authentication and disable the separate VNC password.")
	default:
		writeError(w, 503, "mac_unlock_failed", "Could not open Screen Sharing.")
	}
}
