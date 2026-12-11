package signaling

import (
	"mime"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/itsarvinddev/tailassist/internal/directnet"
	"github.com/itsarvinddev/tailassist/internal/protocol"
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
	if directnet.IsDirectRequest(r) {
		writeError(w, http.StatusForbidden, "local_only", "Direct Network links are managed from the local host dashboard")
		return
	}
	if !requireLocalSystemAction(w, r) {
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
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			writeError(w, http.StatusUnsupportedMediaType, "json_required", "Direct Network updates require application/json")
			return
		}
		var req struct {
			Enabled     *bool `json:"enabled,omitempty"`
			RotateToken bool  `json:"rotate_token,omitempty"`
		}
		if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 1024), &req); err != nil {
			writeError(w, 400, "invalid_json", err.Error())
			return
		}
		if req.Enabled == nil && !req.RotateToken {
			writeError(w, 400, "invalid_request", "enabled or rotate_token is required")
			return
		}
		if req.RotateToken {
			if _, err := s.directNetwork.RotateToken(); err != nil {
				writeError(w, 500, "rotate_failed", err.Error())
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
		if req.RotateToken || req.Enabled != nil && !*req.Enabled {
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
	for _, room := range s.manager.ListRooms() {
		if room.Closed || room.Mode != protocol.RoomModeDirectNetwork {
			continue
		}
		request := r.Clone(r.Context())
		request.SetPathValue("id", room.ID)
		s.handleCloseRoom(&discardHTTPResponse{}, request)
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
	if s.updateInstalling {
		s.updateAdmissionMu.RUnlock()
		writeError(w, http.StatusServiceUnavailable, "update_restarting", "TailAssist is restarting to install an update; reconnect shortly")
		return nil, false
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
