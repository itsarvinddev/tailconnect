package signaling

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/faststream"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
)

type spyFastStreamInjector struct {
	mu     sync.Mutex
	events []protocol.InputEvent
	gotCh  chan protocol.InputEvent
}

func (i *spyFastStreamInjector) BackendName() string { return "spy-faststream" }
func (i *spyFastStreamInjector) Inject(_ context.Context, ev protocol.InputEvent) error {
	i.mu.Lock()
	i.events = append(i.events, ev)
	i.mu.Unlock()
	select {
	case i.gotCh <- ev:
	default:
	}
	return nil
}
func (i *spyFastStreamInjector) ReleaseAll(context.Context) error { return nil }
func (i *spyFastStreamInjector) Close() error                     { return nil }
func (i *spyFastStreamInjector) Count() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return len(i.events)
}

type syncTAWFSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
	ch  chan struct{}
}

func (s *syncTAWFSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	n, err := s.buf.Write(p)
	s.mu.Unlock()
	select {
	case s.ch <- struct{}{}:
	default:
	}
	return n, err
}

func (s *syncTAWFSink) Bytes() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.buf.Bytes()...)
}

func TestFastStreamSignalingHandshakeInputGuardAndRevocation(t *testing.T) {
	inj := &spyFastStreamInjector{gotCh: make(chan protocol.InputEvent, 8)}
	guard := input.NewPermissionGuard()
	srv := NewServer(ServerConfig{
		InputGuard: guard,
		Injector:   inj,
		EnableRTC:  true,
	})
	defer func() { _ = srv.Close() }()

	// 1. Host creates a room.
	createRec := doLocalAdmin(srv, http.MethodPost, "/api/rooms", `{"title":"FastStream E2E","mode":"private_tailnet"}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create room: %d %s", createRec.Code, createRec.Body.String())
	}
	var created protocol.CreateRoomResponse
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	// 2. Guest joins (pending approval).
	joinBody, _ := json.Marshal(protocol.JoinRoomRequest{
		Token:       created.Room.Token,
		PIN:         created.Room.PIN,
		DisplayName: "Desktop Viewer",
	})
	joinReq := httptest.NewRequest(http.MethodPost, "/api/rooms/"+created.Room.ID+"/join", bytes.NewReader(joinBody))
	joinRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(joinRec, joinReq)
	if joinRec.Code != http.StatusOK && joinRec.Code != http.StatusAccepted {
		t.Fatalf("join room: %d %s", joinRec.Code, joinRec.Body.String())
	}
	var joined protocol.JoinRoomResponse
	if err := json.Unmarshal(joinRec.Body.Bytes(), &joined); err != nil {
		t.Fatal(err)
	}

	negotiate := func() *httptest.ResponseRecorder {
		u := fmt.Sprintf("/api/rooms/%s/faststream?participant_id=%s&token=%s", created.Room.ID, joined.Participant.ID, created.Room.Token)
		req := httptest.NewRequest(http.MethodPost, u, bytes.NewBufferString(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Participant-Session", joined.SessionToken)
		rec := httptest.NewRecorder()
		srv.GuestHandler().ServeHTTP(rec, req)
		return rec
	}

	// 3. Unapproved guest MUST be rejected with 403.
	if rec := negotiate(); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unapproved guest faststream negotiate, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Approve guest as view-only (grant_input: false).
	appBody, _ := json.Marshal(protocol.ApproveParticipantRequest{
		ParticipantID: joined.Participant.ID,
		GrantInput:    false,
	})
	appRec := doLocalAdmin(srv, http.MethodPost, "/api/rooms/"+created.Room.ID+"/approve", string(appBody))
	if appRec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", appRec.Code, appRec.Body.String())
	}

	// 5. Negotiate FastStream encrypted LAN UDP session.
	negRec := negotiate()
	if negRec.Code != http.StatusOK {
		t.Fatalf("negotiate failed: %d %s", negRec.Code, negRec.Body.String())
	}
	var sess protocol.FastStreamSessionResponse
	if err := json.Unmarshal(negRec.Body.Bytes(), &sess); err != nil {
		t.Fatal(err)
	}
	if !sess.Enabled || sess.Transport != "lan_udp" || sess.UDPPort == 0 || sess.SessionToken == 0 || sess.AEADKey == "" || !sess.FECEnabled {
		t.Fatalf("unexpected faststream session response: %+v", sess)
	}
	aeadKey, err := base64.StdEncoding.DecodeString(sess.AEADKey)
	if err != nil || len(aeadKey) != 32 {
		t.Fatalf("expected 32-byte AEADKey, got len=%d err=%v", len(aeadKey), err)
	}

	// 6. Connect desktop ViewerClient over encrypted UDP into TAWF sink.
	udpConn, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: sess.UDPPort})
	if err != nil {
		t.Fatalf("DialUDP: %v", err)
	}
	sink := &syncTAWFSink{ch: make(chan struct{}, 8)}
	vc, err := faststream.NewViewerClient(udpConn, faststream.ViewerClientConfig{
		SessionToken: sess.SessionToken,
		AEADKey:      aeadKey,
		Transport:    "udp-fec",
		Sink:         sink,
	})
	if err != nil {
		t.Fatalf("NewViewerClient: %v", err)
	}
	defer func() { _ = vc.Close() }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && srv.FastStreamHub().PeerCount(created.Room.ID) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.FastStreamHub().PeerCount(created.Room.ID) != 1 {
		t.Fatalf("expected 1 FastStream peer attached to hub, got %d", srv.FastStreamHub().PeerCount(created.Room.ID))
	}

	// 7. Single-encode dual-plane video fan-out arrives bit-exact as TAWF in viewer sink.
	wantFrame := make([]byte, 12_288)
	for i := range wantFrame {
		wantFrame[i] = byte((i*17 + 9) & 0xFF)
	}
	srv.FastStreamHub().BroadcastVideoFrame(created.Room.ID, "h265_hdr", wantFrame, true, true, 900*time.Microsecond)

	select {
	case <-sink.ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for TAWF frame via FastStream signaling bridge")
	}
	raw := sink.Bytes()
	if len(raw) != 16+len(wantFrame) || string(raw[:4]) != "TAWF" || raw[4] != 2 || raw[5] != 0x07 {
		t.Fatalf("unexpected TAWF header: len=%d magic=%q codec=%d flags=0x%02x", len(raw), string(raw[:4]), raw[4], raw[5])
	}
	if int(binary.BigEndian.Uint32(raw[12:16])) != len(wantFrame) || !bytes.Equal(raw[16:], wantFrame) {
		t.Fatal("TAWF frame payload mismatch")
	}

	// 8. Binary HID input over UDP MUST be blocked while view-only, then succeed once granted!
	moveFrame, err := protocol.EncodeInputBinary(protocol.InputEvent{Kind: protocol.InputMouseMove, X: 0.25, Y: 0.75})
	if err != nil {
		t.Fatal(err)
	}
	if err := vc.SendInput(moveFrame); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	if inj.Count() != 0 {
		t.Fatalf("view-only faststream peer injected %d events; expected 0", inj.Count())
	}

	permBody, _ := json.Marshal(protocol.UpdatePermissionRequest{
		ParticipantID: joined.Participant.ID,
		GrantInput:    true,
	})
	permRec := doLocalAdmin(srv, http.MethodPost, "/api/rooms/"+created.Room.ID+"/permissions", string(permBody))
	if permRec.Code != http.StatusOK {
		t.Fatalf("grant input: %d %s", permRec.Code, permRec.Body.String())
	}
	if err := vc.SendInput(moveFrame); err != nil {
		t.Fatal(err)
	}
	select {
	case gotEv := <-inj.gotCh:
		if gotEv.Kind != protocol.InputMouseMove {
			t.Fatalf("unexpected injected event: %+v", gotEv)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for granted faststream binary HID event")
	}

	// 9. Revoking the participant immediately detaches the FastStream UDP peer.
	revBody, _ := json.Marshal(protocol.RevokeParticipantRequest{
		ParticipantID: joined.Participant.ID,
		Reason:        "revoked",
	})
	revRec := doLocalAdmin(srv, http.MethodPost, "/api/rooms/"+created.Room.ID+"/revoke", string(revBody))
	if revRec.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", revRec.Code, revRec.Body.String())
	}
	if got := srv.FastStreamHub().PeerCount(created.Room.ID); got != 0 {
		t.Fatalf("expected FastStream peer detached on revoke, still have %d", got)
	}
}

func TestFastStreamTailcatDirectUDPSignalingEndToEnd(t *testing.T) {
	reg := startLocalSignalingTestDERP(t)
	srv := NewServer(ServerConfig{EnableRTC: true})
	defer func() { _ = srv.Close() }()

	mux := http.NewServeMux()
	mux.Handle("/api/", srv)
	peerMux := srv.PeerHandler(mux)

	reqApp := false
	if err := srv.configureTailcat("", peerMux, true, tailcatp2p.StartOptions{
		Region:          reg,
		RequireApproval: &reqApp,
	}); err != nil {
		t.Fatalf("configureTailcat: %v", err)
	}
	hostSt := srv.TailcatStatus()
	if !hostSt.Enabled || !hostSt.DirectUDPActive || hostSt.Address == "" {
		t.Fatalf("expected Tailcat host with DirectUDPActive=true, got %+v", hostSt)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	clientMgr := tailcatp2p.NewClientManager()
	defer func() { _ = clientMgr.Close() }()
	cliSt, err := clientMgr.Connect(ctx, tailcatp2p.ConnectOptions{
		TargetAddress: hostSt.Address,
		ListenAddr:    "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("tailcat Connect: %v", err)
	}

	// Create room & join through the live Tailcat WireGuard HTTP proxy!
	postJSON := func(path string, payload any, sessTok string) (*http.Response, []byte) {
		raw, _ := json.Marshal(payload)
		req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, cliSt.LocalURL+path, bytes.NewReader(raw))
		if rErr != nil {
			t.Fatal(rErr)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", cliSt.LocalURL)
		if sessTok != "" {
			req.Header.Set("X-Participant-Session", sessTok)
		}
		resp, dErr := http.DefaultClient.Do(req)
		if dErr != nil {
			t.Fatalf("POST %s: %v", path, dErr)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, body
	}

	// Host creates a room locally; Tailcat viewer joins & gets approved.
	createRec := doLocalAdmin(srv, http.MethodPost, "/api/rooms", `{"title":"Tailcat UDP E2E","mode":"tailcat"}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create room: %d %s", createRec.Code, createRec.Body.String())
	}
	var created protocol.CreateRoomResponse
	_ = json.Unmarshal(createRec.Body.Bytes(), &created)

	joinResp, joinBytes := postJSON("/api/rooms/"+created.Room.ID+"/join", protocol.JoinRoomRequest{
		Token:       created.Room.Token,
		PIN:         created.Room.PIN,
		DisplayName: "Tailcat Desktop",
	}, "")
	if joinResp.StatusCode != http.StatusOK && joinResp.StatusCode != http.StatusAccepted {
		t.Fatalf("tailcat join: %d %s", joinResp.StatusCode, string(joinBytes))
	}
	var joined protocol.JoinRoomResponse
	_ = json.Unmarshal(joinBytes, &joined)

	if joined.Participant.ApprovalState != protocol.ApprovalApproved {
		appBody, _ := json.Marshal(protocol.ApproveParticipantRequest{
			ParticipantID: joined.Participant.ID,
			GrantInput:    false,
		})
		if appRec := doLocalAdmin(srv, http.MethodPost, "/api/rooms/"+created.Room.ID+"/approve", string(appBody)); appRec.Code != http.StatusOK {
			t.Fatalf("approve tailcat viewer: %d %s", appRec.Code, appRec.Body.String())
		}
	}

	// Negotiate FastStream over Tailcat HTTP proxy -> must advertise tailcat_udp (:7446) with NO double AEAD!
	negPath := fmt.Sprintf("/api/rooms/%s/faststream?participant_id=%s&token=%s", created.Room.ID, joined.Participant.ID, created.Room.Token)
	negResp, negBytes := postJSON(negPath, map[string]any{}, joined.SessionToken)
	if negResp.StatusCode != http.StatusOK {
		t.Fatalf("tailcat faststream negotiate: %d %s", negResp.StatusCode, string(negBytes))
	}
	var sess protocol.FastStreamSessionResponse
	if err := json.Unmarshal(negBytes, &sess); err != nil {
		t.Fatal(err)
	}
	if !sess.Enabled || sess.Transport != "tailcat_udp" || sess.TailcatUDPPort != int(tailcatp2p.TailcatMediaUDPPort) || sess.AEADKey != "" {
		t.Fatalf("unexpected Tailcat FastStream response: %+v", sess)
	}

	// Dial Tailcat Direct UDP (:7446) inside WireGuard and stream TAWF frame end-to-end!
	udpConn, err := clientMgr.DialMediaUDP(ctx)
	if err != nil {
		t.Fatalf("DialMediaUDP: %v", err)
	}
	sink := &syncTAWFSink{ch: make(chan struct{}, 8)}
	vc, err := faststream.NewViewerClient(udpConn, faststream.ViewerClientConfig{
		SessionToken: sess.SessionToken,
		Transport:    "tailcat-udp",
		Sink:         sink,
	})
	if err != nil {
		t.Fatalf("NewViewerClient(tailcat): %v", err)
	}
	defer func() { _ = vc.Close() }()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && srv.FastStreamHub().PeerCount(created.Room.ID) == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if srv.FastStreamHub().PeerCount(created.Room.ID) != 1 {
		t.Fatalf("expected Tailcat FastStream peer attached to hub, got %d", srv.FastStreamHub().PeerCount(created.Room.ID))
	}

	wantFrame := make([]byte, 10_000)
	for i := range wantFrame {
		wantFrame[i] = byte((i*29 + 5) & 0xFF)
	}
	srv.FastStreamHub().BroadcastVideoFrame(created.Room.ID, "av1", wantFrame, true, false, 700*time.Microsecond)

	select {
	case <-sink.ch:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for AV1 TAWF frame over Tailcat Direct UDP")
	}
	raw := sink.Bytes()
	if len(raw) != 16+len(wantFrame) || string(raw[:4]) != "TAWF" || raw[4] != 3 || raw[5] != 1 {
		t.Fatalf("unexpected Tailcat AV1 TAWF header: len=%d magic=%q codec=%d flags=0x%02x", len(raw), string(raw[:4]), raw[4], raw[5])
	}
	if !bytes.Equal(raw[16:], wantFrame) {
		t.Fatal("Tailcat Direct UDP AV1 payload mismatch")
	}
}
