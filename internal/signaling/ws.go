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

	"github.com/itsarvinddev/tailconnect/internal/directnet"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
)

const (
	defaultWSPingInterval  = 20 * time.Second
	defaultWSPingTimeout   = 10 * time.Second
	defaultWSWriteTimeout  = 5 * time.Second
	defaultWSCloseGrace    = 250 * time.Millisecond
	wsReconnectGracePeriod = 3500 * time.Millisecond
	wsMaxReadBytes         = 64 * 1024
	wsSendQueueSize        = 64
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
	nonOwnerHost  bool
	sameMachine   bool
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

type Hub struct {
	hostMediaMu     sync.Mutex
	removeHostPeer  func(string, string)
	manager         *Manager
	dropLockedGrant func(string) bool
	refreshLease    func()
	mu              sync.RWMutex
	rooms           map[string]map[string]*wsClient
	pingInterval    time.Duration
	pingTimeout     time.Duration
}

func NewHub(manager *Manager, pingInterval, pingTimeout time.Duration) *Hub {
	if pingInterval <= 0 {
		pingInterval = defaultWSPingInterval
	}
	if pingTimeout <= 0 {
		pingTimeout = defaultWSPingTimeout
	}
	return &Hub{
		manager:      manager,
		rooms:        make(map[string]map[string]*wsClient),
		pingInterval: pingInterval,
		pingTimeout:  pingTimeout,
	}
}

func (h *Hub) current(client *wsClient) *wsClient {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.rooms[client.roomID][client.participantID]
}

func (h *Hub) register(client *wsClient) (replaced *wsClient) {
	if client.participantID == hostParticipantID {
		h.hostMediaMu.Lock()
		defer h.hostMediaMu.Unlock()
		if old := h.current(client); old != nil && old.nonOwnerHost && h.removeHostPeer != nil {
			h.removeHostPeer(old.roomID, old.participantID)
		}
	}
	h.mu.Lock()
	members, ok := h.rooms[client.roomID]
	if !ok {
		members = make(map[string]*wsClient)
		h.rooms[client.roomID] = members
	}
	replaced = members[client.participantID]
	dropped := replaced != nil && h.dropLockedGrant != nil && h.dropLockedGrant(client.participantID)
	members[client.participantID] = client
	h.mu.Unlock()
	if dropped {
		h.refreshLease()
	}
	return replaced
}

func (h *Hub) unregister(client *wsClient) bool {
	if client.participantID == hostParticipantID {
		h.hostMediaMu.Lock()
		defer h.hostMediaMu.Unlock()
		if client.nonOwnerHost && h.current(client) == client && h.removeHostPeer != nil {
			h.removeHostPeer(client.roomID, client.participantID)
		}
	}
	h.mu.Lock()
	dropped := false
	defer func() {
		h.mu.Unlock()
		if dropped {
			h.refreshLease()
		}
	}()
	members, ok := h.rooms[client.roomID]
	if !ok {
		return false
	}
	if current, exists := members[client.participantID]; !exists || current != client {
		return false
	}
	if h.dropLockedGrant != nil {
		dropped = h.dropLockedGrant(client.participantID)
	}
	delete(members, client.participantID)
	if len(members) == 0 {
		delete(h.rooms, client.roomID)
	}
	return true
}

func (h *Hub) SendTo(roomID, participantID string, env protocol.SignalEnvelope) bool {
	h.mu.RLock()
	var target *wsClient
	if members, ok := h.rooms[roomID]; ok {
		target = members[participantID]
	}
	h.mu.RUnlock()
	if target == nil || !h.manager.isApproved(roomID, participantID) {
		return false
	}
	return target.enqueue(env)
}

func (h *Hub) BroadcastRoom(roomID, excludeID string, env protocol.SignalEnvelope) {
	h.broadcast(roomID, excludeID, env, true)
}

func (h *Hub) broadcast(roomID, excludeID string, env protocol.SignalEnvelope, includeVirtual bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for pid, client := range h.rooms[roomID] {
		if pid == excludeID || (!includeVirtual && pid != canonicalActorID(pid)) {
			continue
		}
		if h.manager.isApproved(roomID, pid) {
			client.enqueue(env)
		}
	}
}

func (h *Hub) ConnectedNonHostCount(roomID string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	count := 0
	for pid := range h.rooms[roomID] {
		if isHostAuthorityPeerID(pid) {
			continue
		}
		count++
	}
	return count
}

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

func (h *Hub) CloseRoom(roomID, reason string) {
	h.CloseRoomWithEnvelope(roomID, nil, reason)
}

func (h *Hub) CloseRoomWithEnvelope(roomID string, finalEnv *protocol.SignalEnvelope, reason string) {
	h.mu.Lock()
	members := h.rooms[roomID]
	delete(h.rooms, roomID)
	h.mu.Unlock()

	for _, c := range members {
		c.enqueueDisconnect(finalEnv, websocket.StatusGoingAway, reason)
	}
}

func (h *Hub) nonOwnerHostConnected() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, members := range h.rooms {
		for _, c := range members {
			if c.nonOwnerHost {
				return true
			}
		}
	}
	return false
}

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

func (h *Hub) leaveIfDisconnected(roomID, participantID string) (protocol.Participant, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.rooms[roomID][participantID] != nil {
		return protocol.Participant{}, false
	}
	return h.manager.LeaveParticipant(roomID, participantID)
}

func (h *Hub) ConnectedCount(roomID string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.rooms[roomID])
}

func (s *Server) handleRoomWS(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	query := r.URL.Query()
	participantID := strings.TrimSpace(query.Get("participant_id"))
	actorID := canonicalActorID(participantID)
	room, participant, err := s.manager.lookupRoomMember(roomID, actorID)
	if err != nil {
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

	token := strings.TrimSpace(query.Get("token"))
	if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(room.Token)) != 1 {
		writeError(w, http.StatusUnauthorized, "invalid_token", ErrInvalidToken.Error())
		return
	}

	if participantID == "" {
		writeError(w, http.StatusBadRequest, "missing_participant_id", "participant_id query parameter is required")
		return
	}

	nonOwnerHost := false
	if isHostAuthorityPeerID(participantID) {
		if !s.requireHostIdentity(w, r, participantID) {
			return
		}
		nonOwnerHost = !s.isOwnerRequest(r)
	}

	isPeerScreenPub := rtc.IsPeerScreenPublisher(participantID)
	isHostVirtualPeer := participantID == rtc.HostScreenPublisherID || participantID == rtc.HostMeetPeerID
	isVirtualPeer := isHostVirtualPeer || isPeerScreenPub
	if isPeerScreenPub && isHostAuthorityPeerID(actorID) {
		writeError(w, http.StatusForbidden, "forbidden", "invalid screen publisher owner")
		return
	}
	if participant.ID == "" {
		writeError(w, http.StatusNotFound, "not_found", ErrParticipantNotFound.Error())
		return
	}
	if participant.ApprovalState == protocol.ApprovalRevoked {
		writeError(w, http.StatusForbidden, "participant_revoked", "participant has been revoked from this room")
		return
	}
	if isPeerScreenPub && participant.ApprovalState != protocol.ApprovalApproved {
		writeError(w, http.StatusForbidden, "not_approved", "only approved participants may publish their screen")
		return
	}

	if actorID != hostParticipantID && !s.requireParticipantSession(w, r, roomID, participantID) {
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: []string{"127.0.0.1:*", "localhost:*", "*.ts.net", "*.ts.net:*"},
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(wsMaxReadBytes)

	connCtx, cancel := context.WithTimeout(context.Background(), room.ExpiresAt.Sub(s.manager.now()))
	defer cancel()

	client := newWSClient(roomID, participantID, conn, cancel)
	client.nonOwnerHost = nonOwnerHost
	client.sameMachine = isLoopbackCaller(r) && !directnet.IsDirectRequest(r) && !tailcatp2p.IsTailcatRequest(r)
	if replaced := s.hub.register(client); replaced != nil {
		replaced.closeNow()
		if s.injector != nil && s.canDispatchInput(roomID, participantID) {
			_ = s.injector.ReleaseAll(context.Background())
		}
	}
	if nonOwnerHost {
		s.refreshSecureDesktopLease()
	}

	_, participant, err = s.manager.lookupRoomMember(roomID, actorID)
	if err != nil || participant.ID == "" || participant.ApprovalState == protocol.ApprovalRevoked ||
		(isVirtualPeer && participant.ApprovalState != protocol.ApprovalApproved) {
		s.hub.unregister(client)
		client.closeNow()
		return
	}
	if isVirtualPeer {
		participant.ID = participantID
		participant.InputGranted = false
		participant.UpdatedAt = time.Now().UTC()
		if participantID != rtc.HostMeetPeerID {
			participant.DisplayName += " (Screen Publisher)"
		}
	}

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

	if !isVirtualPeer && participant.ApprovalState == protocol.ApprovalApproved {
		s.wakeHostDisplay(r.Context())
	}
	s.syncPowerInhibit()

	var wg sync.WaitGroup
	wg.Add(2)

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

	s.readWSLoop(connCtx, client)
	if connCtx.Err() == context.DeadlineExceeded {
		if _, _, err := s.manager.lookupRoomMember(roomID, ""); err == ErrRoomExpired {
			_, _ = s.closeRoom(context.Background(), roomID, "Room expired")
		}
	}

	client.closeNow()
	wg.Wait()

	if removed := s.hub.unregister(client); removed {
		if client.participantID == rtc.HostScreenPublisherID || client.participantID == rtc.HostMeetPeerID {
			if s.rtc != nil {
				s.rtc.RemovePeer(roomID, client.participantID)
			}
			if client.participantID == rtc.HostMeetPeerID {
				time.AfterFunc(wsReconnectGracePeriod, func() { s.stopAbandonedHostCapture(roomID) })
			}
			if client.participantID == rtc.HostScreenPublisherID && !s.hostCaptureFor(roomID) {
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
		if room.DirectRemote && participantID != hostParticipantID {
			s.removeDepartedParticipant(context.Background(), roomID, participantID, "disconnected")
			return
		}
		if client.participantID != hostParticipantID && s.injector != nil && s.inputGuard.CanInject(participantID) {
			_ = s.injector.ReleaseAll(context.Background())
		}
		if client.participantID != hostParticipantID {
			s.clearSharerIfMatches(context.Background(), roomID, client.participantID)
		}
		if _, p, err := s.manager.lookupRoomMember(roomID, participantID); err == nil {
			if p.ApprovalState == protocol.ApprovalApproved {
				s.broadcastPeerPresence(roomID, protocol.SignalPeerLeft, p)
			}
			if client.participantID != hostParticipantID {
				time.AfterFunc(wsReconnectGracePeriod, func() {
					s.removeDepartedParticipant(context.Background(), roomID, participantID, "disconnected")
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

		_, sender, err := s.manager.lookupRoomMember(client.roomID, canonicalActorID(client.participantID))
		if err != nil || sender.ID == "" || sender.ApprovalState == protocol.ApprovalRevoked {
			return
		}
		if sender.ApprovalState != protocol.ApprovalApproved {
			s.sendWSError(client, "not_approved", "waiting for host approval before exchanging signaling messages")
			continue
		}

		switch env.Type {
		case protocol.SignalApprovalUpdate, protocol.SignalPermissionUpdate:
			if sender.Role != protocol.RoleHost {
				s.sendWSError(client, "forbidden", "only the host may send approval or permission updates")
				continue
			}
		case protocol.SignalSDPOffer, protocol.SignalSDPAnswer, protocol.SignalICECandidate, protocol.SignalAnnotation:
		default:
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
			if !s.manager.isApproved(client.roomID, env.TargetID) {
				s.sendWSError(client, "target_not_approved", "target participant is not approved")
				continue
			}
			if !s.hub.SendTo(client.roomID, env.TargetID, env) {
				s.sendWSError(client, "target_offline", "target participant is not connected")
			}
			continue
		}

		s.hub.broadcast(client.roomID, client.participantID, env, false)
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

func (s *Server) notifyParticipantLeft(roomID string, p protocol.Participant, wasApproved bool) {
	if wasApproved {
		s.broadcastPeerPresence(roomID, protocol.SignalPeerLeft, p)
		return
	}
	s.hub.SendTo(roomID, hostParticipantID, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalPeerLeft,
		RoomID:   roomID,
		SenderID: p.ID,
		TargetID: hostParticipantID,
		SentAt:   time.Now().UTC(),
	})
}

func (s *Server) notifyApprovalChange(roomID string, p protocol.Participant, reason string) {
	if p.ApprovalState == protocol.ApprovalApproved {
		s.refreshSecureDesktopLease()
	}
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

	if p.ApprovalState == protocol.ApprovalPending {
		s.hub.SendTo(roomID, hostParticipantID, env)
		return
	}
	if p.ApprovalState == protocol.ApprovalRevoked {
		s.hub.DisconnectParticipant(roomID, rtc.PeerScreenPublisherPrefix+p.ID, nil, "participant revoked")
		s.hub.DisconnectParticipant(roomID, p.ID, &env, "participant revoked")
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
