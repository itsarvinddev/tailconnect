package signaling

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"time"

	"github.com/itsarvinddev/tailassist/internal/capture"
	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/protocol"
)

type secureDesktopStatus struct {
	Platform         string `json:"platform"`
	Supported        bool   `json:"supported"`
	Installed        bool   `json:"installed"`
	Ready            bool   `json:"ready"`
	Active           bool   `json:"active"`
	ApprovalRequired bool   `json:"approval_required"`
	Hint             string `json:"hint,omitempty"`
}

type secureDesktopController interface {
	status(context.Context) secureDesktopStatus
	configure(context.Context, string) error
	acquire(context.Context) error
	revoke(context.Context) error
	wrapInjector(input.Injector) input.Injector
	wrapCapturer(capture.Capturer) capture.Capturer
	close() error
}

type secureDesktopTopologyProvider interface{ topology(context.Context) string }

func (s *Server) handleSecureDesktop(w http.ResponseWriter, r *http.Request) {
	if !s.requireLocalAdmin(w, r, true) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPost {
		var req struct {
			Action string `json:"action"`
		}
		if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 1024), &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		if req.Action != "install" && req.Action != "remove" && req.Action != "settings" {
			writeError(w, http.StatusBadRequest, "invalid_action", "action must be install, remove, or settings")
			return
		}
		if s.secureDesktop == nil {
			writeError(w, http.StatusNotImplemented, "secure_desktop_unsupported", "secure desktop services are unavailable on this platform")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		// Use secureConfigMu (not secureLeaseMu) so a 2-minute OS setup/UAC wait
		// never blocks Panic Cut, permission revocation, or lease refresh.
		s.secureConfigMu.Lock()
		err := s.secureDesktop.configure(ctx, req.Action)
		s.secureConfigMu.Unlock()
		if err != nil {
			writeError(w, http.StatusConflict, "secure_desktop_setup_failed", err.Error())
			return
		}
		s.recordAudit(r.Context(), "", "host@loopback", "secure_desktop."+req.Action, nil)
	}
	status := secureDesktopStatus{Platform: runtime.GOOS, Hint: "Secure desktop services are unavailable on this platform."}
	if s.secureDesktop != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		status = s.secureDesktop.status(ctx)
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) startSecureDesktop() {
	if s.secureDesktop == nil {
		return
	}
	s.secureStop, s.secureDone = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(s.secureDone)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-s.secureStop:
				return
			case <-ticker.C:
				s.refreshSecureDesktopLease()
			}
		}
	}()
}

// Lease decisions are made from the same approved host grants that authorize
// normal input. A desktop service never creates a control permission itself.
func (s *Server) refreshSecureDesktopLease() {
	if s.secureDesktop == nil {
		return
	}
	s.secureLeaseMu.Lock()
	defer s.secureLeaseMu.Unlock()
	if s.secureStop != nil {
		select {
		case <-s.secureStop:
			return
		default:
		}
	}
	allowed := false
	for _, room := range s.manager.ListRooms() {
		if room.Closed {
			continue
		}
		for _, p := range room.Participants {
			if p.Role != protocol.RoleHost && p.ApprovalState == protocol.ApprovalApproved && p.InputGranted && s.inputGuard.CanInject(p.ID) {
				allowed = true
				break
			}
		}
		if allowed {
			break
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if allowed {
		if err := s.secureDesktop.acquire(ctx); err == nil {
			if provider, ok := s.secureDesktop.(secureDesktopTopologyProvider); ok {
				fingerprint := provider.topology(ctx)
				if fingerprint != s.secureTopology {
					s.secureTopology = fingerprint
					s.captureMu.Lock()
					displayID := s.activeDisplay
					s.captureCapsAt = time.Time{}
					s.captureMu.Unlock()
					if invalidator, ok := s.capturer.(interface{ InvalidateDisplayCache() }); ok {
						invalidator.InvalidateDisplayCache()
					}
					s.updateInputDisplayMapping(ctx, displayID)
				}
			}
		}
	} else {
		_ = s.secureDesktop.revoke(ctx)
	}
}

func (s *Server) revokeSecureDesktop() {
	if s.secureDesktop == nil {
		return
	}
	s.secureLeaseMu.Lock()
	defer s.secureLeaseMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.secureDesktop.revoke(ctx)
}

func (s *Server) closeSecureDesktop() {
	s.secureClose.Do(func() {
		if s.secureStop != nil {
			close(s.secureStop)
			<-s.secureDone
		}
		s.revokeSecureDesktop()
		if s.secureDesktop != nil {
			_ = s.secureDesktop.close()
		}
	})
}

var errUnsupportedSecureAction = errors.New("this native setup action is unavailable")

// PanicCut shares the HTTP/native HUD revocation path with desktop shortcuts.
func (s *Server) PanicCut(ctx context.Context) error {
	_, _, err := s.executePanicRevoke(ctx, "desktop_panic_cut")
	return err
}
