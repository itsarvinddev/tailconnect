package signaling

import (
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

func TestApplyRoomTransportPolicyScopesTailnetEnforcement(t *testing.T) {
	node := nodeReturning(ownerLogin)
	node.status.FunnelActive = true
	srv := NewServer(ServerConfig{
		Node:      node,
		Manager:   NewManager(ManagerConfig{HostName: "HostMac"}),
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	cases := []struct {
		name string
		mode protocol.RoomMode
		want bool
	}{
		{name: "private tailnet rooms stay on the tunnel", mode: protocol.RoomModePrivateTailnet, want: true},
		{name: "guest funnel rooms keep public candidates", mode: protocol.RoomModeGuestFunnel, want: false},
		{name: "direct network rooms retain LAN and VPN candidates", mode: protocol.RoomModeDirectNetwork, want: false},
		{name: "tailcat P2P rooms retain local TURN and direct candidates", mode: protocol.RoomModeTailcat, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
				Title: tc.name,
				Mode:  tc.mode,
			})
			if err != nil {
				t.Fatalf("CreateRoom: %v", err)
			}
			srv.applyRoomTransportPolicy(room.ID)
			if got := srv.rtc.RoomTailnetOnly(room.ID); got != tc.want {
				t.Fatalf("RoomTailnetOnly(%s) = %v, want %v", tc.mode, got, tc.want)
			}
		})
	}
}

func TestApplyRoomTransportPolicyIgnoresUnknownRooms(t *testing.T) {
	srv := NewServer(ServerConfig{
		Manager:   NewManager(ManagerConfig{HostName: "HostMac"}),
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	srv.applyRoomTransportPolicy("rm_missing")
	if srv.rtc.RoomTailnetOnly("rm_missing") {
		t.Fatal("an unknown room must not gain a tailnet-only policy")
	}
	srv.applyRoomTransportPolicy("")
}
