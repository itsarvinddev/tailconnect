package signaling

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

func newICEServer(t *testing.T, ice rtc.ICEConfig) (*Server, protocol.Room) {
	t.Helper()
	srv := NewServer(ServerConfig{
		Version: "0.1.0-test",
		Manager: NewManager(ManagerConfig{HostName: "ice-host"}),
		Node:    nodeReturning(malloryLogin),
		ICE:     ice,
	})
	t.Cleanup(func() { _ = srv.Close() })

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "ICE Room",
		Mode:  protocol.RoomModeGuestFunnel,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	return srv, room
}

func getICE(srv *Server, query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/ice"+query, nil)
	req.RemoteAddr = "100.64.0.9:44321"
	rec := httptest.NewRecorder()
	srv.PeerHandler(srv).ServeHTTP(rec, req)
	return rec
}

func TestICEServersEndpointReturnsConfiguredServers(t *testing.T) {
	srv, room := newICEServer(t, rtc.ICEConfig{
		STUNURLs:     []string{"stun:stun.example:3478"},
		TURNURLs:     []string{"turn:relay.example:3478"},
		TURNUsername: "tailconnect",
		TURNCred:     "s3cret",
	})

	rec := getICE(srv, "?room="+room.ID+"&token="+room.Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ice = %d (%s), want 200", rec.Code, rec.Body.String())
	}

	var body protocol.ICEServersResponse
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.ICEServers) != 2 {
		t.Fatalf("expected STUN + TURN entries, got %+v", body.ICEServers)
	}
	if body.ICEServers[0].URLs[0] != "stun:stun.example:3478" {
		t.Fatalf("unexpected STUN entry: %+v", body.ICEServers[0])
	}
	turn := body.ICEServers[1]
	if turn.URLs[0] != "turn:relay.example:3478" || turn.Username != "tailconnect" || turn.Credential != "s3cret" {
		t.Fatalf("unexpected TURN entry: %+v", turn)
	}
}

func TestICEServersEndpointIsGuestSafeButTokenGated(t *testing.T) {
	srv, room := newICEServer(t, rtc.ICEConfig{STUNURLs: []string{"stun:stun.example:3478"}})

	if rec := getICE(srv, "?room="+room.ID+"&token="+room.Token); rec.Code != http.StatusOK {
		t.Fatalf("peer with a valid room token = %d, want 200", rec.Code)
	}

	if rec := getICE(srv, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing credentials = %d, want 400", rec.Code)
	}
	if rec := getICE(srv, "?room="+room.ID+"&token=wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token = %d, want 401", rec.Code)
	}
	if rec := getICE(srv, "?room=rm_missing&token="+room.Token); rec.Code == http.StatusOK {
		t.Fatal("unknown room must not return ICE servers")
	}
}

func TestICEServersEndpointHonoursDisabledSTUN(t *testing.T) {
	srv, room := newICEServer(t, rtc.ICEConfig{})

	rec := getICE(srv, "?room="+room.ID+"&token="+room.Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ice = %d, want 200", rec.Code)
	}
	var body protocol.ICEServersResponse
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.ICEServers) != 0 {
		t.Fatalf("expected an empty server list, got %+v", body.ICEServers)
	}
}

func TestICEServersEndpointRejectsClosedRooms(t *testing.T) {
	srv, room := newICEServer(t, rtc.ICEConfig{STUNURLs: []string{"stun:stun.example:3478"}})
	if _, err := srv.manager.CloseRoom(room.ID); err != nil {
		t.Fatalf("CloseRoom: %v", err)
	}

	if rec := getICE(srv, "?room="+room.ID+"&token="+room.Token); rec.Code == http.StatusOK {
		t.Fatal("closed room must not return ICE servers")
	}
}

func TestPrivateRoomOmitsPublicICEServers(t *testing.T) {
	srv, room := newICEServer(t, rtc.ICEConfig{
		STUNURLs: []string{"stun:stun.example:3478"},
		TURNURLs: []string{"turn:relay.example:3478"},
	})
	if _, err := srv.manager.SetRoomMode(room.ID, protocol.RoomModePrivateTailnet); err != nil {
		t.Fatal(err)
	}
	rec := getICE(srv, "?room="+room.ID+"&token="+room.Token)
	var body protocol.ICEServersResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || len(body.ICEServers) != 0 {
		t.Fatalf("private ICE response: %d %s", rec.Code, rec.Body)
	}
}
