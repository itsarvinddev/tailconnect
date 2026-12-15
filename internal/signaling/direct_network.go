package signaling

import (
	"errors"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/itsarvinddev/tailconnect/internal/directnet"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
)

// ConfigureDirectNetwork wires the opt-in listener after the embedded UI mux
// exists. Its management API is always restricted to the local dashboard.
func (s *Server) ConfigureDirectNetwork(dataDir string, handler http.Handler, addr string) error {
	s.directMu.Lock()
	defer s.directMu.Unlock()
	if s.directNetwork != nil {
		return nil
	}
	s.directListenAddr = strings.TrimSpace(addr)
	s.directNetwork = directnet.New(filepath.Join(dataDir, "direct-network"), handler)
	if s.directListenAddr != "" {
		_, err := s.directNetwork.Start(s.directListenAddr)
		return err
	}
	return nil
}

func (s *Server) handleDirectNetwork(w http.ResponseWriter, r *http.Request) {
	if !s.requireLocalAdmin(w, r, true) {
		return
	}
	s.directMu.Lock()
	defer s.directMu.Unlock()
	if s.directNetwork == nil {
		writeError(w, 503, "unavailable", "Direct Network is not configured")
		return
	}
	switch r.Method {
	case http.MethodPost:
		var req struct {
			Enabled         *bool   `json:"enabled,omitempty"`
			RotateToken     bool    `json:"rotate_token,omitempty"`
			RevokeSessions  bool    `json:"revoke_sessions,omitempty"`
			RevokeOnDisable *bool   `json:"revoke_on_disable,omitempty"`
			Passphrase      *string `json:"passphrase,omitempty"`
			ClearPassphrase bool    `json:"clear_passphrase,omitempty"`
		}
		if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 4096), &req); err != nil {
			writeError(w, 400, "invalid_json", err.Error())
			return
		}
		if req.Enabled == nil && !req.RotateToken && !req.RevokeSessions && req.RevokeOnDisable == nil && req.Passphrase == nil && !req.ClearPassphrase {
			writeError(w, 400, "invalid_request", "at least one direct network setting or action is required")
			return
		}
		if req.Passphrase != nil && req.ClearPassphrase {
			writeError(w, 400, "invalid_request", "cannot set and clear passphrase in the same request")
			return
		}

		passphraseChanged := false
		if req.RevokeOnDisable != nil {
			if _, err := s.directNetwork.SetRevokeOnDisable(*req.RevokeOnDisable); err != nil {
				writeError(w, 500, "config_failed", err.Error())
				return
			}
		}
		if req.Passphrase != nil {
			if _, err := s.directNetwork.SetPassphrase(*req.Passphrase); err != nil {
				if errors.Is(err, directnet.ErrInvalidPassphrase) {
					writeError(w, 400, "invalid_passphrase", err.Error())
					return
				}
				writeError(w, 500, "passphrase_failed", err.Error())
				return
			}
			passphraseChanged = true
		} else if req.ClearPassphrase {
			if _, err := s.directNetwork.ClearPassphrase(); err != nil {
				writeError(w, 500, "passphrase_failed", err.Error())
				return
			}
			passphraseChanged = true
		}
		if req.RotateToken {
			if _, err := s.directNetwork.RotateToken(); err != nil {
				writeError(w, 500, "rotate_failed", err.Error())
				return
			}
		} else if req.RevokeSessions {
			if _, err := s.directNetwork.RevokeSessions(); err != nil {
				writeError(w, 500, "revoke_failed", err.Error())
				return
			}
		}
		if req.Enabled != nil && *req.Enabled {
			listenAddr := s.directListenAddr
			if listenAddr == "" {
				listenAddr = ":7444"
			}
			if _, err := s.directNetwork.Start(listenAddr); err != nil {
				writeError(w, 503, "listen_failed", err.Error())
				return
			}
		} else if req.Enabled != nil {
			if err := s.directNetwork.Close(); err != nil {
				writeError(w, 500, "close_failed", err.Error())
				return
			}
		}
		if req.RotateToken || req.RevokeSessions || passphraseChanged || (req.Enabled != nil && !*req.Enabled) {
			s.directCreationGate.Lock()
			s.closeDirectNetworkRooms(r)
			s.directCreationGate.Unlock()
		}
	}
	writeJSON(w, 200, s.directNetwork.Status())
}

// Closing the signaling listener alone leaves encrypted P2P transports alive.
// Revoke all rooms created for this listener before disabling or rotating it.
func (s *Server) closeDirectNetworkRooms(r *http.Request) {
	closedAny := false
	for _, room := range s.manager.ListRooms() {
		if room.Closed || room.Mode != protocol.RoomModeDirectNetwork {
			continue
		}
		request := r.Clone(r.Context())
		request.SetPathValue("id", room.ID)
		s.handleCloseRoom(&discardHTTPResponse{}, request)
		closedAny = true
	}
	if closedAny {
		s.disablePrivacyScreen()
	}
}

type discardHTTPResponse struct{}

func (*discardHTTPResponse) Header() http.Header         { return make(http.Header) }
func (*discardHTTPResponse) Write(p []byte) (int, error) { return len(p), nil }
func (*discardHTTPResponse) WriteHeader(int)             {}

// Hold only around room creation after body decoding. Revocation invalidates
// request epochs first, then drains creators before its final room sweep.
func (s *Server) lockDirectCreation(w http.ResponseWriter, r *http.Request) (func(), bool) {
	s.updateAdmissionMu.RLock()
	if s.macViewerBusy() {
		s.updateAdmissionMu.RUnlock()
		writeError(w, http.StatusServiceUnavailable, "desktop_busy", "The desktop is temporarily unavailable.")
		return nil, false
	}
	if s.updateInstalling {
		s.updateAdmissionMu.RUnlock()
		writeError(w, http.StatusServiceUnavailable, "update_restarting", "TailConnect is restarting to install an update; reconnect shortly")
		return nil, false
	}
	if tailcatp2p.IsTailcatRequest(r) {
		s.tailcatCreationGate.RLock()
		if !tailcatp2p.Authenticated(r) {
			s.tailcatCreationGate.RUnlock()
			s.updateAdmissionMu.RUnlock()
			writeError(w, 403, "tailcat_access_revoked", "the Tailcat P2P session was revoked or rotated")
			return nil, false
		}
		return func() { s.tailcatCreationGate.RUnlock(); s.updateAdmissionMu.RUnlock() }, true
	}
	if !directnet.IsDirectRequest(r) {
		return s.updateAdmissionMu.RUnlock, true
	}
	s.directCreationGate.RLock()
	if !directnet.Authenticated(r) {
		s.directCreationGate.RUnlock()
		s.updateAdmissionMu.RUnlock()
		writeError(w, 403, "direct_access_revoked", "the Direct Network session was revoked")
		return nil, false
	}
	return func() { s.directCreationGate.RUnlock(); s.updateAdmissionMu.RUnlock() }, true
}
