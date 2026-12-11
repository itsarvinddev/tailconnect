package signaling

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/protocol"
)

// privacySafetyInjector wraps the host OS injector so PanicRevoke and idle
// injector teardown (when the last remote controller disconnects or loses
// control) ALWAYS restore the local host screen by disabling Privacy Screen.
type privacySafetyInjector struct {
	base           input.Injector
	server         *Server
	lastPanicCount atomic.Uint64
}

func wrapPrivacySafetyInjector(base input.Injector, server *Server) input.Injector {
	if base == nil {
		return nil
	}
	wrapped := &privacySafetyInjector{
		base:   base,
		server: server,
	}
	if server != nil && server.inputGuard != nil {
		wrapped.lastPanicCount.Store(server.inputGuard.PanicCount())
	}
	return wrapped
}

func (p *privacySafetyInjector) BackendName() string {
	return p.base.BackendName()
}

func (p *privacySafetyInjector) Inject(ctx context.Context, ev protocol.InputEvent) error {
	return p.base.Inject(ctx, ev)
}

func (p *privacySafetyInjector) ReleaseAll(ctx context.Context) error {
	if p.server != nil && p.server.inputGuard != nil {
		if cur := p.server.inputGuard.PanicCount(); cur != p.lastPanicCount.Swap(cur) {
			p.server.disablePrivacyScreen()
		}
	}
	return p.base.ReleaseAll(ctx)
}

func (p *privacySafetyInjector) Probe() (bool, string) {
	_, ready, hint := input.ProbeInjector(p.base)
	return ready, hint
}

func (p *privacySafetyInjector) Close() error {
	if p.server != nil {
		p.server.disablePrivacyScreen()
	}
	if closer, ok := p.base.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

func (s *Server) disablePrivacyScreen() {
	if s.privacy != nil {
		_ = s.privacy.Disable()
	}
}

func (s *Server) handleCloseRoomWithPrivacy(w http.ResponseWriter, r *http.Request) {
	s.handleCloseRoom(w, r)
	s.disablePrivacyScreen()
}

func (s *Server) handlePanicRevokeWithPrivacy(w http.ResponseWriter, r *http.Request) {
	s.disablePrivacyScreen()
	s.handlePanicRevoke(w, r)
}

func hasPrivacyRoomAuthParams(r *http.Request) bool {
	return strings.TrimSpace(r.URL.Query().Get("room_id")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Room-ID")) != "" ||
		hasRoomAuthParams(r) ||
		strings.TrimSpace(r.URL.Query().Get("session_token")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Participant-Session")) != ""
}

// authorizePrivacyScreen permits ONLY:
//  1. Local host administrators (loopback + loopback Host + same-origin + JSON on POST), OR
//  2. Authenticated room participants who currently hold active host input control.
//
// Cross-origin/cross-site POSTs are always rejected regardless of credentials.
func (s *Server) authorizePrivacyScreen(w http.ResponseWriter, r *http.Request) (roomID, actor string, ok bool) {
	if isStateChangingMethod(r.Method) {
		if !rejectCrossOriginStateChange(w, r) {
			return "", "", false
		}
		if !requireJSONContentType(w, r) {
			return "", "", false
		}
	}

	if !hasPrivacyRoomAuthParams(r) {
		if !s.requireLocalAdmin(w, r, true) {
			return "", "", false
		}
		return "", "host@loopback", true
	}

	rid := strings.TrimSpace(r.URL.Query().Get("room_id"))
	if rid == "" {
		rid = strings.TrimSpace(r.Header.Get("X-Room-ID"))
	}
	if rid == "" {
		writeError(w, http.StatusForbidden, "control_required", "room_id is required for participant privacy screen access")
		return "", "", false
	}

	room, err := s.manager.GetRoom(rid)
	if err != nil {
		writeManagerError(w, err)
		return "", "", false
	}
	if room.Closed {
		writeManagerError(w, ErrRoomClosed)
		return "", "", false
	}
	if time.Now().UTC().After(room.ExpiresAt) {
		writeManagerError(w, ErrRoomExpired)
		return "", "", false
	}

	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("X-Room-Token"))
	}
	if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(room.Token)) != 1 {
		writeError(w, http.StatusUnauthorized, "invalid_token", ErrInvalidToken.Error())
		return "", "", false
	}

	pid := strings.TrimSpace(r.URL.Query().Get("participant_id"))
	if pid == "" {
		pid = strings.TrimSpace(r.Header.Get("X-Participant-ID"))
	}
	participant, found := findParticipant(room.Participants, pid)
	if !found || participant.ApprovalState != protocol.ApprovalApproved {
		writeError(w, http.StatusForbidden, "not_approved", "approved room participant required")
		return "", "", false
	}

	if canonicalActorID(pid) == hostParticipantID || participant.Role == protocol.RoleHost {
		if !s.requireLocalAdmin(w, r, true) {
			return "", "", false
		}
		return room.ID, "host@loopback", true
	}

	// Enforce participant session credential strictly when issued (never bypass on loopback).
	s.participantSessionMu.RLock()
	entry, issued := s.participantSessions[participantSessionKey(room.ID, participant.ID)]
	s.participantSessionMu.RUnlock()
	if issued {
		sessToken := strings.TrimSpace(r.URL.Query().Get("session_token"))
		if sessToken == "" {
			sessToken = strings.TrimSpace(r.Header.Get("X-Participant-Session"))
		}
		digest := sha256.Sum256([]byte(sessToken))
		if len(sessToken) != 43 || !time.Now().Before(entry.expiresAt) || subtle.ConstantTimeCompare(digest[:], entry.digest[:]) != 1 {
			writeError(w, http.StatusForbidden, "invalid_session_token", "the participant session credential is required")
			return "", "", false
		}
	}

	if !participant.InputGranted || !s.inputGuard.CanInject(participant.ID) {
		writeError(w, http.StatusForbidden, "control_required", "active remote input control is required to use privacy screen")
		return "", "", false
	}
	return room.ID, participant.ID, true
}

func (s *Server) handlePrivacyScreen(w http.ResponseWriter, r *http.Request) {
	roomID, actor, ok := s.authorizePrivacyScreen(w, r)
	if !ok {
		return
	}
	if s.privacy == nil {
		writeError(w, http.StatusServiceUnavailable, "privacy_unavailable", "privacy screen is unavailable")
		return
	}

	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.privacy.Status())
	case http.MethodPost:
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 1024), &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		if req.Enabled == nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "enabled is required")
			return
		}
		st, err := s.privacy.SetEnabled(*req.Enabled)
		if !st.Supported {
			msg := strings.TrimSpace(st.Hint)
			if msg == "" && err != nil {
				msg = err.Error()
			}
			if msg == "" {
				msg = "privacy screen is not supported on this host"
			}
			writeError(w, http.StatusNotImplemented, "privacy_unsupported", msg)
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "privacy_failed", err.Error())
			return
		}
		action := "privacy_screen.disabled"
		if st.Enabled {
			action = "privacy_screen.enabled"
		}
		s.recordAudit(r.Context(), roomID, actor, action, map[string]any{
			"backend": st.Backend,
			"enabled": st.Enabled,
		})
		writeJSON(w, http.StatusOK, st)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only GET and POST are supported")
	}
}
