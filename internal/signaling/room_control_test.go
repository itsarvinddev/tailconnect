package signaling

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
)

type recordingLocalInjector struct {
	mu       sync.Mutex
	events   []protocol.InputEvent
	released int
}

func (r *recordingLocalInjector) BackendName() string {
	return "test-recording-injector"
}

func (r *recordingLocalInjector) Inject(_ context.Context, ev protocol.InputEvent) error {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
	return nil
}

func (r *recordingLocalInjector) ReleaseAll(_ context.Context) error {
	r.mu.Lock()
	r.released++
	r.mu.Unlock()
	return nil
}

func (r *recordingLocalInjector) snapshot() (events []protocol.InputEvent, released int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]protocol.InputEvent(nil), r.events...), r.released
}

func TestBidirectionalRoomShareAndPeerControlState(t *testing.T) {
	inj := &recordingLocalInjector{}
	srv := NewServer(ServerConfig{
		Manager:   NewManager(ManagerConfig{HostName: "HostMac"}),
		Injector:  inj,
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Team Meet",
		Mode:  protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	peerB, err := srv.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "LinuxPeer",
		Role:        protocol.RolePeer,
	}, "peer-b@example.com")
	if err != nil {
		t.Fatalf("RequestJoin failed: %v", err)
	}
	if _, err := srv.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{
		ParticipantID: peerB.ID,
		GrantInput:    false,
	}); err != nil {
		t.Fatalf("ApproveParticipant failed: %v", err)
	}

	// Default Meet-first room state: both members visible, no active sharer, no control grants.
	snap := srv.snapshotRoomShareState(room.ID)
	if snap == nil {
		t.Fatal("expected non-nil room share snapshot")
	}
	if snap.ActiveSharerID != "" {
		t.Fatalf("expected empty initial ActiveSharerID, got %q", snap.ActiveSharerID)
	}
	if len(snap.Members) != 2 {
		t.Fatalf("expected 2 approved members (host + peerB), got %d", len(snap.Members))
	}

	// Peer B starts sharing their screen with remote control capability enabled.
	ctx := context.Background()
	srv.setRoomScreenShare(ctx, room.ID, peerB.ID, true, true)
	snap = srv.snapshotRoomShareState(room.ID)
	if snap.ActiveSharerID != peerB.ID || !snap.ActiveSharerCanControl {
		t.Fatalf("expected peerB active sharer with control ready, got %+v", snap)
	}

	// Host cannot inject into Peer B before Peer B explicitly grants control.
	if srv.canControlPeer(room.ID, peerB.ID, hostParticipantID) {
		t.Fatal("host must not be allowed to control peerB before peerB grants control")
	}

	// Peer B grants remote control to Host (p_host).
	if err := srv.setPeerControlGrant(ctx, room.ID, peerB.ID, hostParticipantID, true); err != nil {
		t.Fatalf("setPeerControlGrant(peerB -> p_host) failed: %v", err)
	}
	if !srv.canControlPeer(room.ID, peerB.ID, hostParticipantID) {
		t.Fatal("expected host to have control of peerB after grant")
	}
	// Self-control is always rejected.
	if err := srv.setPeerControlGrant(ctx, room.ID, peerB.ID, peerB.ID, true); err == nil {
		t.Fatal("expected self-control grant to fail")
	}

	// Unauthorized peer input from host after Peer B stops sharing is rejected & grant is revoked.
	srv.setRoomScreenShare(ctx, room.ID, peerB.ID, false, false)
	if srv.canControlPeer(room.ID, peerB.ID, hostParticipantID) {
		t.Fatal("stopping screen share must immediately revoke all control grants for that sharer")
	}
	if err := srv.handleBidirectionalInput(ctx, room.ID, rtc.HostMeetPeerID, protocol.InputEvent{
		Kind:     protocol.InputMouseMove,
		TargetID: peerB.ID,
		X:        0.5,
		Y:        0.5,
	}, false); err != input.ErrPermissionDenied {
		t.Fatalf("expected ErrPermissionDenied after share stop, got %v", err)
	}

	// Now Host shares screen and grants control to Peer B (B -> A direction).
	srv.setRoomScreenShare(ctx, room.ID, hostParticipantID, true, true)
	if err := srv.setPeerControlGrant(ctx, room.ID, hostParticipantID, peerB.ID, true); err != nil {
		t.Fatalf("setPeerControlGrant(p_host -> peerB) failed: %v", err)
	}
	if !srv.inputGuard.CanInject(peerB.ID) {
		t.Fatal("expected host inputGuard grant for peerB")
	}
	if err := srv.handleBidirectionalInput(ctx, room.ID, peerB.ID, protocol.InputEvent{
		Kind:     protocol.InputMouseMove,
		TargetID: hostParticipantID,
		X:        0.25,
		Y:        0.75,
	}, false); err != nil {
		t.Fatalf("expected host input injection to succeed for granted peerB, got %v", err)
	}
	events, _ := inj.snapshot()
	if len(events) != 1 || events[0].Kind != protocol.InputMouseMove {
		t.Fatalf("expected 1 injected mouse_move event on host, got %+v", events)
	}

	// Host stops sharing -> automatically revokes peerB's host control grant and releases keys.
	srv.setRoomScreenShare(ctx, room.ID, hostParticipantID, false, false)
	if srv.inputGuard.CanInject(peerB.ID) {
		t.Fatal("stopping host screen share must immediately revoke host control grant")
	}
	_, released := inj.snapshot()
	if released == 0 {
		t.Fatal("expected ReleaseAll to be invoked when host stopped screen share")
	}
}

func TestLocalMemberEndpointsLoopbackOnlyAndGuestForbidden(t *testing.T) {
	inj := &recordingLocalInjector{}
	srv := NewServer(ServerConfig{
		Manager:   NewManager(ManagerConfig{HostName: "LocalDev"}),
		Injector:  inj,
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	// 1. Public Funnel GuestHandler MUST forbid all /api/local/* endpoints.
	guestHandler := srv.GuestHandler()
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/local/share/status"},
		{http.MethodPost, "/api/local/share/start"},
		{http.MethodPost, "/api/local/share/stop"},
		{http.MethodPost, "/api/local/input/release"},
		{http.MethodGet, "/api/local/input/ws"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader("{}"))
		req.RemoteAddr = "127.0.0.1:54321"
		rec := httptest.NewRecorder()
		guestHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("GuestHandler %s %s expected 403, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// 2. Non-loopback callers MUST be blocked even on the primary Server mux.
	req := httptest.NewRequest(http.MethodPost, "/api/local/input/release", nil)
	req.RemoteAddr = "100.64.0.42:12345"
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback /api/local/input/release expected 403, got %d", rec.Code)
	}

	// 3. Loopback WebSocket /api/local/input/ws injects HID events & calls ReleaseAll on close.
	ts := httptest.NewServer(srv)
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/local/input/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {ts.URL}},
	})
	if err != nil {
		t.Fatalf("dial /api/local/input/ws failed: %v", err)
	}
	if err := wsjson.Write(ctx, conn, protocol.InputEvent{
		Kind: protocol.InputMouseMove,
		X:    0.4,
		Y:    0.6,
	}); err != nil {
		t.Fatalf("write input event failed: %v", err)
	}
	if err := wsjson.Write(ctx, conn, protocol.InputEvent{
		Kind: protocol.InputTypeText,
		Text: "hi",
	}); err != nil {
		t.Fatalf("write type_text event failed: %v", err)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "done")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		events, released := inj.snapshot()
		if len(events) >= 3 && released >= 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	events, released := inj.snapshot()
	t.Fatalf("expected injected mouse_move + type_text keystrokes and ReleaseAll on close, got events=%d released=%d", len(events), released)
}

func TestPeerScreenPublisherWebSocketAuthz(t *testing.T) {
	srv := NewServer(ServerConfig{
		Manager:   NewManager(ManagerConfig{HostName: "RoomHost"}),
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Authz Room",
		Mode:  protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	pending, err := srv.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "PendingPeer",
		Role:        protocol.RolePeer,
	}, "pending@example.com")
	if err != nil {
		t.Fatalf("RequestJoin failed: %v", err)
	}

	ts := httptest.NewServer(srv)
	defer ts.Close()
	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Unapproved participant MUST NOT attach p_share_<id>.
	_, resp, err := websocket.Dial(ctx, wsBase+"/api/rooms/"+room.ID+"/ws?participant_id="+rtc.PeerScreenPublisherPrefix+pending.ID+"&token="+room.Token, nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unapproved p_share_, got err=%v resp=%v", err, resp)
	}

	// Spoofing p_share_p_host MUST be rejected.
	_, resp, err = websocket.Dial(ctx, wsBase+"/api/rooms/"+room.ID+"/ws?participant_id="+rtc.PeerScreenPublisherPrefix+"p_host&token="+room.Token, nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for spoofed p_share_p_host, got err=%v resp=%v", err, resp)
	}

	// Once approved, p_share_<id> connects cleanly.
	if _, err := srv.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{
		ParticipantID: pending.ID,
		GrantInput:    false,
	}); err != nil {
		t.Fatalf("ApproveParticipant failed: %v", err)
	}
	conn, _, err := websocket.Dial(ctx, wsBase+"/api/rooms/"+room.ID+"/ws?participant_id="+rtc.PeerScreenPublisherPrefix+pending.ID+"&token="+room.Token, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {ts.URL}},
	})
	if err != nil {
		t.Fatalf("expected approved p_share_<id> to connect, got %v", err)
	}
	var env protocol.SignalEnvelope
	if err := wsjson.Read(ctx, conn, &env); err != nil {
		t.Fatalf("expected initial approval_update envelope, got %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(env.Payload, &body); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "ok")
}
