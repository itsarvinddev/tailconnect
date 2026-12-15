package signaling

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

// clipboardAccess is a per-operation snapshot, never cached across requests.
// Host control and control of another sharer are separate relationships.
type clipboardAccess struct {
	host, peer map[string]bool
}

func (s *Server) clipboardAccess(roomID string) clipboardAccess {
	if roomID == "" {
		return clipboardAccess{host: map[string]bool{hostParticipantID: true}}
	}
	approved := s.manager.approvedGrants(roomID)
	if approved == nil {
		return clipboardAccess{}
	}
	var peer map[string]bool
	s.roomCtrlMu.RLock()
	if st := s.roomCtrl[roomID]; st != nil && st.activeSharerID != "" && st.activeSharerID != hostParticipantID {
		if _, ok := approved[st.activeSharerID]; ok {
			for controller, granted := range st.peerGrants[st.activeSharerID] {
				if _, ok := approved[controller]; granted && ok {
					if peer == nil {
						peer = map[string]bool{st.activeSharerID: true}
					}
					peer[controller] = true
				}
			}
		}
	}
	s.roomCtrlMu.RUnlock()
	// Reuse the private snapshot for the host's group, retaining only live
	// grants. A room approval by itself never authorizes clipboard access.
	for id, granted := range approved {
		if id != hostParticipantID && (!granted || !s.inputGuard.CanInject(id)) {
			delete(approved, id)
		}
	}
	return clipboardAccess{host: approved, peer: peer}
}

func (a clipboardAccess) allows(origin, actor string) bool {
	switch {
	case origin == hostParticipantID:
		return a.host[actor] || (a.peer[hostParticipantID] && a.peer[actor])
	case a.peer[origin]:
		return a.peer[actor]
	default:
		return a.host[origin] && a.host[actor]
	}
}

// clipboardAudience returns a sorted, duplicate-free copy-time audience, used
// both as a loop guard key and for binary search when filtering history.
func (s *Server) clipboardAudience(roomID, origin string) []string {
	origin = canonicalActorID(origin)
	access := s.clipboardAccess(roomID)
	var out []string
	for id := range access.host {
		if access.allows(origin, id) {
			out = append(out, id)
		}
	}
	for id := range access.peer {
		if !access.host[id] && access.allows(origin, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func (s *Server) canSyncClipboard(roomID, peerID string) bool {
	actor := canonicalActorID(peerID)
	return s.clipboardAccess(roomID).allows(actor, actor)
}

func (s *Server) shouldWriteHostClipboard(roomID, peerID string) bool {
	actor := canonicalActorID(peerID)
	if actor == hostParticipantID || roomID == "" {
		return false
	}
	// Most transfers have no guest screen share. Rechecking a host grant
	// on every frame should not rebuild the entire room's audience.
	s.roomCtrlMu.RLock()
	st := s.roomCtrl[roomID]
	peerShare := st != nil && st.activeSharerID != "" && st.activeSharerID != hostParticipantID
	s.roomCtrlMu.RUnlock()
	if peerShare {
		return s.clipboardAccess(roomID).allows(actor, hostParticipantID)
	}
	_, p, err := s.manager.lookupRoomMember(roomID, actor)
	return err == nil && p.ApprovalState == protocol.ApprovalApproved && p.InputGranted && s.inputGuard.CanInject(actor)
}

// A later grant must not reveal old data, and a revoked grant must not
// continue to expose events from its original audience.
func (a clipboardAccess) allowsEvent(event protocol.ClipboardEvent, actor string) bool {
	_, included := slices.BinarySearch(event.AuthorizedRecipients, actor)
	return included && a.allows(event.OriginPeerID, actor)
}

func (s *Server) clipboardEventAllowed(event protocol.ClipboardEvent, peerID string) bool {
	return s.clipboardAccess(event.RoomID).allowsEvent(event, canonicalActorID(peerID))
}

func (s *Server) roomClipboardEvents(roomID string, peerIDs ...string) []protocol.ClipboardEvent {
	actor := hostParticipantID
	if len(peerIDs) > 0 {
		actor = canonicalActorID(peerIDs[0])
	}
	s.clipboardMu.RLock()
	events := make([]protocol.ClipboardEvent, 0, len(s.clipboardHistory))
	for _, event := range s.clipboardHistory {
		if event.RoomID == roomID {
			events = append(events, event)
		}
	}
	s.clipboardMu.RUnlock()
	if len(events) == 0 {
		return events
	}
	access := s.clipboardAccess(roomID)
	return slices.DeleteFunc(events, func(event protocol.ClipboardEvent) bool {
		return !access.allowsEvent(event, actor)
	})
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
	access := s.clipboardAccess(roomID)
	for _, actor := range event.AuthorizedRecipients {
		if !access.allows(event.OriginPeerID, actor) {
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
