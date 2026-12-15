package signaling

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/storage"
)

func TestAnnotationValidationAndAntiSpoofingBroadcast(t *testing.T) {
	// Unit checks on AnnotationEvent.Validate()
	valid := protocol.AnnotationEvent{
		Kind:     protocol.AnnotationStrokeStart,
		StrokeID: "s1",
		Color:    "#38BDF8",
		X:        0.42,
		Y:        0.75,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("expected valid annotation, got %v", err)
	}

	invalidCases := []struct {
		name string
		ev   protocol.AnnotationEvent
	}{
		{"unknown kind", protocol.AnnotationEvent{Kind: "polygon", X: 0.5, Y: 0.5}},
		{"out of bounds x", protocol.AnnotationEvent{Kind: protocol.AnnotationLaser, X: 1.5, Y: 0.5}},
		{"negative y", protocol.AnnotationEvent{Kind: protocol.AnnotationLaser, X: 0.2, Y: -0.1}},
		{"missing stroke id", protocol.AnnotationEvent{Kind: protocol.AnnotationStrokeStart, X: 0.2, Y: 0.3}},
		{"invalid color css injection", protocol.AnnotationEvent{Kind: protocol.AnnotationLaser, X: 0.2, Y: 0.3, Color: "red;alert(1)"}},
	}
	for _, tc := range invalidCases {
		if err := tc.ev.Validate(); err == nil {
			t.Fatalf("expected error for %s, got nil", tc.name)
		}
	}

	// End-to-end WebSocket annotation relay with anti-spoofing verification
	store := storage.NewMemoryRepository()
	srv := NewServer(ServerConfig{
		Version: "test-annot",
		Store:   store,
	})
	defer func() { _ = srv.Close() }()

	httpSrv := httptest.NewServer(srv)
	defer httpSrv.Close()

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Support Room",
		Mode:  protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	guest, err := srv.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "Maya Helper",
		Role:        protocol.RolePeer,
	}, "maya@example.com")
	if err != nil {
		t.Fatalf("RequestJoin: %v", err)
	}
	if _, err := srv.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{
		ParticipantID: guest.ID,
		GrantInput:    false,
	}); err != nil {
		t.Fatalf("ApproveParticipant: %v", err)
	}

	wsBase := "ws" + strings.TrimPrefix(httpSrv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hostConn, _, err := websocket.Dial(ctx, wsBase+"/api/rooms/"+room.ID+"/ws?participant_id=p_host&token="+room.Token, nil)
	if err != nil {
		t.Fatalf("dial host ws: %v", err)
	}
	defer func() { _ = hostConn.Close(websocket.StatusNormalClosure, "") }()

	guestConn, _, err := websocket.Dial(ctx, wsBase+"/api/rooms/"+room.ID+"/ws?participant_id="+guest.ID+"&token="+room.Token+sessionQuery(t, srv, room.ID, guest.ID), nil)
	if err != nil {
		t.Fatalf("dial guest ws: %v", err)
	}
	defer func() { _ = guestConn.Close(websocket.StatusNormalClosure, "") }()

	// Drain initial peer_joined presence frames briefly before sending.
	readAnnotation := func(conn *websocket.Conn) protocol.AnnotationEvent {
		t.Helper()
		for {
			var env protocol.SignalEnvelope
			if err := wsjson.Read(ctx, conn, &env); err != nil {
				t.Fatalf("read ws envelope: %v", err)
			}
			if env.Type != protocol.SignalAnnotation {
				continue
			}
			var got protocol.AnnotationEvent
			if err := json.Unmarshal(env.Payload, &got); err != nil {
				t.Fatalf("unmarshal annotation: %v", err)
			}
			return got
		}
	}

	// Guest attempts to spoof actor_id="p_host" and actor_name="Fake Host".
	spoofPayload, _ := json.Marshal(protocol.AnnotationEvent{
		Kind:      protocol.AnnotationLaser,
		ActorID:   "p_host",
		ActorName: "Fake Host",
		Color:     "#F59E0B",
		X:         0.64,
		Y:         0.32,
	})
	if err := wsjson.Write(ctx, guestConn, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalAnnotation,
		RoomID:   room.ID,
		SenderID: guest.ID,
		SentAt:   time.Now().UTC(),
		Payload:  spoofPayload,
	}); err != nil {
		t.Fatalf("write guest annotation: %v", err)
	}

	received := readAnnotation(hostConn)
	if received.ActorID != guest.ID {
		t.Fatalf("expected server-stamped actor_id=%q, got %q", guest.ID, received.ActorID)
	}
	if received.ActorName != "Maya Helper" {
		t.Fatalf("expected server-stamped actor_name=%q, got %q", "Maya Helper", received.ActorName)
	}
	if received.Kind != protocol.AnnotationLaser || received.X != 0.64 || received.Y != 0.32 {
		t.Fatalf("unexpected annotation payload: %+v", received)
	}

	// Host clears annotations -> guest receives server-stamped clear from p_host.
	clearPayload, _ := json.Marshal(protocol.AnnotationEvent{
		Kind: protocol.AnnotationClear,
	})
	if err := wsjson.Write(ctx, hostConn, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalAnnotation,
		RoomID:   room.ID,
		SenderID: "p_host",
		SentAt:   time.Now().UTC(),
		Payload:  clearPayload,
	}); err != nil {
		t.Fatalf("write host clear: %v", err)
	}

	cleared := readAnnotation(guestConn)
	if cleared.Kind != protocol.AnnotationClear || cleared.ActorID != "p_host" {
		t.Fatalf("unexpected clear annotation: %+v", cleared)
	}
}
