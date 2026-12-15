package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/webrtc/v4"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/signaling"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
	"github.com/itsarvinddev/tailconnect/internal/telemetry"
)

type spyInjector struct {
	mu          sync.Mutex
	events      []protocol.InputEvent
	releaseAlls int
}

func (s *spyInjector) BackendName() string { return "e2e-spy-injector" }

func (s *spyInjector) Inject(_ context.Context, ev protocol.InputEvent) error {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
	return nil
}

func (s *spyInjector) ReleaseAll(_ context.Context) error {
	s.mu.Lock()
	s.releaseAlls++
	s.mu.Unlock()
	return nil
}

func (s *spyInjector) counts() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.events), s.releaseAlls
}

type spyReporter struct {
	ch chan telemetry.Event
}

func (r *spyReporter) Name() string     { return "e2e-spy" }
func (r *spyReporter) Endpoint() string { return "https://stats.example.test/v1/event" }
func (r *spyReporter) Close() error     { return nil }
func (r *spyReporter) Report(_ context.Context, ev telemetry.Event) error {
	r.ch <- ev
	return nil
}

type rtcPeerHarness struct {
	participant  protocol.Participant
	sessionToken string
	ws           *websocket.Conn
	pc           *webrtc.PeerConnection
	controlCh    *webrtc.DataChannel
	inputCh      *webrtc.DataChannel
	chatCh       *webrtc.DataChannel
	clipCh       *webrtc.DataChannel

	controlMsgs chan protocol.ControlMessage
	chatMsgs    chan protocol.ChatMessage
	clipMsgs    chan protocol.ClipboardEvent
}

func (h *rtcPeerHarness) Close() {
	if h.pc != nil {
		_ = h.pc.Close()
	}
	if h.ws != nil {
		_ = h.ws.CloseNow()
	}
}

func dialApprovedRTCPeer(
	t *testing.T,
	ctx context.Context,
	hostURL, guestURL string,
	room protocol.Room,
	displayName string,
) *rtcPeerHarness {
	t.Helper()

	// Join via public GuestHandler URL to prove guest join works cleanly over Funnel.
	joinBody, _ := json.Marshal(protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: displayName,
		Role:        protocol.RoleGuest,
	})
	resp, err := http.Post(guestURL+"/api/rooms/"+room.ID+"/join", "application/json", bytes.NewReader(joinBody))
	if err != nil {
		t.Fatalf("guest join %s: %v", displayName, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("guest join %s status = %d, want 202", displayName, resp.StatusCode)
	}
	var joined protocol.JoinRoomResponse
	if err := json.NewDecoder(resp.Body).Decode(&joined); err != nil {
		t.Fatalf("decode join %s: %v", displayName, err)
	}

	// Host approves participant (view-only by default).
	approveBody, _ := json.Marshal(protocol.ApproveParticipantRequest{
		ParticipantID: joined.Participant.ID,
		GrantInput:    false,
	})
	aResp, err := http.Post(hostURL+"/api/rooms/"+room.ID+"/approve", "application/json", bytes.NewReader(approveBody))
	if err != nil {
		t.Fatalf("approve %s: %v", displayName, err)
	}
	_ = aResp.Body.Close()
	if aResp.StatusCode != http.StatusOK {
		t.Fatalf("approve %s status = %d, want 200", displayName, aResp.StatusCode)
	}

	// Open WebSocket over GuestHandler URL.
	wsURL := "ws" + strings.TrimPrefix(guestURL, "http") +
		"/api/rooms/" + room.ID + "/ws?participant_id=" + joined.Participant.ID + "&token=" + room.Token + "&session_token=" + joined.SessionToken
	wsConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial %s: %v", displayName, err)
	}

	// Drain initial approval_update envelope.
	var initEnv protocol.SignalEnvelope
	if err := wsjson.Read(ctx, wsConn, &initEnv); err != nil {
		t.Fatalf("read initial ws envelope for %s: %v", displayName, err)
	}

	// Create client Pion PeerConnection with 4 DataChannels.
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("NewPeerConnection %s: %v", displayName, err)
	}
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatalf("AddTransceiver %s: %v", displayName, err)
	}

	h := &rtcPeerHarness{
		participant:  joined.Participant,
		sessionToken: joined.SessionToken,
		ws:           wsConn,
		pc:           pc,
		controlMsgs:  make(chan protocol.ControlMessage, 16),
		chatMsgs:     make(chan protocol.ChatMessage, 16),
		clipMsgs:     make(chan protocol.ClipboardEvent, 16),
	}

	openWg := sync.WaitGroup{}
	openWg.Add(4)
	openOnce := func() func() {
		var once sync.Once
		return func() { once.Do(openWg.Done) }
	}

	var errCh error
	h.controlCh, errCh = pc.CreateDataChannel("control", nil)
	if errCh != nil {
		t.Fatalf("create control dc: %v", errCh)
	}
	doneControl := openOnce()
	h.controlCh.OnOpen(doneControl)
	h.controlCh.OnMessage(func(msg webrtc.DataChannelMessage) {
		var cm protocol.ControlMessage
		if json.Unmarshal(msg.Data, &cm) == nil {
			select {
			case h.controlMsgs <- cm:
			default:
			}
		}
	})

	ordered := false
	maxRetrans := uint16(0)
	h.inputCh, errCh = pc.CreateDataChannel("input", &webrtc.DataChannelInit{
		Ordered:        &ordered,
		MaxRetransmits: &maxRetrans,
	})
	if errCh != nil {
		t.Fatalf("create input dc: %v", errCh)
	}
	h.inputCh.OnOpen(openOnce())

	h.chatCh, errCh = pc.CreateDataChannel("chat", nil)
	if errCh != nil {
		t.Fatalf("create chat dc: %v", errCh)
	}
	h.chatCh.OnOpen(openOnce())
	h.chatCh.OnMessage(func(msg webrtc.DataChannelMessage) {
		var cm protocol.ChatMessage
		if json.Unmarshal(msg.Data, &cm) == nil {
			select {
			case h.chatMsgs <- cm:
			default:
			}
		}
	})

	h.clipCh, errCh = pc.CreateDataChannel("clipboard", nil)
	if errCh != nil {
		t.Fatalf("create clipboard dc: %v", errCh)
	}
	h.clipCh.OnOpen(openOnce())
	h.clipCh.OnMessage(func(msg webrtc.DataChannelMessage) {
		var ce protocol.ClipboardEvent
		if json.Unmarshal(msg.Data, &ce) == nil {
			select {
			case h.clipMsgs <- ce:
			default:
			}
		}
	})

	// Send SDP offer after ICE gathering completes for deterministic local negotiation.
	gatherDone := webrtc.GatheringCompletePromise(pc)
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer %s: %v", displayName, err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatalf("SetLocalDescription %s: %v", displayName, err)
	}
	<-gatherDone

	offerPayload, _ := json.Marshal(map[string]string{"sdp": pc.LocalDescription().SDP})
	if err := wsjson.Write(ctx, wsConn, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalSDPOffer,
		RoomID:   room.ID,
		TargetID: "p_host",
		SentAt:   time.Now().UTC(),
		Payload:  offerPayload,
	}); err != nil {
		t.Fatalf("write sdp_offer %s: %v", displayName, err)
	}

	// Read envelopes until sdp_answer arrives, applying any trickle ICE candidates too.
	answerReceived := make(chan struct{})
	go func() {
		var once sync.Once
		for {
			var env protocol.SignalEnvelope
			if err := wsjson.Read(ctx, wsConn, &env); err != nil {
				return
			}
			switch env.Type {
			case protocol.SignalSDPAnswer:
				var ans struct {
					SDP string `json:"sdp"`
				}
				if json.Unmarshal(env.Payload, &ans) == nil && ans.SDP != "" {
					_ = pc.SetRemoteDescription(webrtc.SessionDescription{
						Type: webrtc.SDPTypeAnswer,
						SDP:  ans.SDP,
					})
					once.Do(func() { close(answerReceived) })
				}
			case protocol.SignalICECandidate:
				var cand webrtc.ICECandidateInit
				if json.Unmarshal(env.Payload, &cand) == nil && cand.Candidate != "" {
					_ = pc.AddICECandidate(cand)
				}
			}
		}
	}()

	select {
	case <-answerReceived:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for sdp_answer for %s", displayName)
	}

	allOpen := make(chan struct{})
	go func() {
		openWg.Wait()
		close(allOpen)
	}()
	select {
	case <-allOpen:
	case <-time.After(8 * time.Second):
		t.Fatalf("timed out waiting for WebRTC DataChannels to open for %s", displayName)
	}

	return h
}

func TestEndToEndMultiPeerMeetAndSecurityControls(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	tmp := t.TempDir()
	store, err := storage.OpenSQLite(ctx, filepath.Join(tmp, "tailassist.sqlite"))
	if err != nil {
		t.Fatalf("OpenSQLite failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	fileMgr, err := files.NewManager(filepath.Join(tmp, "transfers"), 10*1024*1024)
	if err != nil {
		t.Fatalf("files.NewManager failed: %v", err)
	}

	spyRep := &spyReporter{ch: make(chan telemetry.Event, 4)}
	telClient, err := telemetry.NewClient(telemetry.ClientConfig{
		StatePath:      filepath.Join(tmp, "telemetry.json"),
		DefaultEnabled: true,
		AppVersion:     "0.4.0-e2e",
		Reporter:       spyRep,
		Getenv:         func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("telemetry.NewClient failed: %v", err)
	}
	defer func() { _ = telClient.Close() }()

	spyInj := &spyInjector{}
	mgr := signaling.NewManager(signaling.ManagerConfig{HostName: "e2e-host"})
	srv := signaling.NewServer(signaling.ServerConfig{
		Version:        "0.4.0-e2e",
		Manager:        mgr,
		Node:           tailnet.NewLocalDevNode("e2e-host", "127.0.0.1:0"),
		Store:          store,
		Telemetry:      telClient,
		Injector:       spyInj,
		Files:          fileMgr,
		ClipboardGuard: clipboard.NewLoopGuard(clipboard.LoopGuardConfig{MaxBytes: 1024, TTL: 10 * time.Second}),
		EnableRTC:      true,
	})
	defer func() { _ = srv.Close() }()

	hostSrv := startDashboard(t, srv)
	defer hostSrv.Close()
	guestSrv := httptest.NewServer(srv.GuestHandler())
	defer guestSrv.Close()

	// 1. Security Check: PIN brute-force lockout (5 bad PINs -> 429 Too Many Requests).
	lockRoom, err := mgr.CreateRoom(protocol.CreateRoomRequest{Title: "Lockout Probe", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatalf("CreateRoom lockout probe: %v", err)
	}
	badPIN := "000000"
	if lockRoom.PIN == badPIN {
		badPIN = "999999"
	}
	for attempt := 1; attempt <= 5; attempt++ {
		body, _ := json.Marshal(protocol.JoinRoomRequest{
			Token:       lockRoom.Token,
			PIN:         badPIN,
			DisplayName: "BruteForcer",
		})
		resp, err := http.Post(guestSrv.URL+"/api/rooms/"+lockRoom.ID+"/join", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("PIN attempt %d failed: %v", attempt, err)
		}
		_ = resp.Body.Close()
		if attempt < 5 && resp.StatusCode != http.StatusForbidden {
			t.Fatalf("attempt %d status = %d, want 403", attempt, resp.StatusCode)
		}
		if attempt == 5 && resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("attempt 5 status = %d, want 429 lockout", resp.StatusCode)
		}
	}
	// Even the real PIN is blocked while locked out.
	validAfterLock, _ := json.Marshal(protocol.JoinRoomRequest{
		Token:       lockRoom.Token,
		PIN:         lockRoom.PIN,
		DisplayName: "AfterLock",
	})
	resp, err := http.Post(guestSrv.URL+"/api/rooms/"+lockRoom.ID+"/join", "application/json", bytes.NewReader(validAfterLock))
	if err != nil {
		t.Fatalf("post valid after lock: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("valid PIN during lockout status = %d, want 429", resp.StatusCode)
	}

	// 2. Security Check: Cross-site WebSocket hijacking (foreign Origin rejected with 403).
	wsEvilURL := "ws" + strings.TrimPrefix(guestSrv.URL, "http") +
		"/api/rooms/" + lockRoom.ID + "/ws?participant_id=p_host&token=" + lockRoom.Token
	_, wsResp, wsErr := websocket.Dial(ctx, wsEvilURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://evil.example"}},
	})
	if wsErr == nil || wsResp == nil || wsResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin WS hijack, got err=%v resp=%v", wsErr, wsResp)
	}

	// 3. Create live multi-peer Meet room (Host + Alice + Bob = 3 participants).
	createResp, err := http.Post(hostSrv.URL+"/api/rooms", "application/json", bytes.NewBufferString(`{"title":"E2E Multi-Peer Meet","mode":"guest_funnel"}`))
	if err != nil {
		t.Fatalf("POST /api/rooms: %v", err)
	}
	var created protocol.CreateRoomResponse
	_ = json.NewDecoder(createResp.Body).Decode(&created)
	_ = createResp.Body.Close()
	room := created.Room

	alice := dialApprovedRTCPeer(t, ctx, hostSrv.URL, guestSrv.URL, room, "Alice")
	defer alice.Close()
	bob := dialApprovedRTCPeer(t, ctx, hostSrv.URL, guestSrv.URL, room, "Bob")
	defer bob.Close()

	// 4. Verify Host Mini-SFU tracks both remote peers.
	meetResp, err := http.Get(hostSrv.URL + "/api/rooms/" + room.ID + "/meet")
	if err != nil {
		t.Fatalf("GET meet status: %v", err)
	}
	var meet protocol.MeetStatusResponse
	_ = json.NewDecoder(meetResp.Body).Decode(&meet)
	_ = meetResp.Body.Close()
	if meet.PeerCount != 2 || meet.MaxPeers != 6 {
		t.Fatalf("expected 2 Mini-SFU peers (max 6), got %+v", meet)
	}

	// 5. Anti-spoofing Chat DataChannel: Alice attempts to spoof Host identity -> stamped as Alice!
	spoofedChat, _ := json.Marshal(protocol.ChatMessage{
		MessageID:  "msg_spoof",
		RoomID:     "wrong_room",
		SenderID:   "p_host",
		SenderName: "Impersonated Host",
		Body:       "Hello Bob from Alice!",
		SentAt:     time.Now().UTC(),
	})
	if err := alice.chatCh.Send(spoofedChat); err != nil {
		t.Fatalf("alice send chat: %v", err)
	}
	select {
	case got := <-bob.chatMsgs:
		if got.SenderID != alice.participant.ID || got.SenderName != "Alice" || got.RoomID != room.ID {
			t.Fatalf("chat anti-spoofing failed: got %+v, want sender_id=%s sender_name=Alice", got, alice.participant.ID)
		}
		if got.Body != "Hello Bob from Alice!" {
			t.Fatalf("unexpected chat body: %q", got.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for stamped chat message on Bob's DataChannel")
	}

	// 6. PermissionGuard: view-only input denied -> clipboard ignored while view-only ->
	// grant input -> input accepted -> clipboard auto-sync works (sensitive still dropped) ->
	// Panic Cut revokes & flushes ReleaseAll.
	moveBytes, _ := json.Marshal(protocol.InputEvent{
		Kind:      protocol.InputMouseMove,
		DisplayID: "display-0",
		X:         0.5,
		Y:         0.5,
	})
	if err := alice.inputCh.Send(moveBytes); err != nil {
		t.Fatalf("alice send denied input: %v", err)
	}
	waitForControlKind(t, alice.controlMsgs, "input_denied")

	viewOnlyPayload := []byte("blocked-while-view-only")
	viewOnlyClip, _ := json.Marshal(protocol.ClipboardEvent{
		EventID:       "cb_view_only",
		OriginPeerID:  "p_host",
		MIMEType:      "text/plain",
		ContentBase64: base64.StdEncoding.EncodeToString(viewOnlyPayload),
		ByteSize:      int64(len(viewOnlyPayload)),
		SHA256:        clipboard.ComputeSHA256(viewOnlyPayload),
		Sensitive:     false,
		SentAt:        time.Now().UTC(),
	})
	if err := alice.clipCh.Send(viewOnlyClip); err != nil {
		t.Fatalf("alice send view-only clipboard: %v", err)
	}
	select {
	case unexpected := <-bob.clipMsgs:
		t.Fatalf("clipboard MUST NOT sync while no remote control is granted, got: %+v", unexpected)
	case <-time.After(250 * time.Millisecond):
	}

	grantBody, _ := json.Marshal(protocol.UpdatePermissionRequest{
		ParticipantID: alice.participant.ID,
		GrantInput:    true,
	})
	gResp, err := http.Post(hostSrv.URL+"/api/rooms/"+room.ID+"/permissions", "application/json", bytes.NewReader(grantBody))
	if err != nil {
		t.Fatalf("grant input: %v", err)
	}
	_ = gResp.Body.Close()
	waitForControlKind(t, alice.controlMsgs, "permission_update")

	if err := alice.inputCh.Send(moveBytes); err != nil {
		t.Fatalf("alice send granted input: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		evCount, _ := spyInj.counts()
		if evCount >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if evCount, _ := spyInj.counts(); evCount < 1 {
		t.Fatalf("expected spyInjector to receive >=1 granted input event, got %d", evCount)
	}

	// Bob's view-only approval does not expose Alice's clipboard. Grant his own
	// control permission before asserting clipboard synchronization to him.
	bobGrantBody, _ := json.Marshal(protocol.UpdatePermissionRequest{ParticipantID: bob.participant.ID, GrantInput: true})
	bobGrantResp, err := http.Post(hostSrv.URL+"/api/rooms/"+room.ID+"/permissions", "application/json", bytes.NewReader(bobGrantBody))
	if err != nil {
		t.Fatalf("grant Bob input: %v", err)
	}
	_ = bobGrantResp.Body.Close()
	if bobGrantResp.StatusCode != http.StatusOK {
		t.Fatalf("grant Bob input = %d", bobGrantResp.StatusCode)
	}
	waitForControlKind(t, bob.controlMsgs, "permission_update")

	// 7. Clipboard LoopGuard over DataChannel while remote control is active:
	// sensitive dropped, valid stamped & forwarded, echo suppressed.
	sensClip, _ := json.Marshal(protocol.ClipboardEvent{
		EventID:       "cb_sens",
		OriginPeerID:  "p_host",
		MIMEType:      "text/plain",
		ContentBase64: base64.StdEncoding.EncodeToString([]byte("super-secret-password")),
		ByteSize:      21,
		SHA256:        clipboard.ComputeSHA256([]byte("super-secret-password")),
		Sensitive:     true,
		SentAt:        time.Now().UTC(),
	})
	if err := alice.clipCh.Send(sensClip); err != nil {
		t.Fatalf("alice send sensitive clipboard: %v", err)
	}

	validPayload := []byte("shared-snippet-e2e")
	validClip, _ := json.Marshal(protocol.ClipboardEvent{
		EventID:       "cb_ok",
		OriginPeerID:  "p_host", // attempted spoof -> must be stamped with alice.participant.ID
		MIMEType:      "text/plain",
		ContentBase64: base64.StdEncoding.EncodeToString(validPayload),
		ByteSize:      int64(len(validPayload)),
		SHA256:        clipboard.ComputeSHA256(validPayload),
		Sensitive:     false,
		SentAt:        time.Now().UTC(),
	})
	if err := alice.clipCh.Send(validClip); err != nil {
		t.Fatalf("alice send valid clipboard: %v", err)
	}
	select {
	case got := <-bob.clipMsgs:
		if got.OriginPeerID != alice.participant.ID || got.Sensitive {
			t.Fatalf("clipboard anti-spoofing failed: %+v", got)
		}
		if got.ContentBase64 != base64.StdEncoding.EncodeToString(validPayload) {
			t.Fatalf("unexpected clipboard content (sensitive may have leaked): %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for clipboard event on Bob's DataChannel")
	}

	pResp, err := http.Post(hostSrv.URL+"/api/input/panic", "application/json", nil)
	if err != nil {
		t.Fatalf("POST panic: %v", err)
	}
	_ = pResp.Body.Close()
	waitForControlKind(t, alice.controlMsgs, "panic_cut")
	if _, releaseAlls := spyInj.counts(); releaseAlls < 1 {
		t.Fatalf("expected PanicCut to invoke ReleaseAll, got %d", releaseAlls)
	}

	// 8. Resumable HTTPS File Transfer with SHA-256 verification.
	fileBytes := []byte("e2e-resumable-verified-file-transfer-content")
	sum := sha256.Sum256(fileBytes)
	trOffer, _ := json.Marshal(protocol.CreateTransferRequest{
		SenderPeerID:   alice.participant.ID,
		FileName:       "../../../e2e.log",
		SizeBytes:      int64(len(fileBytes)),
		ExpectedSHA256: hex.EncodeToString(sum[:]),
	})
	trResp, err := http.Post(hostSrv.URL+"/api/transfers", "application/json", bytes.NewReader(trOffer))
	if err != nil {
		t.Fatalf("POST /api/transfers: %v", err)
	}
	var tr protocol.TransferRecord
	_ = json.NewDecoder(trResp.Body).Decode(&tr)
	_ = trResp.Body.Close()
	if tr.SafeFileName != "e2e.log" {
		t.Fatalf("expected sanitized filename e2e.log, got %q", tr.SafeFileName)
	}
	apResp, _ := http.Post(hostSrv.URL+"/api/transfers/"+tr.ID+"/approve", "application/json", nil)
	_ = apResp.Body.Close()

	req1, _ := http.NewRequest(http.MethodPost, hostSrv.URL+"/api/transfers/"+tr.ID+"/chunks", bytes.NewReader(fileBytes[:16]))
	req1.Header.Set("X-Chunk-Offset", "0")
	r1, err := http.DefaultClient.Do(req1)
	if err != nil || r1.StatusCode != http.StatusOK {
		t.Fatalf("chunk 1 failed: err=%v resp=%v", err, r1)
	}
	_ = r1.Body.Close()

	req2, _ := http.NewRequest(http.MethodPost, hostSrv.URL+"/api/transfers/"+tr.ID+"/chunks", bytes.NewReader(fileBytes[16:]))
	req2.Header.Set("X-Chunk-Offset", "16")
	r2, err := http.DefaultClient.Do(req2)
	if err != nil || r2.StatusCode != http.StatusOK {
		t.Fatalf("chunk 2 failed: err=%v resp=%v", err, r2)
	}
	var doneTr protocol.TransferRecord
	_ = json.NewDecoder(r2.Body).Decode(&doneTr)
	_ = r2.Body.Close()
	if doneTr.Status != "completed" || doneTr.ComputedSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("unexpected completed transfer: %+v", doneTr)
	}

	// 9. DERP / high-RTT adaptive quality ladder verification.
	degraded := rtc.SelectVideoProfile(rtc.QualityStats{RelayedViaDERP: true, RTTMillis: 190, PacketLossRatio: 0.06})
	if degraded.Name != "static_clarity" || !degraded.PrioritizeAudioAndInput {
		t.Fatalf("expected static_clarity profile under DERP + 190ms RTT, got %+v", degraded)
	}
	direct := rtc.SelectVideoProfile(rtc.QualityStats{RelayedViaDERP: false, RTTMillis: 12, PacketLossRatio: 0})
	if direct.Name != "4k_60" {
		t.Fatalf("expected 4k_60 profile on direct LAN, got %+v", direct)
	}

	// 10. Close room -> verify zero-PII group_meet telemetry event + SQLite persistence.
	delReq, _ := http.NewRequest(http.MethodDelete, hostSrv.URL+"/api/rooms/"+room.ID, nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE room failed: err=%v resp=%v", err, delResp)
	}
	_ = delResp.Body.Close()

	select {
	case ev := <-spyRep.ch:
		if ev.Type != telemetry.EventSessionEnd || ev.Mode != telemetry.SessionModeGroupMeet {
			t.Fatalf("expected group_meet session_end telemetry event, got %+v", ev)
		}
		if ev.ParticipantsBucket != telemetry.Participants3To4 {
			t.Fatalf("expected participants bucket 3_4, got %q", ev.ParticipantsBucket)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for group_meet telemetry event")
	}

	auditLogs, err := store.RecentAuditLogs(ctx, 20)
	if err != nil || len(auditLogs) < 5 {
		t.Fatalf("expected persisted SQLite audit logs, got count=%d err=%v", len(auditLogs), err)
	}
}

func waitForControlKind(t *testing.T, ch <-chan protocol.ControlMessage, wantKind string) {
	t.Helper()
	deadline := time.After(4 * time.Second)
	for {
		select {
		case msg := <-ch:
			if msg.Kind == wantKind {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for control message kind=%q", wantKind)
		}
	}
}
