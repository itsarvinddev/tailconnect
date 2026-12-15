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

	"github.com/itsarvinddev/tailconnect/internal/tailnet"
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

	// 2. Simulate the peer's WireGuard :80 HTTP listener serving TailConnect /api/.
	plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","version":"0.2.0"}`))
		case "/api/rooms/rm_1/join":
			if !rejectCrossOriginStateChange(w, r) {
				return
			}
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
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/remote/https/tailassist-1.tailabc123.ts.net:443/api/rooms/rm_1/join", bytes.NewBufferString(payload))
	req.RemoteAddr = "127.0.0.1:51234"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:7443")
	req = ownerFixture(req)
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
	req2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7443/api/remote/https/tailassist-1.tailabc123.ts.net/api/health", nil)
	req2.RemoteAddr = "127.0.0.1:51235"
	req2 = ownerFixture(req2)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on cached fallback, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if node.tlsDials.Load() != 1 {
		t.Fatalf("expected cached fallback to skip :443 dial, got tlsDials=%d", node.tlsDials.Load())
	}

	// 5. Probe with explicit https:// tailnet URL also falls back to http :80.
	probeReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7443/api/remote/probe?target=https://tailassist-1.tailabc123.ts.net", nil)
	probeReq.RemoteAddr = "127.0.0.1:51236"
	probeReq = ownerFixture(probeReq)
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
	connReq = ownerFixture(connReq)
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

	// 3a. Anonymous internet caller cannot discover a private_tailnet room via join-by-pin (401).
	pinBody := `{"pin":"` + connResp.PIN + `","display_name":"Stranger"}`
	anonReq := httptest.NewRequest(http.MethodPost, "/api/rooms/join-by-pin", bytes.NewBufferString(pinBody))
	anonReq.RemoteAddr = "198.51.100.26:43212"
	anonRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(anonRec, anonReq)
	if anonRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for anonymous join-by-pin against private_tailnet room, got %d: %s", anonRec.Code, anonRec.Body.String())
	}

	// 3b. Loopback / verified tailnet caller CAN join the private_tailnet room by PIN.
	localPinReq := httptest.NewRequest(http.MethodPost, "/api/rooms/join-by-pin", bytes.NewBufferString(`{"pin":"`+connResp.PIN+`","display_name":"iPad"}`))
	localPinReq.RemoteAddr = "127.0.0.1:43212"
	localPinReq = ownerFixture(localPinReq)
	localPinRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(localPinRec, localPinReq)
	if localPinRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted on tailnet/loopback join-by-pin, got %d: %s", localPinRec.Code, localPinRec.Body.String())
	}
	var pinResp struct {
		RoomID string `json:"room_id"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(localPinRec.Body.Bytes(), &pinResp); err != nil {
		t.Fatalf("decode join-by-pin response: %v", err)
	}
	if pinResp.RoomID != connResp.RoomID || pinResp.Token != connResp.Token {
		t.Fatalf("join-by-pin returned mismatched room/token: %+v vs %+v", pinResp, connResp)
	}

	// 3c. Once upgraded to guest_funnel, an external internet caller CAN join by PIN.
	if _, err := mgr.SetRoomMode(connResp.RoomID, "guest_funnel"); err != nil {
		t.Fatalf("SetRoomMode guest_funnel: %v", err)
	}
	funnelPinReq := httptest.NewRequest(http.MethodPost, "/api/rooms/join-by-pin", bytes.NewBufferString(`{"pin":"`+connResp.PIN+`","display_name":"External Guest"}`))
	funnelPinReq.RemoteAddr = "198.51.100.27:43213"
	funnelPinRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(funnelPinRec, funnelPinReq)
	if funnelPinRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted for external join-by-pin on guest_funnel room, got %d: %s", funnelPinRec.Code, funnelPinRec.Body.String())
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

	// 3. Same-tailnet peer on :8443 dials directly over tsnet WireGuard (avoiding
	// public Funnel cloud detour on LAN/same-tailnet transfers), while foreign
	// :8443 Funnel hosts and :10000 TURN endpoints stay on public HTTPS/TLS.
	if useTsnet, dialIP, _ := srv.shouldDialViaTsnet(ctx, "tailassist-1.tailabc123.ts.net:8443", "tailassist-1.tailabc123.ts.net"); !useTsnet || dialIP != "100.64.1.53" {
		t.Fatalf("expected own-tailnet :8443 peer to stay on direct tsnet IP 100.64.1.53, got useTsnet=%v dialIP=%q", useTsnet, dialIP)
	}
	if useTsnet, _, _ := srv.shouldDialViaTsnet(ctx, "friend.tail999abc.ts.net:8443", "friend.tail999abc.ts.net"); useTsnet {
		t.Fatal("expected foreign :8443 Funnel target to bypass private tsnet and use public HTTPS")
	}
	if useTsnet, _, _ := srv.shouldDialViaTsnet(ctx, "tailassist-1.tailabc123.ts.net:10000", "tailassist-1.tailabc123.ts.net"); useTsnet {
		t.Fatal("expected :10000 TURN target to bypass private tsnet HTTP proxy")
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

func TestFormatRemoteDialErrorAndPublicIPFilter(t *testing.T) {
	dnsNotFound := &net.DNSError{Err: "no such host", Name: "tailassist.taildef456.ts.net", IsNotFound: true}
	msg := formatRemoteDialError("https", "tailassist.taildef456.ts.net", "tailassist.taildef456.ts.net", false, dnsNotFound)
	if !bytes.Contains([]byte(msg), []byte("Public Guest Funnel")) {
		t.Fatalf("expected actionable Funnel guidance for foreign ts.net NXDOMAIN, got %q", msg)
	}

	ownMsg := formatRemoteDialError("https", "tailassist-1.tailabc123.ts.net", "tailassist-1.tailabc123.ts.net", true, dnsNotFound)
	if bytes.Contains([]byte(ownMsg), []byte("different Tailscale account")) {
		t.Fatalf("same-tailnet error should not claim foreign account, got %q", ownMsg)
	}

	if !isPublicRoutableIP(net.ParseIP("198.51.100.10")) {
		t.Fatal("expected public IPv4 to be allowed")
	}
	for _, blocked := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.5", "169.254.169.254", "100.64.0.5", "::1", "fe80::1"} {
		if isPublicRoutableIP(net.ParseIP(blocked)) {
			t.Fatalf("expected non-public IP %s to be rejected", blocked)
		}
	}

	gotIP := selectPublicRoutableIP([]net.IPAddr{
		{IP: net.ParseIP("127.0.0.1")},
		{IP: net.ParseIP("2a00:dd80:3e::47e")},
		{IP: net.ParseIP("176.58.90.46")},
	})
	if gotIP != "176.58.90.46" {
		t.Fatalf("expected IPv4 public Funnel IP preferred, got %q", gotIP)
	}

	srv := NewServer(ServerConfig{})
	defer func() { _ = srv.Close() }()
	srv.setCachedFunnelIP("tailassist.taildef456.ts.net.", "176.58.90.46", 60e9)
	if ip := srv.getCachedFunnelIP("tailassist.taildef456.ts.net"); ip != "176.58.90.46" {
		t.Fatalf("expected cached Funnel IP 176.58.90.46, got %q", ip)
	}
	srv.evictCachedFunnelIP("tailassist.taildef456.ts.net")
	if ip := srv.getCachedFunnelIP("tailassist.taildef456.ts.net"); ip != "" {
		t.Fatalf("expected evicted Funnel IP empty, got %q", ip)
	}
}
