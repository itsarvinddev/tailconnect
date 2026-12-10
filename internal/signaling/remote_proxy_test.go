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
