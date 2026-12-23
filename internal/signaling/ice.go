package signaling

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

func (s *Server) handleICEServers(w http.ResponseWriter, r *http.Request) {
	roomID := strings.TrimSpace(r.URL.Query().Get("room"))
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if roomID == "" || token == "" {
		writeError(w, http.StatusBadRequest, "missing_room_credentials",
			"room and token query parameters are required")
		return
	}

	room, _, err := s.manager.lookupRoomMember(roomID, "")
	if err != nil {
		writeManagerError(w, err)
		return
	}

	if subtle.ConstantTimeCompare([]byte(token), []byte(room.Token)) != 1 {
		writeError(w, http.StatusUnauthorized, "invalid_token", ErrInvalidToken.Error())
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	if room.Mode == protocol.RoomModePrivateTailnet {
		writeJSON(w, http.StatusOK, protocol.ICEServersResponse{ICEServers: []protocol.ICEServer{}})
		return
	}
	servers := s.iceServers()
	if local, ok := s.localICEServer(r, roomID); ok {
		servers = append(servers, local)
	}
	if tcTURN, ok := s.tailcatICEServerForRequest(r); ok {
		servers = append(servers, tcTURN)
	}
	writeJSON(w, http.StatusOK, protocol.ICEServersResponse{ICEServers: servers})
}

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
