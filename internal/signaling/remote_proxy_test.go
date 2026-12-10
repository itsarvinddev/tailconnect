package signaling

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/itsarvinddev/tailassist/internal/tailnet"
)

type fakeTailnetProxyNode struct {
	eofAddr   string
	plainAddr string
	tlsDials  atomic.Int64
	httpDials atomic.Int64
}

func (n *fakeTailnetProxyNode) Start(context.Context) error { return nil }
func (n *fakeTailnetProxyNode) Close() error                { return nil }
func (n *fakeTailnetProxyNode) ListenTLS(tailnet.TLSConfig) (net.Listener, error) {
	return nil, errors.New("unused")
}
func (n *fakeTailnetProxyNode) ListenFunnel(tailnet.FunnelConfig) (net.Listener, error) {
	return nil, tailnet.ErrFunnelUnsupported
}
func (n *fakeTailnetProxyNode) StopFunnel() error                          { return nil }
func (n *fakeTailnetProxyNode) StartLogin(context.Context) (string, error) { return "", nil }
func (n *fakeTailnetProxyNode) WhoIs(context.Context, string) (tailnet.WhoIsIdentity, error) {
	return tailnet.WhoIsIdentity{}, nil
}
func (n *fakeTailnetProxyNode) Peers(context.Context) ([]tailnet.PeerInfo, error) {
	return []tailnet.PeerInfo{
		{
			HostName:   "tailassist-1",
			DNSName:    "tailassist-1.tailabc123.ts.net",
			TailnetIPs: []string{"100.64.1.53"},
			Online:     true,
		},
	}, nil
}
func (n *fakeTailnetProxyNode) Status() tailnet.NodeStatus {
	return tailnet.NodeStatus{
		Mode:         "tailnet",
		Ready:        true,
		BackendState: "Running",
		MagicDNSName: "tailassist-2.tailabc123.ts.net",
		TailnetIPs:   []string{"100.64.4.51"},
	}
}
func (n *fakeTailnetProxyNode) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var dialer net.Dialer
	if port == "443" {
		n.tlsDials.Add(1)
		return dialer.DialContext(ctx, network, n.eofAddr)
	}
	n.httpDials.Add(1)
	return dialer.DialContext(ctx, network, n.plainAddr)
}

func TestRemoteProxyFallsBackToWireGuardHTTPOnTLSEOF(t *testing.T) {
	// 1. Simulate a peer's :443 listener closing immediately during ACME cold start (EOF).
	eofLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen eof: %v", err)
	}
	defer func() { _ = eofLn.Close() }()
	go func() {
		for {
			c, aErr := eofLn.Accept()
			if aErr != nil {
				return
			}
			_ = c.Close()
		}
	}()

	// 2. Simulate the peer's WireGuard :80 HTTP listener serving TailAssist /api/.
	plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","version":"0.2.0"}`))
		case "/api/rooms/rm_1/join":
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer plainSrv.Close()

	node := &fakeTailnetProxyNode{
		eofAddr:   eofLn.Addr().String(),
		plainAddr: plainSrv.Listener.Addr().String(),
	}
	srv := NewServer(ServerConfig{
		Version: "0.2.0-test",
		Manager: NewManager(ManagerConfig{HostName: "mac"}),
		Node:    node,
	})
	defer func() { _ = srv.Close() }()

	// 3. POST /api/remote/https/tailassist-1.../api/rooms/rm_1/join should fall
	// back to WireGuard :80 and preserve the JSON request body intact.
	payload := `{"pin":"015581","display_name":"Arvind"}`
	req := httptest.NewRequest(http.MethodPost, "/api/remote/https/tailassist-1.tailabc123.ts.net/api/rooms/rm_1/join", bytes.NewBufferString(payload))
	req.RemoteAddr = "127.0.0.1:51234"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:7443")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK after WireGuard :80 fallback, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != payload {
		t.Fatalf("expected JSON body preserved %q, got %q", payload, rec.Body.String())
	}
	if node.tlsDials.Load() != 1 || node.httpDials.Load() != 1 {
		t.Fatalf("expected 1 tls dial + 1 http fallback dial, got tls=%d http=%d", node.tlsDials.Load(), node.httpDials.Load())
	}

	// 4. Subsequent request within TTL skips the failing :443 attempt immediately.
	req2 := httptest.NewRequest(http.MethodGet, "/api/remote/https/tailassist-1.tailabc123.ts.net/api/health", nil)
	req2.RemoteAddr = "127.0.0.1:51235"
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on cached fallback, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if node.tlsDials.Load() != 1 {
		t.Fatalf("expected cached fallback to skip :443 dial, got tlsDials=%d", node.tlsDials.Load())
	}

	// 5. Probe with explicit https:// tailnet URL also falls back to http :80.
	probeReq := httptest.NewRequest(http.MethodGet, "/api/remote/probe?target=https://tailassist-1.tailabc123.ts.net", nil)
	probeReq.RemoteAddr = "127.0.0.1:51236"
	probeRec := httptest.NewRecorder()
	srv.ServeHTTP(probeRec, probeReq)
	if probeRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on probe, got %d: %s", probeRec.Code, probeRec.Body.String())
	}
	var pr remoteProbeResponse
	if err := json.Unmarshal(probeRec.Body.Bytes(), &pr); err != nil {
		t.Fatalf("decode probe response: %v", err)
	}
	if !pr.Reachable || pr.Scheme != "http" {
		t.Fatalf("expected probe to succeed via http fallback, got %+v", pr)
	}
}

func TestTeamViewerDirectConnectAndJoinByPIN(t *testing.T) {
	mgr := NewManager(ManagerConfig{HostName: "workstation"})
	srv := NewServer(ServerConfig{
		Version: "0.2.0-test",
		Manager: mgr,
		Node:    tailnet.NewLocalDevNode("workstation", "127.0.0.1:0"),
	})
	defer func() { _ = srv.Close() }()

	// 1. Direct connect from an unverified non-loopback caller must be rejected (403).
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/connect-request", bytes.NewBufferString(`{"display_name":"Stranger"}`))
	unauthReq.RemoteAddr = "198.51.100.25:43210"
	unauthRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unverified direct connect, got %d: %s", unauthRec.Code, unauthRec.Body.String())
	}

	// 2. Direct connect from loopback (or WhoIs-verified tailnet peer) auto-creates
	// a private_tailnet room and enqueues a pending approval request for the host.
	connReq := httptest.NewRequest(http.MethodPost, "/api/connect-request", bytes.NewBufferString(`{"display_name":"MacBook"}`))
	connReq.RemoteAddr = "127.0.0.1:43211"
	connRec := httptest.NewRecorder()
	srv.ServeHTTP(connRec, connReq)
	if connRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted on direct connect, got %d: %s", connRec.Code, connRec.Body.String())
	}
	var connResp struct {
		RoomID      string `json:"room_id"`
		Token       string `json:"token"`
		PIN         string `json:"pin"`
		Participant struct {
			ID            string `json:"id"`
			ApprovalState string `json:"approval_state"`
		} `json:"participant"`
	}
	if err := json.Unmarshal(connRec.Body.Bytes(), &connResp); err != nil {
		t.Fatalf("decode direct connect response: %v", err)
	}
	if connResp.RoomID == "" || connResp.Token == "" || len(connResp.PIN) != 6 || connResp.Participant.ApprovalState != "pending_approval" {
		t.Fatalf("unexpected direct connect response: %+v", connResp)
	}

	// 3. Join-by-PIN works using only the 6-digit PIN without knowing room_id or token.
	pinBody := `{"pin":"` + connResp.PIN + `","display_name":"iPad"}`
	pinReq := httptest.NewRequest(http.MethodPost, "/api/rooms/join-by-pin", bytes.NewBufferString(pinBody))
	pinReq.RemoteAddr = "198.51.100.26:43212"
	pinRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(pinRec, pinReq)
	if pinRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted on join-by-pin, got %d: %s", pinRec.Code, pinRec.Body.String())
	}
	var pinResp struct {
		RoomID string `json:"room_id"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(pinRec.Body.Bytes(), &pinResp); err != nil {
		t.Fatalf("decode join-by-pin response: %v", err)
	}
	if pinResp.RoomID != connResp.RoomID || pinResp.Token != connResp.Token {
		t.Fatalf("join-by-pin returned mismatched room/token: %+v vs %+v", pinResp, connResp)
	}
}

func TestShouldDialViaTsnetDistinguishesOwnTailnetSharedPeersAndCrossAccountFunnel(t *testing.T) {
	node := &fakeTailnetProxyNode{}
	srv := NewServer(ServerConfig{
		Version: "0.2.0-test",
		Manager: NewManager(ManagerConfig{HostName: "mac"}),
		Node:    node,
	})
	defer func() { _ = srv.Close() }()

	ctx := t.Context()

	// 1. Known peer in Peers() (same tailnet or Tailscale Shared Device) uses tsnet.
	if useTsnet, dialIP, _ := srv.shouldDialViaTsnet(ctx, "tailassist-1.tailabc123.ts.net", "tailassist-1.tailabc123.ts.net"); !useTsnet || dialIP != "100.64.1.53" {
		t.Fatalf("expected known peer to dial via tsnet IP 100.64.1.53, got useTsnet=%v dialIP=%q", useTsnet, dialIP)
	}

	// 2. Unlisted machine on our OWN tailnet suffix still uses tsnet.
	if useTsnet, _, _ := srv.shouldDialViaTsnet(ctx, "fresh-node.tailabc123.ts.net", "fresh-node.tailabc123.ts.net"); !useTsnet {
		t.Fatal("expected machine on own tailnet suffix to dial via tsnet")
	}

	// 3. Explicit Funnel port (:8443 or :10000) ALWAYS dials over public HTTPS, never private tsnet.
	if useTsnet, _, _ := srv.shouldDialViaTsnet(ctx, "tailassist-1.tailabc123.ts.net:8443", "tailassist-1.tailabc123.ts.net"); useTsnet {
		t.Fatal("expected :8443 Funnel target to bypass private tsnet and use public HTTPS")
	}
	if useTsnet, _, _ := srv.shouldDialViaTsnet(ctx, "friend.tail999abc.ts.net:10000", "friend.tail999abc.ts.net"); useTsnet {
		t.Fatal("expected :10000 Funnel target to bypass private tsnet and use public HTTPS")
	}

	// 4. Foreign tailnet *.ts.net host NOT in Peers() dials over public HTTPS (cross-account Funnel).
	if useTsnet, _, _ := srv.shouldDialViaTsnet(ctx, "friend.tail999abc.ts.net", "friend.tail999abc.ts.net"); useTsnet {
		t.Fatal("expected foreign tailnet *.ts.net host not in Peers() to dial via public HTTPS")
	}

	// 5. Direct Tailscale CGNAT IP still dials over tsnet.
	if useTsnet, dialIP, _ := srv.shouldDialViaTsnet(ctx, "100.64.1.53", "100.64.1.53"); !useTsnet || dialIP != "100.64.1.53" {
		t.Fatalf("expected Tailscale CGNAT IP to dial via tsnet, got useTsnet=%v dialIP=%q", useTsnet, dialIP)
	}
}
