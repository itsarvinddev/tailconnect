package signaling

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
)

const (
	defaultWSPingInterval = 20 * time.Second
	defaultWSPingTimeout  = 10 * time.Second
	defaultWSWriteTimeout = 5 * time.Second
	defaultWSCloseGrace   = 250 * time.Millisecond
	wsMaxReadBytes        = 64 * 1024 // 64 KiB max signaling envelope
	wsSendQueueSize       = 64
)

type wsOutbound struct {
	env        *protocol.SignalEnvelope
	disconnect bool
	closeCode  websocket.StatusCode
	closeMsg   string
}

type wsClient struct {
	roomID        string
	participantID string
	conn          *websocket.Conn
	send          chan wsOutbound
	closeOnce     sync.Once
	closed        chan struct{}
	cancel        context.CancelFunc
}

func newWSClient(roomID, participantID string, conn *websocket.Conn, cancel context.CancelFunc) *wsClient {
	return &wsClient{
		roomID:        roomID,
		participantID: participantID,
		conn:          conn,
		send:          make(chan wsOutbound, wsSendQueueSize),
		closed:        make(chan struct{}),
		cancel:        cancel,
	}
}

func (c *wsClient) enqueue(env protocol.SignalEnvelope) bool {
	copyEnv := env
	select {
	case <-c.closed:
		return false
	case c.send <- wsOutbound{env: &copyEnv}:
		return true
	default:
		return false
	}
}

func (c *wsClient) enqueueDisconnect(finalEnv *protocol.SignalEnvelope, code websocket.StatusCode, reason string) {
	msg := wsOutbound{
		env:        finalEnv,
		disconnect: true,
		closeCode:  code,
		closeMsg:   reason,
	}
	select {
	case <-c.closed:
	case c.send <- msg:
	default:
		c.closeNow()
	}
}

func (c *wsClient) closeGraceful(code websocket.StatusCode, reason string) {
	c.closeOnce.Do(func() {
		close(c.closed)
		if c.cancel != nil {
			c.cancel()
		}
		done := make(chan struct{})
		go func() {
			_ = c.conn.Close(code, reason)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(defaultWSCloseGrace):
			_ = c.conn.CloseNow()
		}
	})
}

func (c *wsClient) closeNow() {
	c.closeOnce.Do(func() {
		close(c.closed)
		if c.cancel != nil {
			c.cancel()
		}
		_ = c.conn.CloseNow()
	})
}

// Hub manages live WebSocket signaling connections grouped by room ID.
type Hub struct {
	mu           sync.RWMutex
	rooms        map[string]map[string]*wsClient // roomID -> participantID -> client
	pingInterval time.Duration
	pingTimeout  time.Duration
}

// NewHub creates a signaling WebSocket room hub.
func NewHub(pingInterval, pingTimeout time.Duration) *Hub {
	if pingInterval <= 0 {
		pingInterval = defaultWSPingInterval
	}
	if pingTimeout <= 0 {
		pingTimeout = defaultWSPingTimeout
	}
	return &Hub{
		rooms:        make(map[string]map[string]*wsClient),
		pingInterval: pingInterval,
		pingTimeout:  pingTimeout,
	}
}

func (h *Hub) register(client *wsClient) (replaced *wsClient) {
	h.mu.Lock()
	members, ok := h.rooms[client.roomID]
	if !ok {
		members = make(map[string]*wsClient)
		h.rooms[client.roomID] = members
	}
	replaced = members[client.participantID]
	members[client.participantID] = client
	h.mu.Unlock()
	return replaced
}

func (h *Hub) unregister(client *wsClient) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	members, ok := h.rooms[client.roomID]
	if !ok {
		return false
	}
	if current, exists := members[client.participantID]; !exists || current != client {
		return false
	}
	delete(members, client.participantID)
	if len(members) == 0 {
		delete(h.rooms, client.roomID)
	}
	return true
}

// SendTo delivers an envelope directly to a single connected participant in a room.
func (h *Hub) SendTo(roomID, participantID string, env protocol.SignalEnvelope) bool {
	h.mu.RLock()
	var target *wsClient
	if members, ok := h.rooms[roomID]; ok {
		target = members[participantID]
	}
	h.mu.RUnlock()
	if target == nil {
		return false
	}
	return target.enqueue(env)
}

// BroadcastRoom sends an envelope to every connected participant in roomID except excludeID.
func (h *Hub) BroadcastRoom(roomID, excludeID string, env protocol.SignalEnvelope) {
	h.mu.RLock()
	members := h.rooms[roomID]
	targets := make([]*wsClient, 0, len(members))
	for pid, client := range members {
		if pid == excludeID {
			continue
		}
		targets = append(targets, client)
	}
	h.mu.RUnlock()

	for _, c := range targets {
		c.enqueue(env)
	}
}

// ConnectedNonHostCount returns the number of active non-host participant
// WebSockets in roomID (excluding p_host, p_host_share, and p_host_meet).
func (h *Hub) ConnectedNonHostCount(roomID string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	count := 0
	for pid := range h.rooms[roomID] {
		if pid == hostParticipantID || pid == rtc.HostScreenPublisherID || pid == rtc.HostMeetPeerID {
			continue
		}
		count++
	}
	return count
}

// DisconnectParticipant queues a final envelope (delivered by the single writer
// goroutine) and closes the participant's socket cleanly.
func (h *Hub) DisconnectParticipant(roomID, participantID string, finalEnv *protocol.SignalEnvelope, reason string) {
	h.mu.Lock()
	var client *wsClient
	if members, ok := h.rooms[roomID]; ok {
		client = members[participantID]
		delete(members, participantID)
		if len(members) == 0 {
			delete(h.rooms, roomID)
		}
	}
	h.mu.Unlock()

	if client == nil {
		return
	}
	client.enqueueDisconnect(finalEnv, websocket.StatusPolicyViolation, reason)
}

// CloseRoom disconnects every WebSocket client connected to roomID.
func (h *Hub) CloseRoom(roomID, reason string) {
	h.CloseRoomWithEnvelope(roomID, nil, reason)
}

// CloseRoomWithEnvelope sends finalEnv (when non-nil) to every connected
// WebSocket client in roomID right before closing their sockets gracefully.
func (h *Hub) CloseRoomWithEnvelope(roomID string, finalEnv *protocol.SignalEnvelope, reason string) {
	h.mu.Lock()
	members := h.rooms[roomID]
	delete(h.rooms, roomID)
	h.mu.Unlock()

	for _, c := range members {
		c.enqueueDisconnect(finalEnv, websocket.StatusGoingAway, reason)
	}
}

// HasParticipant reports whether participantID currently holds an active
// WebSocket connection in roomID.
func (h *Hub) HasParticipant(roomID, participantID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	members, ok := h.rooms[roomID]
	if !ok {
		return false
	}
	_, exists := members[participantID]
	return exists
}

// ConnectedCount returns the number of live WebSocket connections in roomID.
func (h *Hub) ConnectedCount(roomID string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.rooms[roomID])
}

// handleRoomWS upgrades GET /api/rooms/{id}/ws to a live signaling WebSocket.
// Required query parameters:
//   - participant_id: room participant ID (e.g. p_host or p_...)
//   - token: 128-bit room token (validated in constant time)
func (s *Server) handleRoomWS(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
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

	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		writeJSON(w, http.StatusUpgradeRequired, map[string]any{
			"error":            "websocket upgrade required",
			"room_id":          roomID,
			"protocol_version": protocol.Version,
		})
		return
	}

	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(room.Token)) != 1 {
		writeError(w, http.StatusUnauthorized, "invalid_token", ErrInvalidToken.Error())
		return
	}

	participantID := strings.TrimSpace(r.URL.Query().Get("participant_id"))
	if participantID == "" {
		writeError(w, http.StatusBadRequest, "missing_participant_id", "participant_id query parameter is required")
		return
	}

	// The host participant, screen publisher, and host Meet peer are host
	// credentials: holding the room token is not enough to speak with host authority.
	if participantID == hostParticipantID || participantID == rtc.HostScreenPublisherID || participantID == rtc.HostMeetPeerID {
		if !s.requireHostIdentity(w, r, participantID) {
			return
		}
	}

	isPeerScreenPub := rtc.IsPeerScreenPublisher(participantID)
	isHostVirtualPeer := participantID == rtc.HostScreenPublisherID || participantID == rtc.HostMeetPeerID
	isVirtualPeer := isHostVirtualPeer || isPeerScreenPub
	var participant protocol.Participant
	if participantID == rtc.HostScreenPublisherID {
		participant = protocol.Participant{
			ID:            rtc.HostScreenPublisherID,
			DisplayName:   room.HostName + " (Screen Publisher)",
			Role:          protocol.RoleHost,
			ApprovalState: protocol.ApprovalApproved,
			InputGranted:  false,
			JoinedAt:      room.CreatedAt,
			UpdatedAt:     time.Now().UTC(),
		}
	} else if participantID == rtc.HostMeetPeerID {
		participant = protocol.Participant{
			ID:            rtc.HostMeetPeerID,
			DisplayName:   room.HostName,
			Role:          protocol.RoleHost,
			ApprovalState: protocol.ApprovalApproved,
			InputGranted:  false,
			JoinedAt:      room.CreatedAt,
			UpdatedAt:     time.Now().UTC(),
		}
	} else if isPeerScreenPub {
		ownerID := rtc.PeerScreenPublisherOwner(participantID)
		if ownerID == hostParticipantID || ownerID == rtc.HostMeetPeerID || ownerID == rtc.HostScreenPublisherID {
			writeError(w, http.StatusForbidden, "forbidden", "invalid screen publisher owner")
			return
		}
		owner, ok := findParticipant(room.Participants, ownerID)
		if !ok {
			writeError(w, http.StatusNotFound, "not_found", ErrParticipantNotFound.Error())
			return
		}
		if owner.ApprovalState != protocol.ApprovalApproved {
			writeError(w, http.StatusForbidden, "not_approved", "only approved participants may publish their screen")
			return
		}
		participant = protocol.Participant{
			ID:            participantID,
			DisplayName:   owner.DisplayName + " (Screen Publisher)",
			Role:          owner.Role,
			ApprovalState: protocol.ApprovalApproved,
			InputGranted:  false,
			JoinedAt:      owner.JoinedAt,
			UpdatedAt:     time.Now().UTC(),
		}
	} else {
		var ok bool
		participant, ok = findParticipant(room.Participants, participantID)
		if !ok {
			writeError(w, http.StatusNotFound, "not_found", ErrParticipantNotFound.Error())
			return
		}
		if participant.ApprovalState == protocol.ApprovalRevoked {
			writeError(w, http.StatusForbidden, "participant_revoked", "participant has been revoked from this room")
			return
		}
	}

	if !s.requireParticipantSession(w, r, roomID, participantID) {
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: []string{"127.0.0.1:*", "localhost:*", "*.ts.net", "*.ts.net:*"},
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(wsMaxReadBytes)

	connCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := newWSClient(roomID, participantID, conn, cancel)
	if replaced := s.hub.register(client); replaced != nil {
		replaced.closeNow()
	}

	// Send initial approval/presence + authoritative room_state immediately upon connect.
	initPayload := map[string]any{
		"participant": participant,
	}
	if !isPeerScreenPub && participantID != rtc.HostScreenPublisherID && participant.ApprovalState == protocol.ApprovalApproved {
		if snap := s.snapshotRoomShareState(roomID); snap != nil {
			initPayload["room_state"] = snap
		}
	}
	if payload, err := json.Marshal(initPayload); err == nil {
		client.enqueue(protocol.SignalEnvelope{
			Version:  protocol.Version,
			Type:     protocol.SignalApprovalUpdate,
			RoomID:   roomID,
			SenderID: "p_host",
			TargetID: participantID,
			SentAt:   time.Now().UTC(),
			Payload:  payload,
		})
	}

	if !isVirtualPeer && participant.ApprovalState == protocol.ApprovalApproved {
		s.broadcastPeerPresence(roomID, protocol.SignalPeerJoined, participant)
	}

	// A viewer just connected: turn the controlled display back on and make
	// sure the machine will not idle-sleep while the session is live.
	if !isVirtualPeer {
		s.wakeHostDisplay(r.Context())
	}
	s.syncPowerInhibit()

	var wg sync.WaitGroup
	wg.Add(2)

	// Dedicated single-writer goroutine.
	go func() {
		defer wg.Done()
		for {
			select {
			case <-client.closed:
				return
			case <-connCtx.Done():
				return
			case msg := <-client.send:
				if msg.env != nil {
					writeCtx, wCancel := context.WithTimeout(connCtx, defaultWSWriteTimeout)
					writeErr := wsjson.Write(writeCtx, conn, *msg.env)
					wCancel()
					if writeErr != nil {
						client.closeNow()
						return
					}
				}
				if msg.disconnect {
					client.closeGraceful(msg.closeCode, msg.closeMsg)
					return
				}
			}
		}
	}()

	// Heartbeat ping/pong goroutine.
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(s.hub.pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-client.closed:
				return
			case <-connCtx.Done():
				return
			case <-ticker.C:
				pingCtx, pCancel := context.WithTimeout(connCtx, s.hub.pingTimeout)
				pingErr := conn.Ping(pingCtx)
				pCancel()
				if pingErr != nil {
					client.closeNow()
					return
				}
			}
		}
	}()

	// Reader loop (runs on handler goroutine).
	s.readWSLoop(connCtx, client)

	client.closeNow()
	wg.Wait()

	if removed := s.hub.unregister(client); removed {
		if client.participantID == rtc.HostScreenPublisherID || client.participantID == rtc.HostMeetPeerID {
			if s.rtc != nil {
				s.rtc.RemovePeer(roomID, client.participantID)
			}
			if client.participantID == rtc.HostScreenPublisherID && (s.capturer == nil || !s.capturer.IsRunning()) {
				s.setRoomScreenShare(context.Background(), roomID, hostParticipantID, false, false)
			}
			return
		}
		if rtc.IsPeerScreenPublisher(client.participantID) {
			if s.rtc != nil {
				s.rtc.RemovePeer(roomID, client.participantID)
			}
			ownerID := rtc.PeerScreenPublisherOwner(client.participantID)
			s.clearSharerIfMatches(context.Background(), roomID, ownerID)
			return
		}
		// Flush any held mouse buttons/keys on transient WS disconnect without
		// dropping the host's explicit approval grant (prevents stuck clicks
		// while preserving GuestJoinView -> SessionWorkspace handoff).
		if client.participantID != "p_host" && s.injector != nil {
			_ = s.injector.ReleaseAll(context.Background())
		}
		if client.participantID != "p_host" {
			s.clearSharerIfMatches(context.Background(), roomID, client.participantID)
		}
		if currentRoom, err := s.manager.GetRoom(roomID); err == nil {
			if p, exists := findParticipant(currentRoom.Participants, participantID); exists {
				s.broadcastPeerPresence(roomID, protocol.SignalPeerLeft, p)
			}
			// If this was a Direct Remote Access session and the controlling
			// own-device disconnected, cleanly release control, stop capture,
			// and hide the floating Remote Control HUD.
			if currentRoom.DirectRemote && client.participantID != hostParticipantID {
				if s.hub.ConnectedNonHostCount(roomID) == 0 {
					s.cleanupDirectRemoteRoom(context.Background(), roomID)
				}
			} else if client.participantID != hostParticipantID {
				// Grace period (3.5s) preserves GuestJoinView -> SessionWorkspace
				// WebSocket handoff, while automatically removing members who closed
				// their browser/app or dropped offline so member lists & avatars stay accurate.
				pid := client.participantID
				rid := roomID
				time.AfterFunc(3500*time.Millisecond, func() {
					if s.hub.HasParticipant(rid, pid) {
						return
					}
					s.removeDepartedParticipant(context.Background(), rid, pid, "disconnected")
				})
			}
		}
	}
}

func (s *Server) readWSLoop(ctx context.Context, client *wsClient) {
	for {
		var env protocol.SignalEnvelope
		if err := wsjson.Read(ctx, client.conn, &env); err != nil {
			return
		}

		// Stamp authoritative server identity; never trust client-supplied sender/room.
		env.Version = protocol.Version
		env.RoomID = client.roomID
		env.SenderID = client.participantID
		if env.SentAt.IsZero() {
			env.SentAt = time.Now().UTC()
		}

		if err := env.Validate(); err != nil {
			s.sendWSError(client, "invalid_envelope", err.Error())
			continue
		}

		// Re-check participant approval state on every message (enforces instant revokes).
		room, err := s.manager.GetRoom(client.roomID)
		if err != nil || room.Closed || time.Now().UTC().After(room.ExpiresAt) {
			return
		}
		var sender protocol.Participant
		if client.participantID == rtc.HostScreenPublisherID || client.participantID == rtc.HostMeetPeerID {
			sender = protocol.Participant{
				ID:            client.participantID,
				Role:          protocol.RoleHost,
				ApprovalState: protocol.ApprovalApproved,
			}
		} else if rtc.IsPeerScreenPublisher(client.participantID) {
			ownerID := rtc.PeerScreenPublisherOwner(client.participantID)
			owner, exists := findParticipant(room.Participants, ownerID)
			if !exists || owner.ApprovalState != protocol.ApprovalApproved {
				return
			}
			sender = protocol.Participant{
				ID:            client.participantID,
				Role:          owner.Role,
				ApprovalState: protocol.ApprovalApproved,
			}
		} else {
			var exists bool
			sender, exists = findParticipant(room.Participants, client.participantID)
			if !exists || sender.ApprovalState == protocol.ApprovalRevoked {
				return
			}
			if sender.ApprovalState != protocol.ApprovalApproved {
				s.sendWSError(client, "not_approved", "waiting for host approval before exchanging signaling messages")
				continue
			}
		}

		// Server-authoritative events may never be forged by clients over WS.
		switch env.Type {
		case protocol.SignalApprovalUpdate, protocol.SignalPermissionUpdate:
			if sender.Role != protocol.RoleHost {
				s.sendWSError(client, "forbidden", "only the host may send approval or permission updates")
				continue
			}
		case protocol.SignalClipboardEvent, protocol.SignalTransferUpdate, protocol.SignalChatMessage:
			s.sendWSError(client, "forbidden", "server-managed event type cannot be relayed directly over signaling ws")
			continue
		}

		if env.Type == protocol.SignalAnnotation {
			var ev protocol.AnnotationEvent
			if err := protocol.DecodeJSON(env.Payload, &ev); err != nil {
				s.sendWSError(client, "invalid_annotation", err.Error())
				continue
			}
			if err := s.handleAndBroadcastAnnotation(ctx, client.roomID, client.participantID, ev); err != nil {
				s.sendWSError(client, "invalid_annotation", err.Error())
			}
			continue
		}

		if env.TargetID != "" {
			if s.handleHostSignalingEnvelope(ctx, client, env) {
				continue
			}
			targetActor := canonicalActorID(env.TargetID)
			if targetActor != hostParticipantID {
				target, ok := findParticipant(room.Participants, targetActor)
				if !ok || target.ApprovalState != protocol.ApprovalApproved {
					s.sendWSError(client, "target_not_approved", "target participant is not approved")
					continue
				}
			}
			if !s.hub.SendTo(client.roomID, env.TargetID, env) {
				s.sendWSError(client, "target_offline", "target participant is not connected")
			}
			continue
		}

		// Broadcast to all other approved participants connected to this room.
		for _, member := range room.Participants {
			if member.ID == client.participantID || member.ApprovalState != protocol.ApprovalApproved {
				continue
			}
			s.hub.SendTo(client.roomID, member.ID, env)
		}
	}
}

func (s *Server) sendWSError(client *wsClient, code, msg string) {
	payload, _ := json.Marshal(protocol.ErrorResponse{
		Error: msg,
		Code:  code,
	})
	client.enqueue(protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalError,
		RoomID:   client.roomID,
		SenderID: "p_host",
		TargetID: client.participantID,
		SentAt:   time.Now().UTC(),
		Payload:  payload,
	})
}

func (s *Server) broadcastPeerPresence(roomID string, kind protocol.SignalType, p protocol.Participant) {
	payload, err := json.Marshal(map[string]any{"participant": p})
	if err != nil {
		return
	}
	s.hub.BroadcastRoom(roomID, p.ID, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     kind,
		RoomID:   roomID,
		SenderID: p.ID,
		SentAt:   time.Now().UTC(),
		Payload:  payload,
	})
}

func (s *Server) notifyApprovalChange(roomID string, p protocol.Participant, reason string) {
	payloadObj := map[string]any{"participant": p}
	if reason != "" {
		payloadObj["reason"] = reason
	}
	payload, err := json.Marshal(payloadObj)
	if err != nil {
		return
	}
	env := protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalApprovalUpdate,
		RoomID:   roomID,
		SenderID: "p_host",
		TargetID: p.ID,
		SentAt:   time.Now().UTC(),
		Payload:  payload,
	}

	if p.ApprovalState == protocol.ApprovalRevoked {
		s.hub.DisconnectParticipant(roomID, p.ID, &env, "participant revoked")
		s.broadcastPeerPresence(roomID, protocol.SignalPeerLeft, p)
		return
	}

	s.hub.SendTo(roomID, p.ID, env)
	s.hub.BroadcastRoom(roomID, p.ID, env)
	if p.ApprovalState == protocol.ApprovalApproved {
		s.broadcastPeerPresence(roomID, protocol.SignalPeerJoined, p)
	}
}

func findParticipant(list []protocol.Participant, id string) (protocol.Participant, bool) {
	for _, p := range list {
		if p.ID == id {
			return p, true
		}
	}
	return protocol.Participant{}, false
}
