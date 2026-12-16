package signaling

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

func TestWebSocketSignalingApprovalRoutingReconnectAndAudit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	store, err := storage.OpenSQLite(ctx, ":memory:")
	if err != nil {
		t.Fatalf("OpenSQLite(:memory:) failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	mgr := NewManager(ManagerConfig{HostName: "ws-host"})
	srv := NewServer(ServerConfig{
		Version:        "0.1.0-test",
		Manager:        mgr,
		Node:           tailnet.NewLocalDevNode("ws-host", "127.0.0.1:7443"),
		Store:          store,
		WSPingInterval: 100 * time.Millisecond,
		// A Go client answers a ping only while a read is waiting, and this
		// test leaves the host socket unread while it drives the guest. A
		// short timeout dropped the host on a slow runner; real browsers
		// answer pings on their own.
		WSPingTimeout: 30 * time.Second,
	})

	httpSrv := httptest.NewUnstartedServer(srv)
	httpSrv.Config.ConnContext = withLoopbackOwner(nil)
	httpSrv.Start()
	defer httpSrv.Close()

	wsBase := "ws" + strings.TrimPrefix(httpSrv.URL, "http")

	// 1. Create room via HTTP (also records session & audit log).
	res, err := http.Post(httpSrv.URL+"/api/rooms", "application/json", bytes.NewBufferString(`{"title":"WS Live Room","mode":"guest_funnel"}`))
	if err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/rooms failed: err=%v status=%v", err, res)
	}
	var created protocol.CreateRoomResponse
	_ = json.NewDecoder(res.Body).Decode(&created)
	_ = res.Body.Close()
	room := created.Room

	// 2. Reject WebSocket upgrade with invalid token (401).
	badURL := wsBase + "/api/rooms/" + room.ID + "/ws?participant_id=p_host&token=wrong"
	_, badResp, err := websocket.Dial(ctx, badURL, nil)
	if err == nil || badResp == nil || badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad token, got err=%v resp=%v", err, badResp)
	}

	// 3. Host connects over live WebSocket.
	hostWSURL := wsBase + "/api/rooms/" + room.ID + "/ws?participant_id=p_host&token=" + url.QueryEscape(room.Token)
	hostConn, _, err := websocket.Dial(ctx, hostWSURL, nil)
	if err != nil {
		t.Fatalf("host websocket.Dial failed: %v", err)
	}
	defer func() { _ = hostConn.CloseNow() }()

	// Initial approval_update delivered immediately to host.
	initHost := readSignal(t, ctx, hostConn)
	if initHost.Type != protocol.SignalApprovalUpdate || initHost.TargetID != "p_host" {
		t.Fatalf("unexpected initial host signal: %+v", initHost)
	}

	// 4. Guest requests join -> enters pending_approval -> connects WS while waiting.
	joinPayload, _ := json.Marshal(protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "WebRTC Guest",
		Role:        protocol.RoleGuest,
	})
	joinRes, err := http.Post(httpSrv.URL+"/api/rooms/"+room.ID+"/join", "application/json", bytes.NewReader(joinPayload))
	if err != nil || joinRes.StatusCode != http.StatusAccepted {
		t.Fatalf("POST join failed: err=%v", err)
	}
	var joined protocol.JoinRoomResponse
	_ = json.NewDecoder(joinRes.Body).Decode(&joined)
	_ = joinRes.Body.Close()
	guestID := joined.Participant.ID

	// Host receives pending approval notification on live WS.
	pendingNotif := readSignal(t, ctx, hostConn)
	if pendingNotif.Type != protocol.SignalApprovalUpdate {
		t.Fatalf("expected host approval_update on guest join, got %+v", pendingNotif)
	}

	guestWSURL := wsBase + "/api/rooms/" + room.ID + "/ws?participant_id=" + url.QueryEscape(guestID) + "&token=" + url.QueryEscape(room.Token) + "&session_token=" + url.QueryEscape(joined.SessionToken)
	guestConn, _, err := websocket.Dial(ctx, guestWSURL, nil)
	if err != nil {
		t.Fatalf("guest websocket.Dial failed: %v", err)
	}
	defer func() { _ = guestConn.CloseNow() }()

	initGuest := readSignal(t, ctx, guestConn)
	if initGuest.Type != protocol.SignalApprovalUpdate {
		t.Fatalf("unexpected initial guest signal: %+v", initGuest)
	}

	// 5. Pending guest cannot send SDP offer before host approves.
	if err := wsjson.Write(ctx, guestConn, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalSDPOffer,
		RoomID:   room.ID,
		SenderID: "spoofed_sender",
		TargetID: "p_host",
		Payload:  json.RawMessage(`{"sdp":"v=0"}`),
	}); err != nil {
		t.Fatalf("guest write failed: %v", err)
	}
	errEnv := readSignal(t, ctx, guestConn)
	if errEnv.Type != protocol.SignalError {
		t.Fatalf("expected SignalError for unapproved guest SDP offer, got %+v", errEnv)
	}

	// 6. Host approves guest -> guest immediately receives approval_update + SDP routing works!
	approvePayload, _ := json.Marshal(protocol.ApproveParticipantRequest{
		ParticipantID: guestID,
		GrantInput:    true,
	})
	appRes, err := http.Post(httpSrv.URL+"/api/rooms/"+room.ID+"/approve", "application/json", bytes.NewReader(approvePayload))
	if err != nil || appRes.StatusCode != http.StatusOK {
		t.Fatalf("POST approve failed: err=%v", err)
	}
	_ = appRes.Body.Close()

	approvedNotif := readSignal(t, ctx, guestConn)
	if approvedNotif.Type != protocol.SignalApprovalUpdate {
		t.Fatalf("expected guest approval_update on approve, got %+v", approvedNotif)
	}

	// Wait past one heartbeat interval to confirm ping/pong runs smoothly.
	time.Sleep(150 * time.Millisecond)

	// Approved guest sends targeted SDP offer with spoofed sender -> server stamps real guestID!
	if err := wsjson.Write(ctx, guestConn, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalSDPOffer,
		RoomID:   "wrong-room",
		SenderID: "spoofed_sender",
		TargetID: "p_host",
		Payload:  json.RawMessage(`{"sdp":"v=0 offer"}`),
	}); err != nil {
		t.Fatalf("approved guest write failed: %v", err)
	}

	// Drain host approval/peer_joined notifications until sdp_offer arrives.
	var offer protocol.SignalEnvelope
	for i := 0; i < 4; i++ {
		env := readSignal(t, ctx, hostConn)
		if env.Type == protocol.SignalSDPOffer {
			offer = env
			break
		}
	}
	if offer.Type != protocol.SignalSDPOffer || offer.SenderID != guestID || offer.RoomID != room.ID {
		t.Fatalf("unexpected routed SDP offer: %+v", offer)
	}

	// 7. Reconnect test: guest opens a fresh socket with same participant_id -> replaces old socket cleanly.
	guestConn2, _, err := websocket.Dial(ctx, guestWSURL, nil)
	if err != nil {
		t.Fatalf("guest reconnect dial failed: %v", err)
	}
	defer func() { _ = guestConn2.CloseNow() }()
	_ = readSignal(t, ctx, guestConn2) // initial state

	if err := wsjson.Write(ctx, hostConn, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalSDPAnswer,
		RoomID:   room.ID,
		SenderID: "p_host",
		TargetID: guestID,
		Payload:  json.RawMessage(`{"sdp":"v=0 answer"}`),
	}); err != nil {
		t.Fatalf("host write answer failed: %v", err)
	}
	answer := readSignal(t, ctx, guestConn2)
	if answer.Type != protocol.SignalSDPAnswer || answer.SenderID != "p_host" {
		t.Fatalf("expected sdp_answer on reconnected guest socket, got %+v", answer)
	}

	// 8. Host revokes guest -> guest receives final revoked update and socket closes.
	revokePayload, _ := json.Marshal(protocol.RevokeParticipantRequest{
		ParticipantID: guestID,
		Reason:        "session complete",
	})
	revRes, err := http.Post(httpSrv.URL+"/api/rooms/"+room.ID+"/revoke", "application/json", bytes.NewReader(revokePayload))
	if err != nil || revRes.StatusCode != http.StatusOK {
		t.Fatalf("POST revoke failed: err=%v", err)
	}
	_ = revRes.Body.Close()

	revokedEnv := readSignal(t, ctx, guestConn2)
	if revokedEnv.Type != protocol.SignalApprovalUpdate {
		t.Fatalf("expected final approval_update on revoke, got %+v", revokedEnv)
	}
	// Subsequent read fails with close error.
	var dummy protocol.SignalEnvelope
	if err := wsjson.Read(ctx, guestConn2, &dummy); err == nil {
		t.Fatal("expected revoked WebSocket connection to be closed")
	}

	// 9. Verify SQLite audit logs via GET /api/audit.
	auditRes, err := http.Get(httpSrv.URL + "/api/audit?limit=10")
	if err != nil || auditRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/audit failed: err=%v", err)
	}
	var auditBody protocol.AuditLogsResponse
	_ = json.NewDecoder(auditRes.Body).Decode(&auditBody)
	_ = auditRes.Body.Close()

	if len(auditBody.Logs) < 4 {
		t.Fatalf("expected at least 4 audit logs (created, join, approve, revoke), got %d", len(auditBody.Logs))
	}
	if auditBody.Logs[0].Action != "room.participant_revoked" {
		t.Fatalf("expected newest audit log to be room.participant_revoked, got %q", auditBody.Logs[0].Action)
	}
}

func readSignal(t *testing.T, ctx context.Context, conn *websocket.Conn) protocol.SignalEnvelope {
	t.Helper()
	rCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var env protocol.SignalEnvelope
	if err := wsjson.Read(rCtx, conn, &env); err != nil {
		t.Fatalf("wsjson.Read failed: %v", err)
	}
	return env
}

func TestWebSocketDeliveryRequiresLiveApproval(t *testing.T) {
	s := NewServer(ServerConfig{Manager: NewManager(ManagerConfig{})})
	t.Cleanup(func() { _ = s.Close() })
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token: room.Token, PIN: room.PIN, DisplayName: "Waiting",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	host := captureClipboardClient(t, s, room.ID, hostParticipantID)
	waiting := captureClipboardClient(t, s, room.ID, p.ID)
	approved := approvedClipboardPeer(t, s, room, "Member", false)
	viewer := captureClipboardClient(t, s, room.ID, approved.ID)
	s.notifyApprovalChange(room.ID, p, "")
	if len(host.send) == 0 || len(viewer.send) != 0 {
		t.Error("a pending join request must only be shown to the host")
	}
	for len(waiting.send) != 0 {
		<-waiting.send
	}
	private := protocol.SignalEnvelope{Type: protocol.SignalChatMessage, RoomID: room.ID}
	s.hub.BroadcastRoom(room.ID, hostParticipantID, private)
	if s.hub.SendTo(room.ID, p.ID, private) || len(waiting.send) != 0 {
		t.Fatal("waiting participant received room traffic")
	}
	if len(viewer.send) != 1 {
		t.Fatal("approved viewer missed a room broadcast")
	}
	p, err = s.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	s.notifyApprovalChange(room.ID, p, "")
	if len(waiting.send) == 0 || (<-waiting.send).env.Type != protocol.SignalApprovalUpdate {
		t.Fatal("newly approved participant missed their approval update")
	}
	s.hub.BroadcastRoom(room.ID, "", private)
	if len(waiting.send) != 1 {
		t.Fatal("newly approved participant missed room traffic")
	}
	if _, err := s.manager.RevokeParticipant(room.ID, protocol.RevokeParticipantRequest{ParticipantID: p.ID}); err != nil {
		t.Fatal(err)
	}
	s.hub.BroadcastRoom(room.ID, "", private)
	if len(waiting.send) != 1 {
		t.Fatal("revoked participant received traffic before disconnect")
	}
}

func TestPendingDepartureIsPrivateAndDoesNotReleaseInput(t *testing.T) {
	for _, action := range []string{"disconnected", "denied"} {
		t.Run(action, func(t *testing.T) {
			inj := &recordingLocalInjector{}
			s := NewServer(ServerConfig{Injector: inj})
			t.Cleanup(func() { _ = s.Close() })
			room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{})
			if err != nil {
				t.Fatal(err)
			}
			controller := approvedClipboardPeer(t, s, room, "Controller", true)
			host := captureClipboardClient(t, s, room.ID, hostParticipantID)
			viewer := captureClipboardClient(t, s, room.ID, controller.ID)
			p, err := s.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
				Token: room.Token, PIN: room.PIN, DisplayName: "Waiting",
			}, "waiting@example.com")
			if err != nil {
				t.Fatal(err)
			}
			if action == "denied" {
				body, _ := json.Marshal(protocol.RevokeParticipantRequest{ParticipantID: p.ID})
				req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
				req.SetPathValue("id", room.ID)
				rec := httptest.NewRecorder()
				s.handleRevokeParticipant(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatal(rec.Body.String())
				}
			} else {
				s.removeDepartedParticipant(t.Context(), room.ID, p.ID, "disconnected")
			}
			if len(host.send) == 0 || (<-host.send).env.Type != protocol.SignalPeerLeft {
				t.Fatal("host missed waiting list change")
			}
			for len(viewer.send) > 0 {
				env := (<-viewer.send).env
				if env.Type == protocol.SignalPeerLeft || bytes.Contains(env.Payload, []byte(p.ID)) {
					t.Fatal("viewer learned about pending departure")
				}
			}
			if _, releases := inj.snapshot(); releases != 0 || !s.inputGuard.CanInject(controller.ID) {
				t.Fatal("pending departure interrupted the controller")
			}
		})
	}
}

func TestDirectRemoteDeparturePreservesOtherDevices(t *testing.T) {
	s := NewServer(ServerConfig{Injector: &recordingLocalInjector{}})
	t.Cleanup(func() { _ = s.Close() })
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{DirectRemote: true})
	if err != nil {
		t.Fatal(err)
	}
	a := approvedClipboardPeer(t, s, room, "A", true)
	b := approvedClipboardPeer(t, s, room, "B", true)
	alias := captureClipboardClient(t, s, room.ID, rtc.PeerScreenPublisherPrefix+a.ID)
	// The grace timer for an old socket must not evict a replacement.
	replacement := captureClipboardClient(t, s, room.ID, a.ID)
	s.removeDepartedParticipant(t.Context(), room.ID, a.ID, "disconnected")
	if !s.manager.isApproved(room.ID, a.ID) {
		t.Fatal("old socket removed a reconnected device")
	}
	s.hub.unregister(replacement)
	s.removeDepartedParticipant(t.Context(), room.ID, a.ID, "disconnected")
	if s.manager.isApproved(room.ID, a.ID) || s.inputGuard.CanInject(a.ID) ||
		len(alias.send) == 0 || !(<-alias.send).disconnect {
		t.Fatal("departing device kept its membership, input grant or screen publisher")
	}
	if !s.manager.isApproved(room.ID, b.ID) || !s.inputGuard.CanInject(b.ID) {
		t.Fatal("other device lost access")
	}

	// A newly joined device may still be binding its session credential.
	c, err := s.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token: room.Token, PIN: room.PIN, DisplayName: "C",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	s.removeDepartedParticipant(t.Context(), room.ID, b.ID, "direct_disconnect")
	if _, err := s.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: c.ID}); err != nil {
		t.Fatalf("in-flight join lost its room: %v", err)
	}
	s.removeDepartedParticipant(t.Context(), room.ID, c.ID, "direct_disconnect")
	if current, err := s.manager.GetRoom(room.ID); err != nil || !current.Closed {
		t.Fatal("last device left a direct room running")
	}
}
