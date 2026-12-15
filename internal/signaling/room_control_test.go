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

	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/overlay"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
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
		{http.MethodGet, "/api/local/clipboard/read"},
		{http.MethodPost, "/api/local/clipboard/write"},
		{http.MethodGet, "/api/local/overlay/status"},
		{http.MethodPost, "/api/local/overlay/hud"},
		{http.MethodPost, "/api/local/overlay/annotation"},
		{http.MethodPost, "/api/local/overlay/cursor"},
		{http.MethodPost, "/api/local/overlay/clear"},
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
	conn, _, err := websocket.Dial(ctx, wsBase+"/api/rooms/"+room.ID+"/ws?participant_id="+rtc.PeerScreenPublisherPrefix+pending.ID+"&token="+room.Token+sessionQuery(t, srv, room.ID, pending.ID), &websocket.DialOptions{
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

type recordingOverlayDriver struct {
	mu          sync.Mutex
	hudActive   bool
	hudPaused   bool
	controllers []string
	direct      bool
	clears      int
	annotations []protocol.AnnotationEvent
	cursors     []protocol.RemoteCursorEvent
	onAction    func(string)
}

func (d *recordingOverlayDriver) SetCallbacks(func(), func()) {}
func (d *recordingOverlayDriver) SetActionCallback(fn func(string)) {
	d.mu.Lock()
	d.onAction = fn
	d.mu.Unlock()
}
func (d *recordingOverlayDriver) triggerAction(action string) {
	d.mu.Lock()
	fn := d.onAction
	d.mu.Unlock()
	if fn != nil {
		fn(action)
	}
}
func (d *recordingOverlayDriver) Send(cmd overlay.Command) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch cmd.Kind {
	case "hud":
		d.hudActive = cmd.Active
		d.hudPaused = cmd.Paused
		d.controllers = append([]string(nil), cmd.Controllers...)
		d.direct = cmd.DirectRemote
	case "clear":
		d.clears++
	case "annotation":
		if cmd.Annotation != nil {
			d.annotations = append(d.annotations, *cmd.Annotation)
		}
	case "cursor":
		if cmd.Cursor != nil {
			d.cursors = append(d.cursors, *cmd.Cursor)
		}
	}
}
func (d *recordingOverlayDriver) Close() error { return nil }

func TestOptionalJoinCodeAndRoomInfoEndpoint(t *testing.T) {
	srv := NewServer(ServerConfig{
		Manager:   NewManager(ManagerConfig{HostName: "Arvind MacBook"}),
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	// Create room with RequirePIN = false.
	reqCreate := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"title":"No Code Meet","require_pin":false}`))
	recCreate := httptest.NewRecorder()
	srv.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", recCreate.Code, recCreate.Body.String())
	}
	var created protocol.CreateRoomResponse
	if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create room: %v", err)
	}
	if created.Room.RequirePIN {
		t.Fatalf("expected RequirePIN=false, got true")
	}
	if strings.Contains(created.Room.Participants[0].DisplayName, "(Host)") {
		t.Fatalf("expected clean host DisplayName without (Host) suffix, got %q", created.Room.Participants[0].DisplayName)
	}

	// GET /api/rooms/{id}/info reports require_pin=false and host_name cleanly.
	reqInfo := httptest.NewRequest(http.MethodGet, "/api/rooms/"+created.Room.ID+"/info?token="+created.Room.Token, nil)
	recInfo := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(recInfo, reqInfo)
	if recInfo.Code != http.StatusOK {
		t.Fatalf("expected 200 on /info, got %d: %s", recInfo.Code, recInfo.Body.String())
	}
	var info protocol.RoomInfoResponse
	if err := json.Unmarshal(recInfo.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode room info: %v", err)
	}
	if info.RequirePIN {
		t.Fatalf("expected info.RequirePIN=false")
	}
	if info.HostName != "Arvind MacBook" {
		t.Fatalf("expected info.HostName='Arvind MacBook', got %q", info.HostName)
	}

	// Joining with empty PIN succeeds when RequirePIN is false.
	reqJoin := httptest.NewRequest(http.MethodPost, "/api/rooms/"+created.Room.ID+"/join",
		strings.NewReader(`{"token":"`+created.Room.Token+`","display_name":"Guest Bob","role":"guest"}`))
	recJoin := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(recJoin, reqJoin)
	if recJoin.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted without PIN, got %d: %s", recJoin.Code, recJoin.Body.String())
	}

	// Host toggles RequirePIN ON live via PATCH /api/rooms/{id}/settings.
	reqPatch := httptest.NewRequest(http.MethodPatch, "/api/rooms/"+created.Room.ID+"/settings",
		strings.NewReader(`{"require_pin":true}`))
	recPatch := httptest.NewRecorder()
	srv.ServeHTTP(recPatch, reqPatch)
	if recPatch.Code != http.StatusOK {
		t.Fatalf("expected 200 on PATCH settings, got %d: %s", recPatch.Code, recPatch.Body.String())
	}

	// Now joining without PIN MUST be rejected with 403 Forbidden.
	reqJoin2 := httptest.NewRequest(http.MethodPost, "/api/rooms/"+created.Room.ID+"/join",
		strings.NewReader(`{"token":"`+created.Room.Token+`","display_name":"Guest Eve","role":"guest"}`))
	recJoin2 := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(recJoin2, reqJoin2)
	if recJoin2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden after enabling RequirePIN, got %d: %s", recJoin2.Code, recJoin2.Body.String())
	}
}

func TestDirectRemoteAccessAndOverlayHUD(t *testing.T) {
	inj := &recordingLocalInjector{}
	drv := &recordingOverlayDriver{}
	ov := overlay.NewManager(drv)
	defer func() { _ = ov.Close() }()

	srv := NewServer(ServerConfig{
		Manager:   NewManager(ManagerConfig{HostName: "Arvind Linux"}),
		Injector:  inj,
		Overlay:   ov,
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	// Loopback caller (owner) can start Direct Remote Access without joining a meeting.
	req := httptest.NewRequest(http.MethodPost, "/api/direct-remote-access",
		strings.NewReader(`{"display_name":"Arvind MacBook"}`))
	req.RemoteAddr = "127.0.0.1:54321"
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/direct-remote-access, got %d: %s", rec.Code, rec.Body.String())
	}
	var res protocol.JoinRoomResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode direct remote response: %v", err)
	}
	if !res.DirectRemote || !res.Participant.InputGranted || res.Participant.ApprovalState != protocol.ApprovalApproved {
		t.Fatalf("expected auto-approved direct remote with input granted, got %+v", res)
	}
	if !srv.inputGuard.CanInject(res.Participant.ID) {
		t.Fatalf("expected inputGuard grant for direct remote participant")
	}
	drv.mu.Lock()
	hudActive := drv.hudActive
	hudDirect := drv.direct
	drv.mu.Unlock()
	if !hudActive || !hudDirect {
		t.Fatalf("expected floating overlay HUD active with direct_remote=true, got active=%v direct=%v", hudActive, hudDirect)
	}

	// Disconnect tears down the direct room and hides the floating HUD.
	reqDisc := httptest.NewRequest(http.MethodPost,
		"/api/rooms/"+res.RoomID+"/direct-disconnect?participant_id="+res.Participant.ID+"&token="+res.Token+"&session_token="+res.SessionToken, nil)
	recDisc := httptest.NewRecorder()
	srv.ServeHTTP(recDisc, reqDisc)
	if recDisc.Code != http.StatusOK {
		t.Fatalf("expected 200 on direct-disconnect, got %d: %s", recDisc.Code, recDisc.Body.String())
	}
	drv.mu.Lock()
	hudAfter := drv.hudActive
	drv.mu.Unlock()
	if hudAfter {
		t.Fatalf("expected floating overlay HUD hidden after direct-disconnect")
	}
}

func TestDualCursorAndHostOverlayAnnotationsAndMediaState(t *testing.T) {
	inj := &recordingLocalInjector{}
	drv := &recordingOverlayDriver{}
	ov := overlay.NewManager(drv)
	defer func() { _ = ov.Close() }()

	srv := NewServer(ServerConfig{
		Manager:   NewManager(ManagerConfig{HostName: "Arvind Studio"}),
		Injector:  inj,
		Overlay:   ov,
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Collab Meet",
		Mode:  protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	peer, err := srv.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "Priya",
		Role:        protocol.RolePeer,
	}, "priya@example.com")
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
	ctx := context.Background()
	srv.setRoomScreenShare(ctx, room.ID, hostParticipantID, true, true)

	// 1. Camera-off media_state updates authoritative room state immediately.
	srv.setPeerMediaState(ctx, room.ID, peer.ID, true, true)
	snap := srv.snapshotRoomShareState(room.ID)
	var peerMember *protocol.MeetParticipant
	for i := range snap.Members {
		if snap.Members[i].ID == peer.ID {
			peerMember = &snap.Members[i]
		}
	}
	if peerMember == nil || !peerMember.CamOn || !peerMember.MicOn {
		t.Fatalf("expected CamOn=true MicOn=true, got %+v", peerMember)
	}
	srv.setPeerMediaState(ctx, room.ID, peer.ID, true, false)
	snap = srv.snapshotRoomShareState(room.ID)
	for i := range snap.Members {
		if snap.Members[i].ID == peer.ID && snap.Members[i].CamOn {
			t.Fatalf("expected CamOn=false after camera off, got %+v", snap.Members[i])
		}
	}

	// 2a. Single-user remote control (main user NOT moving mouse):
	// MUST move hardware OS cursor directly and MUST NOT display any virtual cursor!
	if err := srv.handlePeerInputEvent(ctx, room.ID, peer.ID, protocol.InputEvent{
		Kind: protocol.InputMouseMove,
		X:    0.20,
		Y:    0.30,
	}); err != nil {
		t.Fatalf("handlePeerInputEvent (single cursor) failed: %v", err)
	}
	eventsBefore, _ := inj.snapshot()
	if len(eventsBefore) != 1 {
		t.Fatalf("expected 1 OS mouse_move injection when only remote user moves mouse, got %d", len(eventsBefore))
	}
	drv.mu.Lock()
	cursorCountSingle := len(drv.cursors)
	drv.mu.Unlock()
	if cursorCountSingle != 0 {
		t.Fatalf("expected 0 virtual cursors when only remote user moves mouse, got %d", cursorCountSingle)
	}

	// 2b. Simultaneous dual cursor: while host local mouse is active, remote mouse_move updates
	// the named virtual overlay cursor WITHOUT yanking the OS cursor via injector.
	ov.NotifyLocalMouseActivity()
	if err := srv.handlePeerInputEvent(ctx, room.ID, peer.ID, protocol.InputEvent{
		Kind: protocol.InputMouseMove,
		X:    0.65,
		Y:    0.35,
	}); err != nil {
		t.Fatalf("handlePeerInputEvent failed: %v", err)
	}
	events, _ := inj.snapshot()
	if len(events) != 1 {
		t.Fatalf("expected no additional OS mouse_move injections while main user mouse is active, got %d", len(events))
	}
	drv.mu.Lock()
	cursorCount := len(drv.cursors)
	var lastCur protocol.RemoteCursorEvent
	if cursorCount > 0 {
		lastCur = drv.cursors[cursorCount-1]
	}
	drv.mu.Unlock()
	if cursorCount == 0 || !lastCur.DualMode || !lastCur.Visible || lastCur.ActorName != "Priya" {
		t.Fatalf("expected named dual-mode overlay cursor for Priya, got count=%d cursor=%+v", cursorCount, lastCur)
	}

	// 3. Collaborative laser/pen annotations reach the host's native physical overlay.
	if err := srv.handleAndBroadcastAnnotation(ctx, room.ID, peer.ID, protocol.AnnotationEvent{
		Kind: protocol.AnnotationLaser,
		X:    0.42,
		Y:    0.58,
	}); err != nil {
		t.Fatalf("handleAndBroadcastAnnotation failed: %v", err)
	}
	drv.mu.Lock()
	annCount := len(drv.annotations)
	var lastAnn protocol.AnnotationEvent
	if annCount > 0 {
		lastAnn = drv.annotations[annCount-1]
	}
	drv.mu.Unlock()
	if annCount == 0 || lastAnn.ActorName != "Priya" || lastAnn.Kind != protocol.AnnotationLaser {
		t.Fatalf("expected Priya laser annotation on host overlay, got count=%d ann=%+v", annCount, lastAnn)
	}
}

func TestIsCurrentMachinePeerDetection(t *testing.T) {
	st := tailnet.NodeStatus{
		MagicDNSName: "tailassist-1.tailabc123.ts.net",
		TailnetIPs:   []string{"100.64.1.53"},
	}
	localIPs := map[string]struct{}{
		"100.64.5.122": {},
		"192.168.1.50":   {},
	}
	osHostNorm := normalizeMachineLabel("Arvind-Z690-AORUS-ULTRA")

	// System Tailscale daemon on the SAME Linux computer matches via local interface IP.
	sameByIP := tailnet.PeerInfo{
		HostName:   "Arvind-Z690-AORUS-ULTRA",
		DNSName:    "workstation-linux.tailabc123.ts.net",
		OS:         "linux",
		TailnetIPs: []string{"100.64.5.122"},
	}
	if !isCurrentMachinePeer(sameByIP, st, localIPs, osHostNorm) {
		t.Fatal("expected current machine system Tailscale peer to be detected as current machine")
	}

	// Remote MacBook on the same Tailscale account MUST NOT be marked as current machine.
	remoteMac := tailnet.PeerInfo{
		HostName:   "tailassist",
		DNSName:    "tailassist-2.tailabc123.ts.net",
		OS:         "macos",
		TailnetIPs: []string{"100.64.4.51"},
	}
	if isCurrentMachinePeer(remoteMac, st, localIPs, osHostNorm) {
		t.Fatal("expected remote MacBook peer not to be detected as current machine")
	}
}

func TestLeaveRoomUpdatesMembersAndRevokesInput(t *testing.T) {
	inj := &recordingLocalInjector{}
	srv := NewServer(ServerConfig{
		Manager:   NewManager(ManagerConfig{HostName: "Arvind MacBook"}),
		Injector:  inj,
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Sync Leave Meet",
		Mode:  protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	peer, err := srv.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "Guest Sam",
		Role:        protocol.RolePeer,
	}, "sam@example.com")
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

	if snap := srv.snapshotRoomShareState(room.ID); snap == nil || len(snap.Members) != 2 {
		t.Fatalf("expected 2 members before leave, got %+v", snap)
	}

	// Wrong token is rejected.
	badReq := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/leave?participant_id="+peer.ID+"&token=wrong", nil)
	badRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid leave token, got %d", badRec.Code)
	}

	// Impersonating p_host from a non-host remote IP is rejected with 403.
	spoofHostReq := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/leave?participant_id="+hostParticipantID+"&token="+room.Token, nil)
	spoofHostReq.RemoteAddr = "198.51.100.99:41000"
	spoofHostRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(spoofHostRec, spoofHostReq)
	if spoofHostRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when non-host impersonates p_host on leave, got %d: %s", spoofHostRec.Code, spoofHostRec.Body.String())
	}

	// Host leave via participant leave endpoint (from loopback host) is a safe no-op returning left=false.
	hostReq := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/leave?participant_id="+hostParticipantID+"&token="+room.Token, nil)
	hostReq.RemoteAddr = "127.0.0.1:41001"
	hostRec := httptest.NewRecorder()
	srv.ServeHTTP(hostRec, hostReq)
	if hostRec.Code != http.StatusOK || !strings.Contains(hostRec.Body.String(), `"left":false`) {
		t.Fatalf("expected 200 with left=false when host calls participant leave, got %d: %s", hostRec.Code, hostRec.Body.String())
	}

	// Valid participant leave via GuestHandler removes member and revokes input immediately.
	leaveReq := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/leave?participant_id="+peer.ID+"&token="+room.Token, nil)
	leaveRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(leaveRec, leaveReq)
	if leaveRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid leave, got %d: %s", leaveRec.Code, leaveRec.Body.String())
	}

	snap := srv.snapshotRoomShareState(room.ID)
	if snap == nil || len(snap.Members) != 1 || snap.Members[0].ID != hostParticipantID {
		t.Fatalf("expected only host remaining after leave, got %+v", snap)
	}
	if srv.inputGuard.CanInject(peer.ID) {
		t.Fatal("expected input grant to be revoked after participant leaves")
	}
	if _, released := inj.snapshot(); released == 0 {
		t.Fatal("expected ReleaseAll to be called when controlling participant leaves")
	}
}

func TestHostCloseRoomDeliversRoomClosedEnvelope(t *testing.T) {
	srv := NewServer(ServerConfig{
		Manager:   NewManager(ManagerConfig{HostName: "Arvind Studio"}),
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Auto Close Meet",
		Mode:  protocol.RoomModePrivateTailnet,
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	peer, err := srv.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "Remote Guest",
		Role:        protocol.RolePeer,
	}, "guest@example.com")
	if err != nil {
		t.Fatalf("RequestJoin failed: %v", err)
	}
	if _, err := srv.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{
		ParticipantID: peer.ID,
		GrantInput:    false,
	}); err != nil {
		t.Fatalf("ApproveParticipant failed: %v", err)
	}

	ts := httptest.NewServer(srv)
	defer ts.Close()
	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsBase+"/api/rooms/"+room.ID+"/ws?participant_id="+peer.ID+"&token="+room.Token+sessionQuery(t, srv, room.ID, peer.ID), &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {ts.URL}},
	})
	if err != nil {
		t.Fatalf("dial participant ws failed: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	// Drain initial approval_update envelope.
	var first protocol.SignalEnvelope
	if err := wsjson.Read(ctx, conn, &first); err != nil {
		t.Fatalf("read initial envelope failed: %v", err)
	}

	// Host closes the room via DELETE /api/rooms/{id}.
	closeReq := httptest.NewRequest(http.MethodDelete, "/api/rooms/"+room.ID, nil)
	closeRec := httptest.NewRecorder()
	srv.ServeHTTP(closeRec, closeReq)
	if closeRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on DELETE room, got %d: %s", closeRec.Code, closeRec.Body.String())
	}

	// Participant receives room_closed notification before WS closes.
	gotClosed := false
	for i := 0; i < 6; i++ {
		var env protocol.SignalEnvelope
		if err := wsjson.Read(ctx, conn, &env); err != nil {
			break
		}
		if env.Type == protocol.SignalApprovalUpdate {
			var payload map[string]any
			if json.Unmarshal(env.Payload, &payload) == nil {
				if closed, ok := payload["room_closed"].(bool); ok && closed {
					gotClosed = true
					break
				}
			}
		}
	}
	if !gotClosed {
		t.Fatal("expected joined participant to receive room_closed=true envelope when host closes room")
	}
}

func TestOverlayHUDActionsAndHealthMachineName(t *testing.T) {
	inj := &recordingLocalInjector{}
	drv := &recordingOverlayDriver{}
	ov := overlay.NewManager(drv)
	defer func() { _ = ov.Close() }()

	srv := NewServer(ServerConfig{
		Manager:   NewManager(ManagerConfig{HostName: "Arvind Linux"}),
		Injector:  inj,
		Overlay:   ov,
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	// 1. /api/health returns a populated machine_name.
	hReq := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	hRec := httptest.NewRecorder()
	srv.ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/health, got %d", hRec.Code)
	}
	var health protocol.HealthResponse
	if err := json.Unmarshal(hRec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if strings.TrimSpace(health.MachineName) == "" {
		t.Fatalf("expected non-empty machine_name in /api/health, got %+v", health)
	}

	// 2. Start direct remote access, pause via HUD button, verify input is blocked, then resume.
	req := httptest.NewRequest(http.MethodPost, "/api/direct-remote-access",
		strings.NewReader(`{"display_name":"Arvind MacBook"}`))
	req.RemoteAddr = "127.0.0.1:54321"
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("direct remote access failed: %d %s", rec.Code, rec.Body.String())
	}
	var res protocol.JoinRoomResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode direct remote response: %v", err)
	}

	waitFor := func(cond func() bool) bool {
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return cond()
	}

	drv.triggerAction("pause_control")
	if !waitFor(ov.IsPaused) {
		t.Fatal("expected overlay to enter paused state after pause_control HUD action")
	}
	drv.mu.Lock()
	pausedFlag := drv.hudPaused
	drv.mu.Unlock()
	if !pausedFlag {
		t.Fatal("expected HUD command to reflect paused=true")
	}
	ctx := context.Background()
	if err := srv.handlePeerInputEvent(ctx, res.RoomID, res.Participant.ID, protocol.InputEvent{
		Kind: protocol.InputMouseMove,
		X:    0.5,
		Y:    0.5,
	}); err != nil {
		t.Fatalf("paused handlePeerInputEvent returned unexpected error: %v", err)
	}
	if events, _ := inj.snapshot(); len(events) != 0 {
		t.Fatalf("expected 0 injected events while HUD paused, got %d", len(events))
	}

	// Clear annotations action clears overlay via AnnotationClear event.
	drv.triggerAction("clear_annotations")
	if !waitFor(func() bool {
		drv.mu.Lock()
		defer drv.mu.Unlock()
		for _, a := range drv.annotations {
			if a.Kind == protocol.AnnotationClear {
				return true
			}
		}
		return drv.clears > 0
	}) {
		t.Fatal("expected clear_annotations HUD action to dispatch clear annotation to overlay")
	}

	// Resume via HUD pause_control toggle and verify input flows again.
	drv.triggerAction("pause_control")
	if !waitFor(func() bool { return !ov.IsPaused() }) {
		t.Fatal("expected overlay pause to toggle off on second pause_control action")
	}
	if err := srv.handlePeerInputEvent(ctx, res.RoomID, res.Participant.ID, protocol.InputEvent{
		Kind: protocol.InputMouseMove,
		X:    0.5,
		Y:    0.5,
	}); err != nil {
		t.Fatalf("resumed handlePeerInputEvent failed: %v", err)
	}
	if events, _ := inj.snapshot(); len(events) != 1 {
		t.Fatalf("expected 1 injected event after resuming HUD pause, got %d", len(events))
	}

	// 3. Default cursor visibility is hidden (false) while remotely controlled,
	//    respects explicit override (true), and returns to visible (true) once revoked.
	if srv.desiredHostShowCursor() {
		t.Fatal("expected host main cursor hidden by default while a remote user is controlling")
	}
	wantTrue := true
	srv.captureMu.Lock()
	srv.hostCursorOverride = &wantTrue
	srv.captureMu.Unlock()
	if !srv.desiredHostShowCursor() {
		t.Fatal("expected explicit hostCursorOverride=true to show host main cursor")
	}
	srv.inputGuard.Revoke(res.Participant.ID)
	srv.syncHostOverlayHUD()
	if !srv.desiredHostShowCursor() {
		t.Fatal("expected host main cursor visible again after remote control ends")
	}
}

func TestCloseLastRoomStopsActiveCapture(t *testing.T) {
	capFake := &fakeCapturer{}
	srv := NewServer(ServerConfig{
		Version:   "0.1.0-test",
		Manager:   NewManager(ManagerConfig{HostName: "cleanup-host"}),
		Node:      nodeReturning(ownerLogin),
		Capturer:  capFake,
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	// Create room and start native capture.
	createReq := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"title":"Cleanup Test"}`))
	createReq.RemoteAddr = "127.0.0.1:50001"
	createRec := httptest.NewRecorder()
	srv.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create room failed: %d %s", createRec.Code, createRec.Body.String())
	}
	var created protocol.CreateRoomResponse
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode room: %v", err)
	}
	if err := srv.startCapture(protocol.StartCaptureRequest{
		DisplayID:   "display-0",
		TargetFPS:   30,
		BitrateKbps: 6000,
	}, false); err != nil {
		t.Fatalf("startCapture: %v", err)
	}
	if !capFake.IsRunning() {
		t.Fatal("expected capture running before closing room")
	}

	// Closing the last active room must automatically stop native capture.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/rooms/"+created.Room.ID, nil)
	delReq.RemoteAddr = "127.0.0.1:50001"
	delRec := httptest.NewRecorder()
	srv.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("close room failed: %d %s", delRec.Code, delRec.Body.String())
	}
	if capFake.IsRunning() {
		t.Fatal("expected native capture to stop automatically when last room closes")
	}
}
