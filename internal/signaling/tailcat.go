package signaling

import (
	"context"
	"errors"
	"net/http"
	"path"
	"path/filepath"
	"strings"

	"tailscale.com/tailcfg"

	"github.com/tailscale/tailcat"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
)

// ConfigureTailcat wires the opt-in zero-account Tailcat P2P host listener and
// local outbound client tunnel manager after the embedded UI mux exists.
// Pass PeerHandler(rootMux) as handler so Guest Approval Mode (default)
// enforces the strict guest-safe route surface while Unattended Self-Machine
// Mode unlocks host remote-control routes.
func (s *Server) ConfigureTailcat(dataDir string, handler http.Handler, autoEnable bool, derpMapURL string, requireApproval *bool) error {
	dir := ""
	if strings.TrimSpace(dataDir) != "" {
		dir = filepath.Join(dataDir, "tailcat")
	}
	return s.configureTailcat(dir, handler, autoEnable, tailcatp2p.StartOptions{
		DERPMapURL:      strings.TrimSpace(derpMapURL),
		RequireApproval: requireApproval,
	})
}

func (s *Server) configureTailcat(dir string, handler http.Handler, autoEnable bool, opts tailcatp2p.StartOptions) error {
	s.tailcatMu.Lock()
	defer s.tailcatMu.Unlock()
	if s.tailcatHost != nil {
		return nil
	}
	s.tailcatHost = tailcatp2p.NewHostManager(dir, handler)
	s.tailcatHost.SetMediaUDPHandler(s.handleTailcatMediaUDP)
	s.tailcatClient = tailcatp2p.NewClientManager()
	if strings.TrimSpace(opts.DERPMapURL) != "" {
		s.tailcatDERPURL = strings.TrimSpace(opts.DERPMapURL)
	} else {
		s.tailcatDERPURL = s.tailcatHost.Status().DERPMapURL
	}
	s.tailcatTestReg = opts.Region
	if autoEnable {
		_, err := s.tailcatHost.Start(context.Background(), opts)
		return err
	}
	if opts.RequireApproval != nil {
		_, _ = s.tailcatHost.SetRequireApproval(*opts.RequireApproval)
	}
	return nil
}

// TailcatStatus returns the current host Tailcat P2P sharing status (or a
// disabled status when Tailcat is not configured).
func (s *Server) TailcatStatus() tailcatp2p.HostStatus {
	s.tailcatMu.Lock()
	host := s.tailcatHost
	s.tailcatMu.Unlock()
	if host == nil {
		return tailcatp2p.HostStatus{RequireApproval: true, Peers: []tailcatp2p.PeerStatus{}}
	}
	return host.Status()
}

// DialTailcatMediaUDP opens a direct UDP media flow (:7446) through the active
// outbound Tailcat WireGuard tunnel for the local desktop native viewer plane.
func (s *Server) DialTailcatMediaUDP(ctx context.Context) (tailcat.ConnPacketConn, error) {
	s.tailcatMu.Lock()
	clientMgr := s.tailcatClient
	s.tailcatMu.Unlock()
	if clientMgr == nil {
		return nil, errTailcatUnavailable
	}
	return clientMgr.DialMediaUDP(ctx)
}

var errTailcatUnavailable = errors.New("tailcat P2P client is not configured")

// SetTailcatTestRegion injects a local DERP region for hermetic integration tests.
func (s *Server) SetTailcatTestRegion(reg *tailcfg.DERPRegion) {
	s.tailcatMu.Lock()
	s.tailcatTestReg = reg
	s.tailcatMu.Unlock()
}

func (s *Server) handleTailcat(w http.ResponseWriter, r *http.Request) {
	if !s.requireLocalAdmin(w, r, true) {
		return
	}
	s.tailcatMu.Lock()
	defer s.tailcatMu.Unlock()
	if s.tailcatHost == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "Tailcat P2P is not configured")
		return
	}

	if r.Method == http.MethodPost {
		var req struct {
			Enabled         *bool   `json:"enabled,omitempty"`
			RotateAddress   bool    `json:"rotate_address,omitempty"`
			DERPMapURL      *string `json:"derp_map_url,omitempty"`
			RequireApproval *bool   `json:"require_approval,omitempty"`
			PersistKey      *bool   `json:"persist_key,omitempty"`
		}
		if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 4096), &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		if req.Enabled == nil && !req.RotateAddress && req.DERPMapURL == nil && req.RequireApproval == nil && req.PersistKey == nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "at least one Tailcat setting or action is required")
			return
		}

		prevRequireApproval := s.tailcatHost.Status().RequireApproval
		if req.DERPMapURL != nil {
			s.tailcatDERPURL = strings.TrimSpace(*req.DERPMapURL)
		}
		if req.RequireApproval != nil {
			if _, err := s.tailcatHost.SetRequireApproval(*req.RequireApproval); err != nil {
				writeError(w, http.StatusInternalServerError, "config_failed", err.Error())
				return
			}
			// Tightening from unattended -> approval mode immediately closes any
			// existing unattended Tailcat rooms.
			if !prevRequireApproval && *req.RequireApproval {
				s.tailcatCreationGate.Lock()
				s.closeTailcatRooms(r)
				s.tailcatCreationGate.Unlock()
			}
		}
		if req.PersistKey != nil {
			if _, err := s.tailcatHost.SetPersistKey(*req.PersistKey); err != nil {
				writeError(w, http.StatusInternalServerError, "config_failed", err.Error())
				return
			}
		}

		if req.Enabled != nil && !*req.Enabled {
			if err := s.tailcatHost.Close(); err != nil {
				writeError(w, http.StatusInternalServerError, "close_failed", err.Error())
				return
			}
			s.tailcatCreationGate.Lock()
			s.closeTailcatRooms(r)
			s.tailcatCreationGate.Unlock()
			writeJSON(w, http.StatusOK, s.tailcatHost.Status())
			return
		}

		if req.RotateAddress {
			if _, err := s.tailcatHost.RotateAddress(r.Context()); err != nil {
				writeError(w, http.StatusBadRequest, "rotate_failed", err.Error())
				return
			}
			s.tailcatCreationGate.Lock()
			s.closeTailcatRooms(r)
			s.tailcatCreationGate.Unlock()
			writeJSON(w, http.StatusOK, s.tailcatHost.Status())
			return
		}

		if (req.Enabled != nil && *req.Enabled) || (req.DERPMapURL != nil && s.tailcatHost.Status().Enabled) {
			status, err := s.tailcatHost.Start(r.Context(), tailcatp2p.StartOptions{
				DERPMapURL:      s.tailcatDERPURL,
				RequireApproval: req.RequireApproval,
				PersistKey:      req.PersistKey,
				Region:          s.tailcatTestReg,
			})
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, "tailcat_start_failed", err.Error())
				return
			}
			writeJSON(w, http.StatusOK, status)
			return
		}
	}

	writeJSON(w, http.StatusOK, s.tailcatHost.Status())
}

func (s *Server) handleTailcatConnect(w http.ResponseWriter, r *http.Request) {
	if !s.requireLocalAdmin(w, r, true) {
		return
	}
	s.tailcatMu.Lock()
	clientMgr := s.tailcatClient
	s.tailcatMu.Unlock()
	if clientMgr == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "Tailcat P2P client is not configured")
		return
	}

	if r.Method == http.MethodPost {
		var req struct {
			Address    string `json:"address,omitempty"`
			DERPMapURL string `json:"derp_map_url,omitempty"`
			Disconnect bool   `json:"disconnect,omitempty"`
		}
		if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 8192), &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		if req.Disconnect {
			if err := clientMgr.Disconnect(); err != nil {
				writeError(w, http.StatusInternalServerError, "disconnect_failed", err.Error())
				return
			}
			writeJSON(w, http.StatusOK, clientMgr.Status())
			return
		}
		if strings.TrimSpace(req.Address) == "" {
			writeError(w, http.StatusBadRequest, "invalid_request", "a tc... Tailcat address is required")
			return
		}
		status, err := clientMgr.Connect(r.Context(), tailcatp2p.ConnectOptions{
			TargetAddress: req.Address,
			ListenAddr:    "127.0.0.1:0",
			DERPMapURL:    req.DERPMapURL,
		})
		if err != nil {
			writeError(w, http.StatusBadGateway, "tailcat_connect_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, status)
		return
	}

	writeJSON(w, http.StatusOK, clientMgr.Status())
}

// handleTailcatProxy forwards same-origin local Desktop App API and WebSocket
// requests (/api/tailcat/proxy/api/...) directly through the active outbound
// Tailcat P2P WireGuard tunnel so users connect to any remote tc... host
// inside the same app window with zero extra tabs or terminal steps.
func (s *Server) handleTailcatProxy(w http.ResponseWriter, r *http.Request) {
	s.tailcatMu.Lock()
	clientMgr := s.tailcatClient
	s.tailcatMu.Unlock()
	if clientMgr == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "Tailcat P2P client is not configured")
		return
	}
	rest := strings.TrimPrefix(r.PathValue("rest"), "/")
	cleanPath := path.Clean("/" + rest)
	if !strings.HasPrefix(cleanPath, "/api/") || isBlockedRemoteProxyPath(cleanPath) {
		writeError(w, http.StatusForbidden, "proxy_path_blocked", "this endpoint cannot be accessed through the Tailcat proxy")
		return
	}
	if !clientMgr.ServeProxyHTTP(w, r, cleanPath) {
		writeError(w, http.StatusServiceUnavailable, "tailcat_not_connected", "no active Tailcat P2P connection")
	}
}

func (s *Server) closeTailcatRooms(r *http.Request) {
	closedAny := false
	for _, room := range s.manager.ListRooms() {
		if room.Closed || room.Mode != protocol.RoomModeTailcat {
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

func (s *Server) tailcatICEServerForRequest(r *http.Request) (protocol.ICEServer, bool) {
	turnPort, ok := tailcatp2p.RequestTURNPort(r)
	if !ok {
		return protocol.ICEServer{}, false
	}
	s.tailcatMu.Lock()
	host := s.tailcatHost
	s.tailcatMu.Unlock()
	if host == nil {
		return protocol.ICEServer{}, false
	}
	return host.ICEServerForPort(turnPort)
}
