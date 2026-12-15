package signaling

import (
	"bytes"
	"context"
	"encoding/base64"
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

	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
	"github.com/itsarvinddev/tailconnect/internal/wol"
)

func TestAuditCritical_HostImpersonationRejectedOnGuestRoomRoutes(t *testing.T) {
	fileMgr, err := files.NewManager(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("files.NewManager: %v", err)
	}
	srv := NewServer(ServerConfig{
		Manager: NewManager(ManagerConfig{HostName: "Host"}),
		Files:   fileMgr,
	})
	defer func() { _ = srv.Close() }()

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Impersonation Test",
		Mode:  protocol.RoomModeGuestFunnel,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	routes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/rooms/" + room.ID + "/clipboard", ""},
		{http.MethodPost, "/api/rooms/" + room.ID + "/clipboard", `{"mime_type":"text/plain","content_base64":"aGk="}`},
		{http.MethodGet, "/api/rooms/" + room.ID + "/transfers", ""},
		{http.MethodGet, "/api/rooms/" + room.ID + "/chat", ""},
		{http.MethodPost, "/api/rooms/" + room.ID + "/chat", `{"body":"spoofed host message"}`},
		{http.MethodPost, "/api/rooms/" + room.ID + "/leave", ""},
	}
	for _, tc := range routes {
		req := httptest.NewRequest(tc.method, tc.path+"?token="+room.Token+"&participant_id=p_host", strings.NewReader(tc.body))
		req.RemoteAddr = "198.51.100.77:54321"
		rec := httptest.NewRecorder()
		srv.GuestHandler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s with spoofed p_host = %d (%s), want 403", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "host_identity_required") {
			t.Fatalf("%s %s expected host_identity_required, got %s", tc.method, tc.path, rec.Body.String())
		}
	}
}

func TestAuditCritical_PanicCutNotBlockedBySlowSecureDesktopConfigure(t *testing.T) {
	srv := NewServer(ServerConfig{
		Manager: NewManager(ManagerConfig{HostName: "Host"}),
	})
	defer func() { _ = srv.Close() }()

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{Title: "Panic Cut Test"})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	peer, err := srv.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token: room.Token, PIN: room.PIN, DisplayName: "Controller",
	}, "")
	if err != nil {
		t.Fatalf("RequestJoin: %v", err)
	}
	if _, err := srv.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{
		ParticipantID: peer.ID, GrantInput: true,
	}); err != nil {
		t.Fatalf("ApproveParticipant: %v", err)
	}
	srv.inputGuard.Grant(peer.ID)
	if !srv.inputGuard.CanInject(peer.ID) {
		t.Fatal("expected peer input grant active before panic cut")
	}

	// Simulate an in-flight slow secure-desktop configure/install holding secureConfigMu.
	srv.secureConfigMu.Lock()
	defer srv.secureConfigMu.Unlock()

	done := make(chan error, 1)
	go func() {
		_, _, err := srv.executePanicRevoke(context.Background(), "test")
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("executePanicRevoke failed: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("executePanicRevoke deadlocked behind secureConfigMu")
	}

	if srv.inputGuard.CanInject(peer.ID) {
		t.Fatal("peer input grant survived Panic Cut")
	}
}

func TestAuditCritical_DNSRebindingCrossOriginAndRemoteProxyHardening(t *testing.T) {
	// Upstream mock server that echoes sensitive headers and sets Set-Cookie.
	var seenCookie, seenAuth, seenXFF string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenCookie = r.Header.Get("Cookie")
		seenAuth = r.Header.Get("Authorization")
		seenXFF = r.Header.Get("X-Forwarded-For")
		w.Header().Set("Set-Cookie", "evil_session=1; Path=/")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	srv := NewServer(ServerConfig{
		Manager: NewManager(ManagerConfig{HostName: "Host"}),
	})
	defer func() { _ = srv.Close() }()

	// 1. DNS rebinding against /api/local/input/ws (non-loopback Host header) -> 403.
	wsRebind := httptest.NewRequest(http.MethodGet, "http://evil.attacker.test/api/local/input/ws", nil)
	wsRebind.RemoteAddr = "127.0.0.1:45001"
	wsRec := httptest.NewRecorder()
	srv.ServeHTTP(wsRec, wsRebind)
	if wsRec.Code != http.StatusForbidden {
		t.Fatalf("DNS rebinding on /api/local/input/ws = %d, want 403", wsRec.Code)
	}

	// 2. Cross-origin POST on host API via PeerHandler -> 403.
	csrfReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/rooms", strings.NewReader(`{}`))
	csrfReq.RemoteAddr = "127.0.0.1:45002"
	csrfReq.Header.Set("Origin", "https://evil.example")
	csrfRec := httptest.NewRecorder()
	srv.PeerHandler(srv).ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST /api/rooms = %d (%s), want 403", csrfRec.Code, csrfRec.Body.String())
	}

	// 3. Self-proxy blocked (127.0.0.1:7443 -> localhost:7443) -> 403.
	selfReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7443/api/remote/http/localhost:7443/api/health", nil)
	selfReq.RemoteAddr = "127.0.0.1:45003"
	selfReq = ownerFixture(selfReq)
	selfRec := httptest.NewRecorder()
	srv.ServeHTTP(selfRec, selfReq)
	if selfRec.Code != http.StatusForbidden || !strings.Contains(selfRec.Body.String(), "self_proxy_blocked") {
		t.Fatalf("self-proxy = %d (%s), want 403 self_proxy_blocked", selfRec.Code, selfRec.Body.String())
	}

	// 4. Local-only admin endpoints blocked through remote proxy -> 403.
	for _, blocked := range []string{
		"/api/system/secure-desktop",
		"/api/system/update/apply",
		"/api/system/open-url",
		"/api/displays/driver/install",
		"/api/network/direct",
		"/api/local/input/release",
		"/api/remote/http/example.com/api/health",
	} {
		admReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/remote/http/"+upURL.Host+blocked, strings.NewReader(`{}`))
		admReq.RemoteAddr = "127.0.0.1:45004"
		admRec := httptest.NewRecorder()
		srv.ServeHTTP(admRec, admReq)
		if admRec.Code != http.StatusForbidden {
			t.Fatalf("proxying blocked admin path %s = %d, want 403", blocked, admRec.Code)
		}
	}

	// 5. Cookie / Authorization / X-Forwarded-For / Set-Cookie stripped on proxied request.
	proxyReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7443/api/remote/http/"+upURL.Host+"/api/health", nil)
	proxyReq.RemoteAddr = "127.0.0.1:45005"
	proxyReq = ownerFixture(proxyReq)
	proxyReq.Header.Set("Cookie", "tailassist_direct=secret")
	proxyReq.Header.Set("Authorization", "Bearer topsecret")
	proxyReq.Header.Set("X-Forwarded-For", "10.0.0.1")
	proxyRec := httptest.NewRecorder()
	srv.ServeHTTP(proxyRec, proxyReq)
	if proxyRec.Code != http.StatusOK {
		t.Fatalf("proxied /api/health = %d (%s), want 200", proxyRec.Code, proxyRec.Body.String())
	}
	if seenCookie != "" || seenAuth != "" || seenXFF != "" {
		t.Fatalf("sensitive headers leaked to upstream: Cookie=%q Auth=%q XFF=%q", seenCookie, seenAuth, seenXFF)
	}
	if sc := proxyRec.Header().Get("Set-Cookie"); sc != "" {
		t.Fatalf("upstream Set-Cookie leaked to loopback client: %q", sc)
	}

	// 6. IPv4-mapped IPv6 metadata & zone-scoped IPv6 rejected by validateRemoteTarget.
	for _, badTarget := range []string{
		"[::ffff:169.254.169.254]:80",
		"::ffff:169.254.169.254",
		"[fe80::1%25eth0]:80",
		"fe80::1%eth0",
		"0.0.0.0:80",
		"[::]:80",
	} {
		if _, _, _, err := validateRemoteTarget("http", badTarget); err == nil {
			t.Fatalf("expected validateRemoteTarget to block %q", badTarget)
		}
	}
}

func TestAuditHigh_JoinByPINRateLimitAndDirectRemoteIsolation(t *testing.T) {
	srv := NewServer(ServerConfig{
		Manager: NewManager(ManagerConfig{HostName: "Host"}),
	})
	defer func() { _ = srv.Close() }()

	// DirectRemote room must NEVER be discoverable via join-by-pin.
	directRoom, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title:        "Unattended Direct",
		Mode:         protocol.RoomModeGuestFunnel,
		DirectRemote: true,
	})
	if err != nil {
		t.Fatalf("CreateRoom DirectRemote: %v", err)
	}
	drReq := httptest.NewRequest(http.MethodPost, "/api/rooms/join-by-pin", strings.NewReader(`{"pin":"`+directRoom.PIN+`","display_name":"Intruder"}`))
	drReq.RemoteAddr = "127.0.0.1:46001"
	drRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(drRec, drReq)
	if drRec.Code != http.StatusUnauthorized {
		t.Fatalf("DirectRemote join-by-pin = %d (%s), want 401", drRec.Code, drRec.Body.String())
	}

	// Public funnel room exists, but 5 bad PIN guesses lock out the caller IP with 429.
	funnelRoom, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Public Meet",
		Mode:  protocol.RoomModeGuestFunnel,
	})
	if err != nil {
		t.Fatalf("CreateRoom funnel: %v", err)
	}
	wrongPIN := "000000"
	if funnelRoom.PIN == wrongPIN {
		wrongPIN = "999999"
	}
	attackerIP := "203.0.113.55:46002"
	for i := 0; i < maxFailedPINAttempts; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/rooms/join-by-pin", strings.NewReader(`{"pin":"`+wrongPIN+`","display_name":"Brute"}`))
		req.RemoteAddr = attackerIP
		rec := httptest.NewRecorder()
		srv.GuestHandler().ServeHTTP(rec, req)
		if i < maxFailedPINAttempts-1 && rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status = %d, want 401", i+1, rec.Code)
		}
		if i == maxFailedPINAttempts-1 && rec.Code != http.StatusTooManyRequests {
			t.Fatalf("final lockout attempt status = %d (%s), want 429", rec.Code, rec.Body.String())
		}
	}

	// Even with the real PIN, the locked-out IP remains blocked with 429.
	lockedReq := httptest.NewRequest(http.MethodPost, "/api/rooms/join-by-pin", strings.NewReader(`{"pin":"`+funnelRoom.PIN+`","display_name":"Brute"}`))
	lockedReq.RemoteAddr = attackerIP
	lockedRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(lockedRec, lockedReq)
	if lockedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("locked IP with valid PIN = %d (%s), want 429", lockedRec.Code, lockedRec.Body.String())
	}
}

func TestAuditHigh_PeerHandlerBlocksNonHostWakeBypass(t *testing.T) {
	sender, _ := wakeTestSender(t)
	mgr := &wol.Manager{Sender: sender, Cache: wol.NewPeerCache()}
	node := &wakeNode{
		LocalDevNode: tailnet.NewLocalDevNode("wake-host", "127.0.0.1:7443"),
		status:       tailnet.NodeStatus{Mode: "tailnet", SelfLogin: "owner@example.com", Ready: true},
		whoisFn: func(context.Context, string) (tailnet.WhoIsIdentity, error) {
			return tailnet.WhoIsIdentity{LoginName: "other-user@example.com"}, nil
		},
	}
	srv, _ := newWakeServer(t, node, mgr)

	req := httptest.NewRequest(http.MethodPost, "http://100.64.0.1/api/wake", strings.NewReader(`{"mac":"aa:bb:cc:dd:ee:ff"}`))
	req.RemoteAddr = "100.64.0.99:55555"
	rec := httptest.NewRecorder()
	srv.PeerHandler(srv).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("PeerHandler POST /api/wake by non-host tailnet user = %d (%s), want 403", rec.Code, rec.Body.String())
	}
}

func TestAuditHigh_WSBlocksClientForgedServerAuthorityEvents(t *testing.T) {
	srv := NewServer(ServerConfig{
		Manager: NewManager(ManagerConfig{HostName: "Host"}),
	})
	defer func() { _ = srv.Close() }()

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "WS Spoof Room",
		Mode:  protocol.RoomModeGuestFunnel,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	alice, err := srv.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token: room.Token, PIN: room.PIN, DisplayName: "Alice",
	}, "")
	if err != nil {
		t.Fatalf("RequestJoin alice: %v", err)
	}
	bob, err := srv.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token: room.Token, PIN: room.PIN, DisplayName: "Bob",
	}, "")
	if err != nil {
		t.Fatalf("RequestJoin bob: %v", err)
	}
	_, _ = srv.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: alice.ID})
	_, _ = srv.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: bob.ID})

	ts := httptest.NewServer(srv.GuestHandler())
	defer ts.Close()
	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	aliceConn, _, err := websocket.Dial(ctx, wsBase+"/api/rooms/"+room.ID+"/ws?participant_id="+alice.ID+"&token="+room.Token+sessionQuery(t, srv, room.ID, alice.ID), nil)
	if err != nil {
		t.Fatalf("dial alice: %v", err)
	}
	defer func() { _ = aliceConn.Close(websocket.StatusNormalClosure, "done") }()

	bobConn, _, err := websocket.Dial(ctx, wsBase+"/api/rooms/"+room.ID+"/ws?participant_id="+bob.ID+"&token="+room.Token+sessionQuery(t, srv, room.ID, bob.ID), nil)
	if err != nil {
		t.Fatalf("dial bob: %v", err)
	}
	defer func() { _ = bobConn.Close(websocket.StatusNormalClosure, "done") }()

	// Drain initial share_state frames if present, then have Alice try to spoof server-authority events.
	for _, forged := range []protocol.SignalType{
		protocol.SignalClipboardEvent,
		protocol.SignalTransferUpdate,
		protocol.SignalChatMessage,
	} {
		_ = wsjson.Write(ctx, aliceConn, protocol.SignalEnvelope{
			Version: protocol.Version,
			Type:    forged,
			RoomID:  room.ID,
			Payload: json.RawMessage(`{"spoofed":true}`),
		})
	}
	// Send a legitimate ice_candidate sentinel addressed to Bob so we know the loop processed all prior frames.
	_ = wsjson.Write(ctx, aliceConn, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalICECandidate,
		RoomID:   room.ID,
		TargetID: bob.ID,
		Payload:  json.RawMessage(`{"candidate":"sentinel"}`),
	})

	for {
		var env protocol.SignalEnvelope
		if err := wsjson.Read(ctx, bobConn, &env); err != nil {
			t.Fatalf("bob read: %v", err)
		}
		switch env.Type {
		case protocol.SignalClipboardEvent, protocol.SignalTransferUpdate, protocol.SignalChatMessage:
			t.Fatalf("forged client event %q was relayed to Bob!", env.Type)
		case protocol.SignalICECandidate:
			return // Sentinel reached Bob without any forged event preceding it.
		}
	}
}

func TestAuditHigh_B2BWSConnConcurrentEnqueueAndCloseNoPanic(t *testing.T) {
	c := &b2bWSConn{
		peerID: "bp_test",
		send:   make(chan b2bSignalMsg, 4),
		closed: make(chan struct{}),
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				c.enqueue(b2bSignalMsg{Type: "ice"})
			}
		}()
	}
	time.Sleep(time.Millisecond)
	c.closeSend()
	wg.Wait()
}

func TestAuditHigh_ClipboardAuthCheckedBeforePNGDecodeAndTransferDownloadCompletedOnly(t *testing.T) {
	fileMgr, err := files.NewManager(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("files.NewManager: %v", err)
	}
	srv := NewServer(ServerConfig{
		Manager: NewManager(ManagerConfig{HostName: "Host"}),
		Files:   fileMgr,
	})
	defer func() { _ = srv.Close() }()

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Clipboard & Transfer Gate",
		Mode:  protocol.RoomModeGuestFunnel,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	viewer, err := srv.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token: room.Token, PIN: room.PIN, DisplayName: "View Only",
	}, "")
	if err != nil {
		t.Fatalf("RequestJoin: %v", err)
	}
	// Approved WITHOUT remote input grant -> cannot sync clipboard.
	_, _ = srv.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{
		ParticipantID: viewer.ID, GrantInput: false,
	})

	// Send invalid/corrupt PNG bytes: must fail with 403 control_required BEFORE PNG decode (not 400).
	body, _ := json.Marshal(protocol.ClipboardSyncRequest{
		MIMEType:      "image/png",
		ContentBase64: base64.StdEncoding.EncodeToString([]byte("not-a-valid-png")),
	})
	req := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/clipboard", bytes.NewReader(body))
	req.Header.Set("X-Room-Token", room.Token)
	req.Header.Set("X-Participant-ID", viewer.ID)
	rec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "control_required") {
		t.Fatalf("view-only PNG clipboard sync = %d (%s), want 403 control_required", rec.Code, rec.Body.String())
	}

	// Downloading an offered/in-progress (incomplete) transfer must be rejected.
	tr, err := fileMgr.CreateOffer(files.Offer{
		RoomID:       room.ID,
		SenderPeerID: viewer.ID,
		FileName:     "partial.bin",
		SizeBytes:    100,
	})
	if err != nil {
		t.Fatalf("Offer: %v", err)
	}
	dlReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.ID+"/transfers/"+tr.ID+"/download", nil)
	dlReq.Header.Set("X-Room-Token", room.Token)
	dlReq.Header.Set("X-Participant-ID", viewer.ID)
	dlRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(dlRec, dlReq)
	if dlRec.Code == http.StatusOK || dlRec.Code == http.StatusPartialContent {
		t.Fatalf("download of non-completed transfer succeeded with %d", dlRec.Code)
	}
}

func TestAuditMedium_ValidateExternalBrowserURLHardening(t *testing.T) {
	for _, bad := range []string{
		"https://.tailscale.com/login",
		"https://a..tailscale.com/login",
		`https://login.tailscale.com/a"b`,
		"https://login.tailscale.com/a`whoami`",
		"https://login.tailscale.com/a<script>",
		"https://login.tailscale.com/a\u00a0b",
	} {
		if got, err := validateExternalBrowserURL(bad, ""); err == nil {
			t.Fatalf("validateExternalBrowserURL(%q) unexpectedly allowed %q", bad, got)
		}
	}
}
