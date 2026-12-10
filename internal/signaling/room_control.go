package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/notify"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
)

// roomControlState tracks the authoritative bidirectional screen-sharing and
// per-sharer remote-control grants for a single TailAssist room.
type roomControlState struct {
	activeSharerID         string
	activeSharerCanControl bool
	// peerGrants maps non-host sharerID -> controllerID -> granted.
	// Grants for p_host are read authoritatively from room.Participants + s.inputGuard.
	peerGrants map[string]map[string]bool
}

func canonicalActorID(peerID string) string {
	switch peerID {
	case rtc.HostMeetPeerID, rtc.HostScreenPublisherID, hostParticipantID:
		return hostParticipantID
	default:
		return rtc.PeerScreenPublisherOwner(peerID)
	}
}

func rtcPeerIDForActor(actorID string) string {
	if actorID == hostParticipantID {
		return rtc.HostMeetPeerID
	}
	return actorID
}

func (s *Server) getOrCreateRoomCtrlLocked(roomID string) *roomControlState {
	if s.roomCtrl == nil {
		s.roomCtrl = make(map[string]*roomControlState)
	}
	st, ok := s.roomCtrl[roomID]
	if !ok {
		st = &roomControlState{
			peerGrants: make(map[string]map[string]bool),
		}
		s.roomCtrl[roomID] = st
	}
	return st
}

func (s *Server) deleteRoomControlState(roomID string) {
	s.roomCtrlMu.Lock()
	delete(s.roomCtrl, roomID)
	s.roomCtrlMu.Unlock()
}

// snapshotRoomShareState builds a consistent single-source-of-truth snapshot of
// active members, active screen sharer, and every active control grant in roomID.
func (s *Server) snapshotRoomShareState(roomID string) *protocol.RoomShareControlState {
	room, err := s.manager.GetRoom(roomID)
	if err != nil {
		return nil
	}

	members := make([]protocol.MeetParticipant, 0, len(room.Participants))
	nameByID := make(map[string]string, len(room.Participants)+1)
	hostGrants := make([]string, 0)

	for _, p := range room.Participants {
		if p.ApprovalState != protocol.ApprovalApproved {
			continue
		}
		display := p.DisplayName
		if p.ID == hostParticipantID && display == "" {
			display = room.HostName
		}
		members = append(members, protocol.MeetParticipant{
			ID:          p.ID,
			DisplayName: display,
			Role:        string(p.Role),
		})
		nameByID[p.ID] = display
		if p.Role != protocol.RoleHost && p.InputGranted && s.inputGuard.CanInject(p.ID) {
			hostGrants = append(hostGrants, p.ID)
		}
	}
	sort.Strings(hostGrants)

	s.roomCtrlMu.RLock()
	st := s.roomCtrl[roomID]
	var (
		sharerID   string
		canControl bool
		grantsCopy map[string][]string
	)
	if st != nil {
		sharerID = st.activeSharerID
		canControl = st.activeSharerCanControl
		if len(st.peerGrants) > 0 {
			grantsCopy = make(map[string][]string, len(st.peerGrants)+1)
			for sid, controllers := range st.peerGrants {
				if len(controllers) == 0 {
					continue
				}
				ids := make([]string, 0, len(controllers))
				for cid, ok := range controllers {
					if ok {
						ids = append(ids, cid)
					}
				}
				if len(ids) > 0 {
					sort.Strings(ids)
					grantsCopy[sid] = ids
				}
			}
		}
	}
	s.roomCtrlMu.RUnlock()

	if len(hostGrants) > 0 {
		if grantsCopy == nil {
			grantsCopy = make(map[string][]string, 1)
		}
		grantsCopy[hostParticipantID] = hostGrants
	}

	// If the host is actively sharing (native capture or p_host_share) but
	// roomCtrl wasn't explicitly set yet, reflect live host capture accurately.
	if sharerID == "" && ((s.capturer != nil && s.capturer.IsRunning()) || (s.rtc != nil && s.rtc.RoomHasScreenPublisher(roomID))) {
		_, inReady, _ := input.ProbeInjector(s.injector)
		sharerID = hostParticipantID
		canControl = inReady
	}

	sharerName := ""
	if sharerID != "" {
		if name, ok := nameByID[sharerID]; ok && name != "" {
			sharerName = name
		} else if sharerID == hostParticipantID {
			sharerName = room.HostName
		} else {
			sharerName = sharerID
		}
	}

	return &protocol.RoomShareControlState{
		ActiveSharerID:         sharerID,
		ActiveSharerName:       sharerName,
		ActiveSharerCanControl: canControl,
		ControlGrants:          grantsCopy,
		Members:                members,
	}
}

// broadcastRoomShareState pushes the authoritative room_state snapshot to every
// connected participant over WebRTC DataChannel (control) and WebSocket Hub.
func (s *Server) broadcastRoomShareState(ctx context.Context, roomID string) {
	snap := s.snapshotRoomShareState(roomID)
	if snap == nil {
		return
	}
	now := time.Now().UTC()
	if s.rtc != nil {
		if raw, err := json.Marshal(protocol.ControlMessage{
			Kind:      "room_state",
			RoomState: snap,
			SentAt:    now,
		}); err == nil {
			s.rtc.BroadcastRoom(ctx, roomID, "", rtc.ChannelControl, raw)
		}
	}
	if payload, err := json.Marshal(map[string]any{
		"room_state": snap,
	}); err == nil {
		s.hub.BroadcastRoom(roomID, "", protocol.SignalEnvelope{
			Version:  protocol.Version,
			Type:     protocol.SignalPermissionUpdate,
			RoomID:   roomID,
			SenderID: hostParticipantID,
			SentAt:   now,
			Payload:  payload,
		})
	}
}

// sendRoomShareStateToPeer sends the current room_state snapshot to a single peer
// (used immediately when its control DataChannel opens).
func (s *Server) sendRoomShareStateToPeer(ctx context.Context, roomID, peerID string) {
	snap := s.snapshotRoomShareState(roomID)
	if snap == nil {
		return
	}
	s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
		Kind:      "room_state",
		RoomState: snap,
		SentAt:    time.Now().UTC(),
	})
}

// setRoomScreenShare updates the active screen sharer for roomID and enforces
// clean control-grant revocation whenever a sharer stops or is replaced.
func (s *Server) setRoomScreenShare(ctx context.Context, roomID, actorID string, sharing, canControl bool) {
	actorID = canonicalActorID(actorID)
	if roomID == "" || actorID == "" {
		return
	}

	var (
		revokedHost   bool
		revokedPeerID string
	)

	s.roomCtrlMu.Lock()
	st := s.getOrCreateRoomCtrlLocked(roomID)
	if sharing {
		if st.activeSharerID != "" && st.activeSharerID != actorID {
			prev := st.activeSharerID
			if prev == hostParticipantID {
				revokedHost = true
			} else {
				delete(st.peerGrants, prev)
				revokedPeerID = prev
			}
		}
		st.activeSharerID = actorID
		st.activeSharerCanControl = canControl
	} else if st.activeSharerID == actorID {
		st.activeSharerID = ""
		st.activeSharerCanControl = false
		if actorID == hostParticipantID {
			revokedHost = true
		} else {
			delete(st.peerGrants, actorID)
			revokedPeerID = actorID
		}
	}
	s.roomCtrlMu.Unlock()

	if revokedHost {
		s.revokeHostGrantsInRoom(ctx, roomID)
	}
	if revokedPeerID != "" {
		s.sendReleaseAllToPeer(ctx, roomID, revokedPeerID)
	}
	s.broadcastRoomShareState(ctx, roomID)
}

// clearSharerIfMatches revokes active share and grants when a participant
// disconnects or is revoked from the room.
func (s *Server) clearSharerIfMatches(ctx context.Context, roomID, actorID string) {
	actorID = canonicalActorID(actorID)
	if roomID == "" || actorID == "" {
		return
	}

	changed := false
	s.roomCtrlMu.Lock()
	if st, ok := s.roomCtrl[roomID]; ok {
		if st.activeSharerID == actorID {
			st.activeSharerID = ""
			st.activeSharerCanControl = false
			changed = true
		}
		if _, had := st.peerGrants[actorID]; had {
			delete(st.peerGrants, actorID)
			changed = true
		}
		for sid, ctrls := range st.peerGrants {
			if ctrls[actorID] {
				delete(ctrls, actorID)
				if len(ctrls) == 0 {
					delete(st.peerGrants, sid)
				}
				changed = true
			}
		}
	}
	s.roomCtrlMu.Unlock()

	if changed {
		if actorID == hostParticipantID {
			s.revokeHostGrantsInRoom(ctx, roomID)
		} else {
			s.sendReleaseAllToPeer(ctx, roomID, actorID)
		}
		s.broadcastRoomShareState(ctx, roomID)
	}
}

func (s *Server) revokeHostGrantsInRoom(ctx context.Context, roomID string) {
	room, err := s.manager.GetRoom(roomID)
	if err != nil {
		return
	}
	revokedAny := false
	for _, p := range room.Participants {
		if p.Role == protocol.RoleHost || !p.InputGranted {
			continue
		}
		if _, err := s.manager.SetParticipantInputGrant(roomID, p.ID, false); err == nil {
			s.inputGuard.Revoke(p.ID)
			granted := false
			s.sendControlToPeer(ctx, roomID, p.ID, protocol.ControlMessage{
				Kind:         "permission_update",
				InputGranted: &granted,
				Reason:       "screen_share_stopped",
				SentAt:       time.Now().UTC(),
			})
			revokedAny = true
		}
	}
	if revokedAny {
		s.releaseInjectorIfIdle(ctx)
	}
}

func (s *Server) sendReleaseAllToPeer(ctx context.Context, roomID, peerID string) {
	if s.rtc == nil || peerID == "" || peerID == hostParticipantID {
		return
	}
	s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
		Kind:     "peer_input",
		SenderID: hostParticipantID,
		TargetID: peerID,
		Input: &protocol.InputEvent{
			Kind:     protocol.InputReleaseAll,
			TargetID: peerID,
		},
		SentAt: time.Now().UTC(),
	})
}

// setPeerControlGrant lets the active sharer (Host or any approved Peer) grant
// or revoke remote control of THEIR OWN computer to controllerID.
func (s *Server) setPeerControlGrant(ctx context.Context, roomID, sharerPeerID, controllerID string, granted bool) error {
	sharerID := canonicalActorID(sharerPeerID)
	controllerID = canonicalActorID(strings.TrimSpace(controllerID))
	if roomID == "" || sharerID == "" || controllerID == "" {
		return errors.New("room, sharer, and controller are required")
	}
	if sharerID == controllerID {
		return errors.New("cannot grant remote control to self")
	}

	room, err := s.manager.GetRoom(roomID)
	if err != nil {
		return err
	}

	// Verify both sharer and controller are approved members of the room.
	if sharerID != hostParticipantID {
		p, ok := findParticipant(room.Participants, sharerID)
		if !ok || p.ApprovalState != protocol.ApprovalApproved {
			return errors.New("only approved members may manage control grants")
		}
	}
	if controllerID != hostParticipantID {
		p, ok := findParticipant(room.Participants, controllerID)
		if !ok || p.ApprovalState != protocol.ApprovalApproved {
			return errors.New("controller must be an approved room member")
		}
	}

	// Host grants flow through the authoritative host inputGuard + manager state.
	if sharerID == hostParticipantID {
		if _, err := s.manager.SetParticipantInputGrant(roomID, controllerID, granted); err != nil {
			return err
		}
		if granted {
			s.inputGuard.Grant(controllerID)
		} else {
			s.inputGuard.Revoke(controllerID)
			s.releaseInjectorIfIdle(ctx)
		}
		s.sendControlToPeer(ctx, roomID, controllerID, protocol.ControlMessage{
			Kind:         "permission_update",
			InputGranted: &granted,
			SentAt:       time.Now().UTC(),
		})
		s.broadcastRoomShareState(ctx, roomID)
		return nil
	}

	// Non-host sharer grant: update peerGrants for sharerID.
	s.roomCtrlMu.Lock()
	st := s.getOrCreateRoomCtrlLocked(roomID)
	if granted {
		if st.peerGrants[sharerID] == nil {
			st.peerGrants[sharerID] = make(map[string]bool)
		}
		st.peerGrants[sharerID][controllerID] = true
	} else if st.peerGrants[sharerID] != nil {
		delete(st.peerGrants[sharerID], controllerID)
		if len(st.peerGrants[sharerID]) == 0 {
			delete(st.peerGrants, sharerID)
		}
	}
	s.roomCtrlMu.Unlock()

	if !granted {
		s.sendReleaseAllToPeer(ctx, roomID, sharerID)
	}
	s.broadcastRoomShareState(ctx, roomID)
	return nil
}

func (s *Server) canControlPeer(roomID, targetSharerID, controllerID string) bool {
	if roomID == "" || targetSharerID == "" || controllerID == "" || targetSharerID == controllerID {
		return false
	}
	s.roomCtrlMu.RLock()
	defer s.roomCtrlMu.RUnlock()
	st, ok := s.roomCtrl[roomID]
	if !ok {
		return false
	}
	if st.activeSharerID != targetSharerID {
		return false
	}
	return st.peerGrants[targetSharerID][controllerID]
}

// handleBidirectionalInput routes an incoming HID event either to the room host
// (when target_id is empty or "p_host") or forwards it securely to another
// sharing room member (when that member has explicitly granted control).
func (s *Server) handleBidirectionalInput(ctx context.Context, roomID, senderPeerID string, ev protocol.InputEvent, reliable bool) error {
	targetID := strings.TrimSpace(ev.TargetID)
	if targetID == "" || targetID == hostParticipantID {
		return s.handlePeerInputEvent(ctx, roomID, senderPeerID, ev)
	}

	if err := ev.Validate(); err != nil {
		return err
	}
	canonicalSender := canonicalActorID(senderPeerID)
	if canonicalSender == targetID {
		return input.ErrPermissionDenied
	}
	if !s.canControlPeer(roomID, targetID, canonicalSender) {
		granted := false
		s.sendControlToPeer(ctx, roomID, senderPeerID, protocol.ControlMessage{
			Kind:         "input_denied",
			TargetID:     targetID,
			InputGranted: &granted,
			Reason:       "view_only",
			SentAt:       time.Now().UTC(),
		})
		return input.ErrPermissionDenied
	}

	msg := protocol.ControlMessage{
		Kind:     "peer_input",
		SenderID: canonicalSender,
		TargetID: targetID,
		Input:    &ev,
		SentAt:   time.Now().UTC(),
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}

	if !reliable && ev.Kind == protocol.InputMouseMove {
		// High-frequency pointer motion uses unordered 'input' DataChannel for sub-frame latency.
		if s.rtc != nil && s.rtc.SendToPeer(ctx, roomID, targetID, rtc.ChannelInput, raw) == nil {
			return nil
		}
	}
	if s.rtc != nil {
		return s.rtc.SendToPeer(ctx, roomID, targetID, rtc.ChannelControl, raw)
	}
	return nil
}

// handleBidirectionalControlRequest routes a "Request Control" prompt to
// whichever member is currently sharing their screen (Host or another Peer).
func (s *Server) handleBidirectionalControlRequest(ctx context.Context, roomID, senderPeerID, targetID string) {
	canonicalSender := canonicalActorID(senderPeerID)
	targetID = canonicalActorID(strings.TrimSpace(targetID))
	if targetID == "" {
		s.roomCtrlMu.RLock()
		if st := s.roomCtrl[roomID]; st != nil && st.activeSharerID != "" {
			targetID = st.activeSharerID
		}
		s.roomCtrlMu.RUnlock()
	}
	if targetID == "" {
		targetID = hostParticipantID
	}
	if canonicalSender == targetID {
		return
	}

	displayName := canonicalSender
	if room, err := s.manager.GetRoom(roomID); err == nil {
		if p, ok := findParticipant(room.Participants, canonicalSender); ok && p.DisplayName != "" {
			displayName = p.DisplayName
		} else if canonicalSender == hostParticipantID && room.HostName != "" {
			displayName = room.HostName
		}
	}

	if targetID == hostParticipantID {
		if payload, err := json.Marshal(map[string]any{
			"control_requested": true,
			"participant_id":    canonicalSender,
			"display_name":      displayName,
			"target_id":         hostParticipantID,
		}); err == nil {
			s.hub.SendTo(roomID, hostParticipantID, protocol.SignalEnvelope{
				Version:  protocol.Version,
				Type:     protocol.SignalPermissionUpdate,
				RoomID:   roomID,
				SenderID: canonicalSender,
				TargetID: hostParticipantID,
				SentAt:   time.Now().UTC(),
				Payload:  payload,
			})
		}
		s.sendHostNotification(notify.Message{
			Title:   "TailAssist — Remote Control Requested",
			Body:    displayName + " is asking for mouse & keyboard control.",
			Urgency: notify.UrgencyNormal,
			Key:     "ctrl_req:" + roomID + ":" + canonicalSender,
		})
		return
	}

	// Forward request directly to the sharing peer over their control DataChannel (with WS fallback).
	s.sendControlToPeer(ctx, roomID, targetID, protocol.ControlMessage{
		Kind:       "control_request",
		TargetID:   targetID,
		SenderID:   canonicalSender,
		SenderName: displayName,
		SentAt:     time.Now().UTC(),
	})
	if payload, err := json.Marshal(map[string]any{
		"control_requested": true,
		"participant_id":    canonicalSender,
		"display_name":      displayName,
		"target_id":         targetID,
	}); err == nil {
		s.hub.SendTo(roomID, targetID, protocol.SignalEnvelope{
			Version:  protocol.Version,
			Type:     protocol.SignalPermissionUpdate,
			RoomID:   roomID,
			SenderID: canonicalSender,
			TargetID: targetID,
			SentAt:   time.Now().UTC(),
			Payload:  payload,
		})
	}
}
