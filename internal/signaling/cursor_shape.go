package signaling

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

type cursorShapeTracker struct {
	mu   sync.Mutex
	sent map[string]map[string]protocol.CursorShapeEvent
	send func(ctx context.Context, roomID, peerID string, raw []byte)
}

type cursorShapeDelivery struct {
	roomID, peerID string
}

func normalizeCursorShapeEvent(ev protocol.CursorShapeEvent) protocol.CursorShapeEvent {
	ev.Shape = protocol.NormalizeCursorShape(strings.TrimSpace(ev.Shape))
	return ev
}

func cursorShapeMessage(ev protocol.CursorShapeEvent) ([]byte, error) {
	return json.Marshal(protocol.ControlMessage{
		Kind:        "cursor_shape",
		CursorShape: &ev,
		SentAt:      time.Now().UTC(),
	})
}

func (s *Server) sendCursorShapeRaw(ctx context.Context, roomID, peerID string, raw []byte) {
	if s.cursorShapes.send != nil {
		s.cursorShapes.send(ctx, roomID, peerID, raw)
		return
	}
	if s.rtc != nil {
		_ = s.rtc.SendToPeer(ctx, roomID, peerID, rtc.ChannelControl, raw)
	}
}

func (s *Server) cursorShapeTransport() bool {
	return s.cursorShapes.send != nil || s.rtc != nil
}

func (s *Server) publishCursorShape(ctx context.Context, ev protocol.CursorShapeEvent) {
	if strings.TrimSpace(ev.Shape) == "" || !s.cursorShapeTransport() {
		return
	}
	ev = normalizeCursorShapeEvent(ev)
	if !s.desktopCursorAllowed(ctx) {
		ev = protocol.CursorShapeEvent{Shape: "default"}
	}

	var deliveries []cursorShapeDelivery
	t := &s.cursorShapes
	t.mu.Lock()
	next := make(map[string]map[string]protocol.CursorShapeEvent)
	for _, rm := range s.manager.ListRooms() {
		if rm.Closed || !s.hasActiveRemoteControl(rm.ID) {
			continue
		}
		previous := t.sent[rm.ID]
		current := make(map[string]protocol.CursorShapeEvent)
		for actorID := range s.manager.approvedGrants(rm.ID) {
			peerID := rtcPeerIDForActor(actorID)
			if last, ok := previous[peerID]; !ok || last != ev {
				deliveries = append(deliveries, cursorShapeDelivery{roomID: rm.ID, peerID: peerID})
			}
			current[peerID] = ev
		}
		next[rm.ID] = current
	}
	t.sent = next
	t.mu.Unlock()

	if len(deliveries) == 0 {
		return
	}
	raw, err := cursorShapeMessage(ev)
	if err != nil {
		return
	}
	for _, d := range deliveries {
		s.sendCursorShapeRaw(ctx, d.roomID, d.peerID, raw)
	}
}

func (s *Server) sendCursorShapeOnJoin(ctx context.Context, roomID, peerID string) {
	if s.overlay == nil || !s.manager.isApproved(roomID, peerID) || !s.desktopCursorAllowed(ctx) || !s.hasActiveRemoteControl(roomID) {
		return
	}
	ev := s.overlay.LastCursorShape()
	if strings.TrimSpace(ev.Shape) == "" {
		return
	}
	ev = normalizeCursorShapeEvent(ev)
	raw, err := cursorShapeMessage(ev)
	if err != nil {
		return
	}
	t := &s.cursorShapes
	t.mu.Lock()
	if t.sent == nil {
		t.sent = make(map[string]map[string]protocol.CursorShapeEvent)
	}
	if t.sent[roomID] == nil {
		t.sent[roomID] = make(map[string]protocol.CursorShapeEvent)
	}
	t.sent[roomID][peerID] = ev
	t.mu.Unlock()
	s.sendCursorShapeRaw(ctx, roomID, peerID, raw)
}

func (s *Server) currentCursorShapeName() string {
	if s.overlay == nil {
		return ""
	}
	shape := strings.TrimSpace(s.overlay.LastCursorShape().Shape)
	if shape == "" {
		return ""
	}
	return protocol.NormalizeCursorShape(shape)
}
