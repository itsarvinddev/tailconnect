package signaling

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

const maxChatHistory = 200

func (s *Server) handleGetRoomChat(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	if hasRoomAuthParams(r) {
		if _, _, ok := s.requireApprovedRoomParticipant(w, r); !ok {
			return
		}
	} else {
		if _, err := s.manager.GetRoom(roomID); err != nil {
			writeManagerError(w, err)
			return
		}
	}
	s.writeRoomChatHistory(w, roomID)
}

func (s *Server) handleGuestRoomChatGet(w http.ResponseWriter, r *http.Request) {
	room, _, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	s.writeRoomChatHistory(w, room.ID)
}

func (s *Server) writeRoomChatHistory(w http.ResponseWriter, roomID string) {
	s.chatMu.RLock()
	msgs := append([]protocol.ChatMessage(nil), s.chatByRoom[roomID]...)
	s.chatMu.RUnlock()
	if msgs == nil {
		msgs = []protocol.ChatMessage{}
	}
	writeJSON(w, http.StatusOK, protocol.RoomChatResponse{
		RoomID:   roomID,
		Messages: msgs,
	})
}

func (s *Server) handleSendRoomChat(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var (
		authParticipant *protocol.Participant
	)
	if hasRoomAuthParams(r) {
		_, participant, ok := s.requireApprovedRoomParticipant(w, r)
		if !ok {
			return
		}
		authParticipant = &participant
	} else {
		if _, err := s.manager.GetRoom(roomID); err != nil {
			writeManagerError(w, err)
			return
		}
	}
	s.postRoomChat(w, r, roomID, authParticipant)
}

func (s *Server) handleGuestRoomChatPost(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	s.postRoomChat(w, r, room.ID, &participant)
}

func (s *Server) postRoomChat(w http.ResponseWriter, r *http.Request, roomID string, participant *protocol.Participant) {
	var req protocol.SendChatRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	var senderID, senderName string
	if participant != nil {
		// Authoritative participant identity — viewers cannot spoof host/peer names.
		senderID = participant.ID
		senderName = participant.DisplayName
		if senderName == "" {
			senderName = participant.ID
		}
	} else {
		senderID = strings.TrimSpace(req.SenderID)
		if senderID == "" {
			senderID = "p_host"
		}
		senderName = strings.TrimSpace(req.SenderName)
		if senderName == "" {
			senderName = s.resolveHostDisplayName()
		}
	}

	msg := protocol.ChatMessage{
		MessageID:  fmt.Sprintf("msg_%d", time.Now().UTC().UnixNano()),
		RoomID:     roomID,
		SenderID:   senderID,
		SenderName: senderName,
		Body:       strings.TrimSpace(req.Body),
		SentAt:     time.Now().UTC(),
	}
	if err := msg.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_chat", err.Error())
		return
	}

	s.recordAndBroadcastChat(r.Context(), roomID, msg)
	writeJSON(w, http.StatusCreated, msg)
}

func (s *Server) recordAndBroadcastChat(ctx context.Context, roomID string, msg protocol.ChatMessage) {
	s.appendChatMessage(roomID, msg)
	payload, err := json.Marshal(msg)
	if err != nil {
		return
	}
	if s.rtc != nil {
		s.rtc.BroadcastRoom(ctx, roomID, msg.SenderID, rtc.ChannelChat, payload)
	}
	s.hub.BroadcastRoom(roomID, "", protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalChatMessage,
		RoomID:   roomID,
		SenderID: msg.SenderID,
		SentAt:   msg.SentAt,
		Payload:  payload,
	})
}

func (s *Server) appendChatMessage(roomID string, msg protocol.ChatMessage) {
	s.chatMu.Lock()
	list := append(s.chatByRoom[roomID], msg)
	if len(list) > maxChatHistory {
		list = list[len(list)-maxChatHistory:]
	}
	s.chatByRoom[roomID] = list
	s.chatMu.Unlock()
}

func (s *Server) handleGetMeetStatus(w http.ResponseWriter, r *http.Request) {
	if hasRoomAuthParams(r) {
		s.handleGuestMeetStatus(w, r)
		return
	}
	s.writeMeetStatus(w, r.PathValue("id"))
}

func (s *Server) handleGuestMeetStatus(w http.ResponseWriter, r *http.Request) {
	room, _, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	s.writeMeetStatus(w, room.ID)
}

func (s *Server) writeMeetStatus(w http.ResponseWriter, roomID string) {
	room, err := s.manager.GetRoom(roomID)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	stats := rtc.MiniSFUStats{MaxPeers: rtc.DefaultMaxMeetPeers, PeerIDs: []string{}}
	if s.rtc != nil {
		stats = s.rtc.MeetStats(room.ID)
	}
	participants := make([]protocol.MeetParticipant, 0, len(room.Participants)+1)
	for _, p := range room.Participants {
		if p.ApprovalState != protocol.ApprovalApproved {
			continue
		}
		participants = append(participants, protocol.MeetParticipant{
			ID:          p.ID,
			DisplayName: p.DisplayName,
			Role:        string(p.Role),
		})
	}
	participants = append(participants, protocol.MeetParticipant{
		ID:          rtc.HostMeetPeerID,
		DisplayName: room.HostName,
		Role:        string(protocol.RoleHost),
	})
	writeJSON(w, http.StatusOK, protocol.MeetStatusResponse{
		RoomID:           room.ID,
		PeerCount:        stats.PeerCount,
		MaxPeers:         stats.MaxPeers,
		ActiveTrackCount: stats.ActiveTrackCount,
		ForwardedPackets: stats.ForwardedPackets,
		PeerIDs:          stats.PeerIDs,
		Participants:     participants,
	})
}

func hasRoomAuthParams(r *http.Request) bool {
	query := r.URL.Query()
	return strings.TrimSpace(query.Get("token")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Room-Token")) != "" ||
		strings.TrimSpace(query.Get("participant_id")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Participant-ID")) != ""
}

// requireApprovedRoomParticipant validates the token and identity, returning
// room metadata without a roster. Only the Meet status route needs a roster.
func (s *Server) requireApprovedRoomParticipant(w http.ResponseWriter, r *http.Request) (protocol.Room, protocol.Participant, bool) {
	roomID := r.PathValue("id")
	query := r.URL.Query()
	pid := strings.TrimSpace(query.Get("participant_id"))
	if pid == "" {
		pid = strings.TrimSpace(r.Header.Get("X-Participant-ID"))
	}
	room, participant, err := s.manager.lookupRoomMember(roomID, pid)
	if err != nil {
		writeManagerError(w, err)
		return protocol.Room{}, protocol.Participant{}, false
	}
	token := strings.TrimSpace(query.Get("token"))
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("X-Room-Token"))
	}
	if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(room.Token)) != 1 {
		writeError(w, http.StatusUnauthorized, "invalid_token", ErrInvalidToken.Error())
		return protocol.Room{}, protocol.Participant{}, false
	}
	if participant.ApprovalState != protocol.ApprovalApproved {
		writeError(w, http.StatusForbidden, "not_approved", "approved room participant required")
		return protocol.Room{}, protocol.Participant{}, false
	}
	if canonicalActorID(pid) == hostParticipantID || participant.Role == protocol.RoleHost {
		if !s.requireHostIdentity(w, r, pid) {
			return protocol.Room{}, protocol.Participant{}, false
		}
		return room, participant, true
	}
	if !s.checkParticipantSession(w, r, roomID, pid, false) {
		return protocol.Room{}, protocol.Participant{}, false
	}
	return room, participant, true
}
