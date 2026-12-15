package signaling

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

type spyInjector struct {
	mu       sync.Mutex
	events   []protocol.InputEvent
	released int
}

func (s *spyInjector) BackendName() string { return "spy" }
func (s *spyInjector) Inject(_ context.Context, ev protocol.InputEvent) error {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
	return nil
}
func (s *spyInjector) ReleaseAll(_ context.Context) error {
	s.mu.Lock()
	s.released++
	s.mu.Unlock()
	return nil
}
func (s *spyInjector) Snapshot() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.events), s.released
}

func TestEndToEndWebRTCPermissionGuardAndPanicCut(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	store, err := storage.OpenSQLite(ctx, ":memory:")
	if err != nil {
		t.Fatalf("OpenSQLite failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	spy := &spyInjector{}
	guard := input.NewPermissionGuard()
	srv := NewServer(ServerConfig{
		Version:    "0.2.0-test",
		Manager:    NewManager(ManagerConfig{HostName: "rtc-host"}),
		Node:       tailnet.NewLocalDevNode("rtc-host", "127.0.0.1:7443"),
		Store:      store,
		InputGuard: guard,
		Injector:   spy,
		EnableRTC:  true,
	})
	defer func() { _ = srv.Close() }()

	httpSrv := httptest.NewUnstartedServer(srv)
	httpSrv.Config.ConnContext = withLoopbackOwner(nil)
	httpSrv.Start()
	defer httpSrv.Close()
	wsBase := "ws" + strings.TrimPrefix(httpSrv.URL, "http")

	// 1. Create room, join guest, approve as VIEW-ONLY.
	createRes, err := http.Post(httpSrv.URL+"/api/rooms", "application/json", bytes.NewBufferString(`{"title":"Live RTC Test","mode":"guest_funnel"}`))
	if err != nil || createRes.StatusCode != http.StatusCreated {
		t.Fatalf("create room failed: %v", err)
	}
	var created protocol.CreateRoomResponse
	_ = json.NewDecoder(createRes.Body).Decode(&created)
	_ = createRes.Body.Close()
	room := created.Room

	joinBody, _ := json.Marshal(protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "Remote Viewer",
		Role:        protocol.RoleGuest,
	})
	joinRes, err := http.Post(httpSrv.URL+"/api/rooms/"+room.ID+"/join", "application/json", bytes.NewReader(joinBody))
	if err != nil || joinRes.StatusCode != http.StatusAccepted {
		t.Fatalf("join failed: %v", err)
	}
	var joined protocol.JoinRoomResponse
	_ = json.NewDecoder(joinRes.Body).Decode(&joined)
	_ = joinRes.Body.Close()
	guestID := joined.Participant.ID

	appBody, _ := json.Marshal(protocol.ApproveParticipantRequest{
		ParticipantID: guestID,
		GrantInput:    false, // View-only by default!
	})
	appRes, err := http.Post(httpSrv.URL+"/api/rooms/"+room.ID+"/approve", "application/json", bytes.NewReader(appBody))
	if err != nil || appRes.StatusCode != http.StatusOK {
		t.Fatalf("approve failed: %v", err)
	}
	_ = appRes.Body.Close()

	// 2. Guest opens live signaling WebSocket and creates a real Pion WebRTC client.
	wsURL := wsBase + "/api/rooms/" + room.ID + "/ws?participant_id=" + url.QueryEscape(guestID) + "&token=" + url.QueryEscape(room.Token) + "&session_token=" + url.QueryEscape(joined.SessionToken)
	wsConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("guest ws dial failed: %v", err)
	}
	defer func() { _ = wsConn.CloseNow() }()

	controlCh := make(chan protocol.ControlMessage, 16)
	guestRouter := rtc.NewDataChannelRouter()
	_ = guestRouter.Register(rtc.ChannelControl, func(_ context.Context, _, _ string, payload []byte) error {
		var msg protocol.ControlMessage
		if err := json.Unmarshal(payload, &msg); err == nil {
			controlCh <- msg
		}
		return nil
	})

	inputReady := make(chan struct{})
	var inputReadyOnce sync.Once
	var wsWriteMu sync.Mutex
	writeWS := func(env protocol.SignalEnvelope) error {
		wsWriteMu.Lock()
		defer wsWriteMu.Unlock()
		return wsjson.Write(ctx, wsConn, env)
	}

	guestPeer, err := rtc.NewPionPeerSession(rtc.PionPeerConfig{
		PeerID: guestID,
		Router: guestRouter,
		OnICECandidate: func(_ string, candJSON string) {
			_ = writeWS(protocol.SignalEnvelope{
				Version:  protocol.Version,
				Type:     protocol.SignalICECandidate,
				RoomID:   room.ID,
				SenderID: guestID,
				TargetID: "p_host",
				Payload:  json.RawMessage(candJSON),
			})
		},
		OnDataChannelOpen: func(_ string, label rtc.DataChannelLabel) {
			if label == rtc.ChannelInput {
				inputReadyOnce.Do(func() { close(inputReady) })
			}
		},
	})
	if err != nil {
		t.Fatalf("guest NewPionPeerSession: %v", err)
	}
	defer func() { _ = guestPeer.Close() }()

	// Pump incoming signaling WS messages (sdp_answer + ice_candidate from p_host).
	answerApplied := make(chan struct{})
	var answerOnce sync.Once
	go func() {
		for {
			var env protocol.SignalEnvelope
			if err := wsjson.Read(ctx, wsConn, &env); err != nil {
				return
			}
			switch env.Type {
			case protocol.SignalSDPAnswer:
				var ans sdpPayload
				if err := json.Unmarshal(env.Payload, &ans); err == nil && ans.SDP != "" {
					if err := guestPeer.SetRemoteAnswer(ctx, ans.SDP); err == nil {
						answerOnce.Do(func() { close(answerApplied) })
					}
				}
			case protocol.SignalICECandidate:
				_ = guestPeer.AddICECandidate(ctx, string(env.Payload))
			}
		}
	}()

	offerSDP, err := guestPeer.CreateOffer(ctx)
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	offerPayload, _ := json.Marshal(sdpPayload{SDP: offerSDP})
	if err := writeWS(protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalSDPOffer,
		RoomID:   room.ID,
		SenderID: guestID,
		TargetID: "p_host",
		Payload:  offerPayload,
	}); err != nil {
		t.Fatalf("send sdp_offer: %v", err)
	}

	select {
	case <-answerApplied:
	case <-ctx.Done():
		t.Fatal("timed out waiting for host SDP answer over WebSocket")
	}
	select {
	case <-inputReady:
	case <-ctx.Done():
		t.Fatal("timed out waiting for input DataChannel to open")
	}

	// Wait for initial permission_update(false) on control channel.
	waitForControlKind(t, ctx, controlCh, "permission_update")

	// 3. Attempt input while VIEW-ONLY -> blocked by PermissionGuard, host returns input_denied!
	moveBytes, _ := json.Marshal(protocol.InputEvent{Kind: protocol.InputMouseMove, X: 0.42, Y: 0.58})
	if err := guestPeer.SendData(ctx, rtc.ChannelInput, moveBytes); err != nil {
		t.Fatalf("SendData(input) while view-only: %v", err)
	}
	denied := waitForControlKind(t, ctx, controlCh, "input_denied")
	if denied.Reason != "view_only" {
		t.Fatalf("expected input_denied reason view_only, got %+v", denied)
	}
	if injected, _ := spy.Snapshot(); injected != 0 {
		t.Fatalf("expected 0 OS injections while view-only, got %d", injected)
	}

	// 4. Grant input live via POST /api/rooms/{id}/permissions -> control update arrives & injection succeeds!
	permBody, _ := json.Marshal(protocol.UpdatePermissionRequest{ParticipantID: guestID, GrantInput: true})
	permRes, err := http.Post(httpSrv.URL+"/api/rooms/"+room.ID+"/permissions", "application/json", bytes.NewReader(permBody))
	if err != nil || permRes.StatusCode != http.StatusOK {
		t.Fatalf("POST permissions failed: %v", err)
	}
	_ = permRes.Body.Close()

	grantedMsg := waitForControlKind(t, ctx, controlCh, "permission_update")
	if grantedMsg.InputGranted == nil || !*grantedMsg.InputGranted {
		t.Fatalf("expected input_granted=true, got %+v", grantedMsg)
	}

	if err := guestPeer.SendData(ctx, rtc.ChannelInput, moveBytes); err != nil {
		t.Fatalf("SendData(input) while granted: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		injected, _ := spy.Snapshot()
		return injected == 1
	}, "expected mock injector to receive 1 input event")

	// 5. Verify GET /api/rooms/{id}/stats returns connected WebRTC stats.
	statsRes, err := http.Get(httpSrv.URL + "/api/rooms/" + room.ID + "/stats")
	if err != nil || statsRes.StatusCode != http.StatusOK {
		t.Fatalf("GET stats failed: %v", err)
	}
	var statsBody protocol.RoomStatsResponse
	_ = json.NewDecoder(statsRes.Body).Decode(&statsBody)
	_ = statsRes.Body.Close()
	if len(statsBody.Peers) != 1 || statsBody.Peers[0].PeerID != guestID {
		t.Fatalf("unexpected room stats: %+v", statsBody)
	}

	// 6. Trigger Panic Cut via POST /api/input/panic -> ReleaseAll fires, panic_cut sent, input blocked!
	panicRes, err := http.Post(httpSrv.URL+"/api/input/panic", "application/json", nil)
	if err != nil || panicRes.StatusCode != http.StatusOK {
		t.Fatalf("POST panic failed: %v", err)
	}
	var panicBody protocol.PanicRevokeResponse
	_ = json.NewDecoder(panicRes.Body).Decode(&panicBody)
	_ = panicRes.Body.Close()
	if panicBody.PanicCount != 1 || panicBody.RevokedPeers != 1 {
		t.Fatalf("unexpected panic response: %+v", panicBody)
	}

	panicMsg := waitForControlKind(t, ctx, controlCh, "panic_cut")
	if panicMsg.InputGranted == nil || *panicMsg.InputGranted {
		t.Fatalf("expected panic_cut input_granted=false, got %+v", panicMsg)
	}
	if _, released := spy.Snapshot(); released != 1 {
		t.Fatalf("expected ReleaseAll called once, got %d", released)
	}

	// Subsequent input event must be denied immediately!
	if err := guestPeer.SendData(ctx, rtc.ChannelInput, moveBytes); err != nil {
		t.Fatalf("SendData after panic: %v", err)
	}
	waitForControlKind(t, ctx, controlCh, "input_denied")
	if injected, _ := spy.Snapshot(); injected != 1 {
		t.Fatalf("expected no additional OS injections after panic cut, got %d", injected)
	}
}

func waitForControlKind(t *testing.T, ctx context.Context, ch <-chan protocol.ControlMessage, kind string) protocol.ControlMessage {
	t.Helper()
	for {
		select {
		case msg := <-ch:
			if msg.Kind == kind {
				return msg
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for control message kind %q", kind)
		}
	}
}

func waitUntil(t *testing.T, timeout time.Duration, fn func() bool, failMsg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(failMsg)
}

func TestNonOwnerHostMediaRetiresBeforeCaptureResumes(t *testing.T) {
	for _, replace := range []bool{false, true} {
		s := NewServer(ServerConfig{EnableRTC: true})
		defer s.Close()
		rid, _ := approvedController(t, s)
		admin := newWSClient(rid, hostParticipantID, nil, nil)
		admin.nonOwnerHost = true
		s.hub.register(admin)
		viewer, err := rtc.NewPionPeerSession(rtc.PionPeerConfig{PeerID: "viewer"})
		if err != nil {
			t.Fatal(err)
		}
		defer viewer.Close()
		offer, err := viewer.CreateOffer(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(sdpPayload{SDP: offer})
		env := protocol.SignalEnvelope{Type: protocol.SignalSDPOffer, TargetID: hostParticipantID, Payload: payload}
		s.handleHostSignalingEnvelope(t.Context(), admin, env)
		if _, ok := s.rtc.StatsForPeer(rid, hostParticipantID); !ok {
			t.Fatal("missing receiving peer")
		}
		remove := s.hub.removeHostPeer
		s.hub.removeHostPeer = func(room, id string) {
			if !s.hub.nonOwnerHostConnected() {
				t.Fatal("capture resumed before peer retirement")
			}
			remove(room, id)
		}
		if replace {
			s.hub.register(newWSClient(rid, hostParticipantID, nil, nil))
		}
		s.hub.unregister(admin)
		if s.hub.nonOwnerHostConnected() {
			t.Fatal("retired host still counted")
		}
		if _, ok := s.rtc.StatsForPeer(rid, hostParticipantID); ok {
			t.Fatal("retired host still receives media")
		}
		s.handleHostSignalingEnvelope(t.Context(), admin, env)
		if _, ok := s.rtc.StatsForPeer(rid, hostParticipantID); ok {
			t.Fatal("late offer recreated a retired peer")
		}
	}
}
