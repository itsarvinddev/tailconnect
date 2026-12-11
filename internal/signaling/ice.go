package signaling

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

// handleICEServers returns the STUN/TURN servers a browser PeerConnection
// should use, so Guest Browser (Funnel) sessions can traverse NAT instead of
// stalling at ICE `checking` with only unreachable LAN host candidates.
//
// The response is guest-safe but not public: it requires a valid room token,
// because TURN credentials are per-deployment secrets.
func (s *Server) handleICEServers(w http.ResponseWriter, r *http.Request) {
	roomID := strings.TrimSpace(r.URL.Query().Get("room"))
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if roomID == "" || token == "" {
		writeError(w, http.StatusBadRequest, "missing_room_credentials",
			"room and token query parameters are required")
		return
	}

	room, err := s.manager.GetRoom(roomID)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	if room.Closed {
		writeManagerError(w, ErrRoomClosed)
		return
	}
	if time.Now().UTC().After(room.ExpiresAt) {
		writeManagerError(w, ErrRoomExpired)
		return
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(room.Token)) != 1 {
		writeError(w, http.StatusUnauthorized, "invalid_token", ErrInvalidToken.Error())
		return
	}

	servers := s.iceServers()
	if tcTURN, ok := s.tailcatICEServerForRequest(r); ok {
		servers = append(servers, tcTURN)
	}
	writeJSON(w, http.StatusOK, protocol.ICEServersResponse{ICEServers: servers})
}

// iceServers mirrors the host's rtc.ICEConfig in the browser-facing shape and
// automatically appends the embedded Funnel TURN-over-TLS relay (:10000) when
// public Funnel is active so remote guests behind Symmetric NAT connect reliably.
func (s *Server) iceServers() []protocol.ICEServer {
	servers := make([]protocol.ICEServer, 0, 3)
	if len(s.ice.STUNURLs) > 0 {
		servers = append(servers, protocol.ICEServer{
			URLs: append([]string(nil), s.ice.STUNURLs...),
		})
	}
	if len(s.ice.TURNURLs) > 0 {
		servers = append(servers, protocol.ICEServer{
			URLs:       append([]string(nil), s.ice.TURNURLs...),
			Username:   s.ice.TURNUsername,
			Credential: s.ice.TURNCred,
		})
	}
	if provider, ok := s.funnel.(FunnelICEProvider); ok {
		if funnelTURN, active := provider.FunnelICEServer(); active {
			servers = append(servers, funnelTURN)
		}
	}
	return servers
}
