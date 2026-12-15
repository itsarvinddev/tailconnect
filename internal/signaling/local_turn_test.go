package signaling

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pion/turn/v5"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

func TestLocalTURNRequiresLiveApprovedParticipant(t *testing.T) {
	s, room := newICEServer(t, rtc.ICEConfig{})
	p, err := s.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{Token: room.Token, PIN: room.PIN, DisplayName: "viewer"}, "")
	if err != nil {
		t.Fatal(err)
	}
	session, err := s.issueParticipantSession(room.ID, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:17447/api/ice", nil)
	req.RemoteAddr = "127.0.0.1:34755"
	req.Header.Set("X-Participant-ID", p.ID)
	req.Header.Set("X-Participant-Session", session)
	local := req.WithContext(context.WithValue(req.Context(), localTURNKey{}, true))
	if _, ok := s.localICEServer(local, room.ID); ok {
		t.Fatal("pending viewer received credentials")
	}
	if _, err = s.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: p.ID}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.localICEServer(req, room.ID); ok {
		t.Fatal("the same handler on another listener issued credentials")
	}
	ice, ok := s.localICEServer(local, room.ID)
	if !ok || len(ice.URLs) != 1 || ice.URLs[0] != "turn:127.0.0.1:17447?transport=tcp" || ice.Credential == session || ice.Credential == "" {
		t.Fatal("invalid loopback credentials or forwarded port")
	}
	auth := &turn.RequestAttributes{Username: ice.Username}
	id, key, valid := s.localTURNAuth(auth)
	if !valid || id != ice.Username || !bytes.Equal(key, turn.GenerateAuthKey(id, funnelTURNRealm, ice.Credential)) {
		t.Fatal("credentials did not authenticate")
	}
	for name, edit := range map[string]func(*http.Request){
		"cross-site": func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"origin":     func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:1234") },
		"remote":     func(r *http.Request) { r.RemoteAddr = "192.0.2.1:34755" },
		"host":       func(r *http.Request) { r.Host = "other.example:17447" },
		"port":       func(r *http.Request) { r.Host = "localhost:65536" },
		"absent":     func(r *http.Request) { r.Header.Del("X-Participant-Session") },
		"invalid":    func(r *http.Request) { r.Header.Set("X-Participant-Session", strings.Repeat("X", 43)) },
		"identity":   func(r *http.Request) { r.Header.Set("X-Participant-ID", "p_host") },
	} {
		r := local.Clone(local.Context())
		edit(r)
		if _, ok := s.localICEServer(r, room.ID); ok {
			t.Errorf("credentials issued for %s", name)
		}
	}
	if _, err = s.manager.SetRoomMode(room.ID, protocol.RoomModePrivateTailnet); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.localTURNAuth(auth); ok {
		t.Fatal("private room accepted relay authentication")
	}
	if _, err = s.manager.SetRoomMode(room.ID, protocol.RoomModeGuestFunnel); err != nil {
		t.Fatal(err)
	}
	if _, err = s.manager.RevokeParticipant(room.ID, protocol.RevokeParticipantRequest{ParticipantID: p.ID}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.localTURNAuth(auth); ok {
		t.Fatal("revoked participant could reauthenticate")
	}
}

func TestDashboardSplitAndShutdown(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	web, relay := splitDashboard(ln)
	defer web.Close()
	dial := func() net.Conn {
		c, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		if err = c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		return c
	}
	idle := dial()
	send := func(dst net.Listener, request string) net.Conn {
		t.Helper()
		client := dial()
		if _, err := io.WriteString(client, request); err != nil {
			t.Fatal(err)
		}
		ch := make(chan net.Conn, 1)
		go func() { conn, _ := dst.Accept(); ch <- conn }()
		select {
		case conn := <-ch:
			if conn == nil {
				t.Fatal("connection lost")
			}
			t.Cleanup(func() { _ = conn.Close() })
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			buf := make([]byte, len(request))
			if _, err := io.ReadFull(conn, buf[:3]); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(conn, buf[3:]); err != nil || string(buf) != request {
				t.Fatalf("prefix was lost: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("idle client blocked classification")
		}
		return client
	}
	send(web, "GET /api/health HTTP/1.1\r\n\r\n")
	turnClient := send(relay, "\x00\x03\x00\x00\x21\x12\xa4\x42abcdefghijkl")
	if err = web.Close(); err != nil {
		t.Fatal(err)
	}
	for _, client := range []net.Conn{idle, turnClient} {
		_, err := client.Read(make([]byte, 1))
		if e, ok := err.(net.Error); err == nil || (ok && e.Timeout()) {
			t.Fatalf("connection leaked on shutdown: %v", err)
		}
	}
}
