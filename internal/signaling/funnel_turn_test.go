package signaling

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pion/turn/v5"
	"github.com/pion/webrtc/v4"

	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

func TestFunnelTURNPermissionHandlerBlocksNonLocalPeers(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	relay, err := startFunnelTURN(ln, "127.0.0.1", port, "turn", nil)
	if err != nil {
		t.Fatalf("startFunnelTURN: %v", err)
	}
	defer func() { _ = relay.Close() }()

	if !relay.allowPeerIP(net.ParseIP("127.0.0.1")) {
		t.Fatal("expected loopback IP allowed")
	}
	if !relay.allowPeerIP(relay.relayIP) {
		t.Fatalf("expected host relay IP %s allowed", relay.relayIP)
	}
	for _, blocked := range []string{"8.8.8.8", "1.1.1.1", "198.51.100.25", "203.0.113.99"} {
		if relay.allowPeerIP(net.ParseIP(blocked)) {
			t.Fatalf("expected non-local IP %s to be blocked by PermissionHandler", blocked)
		}
	}
}

func TestFunnelTURNAllocatesIPv4RelayOnIPv6Listener(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	relay, err := startFunnelTURN(ln, "::1", port, "turn", nil)
	if err != nil {
		t.Fatalf("startFunnelTURN on IPv6 listener: %v", err)
	}
	defer func() { _ = relay.Close() }()

	iceSrv := relay.ICEServer()
	conn, err := net.DialTimeout("tcp6", ln.Addr().String(), 3*time.Second)
	if err != nil {
		t.Fatalf("dial IPv6 TURN listener: %v", err)
	}
	defer func() { _ = conn.Close() }()

	client, err := turn.NewClient(&turn.ClientConfig{
		STUNServerAddr: ln.Addr().String(),
		TURNServerAddr: ln.Addr().String(),
		Conn:           turn.NewSTUNConn(conn),
		Username:       iceSrv.Username,
		Password:       iceSrv.Credential,
		Realm:          funnelTURNRealm,
	})
	if err != nil {
		t.Fatalf("turn.NewClient: %v", err)
	}
	defer client.Close()
	if err := client.Listen(); err != nil {
		t.Fatalf("client.Listen: %v", err)
	}
	relayConn, err := client.Allocate()
	if err != nil {
		t.Fatalf("Allocate over IPv6 listener failed (StrictAddressFamily regression): %v", err)
	}
	defer func() { _ = relayConn.Close() }()
	udpAddr, ok := relayConn.LocalAddr().(*net.UDPAddr)
	if !ok || udpAddr.IP == nil || udpAddr.Port <= 0 {
		t.Fatalf("expected valid UDP relay address, got %v", relayConn.LocalAddr())
	}
}

// TestFunnelTURNRelaysWebRTCAcrossForcedRelay proves that a remote WebRTC peer
// forced into ICETransportPolicyRelay (simulating double Symmetric NAT / CGNAT
// where direct UDP hole-punching is impossible) establishes a full WebRTC
// connection and exchanges DataChannel frames with the host PionPeerSession
// purely via our embedded Funnel TURN-over-TCP relay.
func TestFunnelTURNRelaysWebRTCAcrossForcedRelay(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	relay, err := startFunnelTURN(ln, "127.0.0.1", port, "turn", nil)
	if err != nil {
		t.Fatalf("startFunnelTURN: %v", err)
	}
	defer func() { _ = relay.Close() }()

	iceSrv := relay.ICEServer()
	if len(iceSrv.URLs) != 1 || iceSrv.Username == "" || iceSrv.Credential == "" {
		t.Fatalf("unexpected ICE server config: %+v", iceSrv)
	}

	// Remote guest forced to RELAY ONLY (zero direct UDP/host candidates used).
	guestPC, err := webrtc.NewPeerConnection(webrtc.Configuration{
		ICEServers: []webrtc.ICEServer{
			{
				URLs:           iceSrv.URLs,
				Username:       iceSrv.Username,
				Credential:     iceSrv.Credential,
				CredentialType: webrtc.ICECredentialTypePassword,
			},
		},
		ICETransportPolicy: webrtc.ICETransportPolicyRelay,
	})
	if err != nil {
		t.Fatalf("guest NewPeerConnection: %v", err)
	}
	defer func() { _ = guestPC.Close() }()

	// Host side: standard PionPeerSession with NO TURN server (talks local UDP
	// straight to the embedded TURN server's allocated local relay socket!).
	connectedCh := make(chan struct{}, 1)
	chatRecvCh := make(chan string, 1)
	router := rtc.NewDataChannelRouter()
	_ = router.Register(rtc.ChannelChat, func(_ context.Context, _, _ string, payload []byte) error {
		select {
		case chatRecvCh <- string(payload):
		default:
		}
		return nil
	})

	hostICECh := make(chan webrtc.ICECandidateInit, 32)
	hostSess, err := rtc.NewPionPeerSession(rtc.PionPeerConfig{
		PeerID:      "p_guest_symnat",
		Router:      router,
		TailnetOnly: false,
		OnICECandidate: func(_ string, candJSON string) {
			var init webrtc.ICECandidateInit
			if jsonErr := json.Unmarshal([]byte(candJSON), &init); jsonErr == nil {
				hostICECh <- init
			}
		},
		OnStateChange: func(_ string, state webrtc.PeerConnectionState, _ rtc.QualityStats) {
			if state == webrtc.PeerConnectionStateConnected {
				select {
				case connectedCh <- struct{}{}:
				default:
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("NewPionPeerSession: %v", err)
	}
	defer func() { _ = hostSess.Close() }()

	dc, err := guestPC.CreateDataChannel("chat", nil)
	if err != nil {
		t.Fatalf("CreateDataChannel: %v", err)
	}
	dc.OnOpen(func() {
		_ = dc.SendText("hello-over-funnel-turn")
	})

	guestPC.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		raw, _ := json.Marshal(c.ToJSON())
		_ = hostSess.AddICECandidate(context.Background(), string(raw))
	})

	offer, err := guestPC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	if err := guestPC.SetLocalDescription(offer); err != nil {
		t.Fatalf("SetLocalDescription: %v", err)
	}

	answerSDP, err := hostSess.SetRemoteOffer(t.Context(), offer.SDP)
	if err != nil {
		t.Fatalf("SetRemoteOffer: %v", err)
	}
	if err := guestPC.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  answerSDP,
	}); err != nil {
		t.Fatalf("SetRemoteDescription: %v", err)
	}

	// Trickle host candidates to guest.
	go func() {
		for cand := range hostICECh {
			_ = guestPC.AddICECandidate(cand)
		}
	}()

	select {
	case <-connectedCh:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for WebRTC connection over embedded Funnel TURN (guest ICE=%s)", guestPC.ICEConnectionState())
	}

	select {
	case msg := <-chatRecvCh:
		if msg != "hello-over-funnel-turn" {
			t.Fatalf("unexpected DataChannel message: %q", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for DataChannel payload over embedded Funnel TURN")
	}
}

func TestDownloadTransferStreamsFullFileOver8MiBWithoutTruncation(t *testing.T) {
	fileMgr, err := files.NewManager(t.TempDir(), 32*1024*1024)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	srv := NewServer(ServerConfig{
		Files: fileMgr,
	})
	defer func() { _ = srv.Close() }()

	const totalSize = 9 * 1024 * 1024 // 9 MiB (> 8 MiB chunk cap)
	tr, err := fileMgr.CreateOffer(files.Offer{
		SenderPeerID: "p_host",
		SenderName:   "Host",
		FileName:     "big-recording.bin",
		SizeBytes:    totalSize,
		MIMEType:     "application/octet-stream",
	})
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	if _, err := fileMgr.Approve(tr.ID); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	chunk := bytes.Repeat([]byte("A"), 3*1024*1024)
	for off := int64(0); off < totalSize; off += int64(len(chunk)) {
		if _, err := fileMgr.WriteChunk(tr.ID, off, chunk); err != nil {
			t.Fatalf("WriteChunk(%d): %v", off, err)
		}
	}
	if _, err := fileMgr.Finalize(tr.ID); err != nil {
		t.Fatalf("Finalize: %v", err)
	}

	// Full download (no Range header) must return 200 OK with all 9 MiB intact.
	req := httptest.NewRequest(http.MethodGet, "/api/transfers/"+tr.ID+"/chunks", nil)
	req.RemoteAddr = "127.0.0.1:45678"
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("full download status = %d, want 200", rec.Code)
	}
	if rec.Body.Len() != totalSize {
		t.Fatalf("full download len = %d, want %d (must not truncate at 8 MiB)", rec.Body.Len(), totalSize)
	}

	// Explicit Range request must return 206 Partial Content with exact slice.
	rReq := httptest.NewRequest(http.MethodGet, "/api/transfers/"+tr.ID+"/chunks", nil)
	rReq.RemoteAddr = "127.0.0.1:45679"
	rReq.Header.Set("Range", "bytes=0-1023")
	rRec := httptest.NewRecorder()
	srv.ServeHTTP(rRec, rReq)
	if rRec.Code != http.StatusPartialContent || rRec.Body.Len() != 1024 {
		t.Fatalf("range download = (%d, %d bytes), want (206, 1024)", rRec.Code, rRec.Body.Len())
	}
}

type fakeExtraFunnelNode struct {
	tailnet.LocalDevNode
	mainCfg  tailnet.FunnelConfig
	extraCfg tailnet.FunnelConfig
	mainLn   net.Listener
	extraLn  net.Listener
}

func (n *fakeExtraFunnelNode) Status() tailnet.NodeStatus {
	return tailnet.NodeStatus{
		Mode:         "tailnet",
		Ready:        true,
		MagicDNSName: "tailassist-test.tail0000.ts.net",
		FunnelActive: n.mainLn != nil,
		FunnelURL:    "https://tailassist-test.tail0000.ts.net:8443",
		Capabilities: tailnet.Capabilities{HTTPSEnabled: true, FunnelCapable: true},
	}
}

func (n *fakeExtraFunnelNode) ListenFunnel(cfg tailnet.FunnelConfig) (net.Listener, error) {
	n.mainCfg = cfg
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	n.mainLn = ln
	return ln, nil
}

func (n *fakeExtraFunnelNode) ListenFunnelExtra(cfg tailnet.FunnelConfig) (net.Listener, error) {
	n.extraCfg = cfg
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	n.extraLn = ln
	return ln, nil
}

func (n *fakeExtraFunnelNode) StopFunnel() error {
	if n.mainLn != nil {
		_ = n.mainLn.Close()
		n.mainLn = nil
	}
	if n.extraLn != nil {
		_ = n.extraLn.Close()
		n.extraLn = nil
	}
	return nil
}

func TestFunnelServerAcceptsBothPublicAndTailnetPeersOn8443And10000(t *testing.T) {
	node := &fakeExtraFunnelNode{}
	fs := NewFunnelServer(node, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), tailnet.DefaultFunnelAddr, nil)
	defer func() { _ = fs.Close(context.Background()) }()

	if _, err := fs.SetFunnelEnabled(context.Background(), true); err != nil {
		t.Fatalf("SetFunnelEnabled(true): %v", err)
	}
	if node.mainCfg.FunnelOnly {
		t.Fatal("expected :8443 Funnel listener FunnelOnly=false so same-tailnet devices can also open :8443 invite URLs")
	}
	if node.extraCfg.FunnelOnly {
		t.Fatal("expected :10000 Funnel TURN listener FunnelOnly=false so both public Funnel and tailnet peers can connect")
	}
	iceSrv, ok := fs.FunnelICEServer()
	if !ok || len(iceSrv.URLs) == 0 {
		t.Fatalf("expected active FunnelICEServer after SetFunnelEnabled(true), got (%+v, %v)", iceSrv, ok)
	}
}
