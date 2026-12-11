package signaling

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailassist/internal/directnet"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
	"github.com/itsarvinddev/tailassist/internal/storage"
	"github.com/itsarvinddev/tailassist/internal/tailcatp2p"
	"github.com/itsarvinddev/tailassist/internal/telemetry"
)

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
	unlock, ok := s.lockDirectCreation(w, r)
	if !ok {
		return
	}
	defer unlock()
	if directnet.Authenticated(r) {
		req.Mode = protocol.RoomModeDirectNetwork
	} else if tailcatp2p.Authenticated(r) {
		req.Mode = protocol.RoomModeTailcat
	}
	if strings.TrimSpace(req.HostDisplayName) == "" {
		req.HostDisplayName = s.resolveHostDisplayName()
	}
	room, err := s.manager.CreateRoom(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if s.store != nil {
		_ = s.store.SaveSession(r.Context(), storage.SessionRecord{
			ID:               room.ID,
			RoomID:           room.ID,
			Mode:             string(room.Mode),
			HostName:         room.HostName,
			StartedAt:        room.CreatedAt,
			ParticipantCount: room.ApprovedCount,
		})
		s.recordAudit(r.Context(), room.ID, "p_host", "room.created", map[string]any{
			"title":       room.Title,
			"mode":        room.Mode,
			"require_pin": room.RequirePIN,
		})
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

// handleGetRoomInfo returns sanitized room metadata (title, host_name,
// require_pin) plus Tailscale WhoIs caller identity so known Tailscale users
// skip redundant name prompts and open meetings skip the 6-digit code screen.
func (s *Server) handleGetRoomInfo(w http.ResponseWriter, r *http.Request) {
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
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(room.Token)) != 1 {
		writeError(w, http.StatusUnauthorized, "invalid_token", ErrInvalidToken.Error())
		return
	}

	callerKnown := false
	callerName := ""
	callerLogin := ""
	if s.node != nil {
		if who, wErr := s.node.WhoIs(r.Context(), r.RemoteAddr); wErr == nil && (who.DisplayName != "" || who.LoginName != "") {
			callerKnown = true
			callerLogin = who.LoginName
			if strings.TrimSpace(who.DisplayName) != "" {
				callerName = strings.TrimSpace(who.DisplayName)
			} else if localPart, _, ok := strings.Cut(who.LoginName, "@"); ok && localPart != "" {
				callerName = localPart
			} else {
				callerName = who.LoginName
			}
		}
	}
	if !callerKnown && isLoopbackCaller(r) {
		st := s.currentNodeStatus()
		if strings.TrimSpace(st.SelfDisplayName) != "" {
			callerKnown = true
			callerName = strings.TrimSpace(st.SelfDisplayName)
			callerLogin = st.SelfLogin
		}
	}

	writeJSON(w, http.StatusOK, protocol.RoomInfoResponse{
		RoomID:            room.ID,
		Title:             room.Title,
		HostName:          room.HostName,
		RequirePIN:        room.RequirePIN,
		DirectRemote:      room.DirectRemote,
		CallerKnown:       callerKnown,
		CallerDisplayName: callerName,
		CallerLogin:       callerLogin,
	})
}

func (s *Server) handleUpdateRoomSettings(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var req protocol.UpdateRoomSettingsRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	room, err := s.manager.GetRoom(roomID)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	if req.RequirePIN != nil {
		room, err = s.manager.SetRoomRequirePIN(roomID, *req.RequirePIN)
		if err != nil {
			writeManagerError(w, err)
			return
		}
		s.broadcastRoomShareState(r.Context(), roomID)
		s.recordAudit(r.Context(), roomID, "p_host", "room.settings_updated", map[string]any{
			"require_pin": room.RequirePIN,
		})
	}
	writeJSON(w, http.StatusOK, protocol.CreateRoomResponse{Room: room})
}

func (s *Server) handleCloseRoom(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var rtcConnected, rtcRelayed bool
	if s.rtc != nil {
		rtcConnected, rtcRelayed = s.rtc.RoomTransportSummary(roomID)
	}

	room, summary, err := s.manager.CloseRoomWithSummary(roomID)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	for _, p := range room.Participants {
		if p.Role != protocol.RoleHost {
			s.inputGuard.Revoke(p.ID)
		}
	}
	s.releaseInjectorIfIdle(r.Context())
	s.notifyRoomClosed(r.Context(), roomID, "Host ended the meeting")
	s.deleteRoomControlState(roomID)
	s.syncHostOverlayHUD()
	if s.rtc != nil {
		s.rtc.CloseRoom(roomID)
	}
	if s.capturer != nil && s.capturer.IsRunning() && s.manager.ActiveRoomCount() == 0 {
		_ = s.capturer.Stop()
	}
	if s.overlay != nil && s.manager.ActiveRoomCount() == 0 {
		s.overlay.ApplyAnnotation(protocol.AnnotationEvent{Kind: protocol.AnnotationClear})
		s.overlay.ClearCursors()
	}
	if s.store != nil && !summary.AlreadyClosed {
		ended := time.Now().UTC()
		_ = s.store.SaveSession(r.Context(), storage.SessionRecord{
			ID:               room.ID,
			RoomID:           room.ID,
			Mode:             string(room.Mode),
			HostName:         room.HostName,
			StartedAt:        room.CreatedAt,
			EndedAt:          &ended,
			ParticipantCount: summary.PeakApproved,
		})
		s.recordAudit(r.Context(), room.ID, "p_host", "room.closed", map[string]any{
			"peak_approved": summary.PeakApproved,
		})
	}
	if s.telemetry != nil && !summary.AlreadyClosed && summary.PeakApproved >= 2 {
		telSummary := telemetrySummaryFromRoom(summary)
		if rtcConnected {
			if rtcRelayed {
				telSummary.Connection = telemetry.ConnectionDERPRelay
			} else {
				telSummary.Connection = telemetry.ConnectionP2PDirect
			}
		}
		s.telemetry.RecordSessionEnd(telSummary)
	}
	writeJSON(w, http.StatusOK, protocol.CreateRoomResponse{Room: room})
}

// notifyRoomClosed broadcasts a room_closed notification over both WebRTC
// control DataChannels and signaling WebSockets right before closing room sockets,
// so all joined participants transition cleanly with a closing countdown.
func (s *Server) notifyRoomClosed(ctx context.Context, roomID, reason string) {
	s.forgetRoomParticipantSessions(roomID)
	now := time.Now().UTC()
	if reason == "" {
		reason = "Host ended the meeting"
	}
	if s.rtc != nil {
		if raw, err := json.Marshal(protocol.ControlMessage{
			Kind:   "room_closed",
			Reason: reason,
			SentAt: now,
		}); err == nil {
			s.rtc.BroadcastRoom(ctx, roomID, "", rtc.ChannelControl, raw)
		}
	}
	var finalEnv *protocol.SignalEnvelope
	if payload, err := json.Marshal(map[string]any{
		"room_closed": true,
		"reason":      reason,
	}); err == nil {
		env := protocol.SignalEnvelope{
			Version:  protocol.Version,
			Type:     protocol.SignalApprovalUpdate,
			RoomID:   roomID,
			SenderID: hostParticipantID,
			SentAt:   now,
			Payload:  payload,
		}
		finalEnv = &env
	}
	s.hub.CloseRoomWithEnvelope(roomID, finalEnv, reason)
}

func (s *Server) handleLeaveRoom(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	if participant.Role == protocol.RoleHost {
		writeJSON(w, http.StatusOK, map[string]any{"left": false})
		return
	}
	s.removeDepartedParticipant(r.Context(), room.ID, participant.ID, "left")
	writeJSON(w, http.StatusOK, map[string]any{"left": true})
}

// removeDepartedParticipant removes a participant who explicitly left or whose
// connection did not return after the reconnect grace period, immediately
// updating active member lists, Meet avatar grids, SFU tracks, and input grants.
func (s *Server) removeDepartedParticipant(ctx context.Context, roomID, participantID, reason string) {
	if roomID == "" || participantID == "" || participantID == hostParticipantID {
		return
	}
	room, err := s.manager.GetRoom(roomID)
	if err != nil || room.Closed {
		return
	}
	left, existed := s.manager.LeaveParticipant(roomID, participantID)
	if !existed {
		return
	}
	s.forgetParticipantSession(roomID, participantID)
	s.inputGuard.Revoke(participantID)
	s.releaseInjectorIfIdle(ctx)
	s.clearSharerIfMatches(ctx, roomID, participantID)
	if s.rtc != nil {
		s.rtc.RemovePeer(roomID, participantID)
		s.rtc.RemovePeer(roomID, rtc.PeerScreenPublisherPrefix+participantID)
	}
	s.hub.DisconnectParticipant(roomID, participantID, nil, reason)
	s.broadcastPeerPresence(roomID, protocol.SignalPeerLeft, left)
	s.syncHostOverlayHUD()
	s.broadcastRoomShareState(ctx, roomID)

	if room.DirectRemote {
		s.cleanupDirectRemoteRoom(ctx, roomID)
	}
}

func (s *Server) handleDirectDisconnect(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	s.removeDepartedParticipant(r.Context(), room.ID, participant.ID, "direct_disconnect")
	writeJSON(w, http.StatusOK, map[string]any{"disconnected": true})
}

func (s *Server) cleanupDirectRemoteRoom(ctx context.Context, roomID string) {
	room, err := s.manager.GetRoom(roomID)
	if err != nil || !room.DirectRemote {
		return
	}
	for _, p := range room.Participants {
		if p.Role != protocol.RoleHost {
			s.inputGuard.Revoke(p.ID)
		}
	}
	_, _ = s.manager.CloseRoom(roomID)
	s.releaseInjectorIfIdle(ctx)
	s.notifyRoomClosed(ctx, roomID, "Direct remote session ended")
	s.deleteRoomControlState(roomID)
	if s.rtc != nil {
		s.rtc.CloseRoom(roomID)
	}
	if s.capturer != nil && s.capturer.IsRunning() && s.manager.ActiveRoomCount() == 0 {
		_ = s.capturer.Stop()
	}
	if s.overlay != nil && s.manager.ActiveRoomCount() == 0 {
		s.overlay.ApplyAnnotation(protocol.AnnotationEvent{Kind: protocol.AnnotationClear})
		s.overlay.ClearCursors()
	}
	// Stop native capture if no other open rooms exist.
	if s.capturer != nil && s.capturer.IsRunning() && s.manager.ActiveRoomCount() == 0 {
		_ = s.capturer.Stop()
	}
	if s.overlay != nil {
		s.overlay.ApplyAnnotation(protocol.AnnotationEvent{Kind: protocol.AnnotationClear})
		s.overlay.ClearCursors()
	}
	s.syncHostOverlayHUD()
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
	if req.GrantInput {
		s.inputGuard.Grant(participant.ID)
	} else {
		s.inputGuard.Revoke(participant.ID)
	}
	s.notifyApprovalChange(roomID, participant, "")
	s.syncHostOverlayHUD()
	s.broadcastRoomShareState(r.Context(), roomID)
	if s.store != nil {
		peerID := participant.ID
		trusted := false
		allowInputDefault := false
		createdAt := participant.JoinedAt
		if participant.TailnetLogin != "" {
			peerID = canonicalTailnetPeerID(participant.TailnetLogin)
			if existing, ok := s.findStoredPeerByLogin(r.Context(), participant.TailnetLogin); ok {
				peerID = existing.ID
				trusted = existing.Trusted
				allowInputDefault = existing.AllowInputDefault
				if !existing.CreatedAt.IsZero() {
					createdAt = existing.CreatedAt
				}
			}
		}
		_ = s.store.UpsertPeer(r.Context(), storage.PeerRecord{
			ID:                peerID,
			DisplayName:       participant.DisplayName,
			TailnetLogin:      participant.TailnetLogin,
			Trusted:           trusted,
			AllowInputDefault: allowInputDefault,
			LastSeenAt:        participant.UpdatedAt,
			CreatedAt:         createdAt,
		})
		if room, getErr := s.manager.GetRoom(roomID); getErr == nil {
			_ = s.store.SaveSession(r.Context(), storage.SessionRecord{
				ID:               room.ID,
				RoomID:           room.ID,
				Mode:             string(room.Mode),
				HostName:         room.HostName,
				StartedAt:        room.CreatedAt,
				ParticipantCount: room.ApprovedCount,
			})
		}
		s.recordAudit(r.Context(), roomID, "p_host", "room.participant_approved", map[string]any{
			"participant_id": participant.ID,
			"display_name":   participant.DisplayName,
			"grant_input":    req.GrantInput,
		})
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
	s.inputGuard.Revoke(participant.ID)
	s.releaseInjectorIfIdle(r.Context())
	if s.rtc != nil {
		s.rtc.RemovePeer(roomID, participant.ID)
		s.rtc.RemovePeer(roomID, rtc.PeerScreenPublisherPrefix+participant.ID)
	}
	s.clearSharerIfMatches(r.Context(), roomID, participant.ID)
	s.notifyApprovalChange(roomID, participant, req.Reason)
	s.syncHostOverlayHUD()
	s.broadcastRoomShareState(r.Context(), roomID)
	if s.store != nil {
		s.recordAudit(r.Context(), roomID, "p_host", "room.participant_revoked", map[string]any{
			"participant_id": participant.ID,
			"display_name":   participant.DisplayName,
			"reason":         req.Reason,
		})
	}
	writeJSON(w, http.StatusOK, protocol.JoinRoomResponse{
		RoomID:      roomID,
		Participant: participant,
	})
}
