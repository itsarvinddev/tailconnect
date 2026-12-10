package signaling

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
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

	if srv.dataRouter == nil {
		t.Fatal("expected initRTCBridge to expose the DataChannel router")
	}
	if srv.setPeerRoom == nil {
		t.Fatal("expected initRTCBridge to expose setPeerRoom")
	}
	srv.setPeerRoom(peer.ID, room.ID)

	return srv, room, peer, inj
}

func TestBinaryInputFramesRouteThroughBothDataChannels(t *testing.T) {
	srv, _, peer, inj := newBinaryInputTestServer(t)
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
			event:   protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: 4, Modifiers: []string{"ctrl"}},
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
			if err := srv.dataRouter.Route(ctx, peer.ID, tc.label, raw); err != nil {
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
	srv, _, peer, inj := newBinaryInputTestServer(t)
	ctx := context.Background()

	// Bare JSON InputEvent on the unordered channel.
	bare, err := json.Marshal(protocol.InputEvent{Kind: protocol.InputMouseMove, X: 0.1, Y: 0.2})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := srv.dataRouter.Route(ctx, peer.ID, rtc.ChannelInput, bare); err != nil {
		t.Fatalf("Route bare JSON failed: %v", err)
	}

	// Wrapped reliable JSON control message on the ordered channel.
	wrapped, err := json.Marshal(protocol.ControlMessage{
		Kind:  "input_reliable",
		Input: &protocol.InputEvent{Kind: protocol.InputKeyUp, HIDCode: 4},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := srv.dataRouter.Route(ctx, peer.ID, rtc.ChannelControl, wrapped); err != nil {
		t.Fatalf("Route wrapped JSON failed: %v", err)
	}

	events, _ := inj.snapshot()
	if len(events) != 2 {
		t.Fatalf("injected %d events, want 2", len(events))
	}
	if events[0].Kind != protocol.InputMouseMove || events[1].Kind != protocol.InputKeyUp {
		t.Fatalf("unexpected events: %+v", events)
	}
}

func TestBinaryInputFramesHonorPermissionGuard(t *testing.T) {
	srv, _, peer, inj := newBinaryInputTestServer(t)
	ctx := context.Background()

	srv.inputGuard.Revoke(peer.ID)

	raw, err := protocol.EncodeInputBinary(protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: 4})
	if err != nil {
		t.Fatalf("EncodeInputBinary: %v", err)
	}
	if err := srv.dataRouter.Route(ctx, peer.ID, rtc.ChannelControl, raw); err == nil {
		t.Fatal("expected a permission error for a revoked peer")
	}
	events, _ := inj.snapshot()
	if len(events) != 0 {
		t.Fatalf("revoked peer injected %d events, want 0", len(events))
	}
}

func TestMalformedBinaryInputFramesAreRejected(t *testing.T) {
	srv, _, peer, inj := newBinaryInputTestServer(t)
	ctx := context.Background()

	payloads := [][]byte{
		{0x01, 0, 0, 0},           // truncated mouse_move
		{0x02, 0, 99, 0, 0, 0, 0}, // unknown button code
		{0x05, 0, 0, 0, 0},        // zero HID code
	}
	for _, payload := range payloads {
		if err := srv.dataRouter.Route(ctx, peer.ID, rtc.ChannelControl, payload); err == nil {
			t.Fatalf("expected %x to be rejected", payload)
		}
	}
	events, _ := inj.snapshot()
	if len(events) != 0 {
		t.Fatalf("malformed frames injected %d events, want 0", len(events))
	}
}
