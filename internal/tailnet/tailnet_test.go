package tailnet

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/tailcfg/nodecap"
	"tailscale.com/types/key"
	"tailscale.com/types/views"
)

func TestLocalDevNodeLifecycle(t *testing.T) {
	ctx := context.Background()
	node := NewLocalDevNode("test-host", "127.0.0.1:0")

	if err := node.Start(ctx); err != nil {
		t.Fatalf("Start() failed: %v", err)
	}

	ln, err := node.ListenTLS(TLSConfig{Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("ListenTLS() failed: %v", err)
	}
	defer func() { _ = node.Close() }()

	if _, err := node.ListenFunnel(FunnelConfig{Addr: ":443"}); !errors.Is(err, ErrFunnelUnsupported) {
		t.Fatalf("expected ErrFunnelUnsupported, got %v", err)
	}
	if err := node.StopFunnel(); err != nil {
		t.Fatalf("StopFunnel() failed: %v", err)
	}
	if _, err := node.StartLogin(ctx); !errors.Is(err, ErrLoginNotRequired) {
		t.Fatalf("expected ErrLoginNotRequired, got %v", err)
	}
	peers, err := node.Peers(ctx)
	if err != nil || len(peers) != 0 {
		t.Fatalf("expected empty local peers, got (%v, %v)", peers, err)
	}

	status := node.Status()
	if !status.Ready || status.Hostname != "test-host" || status.ListenAddr != ln.Addr().String() || status.BackendState != "LocalDev" {
		t.Fatalf("unexpected status: %+v", status)
	}

	who, err := node.WhoIs(ctx, ln.Addr().String())
	if err != nil {
		t.Fatalf("WhoIs() failed: %v", err)
	}
	if who.LoginName == "" || who.NodeName != "test-host" {
		t.Fatalf("unexpected WhoIs identity: %+v", who)
	}
}

func TestExtractCapabilitiesPeersAndWhoIs(t *testing.T) {
	k1 := key.NewNode().Public()
	k2 := key.NewNode().Public()
	tags := views.SliceOf([]string{"tag:workstation"})

	st := &ipnstate.Status{
		BackendState: "Running",
		TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.1")},
		CertDomains:  []string{"host.tail-example.ts.net"},
		CurrentTailnet: &ipnstate.TailnetStatus{
			Name:            "example.ts.net",
			MagicDNSSuffix:  "tail-example.ts.net",
			MagicDNSEnabled: true,
		},
		Self: &ipnstate.PeerStatus{
			ID:      "nSelf",
			DNSName: "host.tail-example.ts.net.",
			UserID:  1,
			CapMap: tailcfg.NodeCapMap{
				nodecap.HTTPS:  nil,
				nodecap.Funnel: nil,
			},
		},
		User: map[tailcfg.UserID]tailcfg.UserProfile{
			1: {ID: 1, LoginName: "alice@example.com", DisplayName: "Alice"},
			2: {ID: 2, LoginName: "bob@example.com", DisplayName: "Bob"},
		},
		Peer: map[key.NodePublic]*ipnstate.PeerStatus{
			k1: {
				ID:           "nPeerOffline",
				HostName:     "zeta-box",
				DNSName:      "zeta-box.tail-example.ts.net.",
				OS:           "windows",
				UserID:       2,
				TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.9")},
				Online:       false,
				Relay:        "nyc",
			},
			k2: {
				ID:           "nPeerOnline",
				HostName:     "alpha-mac",
				DNSName:      "alpha-mac.tail-example.ts.net.",
				OS:           "macOS",
				UserID:       1,
				TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.2")},
				Tags:         &tags,
				Online:       true,
				Active:       true,
				CurAddr:      "192.168.1.50:41641",
				Relay:        "sfo",
			},
		},
	}

	caps := ExtractCapabilities(st)
	if !caps.MagicDNSEnabled || !caps.HTTPSEnabled || !caps.FunnelCapable {
		t.Fatalf("expected all capabilities true, got %+v", caps)
	}
	if len(caps.Warnings) != 0 {
		t.Fatalf("expected no warnings, got %v", caps.Warnings)
	}

	limited := &ipnstate.Status{
		BackendState: "Running",
		CurrentTailnet: &ipnstate.TailnetStatus{
			MagicDNSEnabled: false,
		},
		Self: &ipnstate.PeerStatus{},
	}
	limCaps := ExtractCapabilities(limited)
	if limCaps.MagicDNSEnabled || limCaps.HTTPSEnabled || limCaps.FunnelCapable {
		t.Fatalf("expected all capabilities false, got %+v", limCaps)
	}
	if len(limCaps.Warnings) != 3 {
		t.Fatalf("expected 3 capability warnings, got %d: %v", len(limCaps.Warnings), limCaps.Warnings)
	}

	peers := ExtractPeers(st)
	if len(peers) != 2 {
		t.Fatalf("expected 2 peers, got %d", len(peers))
	}
	if peers[0].HostName != "alpha-mac" || !peers[0].Online || peers[0].DNSName != "alpha-mac.tail-example.ts.net" {
		t.Fatalf("unexpected first peer: %+v", peers[0])
	}
	if len(peers[0].Tags) != 1 || peers[0].Tags[0] != "tag:workstation" {
		t.Fatalf("expected tags on first peer, got %v", peers[0].Tags)
	}
	if peers[1].HostName != "zeta-box" || peers[1].Online || peers[1].LoginName != "bob@example.com" {
		t.Fatalf("unexpected second peer: %+v", peers[1])
	}

	k3 := key.NewNode().Public()
	k4 := key.NewNode().Public()
	k5 := key.NewNode().Public()
	st.Peer[k3] = &ipnstate.PeerStatus{
		ID:         "nFunnelIngress1",
		HostName:   "funnel-ingress-node-bom",
		DNSName:    "funnel-ingress-node-bom.ts.net.",
		ShareeNode: true,
		Online:     true,
	}
	st.Peer[k4] = &ipnstate.PeerStatus{
		ID:       "nFunnelService",
		HostName: "funnel-ingress-node-sin",
		DNSName:  "funnel-ingress-node-sin.tailscale.ts.net.",
		Online:   true,
	}
	st.Peer[k5] = &ipnstate.PeerStatus{
		ID:       "nMullvadExit",
		HostName: "us-nyc-wg-001",
		DNSName:  "us-nyc-wg-001.mullvad.ts.net.",
		Online:   true,
	}
	filtered := ExtractPeers(st)
	if len(filtered) != 2 {
		t.Fatalf("expected Funnel ingress & Mullvad infrastructure peers filtered out, got %d: %+v", len(filtered), filtered)
	}

	who := ExtractWhoIs(&apitype.WhoIsResponse{
		Node: &tailcfg.Node{
			StableID:     "nStable123",
			ComputedName: "alpha-mac",
			Name:         "alpha-mac.tail-example.ts.net.",
			Addresses:    []netip.Prefix{netip.MustParsePrefix("100.64.0.2/32")},
			Tags:         []string{"tag:dev"},
		},
		UserProfile: &tailcfg.UserProfile{
			LoginName:   "alice@example.com",
			DisplayName: "Alice",
		},
	})
	if who.NodeStableID != "nStable123" || who.NodeName != "alpha-mac" || !who.IsTagged {
		t.Fatalf("unexpected WhoIs: %+v", who)
	}
	if who.LoginName != "" || who.DisplayName != "" {
		t.Fatalf("a tagged node was given a person's identity: %+v", who)
	}
	ingress := ExtractWhoIs(&apitype.WhoIsResponse{
		Node:        &tailcfg.Node{StableID: "nIngress", ComputedName: "funnel-ingress-node"},
		UserProfile: &tailcfg.UserProfile{LoginName: "tagged-devices", DisplayName: "Tagged Devices"},
	})
	if ingress.LoginName != "" || ingress.DisplayName != "" {
		t.Fatalf("a public Funnel visitor was given a tailnet identity: %+v", ingress)
	}
	owned := ExtractWhoIs(&apitype.WhoIsResponse{
		Node:        &tailcfg.Node{StableID: "nOwned", ComputedName: "alice-laptop"},
		UserProfile: &tailcfg.UserProfile{LoginName: "alice@example.com", DisplayName: "Alice"},
	})
	if owned.LoginName != "alice@example.com" || owned.DisplayName != "Alice" || owned.IsTagged {
		t.Fatalf("unexpected WhoIs for a person's own device: %+v", owned)
	}
	if len(who.TailnetIPs) != 1 || who.TailnetIPs[0] != "100.64.0.2" {
		t.Fatalf("unexpected WhoIs IPs: %v", who.TailnetIPs)
	}
}

func TestTsnetNodeStateTransitionsAndFunnelURL(t *testing.T) {
	if _, err := NewTsnetNode(TsnetConfig{}); err == nil {
		t.Fatal("expected error for missing hostname/stateDir")
	}

	readyNotified := make(chan NodeStatus, 1)
	node, err := NewTsnetNode(TsnetConfig{
		Hostname: "studio-linux",
		StateDir: t.TempDir(),
		OnReady: func(st NodeStatus) {
			readyNotified <- st
		},
	})
	if err != nil {
		t.Fatalf("NewTsnetNode failed: %v", err)
	}

	node.applyIPNStatus(&ipnstate.Status{
		BackendState: "NeedsLogin",
		AuthURL:      "https://login.tailscale.com/a/test-auth-token",
	})
	st := node.Status()
	if st.Ready || st.BackendState != "NeedsLogin" || st.AuthURL != "https://login.tailscale.com/a/test-auth-token" {
		t.Fatalf("unexpected NeedsLogin status: %+v", st)
	}

	node.applyIPNStatus(&ipnstate.Status{
		BackendState: "Running",
		TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.10.20")},
		CertDomains:  []string{"studio-linux.tail123.ts.net"},
		CurrentTailnet: &ipnstate.TailnetStatus{
			Name:            "tail123.ts.net",
			MagicDNSEnabled: true,
		},
		Self: &ipnstate.PeerStatus{
			DNSName: "studio-linux.tail123.ts.net.",
			UserID:  7,
			CapMap:  tailcfg.NodeCapMap{nodecap.HTTPS: nil, nodecap.Funnel: nil},
		},
		User: map[tailcfg.UserID]tailcfg.UserProfile{
			7: {LoginName: "arvind@example.com", DisplayName: "Arvind"},
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := node.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady failed: %v", err)
	}

	select {
	case readySt := <-readyNotified:
		if !readySt.Ready || readySt.AuthURL != "" || readySt.MagicDNSName != "studio-linux.tail123.ts.net" {
			t.Fatalf("unexpected OnReady status: %+v", readySt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnReady callback")
	}

	if got := buildFunnelURL("studio-linux.tail123.ts.net.", ":443"); got != "https://studio-linux.tail123.ts.net" {
		t.Fatalf("buildFunnelURL(:443) = %q", got)
	}
	if got := buildFunnelURL("studio-linux.tail123.ts.net", ":8443"); got != "https://studio-linux.tail123.ts.net:8443" {
		t.Fatalf("buildFunnelURL(:8443) = %q", got)
	}
}

type mockPeerNode struct {
	*LocalDevNode
	peers []PeerInfo
}

func (m *mockPeerNode) Peers(_ context.Context) ([]PeerInfo, error) {
	return m.peers, nil
}

func TestDialPeerTLSAndLoopbackProxyDNSBypass(t *testing.T) {
	const fakeFQDN = "remote-peer.tail-nonexistent.ts.net"
	cert, pool := mustGenerateSelfSignedCert(t, fakeFQDN)

	tlsSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("hello-via-dns-bypass:" + r.URL.Path))
	}))
	tlsSrv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	tlsSrv.StartTLS()
	defer tlsSrv.Close()

	_, port, err := net.SplitHostPort(tlsSrv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}

	baseNode := NewLocalDevNode("host", "127.0.0.1:0")
	node := &mockPeerNode{
		LocalDevNode: baseNode,
		peers: []PeerInfo{
			{
				ID:         "n1",
				HostName:   "remote-peer",
				DNSName:    fakeFQDN,
				TailnetIPs: []string{"127.0.0.1"},
				Online:     true,
			},
		},
	}

	conn, err := DialPeerTLS(context.Background(), node, "127.0.0.1", fakeFQDN, port, &tls.Config{RootCAs: pool})
	if err != nil {
		t.Fatalf("DialPeerTLS failed: %v", err)
	}
	_ = conn.Close()

	proxy := NewLoopbackProxy(node, LoopbackProxyConfig{Enabled: true, ListenAddr: "127.0.0.1:0"})
	proxy.tlsCfg = &tls.Config{RootCAs: pool}
	proxyAddr, err := proxy.Start()
	if err != nil {
		t.Fatalf("LoopbackProxy.Start failed: %v", err)
	}
	defer func() { _ = proxy.Close(context.Background()) }()

	resp, err := http.Get("http://" + proxyAddr + "/peer/" + fakeFQDN + ":" + port + "/api/health")
	if err != nil {
		t.Fatalf("GET via LoopbackProxy failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "hello-via-dns-bypass:/api/health" {
		t.Fatalf("unexpected proxy response: %d %q", resp.StatusCode, string(body))
	}

	for _, blocked := range []string{"169.254.169.254", "evil.example:443"} {
		bResp, err := http.Get("http://" + proxyAddr + "/peer/" + blocked + "/latest/meta-data/")
		if err != nil {
			t.Fatalf("GET blocked target %s failed: %v", blocked, err)
		}
		_ = bResp.Body.Close()
		if bResp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for non-peer target %s, got %d", blocked, bResp.StatusCode)
		}
	}
}

func TestHTTPDeviceInviteClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tskey-api-test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/device/dev123/device-invites":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id":        "inv_1",
				"inviteUrl": "https://login.tailscale.com/admin/invite/inv_1",
				"created":   "2026-12-09T12:00:00Z",
				"accepted":  false,
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/device/dev123/device-invites":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id":        "inv_1",
				"inviteUrl": "https://login.tailscale.com/admin/invite/inv_1",
				"created":   "2026-12-09T12:00:00Z",
				"accepted":  false,
			}})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v2/device-invites/inv_1":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewHTTPDeviceInviteClient("tskey-api-test", srv.URL, srv.Client())
	if err != nil {
		t.Fatalf("NewHTTPDeviceInviteClient failed: %v", err)
	}

	inv, err := client.CreateInvite(context.Background(), DeviceInviteRequest{
		DeviceID: "dev123",
		Email:    "guest@example.com",
	})
	if err != nil {
		t.Fatalf("CreateInvite failed: %v", err)
	}
	if inv.ID != "inv_1" || !strings.Contains(inv.InviteURL, "inv_1") {
		t.Fatalf("unexpected invite: %+v", inv)
	}

	list, err := client.ListInvites(context.Background(), "dev123")
	if err != nil || len(list) != 1 {
		t.Fatalf("ListInvites = (%+v, %v)", list, err)
	}

	if err := client.DeleteInvite(context.Background(), "inv_1"); err != nil {
		t.Fatalf("DeleteInvite failed: %v", err)
	}
}

func mustGenerateSelfSignedCert(t *testing.T, dnsName string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: dnsName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{dnsName},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
		Leaf:        parsed,
	}, pool
}
