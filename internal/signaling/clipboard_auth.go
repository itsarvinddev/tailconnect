package signaling

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
)

// clipboardAudience identifies the source's exact current control relationship.
// A grant to control one computer never exposes a different computer's clipboard.
func (s *Server) clipboardAudience(roomID, origin string) []string {
	origin = canonicalActorID(origin)
	if roomID == "" {
		if origin == hostParticipantID {
			return []string{hostParticipantID}
		}
		return nil
	}
	room, err := s.manager.GetRoom(roomID)
	if err != nil || room.Closed || time.Now().UTC().After(room.ExpiresAt) {
		return nil
	}
	approved := make(map[string]bool, len(room.Participants))
	hostGroup := map[string]bool{hostParticipantID: true}
	for _, p := range room.Participants {
		if p.ApprovalState != protocol.ApprovalApproved {
			continue
		}
		approved[p.ID] = true
		if p.ID != hostParticipantID && p.InputGranted && s.inputGuard.CanInject(p.ID) {
			hostGroup[p.ID] = true
		}
	}
	approved[hostParticipantID] = true
	peerGroup := make(map[string]bool)
	s.roomCtrlMu.RLock()
	if st := s.roomCtrl[roomID]; st != nil && st.activeSharerID != "" && st.activeSharerID != hostParticipantID && approved[st.activeSharerID] {
		for controller, granted := range st.peerGrants[st.activeSharerID] {
			if granted && approved[controller] {
				peerGroup[controller] = true
			}
		}
		if len(peerGroup) > 0 {
			peerGroup[st.activeSharerID] = true
		}
	}
	s.roomCtrlMu.RUnlock()
	var audience map[string]bool
	switch {
	case origin == hostParticipantID:
		audience = hostGroup
		// Host OS clipboard participates in peer control only when the host is
		// itself a controller of that peer, rather than merely hosting the room.
		if peerGroup[hostParticipantID] {
			for actor := range peerGroup {
				audience[actor] = true
			}
		}
	case peerGroup[origin]:
		audience = peerGroup
	case hostGroup[origin]:
		audience = hostGroup
	default:
		return nil
	}
	out := make([]string, 0, len(audience))
	for actor := range audience {
		out = append(out, actor)
	}
	sort.Strings(out)
	return out
}

func (s *Server) canSyncClipboard(roomID, peerID string) bool {
	return slices.Contains(s.clipboardAudience(roomID, peerID), canonicalActorID(peerID))
}

func (s *Server) shouldWriteHostClipboard(roomID, peerID string) bool {
	return canonicalActorID(peerID) != hostParticipantID && slices.Contains(s.clipboardAudience(roomID, peerID), hostParticipantID)
}

// A recipient must belong both to the copy-time audience and to the same
// source's current control relationship. Future grants cannot reveal old data.
func (s *Server) clipboardEventAllowed(event protocol.ClipboardEvent, peerID string) bool {
	actor := canonicalActorID(peerID)
	return slices.Contains(event.AuthorizedRecipients, actor) && slices.Contains(s.clipboardAudience(event.RoomID, event.OriginPeerID), actor)
}

func (s *Server) roomClipboardEvents(roomID string, peerIDs ...string) []protocol.ClipboardEvent {
	actor := hostParticipantID
	if len(peerIDs) > 0 {
		actor = canonicalActorID(peerIDs[0])
	}
	s.clipboardMu.RLock()
	history := append([]protocol.ClipboardEvent(nil), s.clipboardHistory...)
	s.clipboardMu.RUnlock()
	events := make([]protocol.ClipboardEvent, 0)
	for _, event := range history {
		if event.RoomID == roomID && s.clipboardEventAllowed(event, actor) {
			events = append(events, event)
		}
	}
	return events
}

func (s *Server) writeRoomClipboardStatus(w http.ResponseWriter, roomID string, peerIDs ...string) {
	events := s.roomClipboardEvents(roomID, peerIDs...)
	last := ""
	if len(events) > 0 {
		last = events[0].SHA256
	}
	writeJSON(w, http.StatusOK, protocol.ClipboardStatusResponse{LastSHA256: last, RecentEvents: events})
}

func (s *Server) broadcastClipboardEvent(ctx context.Context, roomID, origin string, event protocol.ClipboardEvent) {
	if event.RoomID != roomID {
		return
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return
	}
	for _, actor := range event.AuthorizedRecipients {
		if !s.clipboardEventAllowed(event, actor) {
			continue
		}
		if s.rtc != nil && actor != canonicalActorID(origin) {
			_ = s.rtc.SendToPeer(ctx, roomID, rtcPeerIDForActor(actor), rtc.ChannelClipboard, payload)
		}
		s.hub.SendTo(roomID, actor, protocol.SignalEnvelope{
			Version: protocol.Version, Type: protocol.SignalClipboardEvent, RoomID: roomID,
			SenderID: origin, TargetID: actor, SentAt: event.SentAt, Payload: payload,
		})
	}
}
