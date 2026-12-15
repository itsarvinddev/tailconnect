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
)

func TestRemoteProxy_AppToAppHTTPAndWSAndSecurityGuards(t *testing.T) {
	// Target remote TailConnect host server (simulating Peer B's Desktop App).
	remoteSrv := NewServer(ServerConfig{Version: "remote-1.0"})
	defer func() { _ = remoteSrv.Close() }()
	remoteHTTP := httptest.NewServer(remoteSrv.PeerHandler(remoteSrv))
	defer remoteHTTP.Close()

	remoteURL, err := url.Parse(remoteHTTP.URL)
	if err != nil {
		t.Fatal(err)
	}

	// Local TailConnect Desktop App server (simulating Peer A's Desktop App).
	localSrv := NewServer(ServerConfig{Version: "local-1.0"})
	defer func() { _ = localSrv.Close() }()
	localHTTP := httptest.NewUnstartedServer(localSrv.PeerHandler(localSrv))
	localHTTP.Config.ConnContext = withLoopbackOwner(nil)
	localHTTP.Start()
	defer localHTTP.Close()

	// 1. /api/remote/probe detects remote health and returns ready-to-use proxy prefix.
	probeResp, err := http.Get(localHTTP.URL + "/api/remote/probe?target=" + url.QueryEscape(remoteHTTP.URL))
	if err != nil {
		t.Fatalf("remote probe failed: %v", err)
	}
	defer probeResp.Body.Close()
	if probeResp.StatusCode != http.StatusOK {
		t.Fatalf("remote probe status = %d, want 200", probeResp.StatusCode)
	}
	var probe remoteProbeResponse
	if err := json.NewDecoder(probeResp.Body).Decode(&probe); err != nil {
		t.Fatalf("decode probe: %v", err)
	}
	if !probe.Reachable || probe.ProxyPrefix != "/api/remote/http/"+remoteURL.Host {
		t.Fatalf("unexpected probe response: %+v", probe)
	}

	// 2. Proxying /api/health returns the REMOTE server's version ("remote-1.0").
	hResp, err := http.Get(localHTTP.URL + probe.ProxyPrefix + "/api/health")
	if err != nil {
		t.Fatalf("proxied health failed: %v", err)
	}
	defer hResp.Body.Close()
	var hBody map[string]any
	if err := json.NewDecoder(hResp.Body).Decode(&hBody); err != nil {
		t.Fatal(err)
	}
	if hBody["version"] != "remote-1.0" {
		t.Fatalf("expected remote-1.0 via proxy, got %v", hBody["version"])
	}

	// 3. Create a room on remote host, then join & open a real WebSocket THROUGH the proxy!
	room, err := remoteSrv.manager.CreateRoom(protocol.CreateRoomRequest{Title: "App-to-App Room"})
	if err != nil {
		t.Fatal(err)
	}
	joinBody, _ := json.Marshal(map[string]string{
		"token":        room.Token,
		"pin":          room.PIN,
		"display_name": "Desktop App Peer A",
	})
	jResp, err := http.Post(localHTTP.URL+probe.ProxyPrefix+"/api/rooms/"+room.ID+"/join", "application/json", bytes.NewReader(joinBody))
	if err != nil {
		t.Fatalf("proxied join failed: %v", err)
	}
	defer jResp.Body.Close()
	if jResp.StatusCode != http.StatusAccepted && jResp.StatusCode != http.StatusOK {
		t.Fatalf("proxied join status = %d, want 200 or 202", jResp.StatusCode)
	}
	var joined struct {
		SessionToken string `json:"session_token"`
		Participant  struct {
			ID string `json:"id"`
		} `json:"participant"`
	}
	if err := json.NewDecoder(jResp.Body).Decode(&joined); err != nil {
		t.Fatal(err)
	}
	if joined.Participant.ID == "" {
		t.Fatal("expected non-empty participant ID from proxied join")
	}

	wsURL := strings.Replace(localHTTP.URL, "http://", "ws://", 1) +
		probe.ProxyPrefix + "/api/rooms/" + room.ID + "/ws?participant_id=" + joined.Participant.ID + "&token=" + room.Token + "&session_token=" + joined.SessionToken
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("proxied WebSocket dial failed: %v", err)
	}
	_ = wsConn.Close(websocket.StatusNormalClosure, "ok")

	// 4. Security guard: non-/api/ path is blocked (403).
	badPathResp, err := http.Get(localHTTP.URL + probe.ProxyPrefix + "/etc/passwd")
	if err != nil {
		t.Fatal(err)
	}
	_ = badPathResp.Body.Close()
	if badPathResp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-/api/ proxy path status = %d, want 403", badPathResp.StatusCode)
	}

	// 5. Security guard: cloud metadata SSRF target is blocked (400).
	ssrfResp, err := http.Get(localHTTP.URL + "/api/remote/http/169.254.169.254/api/health")
	if err != nil {
		t.Fatal(err)
	}
	_ = ssrfResp.Body.Close()
	if ssrfResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("metadata SSRF status = %d, want 400", ssrfResp.StatusCode)
	}

	// 6. Security guard: non-loopback caller cannot invoke /api/remote/ (403).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/remote/http/"+remoteURL.Host+"/api/health", nil)
	req.RemoteAddr = "100.64.3.7:54321"
	localSrv.PeerHandler(localSrv).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback remote proxy status = %d, want 403", rec.Code)
	}
}

func TestB2BRelay_FullBrowserToBrowserSignalingLifecycle(t *testing.T) {
	srv := NewServer(ServerConfig{Version: "b2b-test"})
	defer func() { _ = srv.Close() }()
	// Mount on GuestHandler to prove B2B works even across public Funnel / non-host browsers!
	ts := httptest.NewServer(srv.GuestHandler())
	defer ts.Close()

	// 1. Browser Host creates an ephemeral B2B signaling room.
	createResp, err := http.Post(ts.URL+"/api/b2b/rooms", "application/json", strings.NewReader(`{"host_name":"Chrome Mac","title":"Mac <-> Linux P2P"}`))
	if err != nil {
		t.Fatalf("create b2b room: %v", err)
	}
	defer createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create b2b status = %d, want 201", createResp.StatusCode)
	}
	var created struct {
		RoomID     string `json:"room_id"`
		HostToken  string `json:"host_token"`
		GuestToken string `json:"guest_token"`
		PIN        string `json:"pin"`
	}
	if err := json.NewDecoder(createResp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.RoomID == "" || len(created.PIN) != 6 {
		t.Fatalf("unexpected b2b create response: %+v", created)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsBase := strings.Replace(ts.URL, "http://", "ws://", 1)

	// 2. Browser Host opens signaling WS.
	hostWS, _, err := websocket.Dial(ctx, wsBase+"/api/b2b/rooms/"+created.RoomID+"/ws?role=host&token="+created.HostToken, nil)
	if err != nil {
		t.Fatalf("host ws dial: %v", err)
	}
	defer hostWS.Close(websocket.StatusNormalClosure, "done")

	// 3. Browser Guest with wrong PIN is rejected (403).
	badJoin, _ := http.Post(ts.URL+"/api/b2b/rooms/"+created.RoomID+"/join", "application/json",
		strings.NewReader(`{"token":"`+created.GuestToken+`","pin":"999999","display_name":"Bad"}`))
	_ = badJoin.Body.Close()
	if badJoin.StatusCode != http.StatusForbidden {
		t.Fatalf("bad PIN join status = %d, want 403", badJoin.StatusCode)
	}

	// 4. Browser Guest joins with valid token + PIN.
	joinPayload, _ := json.Marshal(map[string]string{
		"token":        created.GuestToken,
		"pin":          created.PIN,
		"display_name": "Firefox Linux",
	})
	joinResp, err := http.Post(ts.URL+"/api/b2b/rooms/"+created.RoomID+"/join", "application/json", bytes.NewReader(joinPayload))
	if err != nil {
		t.Fatalf("guest join: %v", err)
	}
	defer joinResp.Body.Close()
	if joinResp.StatusCode != http.StatusOK {
		t.Fatalf("guest join status = %d, want 200", joinResp.StatusCode)
	}
	var guestJoined struct {
		PeerID string `json:"peer_id"`
	}
	if err := json.NewDecoder(joinResp.Body).Decode(&guestJoined); err != nil {
		t.Fatal(err)
	}

	// Host receives b2b_knock!
	var knock b2bSignalMsg
	if err := wsjson.Read(ctx, hostWS, &knock); err != nil {
		t.Fatalf("host read knock: %v", err)
	}
	if knock.Type != "b2b_knock" || knock.From != guestJoined.PeerID {
		t.Fatalf("unexpected knock: %+v", knock)
	}

	// 5. Browser Guest opens signaling WS.
	guestWS, _, err := websocket.Dial(ctx, wsBase+"/api/b2b/rooms/"+created.RoomID+"/ws?role=guest&token="+created.GuestToken+"&peer_id="+guestJoined.PeerID, nil)
	if err != nil {
		t.Fatalf("guest ws dial: %v", err)
	}
	defer guestWS.Close(websocket.StatusNormalClosure, "done")

	// Drain duplicate knock delivered on guest WS connect if present, then Host approves Guest.
	if err := wsjson.Write(ctx, hostWS, b2bSignalMsg{
		Type: "b2b_approved",
		To:   guestJoined.PeerID,
	}); err != nil {
		t.Fatalf("host write approve: %v", err)
	}
	var approved b2bSignalMsg
	if err := wsjson.Read(ctx, guestWS, &approved); err != nil {
		t.Fatalf("guest read approved: %v", err)
	}
	if approved.Type != "b2b_approved" {
		t.Fatalf("expected b2b_approved, got %+v", approved)
	}

	// 6. Exchange SDP offer (Guest -> Host) and SDP answer (Host -> Guest).
	if err := wsjson.Write(ctx, guestWS, b2bSignalMsg{
		Type:    "b2b_sdp_offer",
		Payload: json.RawMessage(`{"sdp":"v=0-offer"}`),
	}); err != nil {
		t.Fatalf("guest write offer: %v", err)
	}
	var gotOffer b2bSignalMsg
	for i := 0; i < 3; i++ {
		if err := wsjson.Read(ctx, hostWS, &gotOffer); err != nil {
			t.Fatalf("host read offer: %v", err)
		}
		if gotOffer.Type == "b2b_sdp_offer" {
			break
		}
	}
	if gotOffer.Type != "b2b_sdp_offer" || !strings.Contains(string(gotOffer.Payload), "v=0-offer") {
		t.Fatalf("unexpected offer on host: %+v", gotOffer)
	}

	if err := wsjson.Write(ctx, hostWS, b2bSignalMsg{
		Type:    "b2b_sdp_answer",
		To:      guestJoined.PeerID,
		Payload: json.RawMessage(`{"sdp":"v=0-answer"}`),
	}); err != nil {
		t.Fatalf("host write answer: %v", err)
	}
	var gotAnswer b2bSignalMsg
	if err := wsjson.Read(ctx, guestWS, &gotAnswer); err != nil {
		t.Fatalf("guest read answer: %v", err)
	}
	if gotAnswer.Type != "b2b_sdp_answer" || !strings.Contains(string(gotAnswer.Payload), "v=0-answer") {
		t.Fatalf("unexpected answer on guest: %+v", gotAnswer)
	}
}
