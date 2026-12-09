package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/tailnet"
	"github.com/itsarvinddev/tailassist/internal/telemetry"
)

// FunnelController manages the lifecycle of the on-demand public ListenFunnel
// HTTP server for Guest Browser Meet/Support sessions.
type FunnelController interface {
	SetFunnelEnabled(ctx context.Context, enabled bool) (tailnet.NodeStatus, error)
}

// ServerConfig configures the signaling HTTP/WS API handler.
type ServerConfig struct {
	Version    string
	Manager    *Manager
	Node       tailnet.Node
	Funnel     FunnelController
	Telemetry  *telemetry.Client
	EmbeddedUI bool
	StartedAt  time.Time
}

// Server exposes the /api/* HTTP and WebSocket signaling routes.
type Server struct {
	version    string
	manager    *Manager
	node       tailnet.Node
	funnel     FunnelController
	telemetry  *telemetry.Client
	embeddedUI bool
	startedAt  time.Time
	mux        *http.ServeMux
	guestMux   *http.ServeMux
}

// NewServer builds a signaling HTTP Server using Go's stdlib ServeMux.
func NewServer(cfg ServerConfig) *Server {
	if cfg.Version == "" {
		cfg.Version = "0.1.0-dev"
	}
	if cfg.Manager == nil {
		cfg.Manager = NewManager(ManagerConfig{})
	}
	if cfg.StartedAt.IsZero() {
		cfg.StartedAt = time.Now().UTC()
	}

	s := &Server{
		version:    cfg.Version,
		manager:    cfg.Manager,
		node:       cfg.Node,
		funnel:     cfg.Funnel,
		telemetry:  cfg.Telemetry,
		embeddedUI: cfg.EmbeddedUI,
		startedAt:  cfg.StartedAt,
		mux:        http.NewServeMux(),
		guestMux:   http.NewServeMux(),
	}

	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/rooms", s.handleListRooms)
	s.mux.HandleFunc("POST /api/rooms", s.handleCreateRoom)
	s.mux.HandleFunc("GET /api/rooms/{id}", s.handleGetRoom)
	s.mux.HandleFunc("DELETE /api/rooms/{id}", s.handleCloseRoom)
	s.mux.HandleFunc("POST /api/rooms/{id}/join", s.handleJoinRoom)
	s.mux.HandleFunc("POST /api/rooms/{id}/approve", s.handleApproveParticipant)
	s.mux.HandleFunc("POST /api/rooms/{id}/revoke", s.handleRevokeParticipant)
	s.mux.HandleFunc("GET /api/rooms/{id}/ws", s.handleRoomWS)
	s.mux.HandleFunc("GET /api/tailnet/status", s.handleTailnetStatus)
	s.mux.HandleFunc("GET /api/tailnet/peers", s.handleTailnetPeers)
	s.mux.HandleFunc("POST /api/tailnet/login", s.handleTailnetLogin)
	s.mux.HandleFunc("POST /api/tailnet/funnel", s.handleTailnetFunnel)
	s.mux.HandleFunc("GET /api/settings/telemetry", s.handleGetTelemetrySettings)
	s.mux.HandleFunc("PATCH /api/settings/telemetry", s.handleUpdateTelemetrySettings)
	s.mux.HandleFunc("PUT /api/settings/telemetry", s.handleUpdateTelemetrySettings)

	// Guest-only Funnel mux: strictly isolates public Funnel traffic from host-only controls.
	s.guestMux.HandleFunc("GET /api/health", s.handleGuestHealth)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/join", s.handleJoinRoom)
	s.guestMux.HandleFunc("GET /api/rooms/{id}/ws", s.handleRoomWS)
	s.guestMux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusForbidden, "funnel_forbidden", "host-only endpoint is not exposed on public Funnel")
	})

	return s
}

// ServeHTTP dispatches signaling API requests with clean JSON defaults.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	s.mux.ServeHTTP(w, r)
}

// GuestHandler returns an HTTP handler restricted strictly to guest-safe
// signaling routes (POST /api/rooms/{id}/join, GET /api/rooms/{id}/ws, and
// sanitized GET /api/health) for binding onto public tsnet.ListenFunnel listeners.
func (s *Server) GuestHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		s.guestMux.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	status := s.currentNodeStatus()

	resp := protocol.HealthResponse{
		Status:       "ok",
		Version:      s.version,
		Mode:         status.Mode,
		Hostname:     status.Hostname,
		BackendState: status.BackendState,
		TailnetReady: status.Ready,
		FunnelActive: status.FunnelActive,
		FunnelURL:    status.FunnelURL,
		MagicDNSName: status.MagicDNSName,
		TailnetIPs:   status.TailnetIPs,
		AuthURL:      status.AuthURL,
		EmbeddedUI:   s.embeddedUI,
		ActiveRooms:  s.manager.ActiveRoomCount(),
		UptimeSec:    int64(time.Since(s.startedAt).Seconds()),
		Timestamp:    time.Now().UTC(),
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGuestHealth(w http.ResponseWriter, _ *http.Request) {
	status := s.currentNodeStatus()

	// Intentionally omit auth_url, tailnet_ips, and internal active_rooms count on public Funnel.
	resp := protocol.HealthResponse{
		Status:       "ok",
		Version:      s.version,
		Mode:         "guest_funnel",
		Hostname:     status.Hostname,
		TailnetReady: status.Ready,
		FunnelActive: status.FunnelActive,
		EmbeddedUI:   s.embeddedUI,
		UptimeSec:    int64(time.Since(s.startedAt).Seconds()),
		Timestamp:    time.Now().UTC(),
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) currentNodeStatus() tailnet.NodeStatus {
	if s.node != nil {
		return s.node.Status()
	}
	return tailnet.NodeStatus{
		Mode:         "dev-local",
		Hostname:     s.manager.hostName,
		BackendState: "LocalDev",
		Ready:        true,
	}
}

func (s *Server) handleListRooms(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, protocol.ListRoomsResponse{
		Rooms: s.manager.ListRooms(),
	})
}

func (s *Server) handleCreateRoom(w http.ResponseWriter, r *http.Request) {
	var req protocol.CreateRoomRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	room, err := s.manager.CreateRoom(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, protocol.CreateRoomResponse{Room: room})
}

func (s *Server) handleGetRoom(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	room, err := s.manager.GetRoom(roomID)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.CreateRoomResponse{Room: room})
}

func (s *Server) handleCloseRoom(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	room, summary, err := s.manager.CloseRoomWithSummary(roomID)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	if s.telemetry != nil && !summary.AlreadyClosed && summary.PeakApproved >= 2 {
		s.telemetry.RecordSessionEnd(telemetrySummaryFromRoom(summary))
	}
	writeJSON(w, http.StatusOK, protocol.CreateRoomResponse{Room: room})
}

func (s *Server) handleJoinRoom(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var req protocol.JoinRoomRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	var tailnetLogin string
	if s.node != nil {
		if who, err := s.node.WhoIs(r.Context(), r.RemoteAddr); err == nil {
			tailnetLogin = who.LoginName
		}
	}

	participant, err := s.manager.RequestJoin(roomID, req, tailnetLogin)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, protocol.JoinRoomResponse{
		RoomID:      roomID,
		Participant: participant,
	})
}

func (s *Server) handleApproveParticipant(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var req protocol.ApproveParticipantRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	participant, err := s.manager.ApproveParticipant(roomID, req)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.JoinRoomResponse{
		RoomID:      roomID,
		Participant: participant,
	})
}

func (s *Server) handleRevokeParticipant(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var req protocol.RevokeParticipantRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	participant, err := s.manager.RevokeParticipant(roomID, req)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.JoinRoomResponse{
		RoomID:      roomID,
		Participant: participant,
	})
}

// handleRoomWS validates room existence and reports signaling WebSocket upgrade
// readiness. Milestone 1 upgrades this handler with github.com/coder/websocket.
func (s *Server) handleRoomWS(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	if _, err := s.manager.GetRoom(roomID); err != nil {
		writeManagerError(w, err)
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		writeJSON(w, http.StatusUpgradeRequired, map[string]any{
			"error":            "websocket upgrade required",
			"room_id":          roomID,
			"protocol_version": protocol.Version,
		})
		return
	}
	writeJSON(w, http.StatusNotImplemented, protocol.ErrorResponse{
		Error: "live WebSocket signaling upgrade is scheduled for Milestone 1",
		Code:  "ws_milestone_1",
	})
}

func (s *Server) handleTailnetStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, toProtocolTailnetStatus(s.currentNodeStatus()))
}

func (s *Server) handleTailnetPeers(w http.ResponseWriter, r *http.Request) {
	if s.node == nil {
		writeJSON(w, http.StatusOK, protocol.TailnetPeersResponse{Peers: []protocol.TailnetPeer{}})
		return
	}
	peers, err := s.node.Peers(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "peers_unavailable", err.Error())
		return
	}
	out := make([]protocol.TailnetPeer, 0, len(peers))
	for _, p := range peers {
		out = append(out, protocol.TailnetPeer{
			ID:          p.ID,
			HostName:    p.HostName,
			DNSName:     p.DNSName,
			OS:          p.OS,
			LoginName:   p.LoginName,
			DisplayName: p.DisplayName,
			TailnetIPs:  p.TailnetIPs,
			Tags:        p.Tags,
			Online:      p.Online,
			Active:      p.Active,
			DirectAddr:  p.DirectAddr,
			Relay:       p.Relay,
			LastSeen:    p.LastSeen,
		})
	}
	writeJSON(w, http.StatusOK, protocol.TailnetPeersResponse{Peers: out})
}

func (s *Server) handleTailnetLogin(w http.ResponseWriter, r *http.Request) {
	if s.node == nil {
		writeError(w, http.StatusServiceUnavailable, "tailnet_unavailable", "tailnet node is not initialized")
		return
	}
	authURL, err := s.node.StartLogin(r.Context())
	if err != nil {
		if errors.Is(err, tailnet.ErrLoginNotRequired) {
			st := s.node.Status()
			writeJSON(w, http.StatusOK, protocol.TailnetLoginResponse{
				BackendState: st.BackendState,
				Ready:        st.Ready,
			})
			return
		}
		writeError(w, http.StatusBadGateway, "login_failed", err.Error())
		return
	}
	st := s.node.Status()
	if authURL == "" {
		authURL = st.AuthURL
	}
	writeJSON(w, http.StatusOK, protocol.TailnetLoginResponse{
		AuthURL:      authURL,
		BackendState: st.BackendState,
		Ready:        st.Ready,
	})
}

func (s *Server) handleTailnetFunnel(w http.ResponseWriter, r *http.Request) {
	var req protocol.TailnetFunnelRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if s.funnel == nil {
		writeError(w, http.StatusNotImplemented, "funnel_unsupported", tailnet.ErrFunnelUnsupported.Error())
		return
	}
	st, err := s.funnel.SetFunnelEnabled(r.Context(), req.Enabled)
	if err != nil {
		if errors.Is(err, tailnet.ErrFunnelUnsupported) {
			writeError(w, http.StatusNotImplemented, "funnel_unsupported", err.Error())
			return
		}
		if errors.Is(err, tailnet.ErrNodeNotReady) {
			writeError(w, http.StatusConflict, "node_not_ready", err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, "funnel_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, toProtocolTailnetStatus(st))
}

func toProtocolTailnetStatus(st tailnet.NodeStatus) protocol.TailnetStatusResponse {
	return protocol.TailnetStatusResponse{
		Mode:              st.Mode,
		Hostname:          st.Hostname,
		BackendState:      st.BackendState,
		Ready:             st.Ready,
		AuthURL:           st.AuthURL,
		TailnetName:       st.TailnetName,
		SelfLogin:         st.SelfLogin,
		SelfDisplayName:   st.SelfDisplayName,
		FunnelActive:      st.FunnelActive,
		FunnelURL:         st.FunnelURL,
		ListenAddr:        st.ListenAddr,
		LoopbackProxyAddr: st.LoopbackProxyAddr,
		TailnetIPs:        st.TailnetIPs,
		MagicDNSName:      st.MagicDNSName,
		Capabilities: protocol.TailnetCapabilities{
			MagicDNSEnabled: st.Capabilities.MagicDNSEnabled,
			HTTPSEnabled:    st.Capabilities.HTTPSEnabled,
			FunnelCapable:   st.Capabilities.FunnelCapable,
			CertDomains:     st.Capabilities.CertDomains,
			Warnings:        st.Capabilities.Warnings,
		},
		PeerCount:       st.PeerCount,
		OnlinePeerCount: st.OnlinePeerCount,
	}
}

func (s *Server) handleGetTelemetrySettings(w http.ResponseWriter, _ *http.Request) {
	if s.telemetry == nil {
		writeJSON(w, http.StatusOK, protocol.TelemetryStatus{
			Enabled: false,
			Backend: "noop",
		})
		return
	}
	writeJSON(w, http.StatusOK, toProtocolTelemetryStatus(s.telemetry.Status()))
}

func (s *Server) handleUpdateTelemetrySettings(w http.ResponseWriter, r *http.Request) {
	if s.telemetry == nil {
		writeError(w, http.StatusServiceUnavailable, "telemetry_unavailable", "telemetry subsystem is not initialized")
		return
	}
	var req protocol.UpdateTelemetryRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	st, err := s.telemetry.SetEnabled(req.Enabled)
	if err != nil {
		if errors.Is(err, telemetry.ErrLockedByEnv) {
			writeError(w, http.StatusConflict, "locked_by_env", "telemetry is locked off by "+st.LockReason)
			return
		}
		writeError(w, http.StatusInternalServerError, "persist_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, toProtocolTelemetryStatus(st))
}

func telemetrySummaryFromRoom(summary RoomCloseSummary) telemetry.SessionSummary {
	mode := telemetry.SessionModeMeetGuest
	conn := telemetry.ConnectionFunnelFallback
	if summary.Mode == protocol.RoomModePrivateTailnet {
		mode = telemetry.SessionModeOwnDevice
		conn = telemetry.ConnectionP2PDirect
	}
	if summary.PeakApproved >= 3 {
		mode = telemetry.SessionModeGroupMeet
	}
	return telemetry.SessionSummary{
		Mode:         mode,
		Connection:   conn,
		Participants: summary.PeakApproved,
		Duration:     summary.Duration,
	}
}

func toProtocolTelemetryStatus(st telemetry.Status) protocol.TelemetryStatus {
	return protocol.TelemetryStatus{
		Enabled:            st.Enabled,
		LockedByEnv:        st.LockedByEnv,
		LockReason:         st.LockReason,
		Backend:            st.Backend,
		Endpoint:           st.Endpoint,
		InstallHashPreview: st.InstallHashPreview,
		CurrentMonth:       st.CurrentMonth,
		LastHeartbeatDay:   st.LastHeartbeatDay,
		SampleHeartbeat:    toProtocolTelemetryEvent(st.SampleHeartbeat),
		SampleSessionEnd:   toProtocolTelemetryEvent(st.SampleSessionEnd),
	}
}

func toProtocolTelemetryEvent(ev telemetry.Event) protocol.TelemetryEvent {
	return protocol.TelemetryEvent{
		SchemaVersion:      ev.SchemaVersion,
		Type:               string(ev.Type),
		InstallHash:        ev.InstallHash,
		OS:                 ev.OS,
		Arch:               ev.Arch,
		AppVersion:         ev.AppVersion,
		Day:                ev.Day,
		Mode:               string(ev.Mode),
		Connection:         string(ev.Connection),
		ParticipantsBucket: string(ev.ParticipantsBucket),
		DurationBucket:     string(ev.DurationBucket),
	}
}

func decodeOptionalJSON(body io.Reader, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(body, 1<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return protocol.DecodeJSON(raw, dst)
}

func decodeStrictJSON(body io.Reader, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(body, 1<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return errors.New("request body is required")
	}
	return protocol.DecodeJSON(raw, dst)
}

func writeManagerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrRoomNotFound), errors.Is(err, ErrParticipantNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrInvalidToken):
		writeError(w, http.StatusUnauthorized, "invalid_token", err.Error())
	case errors.Is(err, ErrInvalidPIN):
		writeError(w, http.StatusForbidden, "invalid_pin", err.Error())
	case errors.Is(err, ErrRoomClosed), errors.Is(err, ErrRoomExpired):
		writeError(w, http.StatusGone, "room_inactive", err.Error())
	default:
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
	}
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, protocol.ErrorResponse{
		Error: msg,
		Code:  code,
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
