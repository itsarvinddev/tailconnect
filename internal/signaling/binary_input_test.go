package signaling

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

// newBinaryInputTestServer wires a host server with a recording injector and an
// approved, input-granted peer whose DataChannel frames route to that room.
func newBinaryInputTestServer(t *testing.T) (*Server, protocol.Room, protocol.Participant, *recordingLocalInjector) {
	t.Helper()

	inj := &recordingLocalInjector{}
	srv := NewServer(ServerConfig{
		Manager:   NewManager(ManagerConfig{HostName: "HostMac"}),
		Injector:  inj,
		EnableRTC: true,
	})
	t.Cleanup(func() { _ = srv.Close() })

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Binary Input",
		Mode:  protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	peer, err := srv.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "BinaryPeer",
		Role:        protocol.RolePeer,
	}, "binary-peer@example.com")
	if err != nil {
		t.Fatalf("RequestJoin failed: %v", err)
	}
	if _, err := srv.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{
		ParticipantID: peer.ID,
		GrantInput:    true,
	}); err != nil {
		t.Fatalf("ApproveParticipant failed: %v", err)
	}
	srv.inputGuard.Grant(peer.ID)

	return srv, room, peer, inj
}

func TestBinaryInputFramesRouteThroughBothDataChannels(t *testing.T) {
	srv, room, peer, inj := newBinaryInputTestServer(t)
	ctx := context.Background()

	cases := []struct {
		name    string
		label   rtc.DataChannelLabel
		event   protocol.InputEvent
		wantLen int
	}{
		{
			name:    "unordered input channel carries mouse_move",
			label:   rtc.ChannelInput,
			event:   protocol.InputEvent{Kind: protocol.InputMouseMove, X: 0.25, Y: 0.75},
			wantLen: 6,
		},
		{
			name:    "ordered control channel carries button press",
			label:   rtc.ChannelControl,
			event:   protocol.InputEvent{Kind: protocol.InputMouseButton, X: 0.5, Y: 0.5, Button: protocol.MouseLeft, Pressed: true},
			wantLen: 7,
		},
		{
			name:    "ordered control channel carries wheel",
			label:   rtc.ChannelControl,
			event:   protocol.InputEvent{Kind: protocol.InputMouseWheel, DeltaX: -1, DeltaY: 120},
			wantLen: 10,
		},
		{
			name:    "ordered control channel carries key press",
			label:   rtc.ChannelControl,
			event:   protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: input.DefaultPanicHotkey().HIDCode, Modifiers: protocol.DecodeModifiers(protocol.BinModCtrl)},
			wantLen: 5,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := protocol.EncodeInputBinary(tc.event)
			if err != nil {
				t.Fatalf("EncodeInputBinary: %v", err)
			}
			if len(raw) != tc.wantLen {
				t.Fatalf("frame size = %d, want %d", len(raw), tc.wantLen)
			}

			before, _ := inj.snapshot()
			if err := srv.rtc.Router().Route(ctx, room.ID, peer.ID, tc.label, raw); err != nil {
				t.Fatalf("Route failed: %v", err)
			}
			after, _ := inj.snapshot()
			if len(after) != len(before)+1 {
				t.Fatalf("injected %d events, want 1", len(after)-len(before))
			}
			got := after[len(after)-1]
			if got.Kind != tc.event.Kind {
				t.Fatalf("kind = %q, want %q", got.Kind, tc.event.Kind)
			}
			if got.TargetID != "" {
				t.Fatalf("binary frames must never carry a target, got %q", got.TargetID)
			}
		})
	}
}

func TestJSONInputStillRoutesAlongsideBinaryFrames(t *testing.T) {
	srv, room, peer, inj := newBinaryInputTestServer(t)
	ctx := context.Background()

	// Bare JSON InputEvent on the unordered channel.
	bare, err := json.Marshal(protocol.InputEvent{Kind: protocol.InputMouseMove, X: 0.1, Y: 0.2})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := srv.rtc.Router().Route(ctx, room.ID, peer.ID, rtc.ChannelInput, bare); err != nil {
		t.Fatalf("Route bare JSON failed: %v", err)
	}

	// Wrapped reliable JSON control message on the ordered channel.
	wrapped, err := json.Marshal(protocol.ControlMessage{
		Kind:  "input_reliable",
		Input: &protocol.InputEvent{Kind: protocol.InputKeyUp, HIDCode: input.DefaultPanicHotkey().HIDCode},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := srv.rtc.Router().Route(ctx, room.ID, peer.ID, rtc.ChannelControl, wrapped); err != nil {
		t.Fatalf("Route wrapped JSON failed: %v", err)
	}

	events, _ := inj.snapshot()
	if len(events) != 2 {
		t.Fatalf("injected %d events, want 2", len(events))
	}
	if events[0].Kind != protocol.InputMouseMove || events[1].Kind != protocol.InputKeyUp {
		t.Fatal("unexpected event sequence")
	}
}

func TestBinaryInputFramesHonorPermissionGuard(t *testing.T) {
	srv, room, peer, inj := newBinaryInputTestServer(t)
	ctx := context.Background()

	srv.inputGuard.Revoke(peer.ID)

	raw, err := protocol.EncodeInputBinary(protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: input.DefaultPanicHotkey().HIDCode})
	if err != nil {
		t.Fatalf("EncodeInputBinary: %v", err)
	}
	if err := srv.rtc.Router().Route(ctx, room.ID, peer.ID, rtc.ChannelControl, raw); err == nil {
		t.Fatal("expected a permission error for a revoked peer")
	}
	events, _ := inj.snapshot()
	if len(events) != 0 {
		t.Fatalf("revoked peer injected %d events, want 0", len(events))
	}
}

func TestMalformedBinaryInputFramesAreRejected(t *testing.T) {
	srv, room, peer, inj := newBinaryInputTestServer(t)
	ctx := context.Background()

	payloads := [][]byte{
		{0x01, 0, 0, 0},           // truncated mouse_move
		{0x02, 0, 99, 0, 0, 0, 0}, // unknown button code
		{0x05, 0, 0, 0, 0},        // zero HID code
	}
	for _, payload := range payloads {
		if err := srv.rtc.Router().Route(ctx, room.ID, peer.ID, rtc.ChannelControl, payload); err == nil {
			t.Fatal("accepted malformed binary input")
		}
	}
	events, _ := inj.snapshot()
	if len(events) != 0 {
		t.Fatalf("malformed frames injected %d events, want 0", len(events))
	}
}

func TestDataChannelBoundToRoomAndLiveMembership(t *testing.T) {
	s, first, peer, _ := newBinaryInputTestServer(t)
	second, err := s.manager.CreateRoom(protocol.CreateRoomRequest{HostDisplayName: "Other host"})
	if err != nil {
		t.Fatal(err)
	}
	router := s.rtc.Router()
	chat := []byte(`{"room_id":"spoofed","sender_id":"spoofed","sender_name":"spoofed","body":"hello"}`)
	for _, room := range []protocol.Room{first, second, first} {
		if err := router.Route(t.Context(), room.ID, rtc.HostMeetPeerID, rtc.ChannelChat, chat); err != nil {
			t.Fatal(err)
		}
		history := s.chatByRoom[room.ID]
		got := history[len(history)-1]
		if got.RoomID != room.ID || got.SenderID != hostParticipantID || got.SenderName != room.HostName {
			t.Fatalf("incorrect chat identity in %s: %+v", room.ID, got)
		}
	}
	if len(s.chatByRoom[first.ID]) != 2 || len(s.chatByRoom[second.ID]) != 1 {
		t.Fatal("messages crossed rooms")
	}
	if err := router.Route(t.Context(), second.ID, peer.ID, rtc.ChannelChat, chat); err == nil {
		t.Fatal("guest accepted in unrelated room")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := router.Route(ctx, first.ID, peer.ID, rtc.ChannelChat, chat); err == nil {
		t.Fatal("closed session accepted")
	}
	if _, err := s.manager.RevokeParticipant(first.ID, protocol.RevokeParticipantRequest{ParticipantID: peer.ID}); err != nil {
		t.Fatal(err)
	}
	if err := router.Route(t.Context(), first.ID, peer.ID, rtc.ChannelChat, chat); err == nil {
		t.Fatal("revoked guest accepted on open channel")
	}
	if _, err := s.manager.CloseRoom(second.ID); err != nil {
		t.Fatal(err)
	}
	if err := router.Route(t.Context(), second.ID, rtc.HostMeetPeerID, rtc.ChannelChat, chat); err == nil {
		t.Fatal("host peer accepted after room close")
	}
}
