package tailcatp2p

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pion/turn/v5"
	"tailscale.com/derp/derpserver"
	"tailscale.com/envknob"
	"tailscale.com/net/netcheck"
	"tailscale.com/syncs"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

func TestMain(m *testing.M) {
	// Keep Tailscale netcheck hermetic inside tests so local DERP tests never
	// probe external UPnP routers or captive portal endpoints.
	envknob.Setenv("IN_TS_TEST", "true")
	netcheck.HookStartCaptivePortalDetection.SetForTest(func(ctx context.Context, c *netcheck.Client, dm *tailcfg.DERPMap, preferredDERP tailcfg.DERPRegionID, setCaptivePortal func(bool)) (done <-chan struct{}, stop func()) {
		return syncs.ClosedChan(), func() {}
	})
	os.Exit(m.Run())
}

func startLocalTestDERPRegion(t *testing.T) *tailcfg.DERPRegion {
	t.Helper()
	ds := derpserver.New(key.NewNode(), logger.Discard)
	t.Cleanup(func() { _ = ds.Close() })

	derpMux := http.NewServeMux()
	derpMux.Handle("/derp", derpserver.Handler(ds))
	derpMux.HandleFunc("/derp/probe", derpserver.ProbeHandler)
	derpMux.HandleFunc("/derp/latency-check", derpserver.ProbeHandler)

	srv := httptest.NewUnstartedServer(derpMux)
	srv.TLS = &tls.Config{
		NextProtos: []string{"http/1.1"},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	_, portStr, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("split DERP listener addr: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse DERP port: %v", err)
	}
	return &tailcfg.DERPRegion{
		RegionID:   1,
		RegionCode: "local",
		RegionName: "Local Test DERP",
		Nodes: []*tailcfg.DERPNode{{
			Name:             "1a",
			RegionID:         1,
			HostName:         "127.0.0.1",
			IPv4:             "127.0.0.1",
			DERPPort:         port,
			STUNOnly:         false,
			STUNPort:         -1,
			InsecureForTests: true,
		}},
	}
}

func TestTailcatHostAndClientEndToEndHTTPWebSocketAndTURN(t *testing.T) {
	reg := startLocalTestDERPRegion(t)

	mux := http.NewServeMux()
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		turnPort, hasTurn := RequestTURNPort(r)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"is_tailcat":    IsTailcatRequest(r),
			"authenticated": Authenticated(r),
			"peer_key":      PeerKey(r),
			"has_turn_port": hasTurn,
			"turn_port":     turnPort,
			"host_header":   r.Host,
		})
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		if !IsTailcatRequest(r) || !Authenticated(r) {
			http.Error(w, "unauthorized", http.StatusForbidden)
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			InsecureSkipVerify: true,
		})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		typ, msg, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		_ = conn.Write(r.Context(), typ, append([]byte("pong:"), msg...))
		_ = conn.Close(websocket.StatusNormalClosure, "done")
	})

	hostMgr := NewHostManager("", mux)
	defer func() { _ = hostMgr.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	hostStatus, err := hostMgr.Start(ctx, StartOptions{Region: reg})
	if err != nil {
		t.Fatalf("HostManager.Start: %v", err)
	}
	if !hostStatus.Enabled || !strings.HasPrefix(hostStatus.Address, "tc") || !hostStatus.TURNActive {
		t.Fatalf("unexpected initial host status: %+v", hostStatus)
	}

	clientMgr := NewClientManager()
	defer func() { _ = clientMgr.Close() }()

	clientStatus, err := clientMgr.Connect(ctx, ConnectOptions{
		TargetAddress: hostStatus.Address,
		ListenAddr:    "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("ClientManager.Connect: %v", err)
	}
	if !clientStatus.Active || !strings.HasPrefix(clientStatus.LocalURL, "http://127.0.0.1:") || clientStatus.TURNPort == 0 {
		t.Fatalf("unexpected client status: %+v", clientStatus)
	}

	// 1. HTTP GET over Tailcat WireGuard tunnel + verify spoofed TURN header is overwritten.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientStatus.LocalURL+"/echo", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set(TURNPortHeader, "9999") // Must be overwritten by ClientTunnel!
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /echo via Tailcat proxy: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /echo status %d: %s", resp.StatusCode, string(body))
	}

	var echo struct {
		IsTailcat     bool   `json:"is_tailcat"`
		Authenticated bool   `json:"authenticated"`
		PeerKey       string `json:"peer_key"`
		HasTurnPort   bool   `json:"has_turn_port"`
		TurnPort      int    `json:"turn_port"`
		HostHeader    string `json:"host_header"`
	}
	if err := json.Unmarshal(body, &echo); err != nil {
		t.Fatalf("unmarshal echo: %v", err)
	}
	if !echo.IsTailcat || !echo.Authenticated || echo.PeerKey == "" {
		t.Fatalf("expected authenticated Tailcat peer, got %+v", echo)
	}
	if !echo.HasTurnPort || echo.TurnPort != clientStatus.TURNPort {
		t.Fatalf("expected TURN port %d (not spoofed 9999), got %+v", clientStatus.TURNPort, echo)
	}
	if !strings.HasPrefix(echo.HostHeader, "127.0.0.1:") {
		t.Fatalf("expected preserved loopback Host header, got %q", echo.HostHeader)
	}

	// 2. WebSocket upgrade & message exchange over Tailcat WireGuard tunnel.
	wsURL := "ws" + strings.TrimPrefix(clientStatus.LocalURL, "http") + "/ws"
	wsConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("WebSocket dial over Tailcat: %v", err)
	}
	if err := wsConn.Write(ctx, websocket.MessageText, []byte("hello-tailcat")); err != nil {
		t.Fatalf("WebSocket write: %v", err)
	}
	_, wsMsg, err := wsConn.Read(ctx)
	if err != nil {
		t.Fatalf("WebSocket read: %v", err)
	}
	if string(wsMsg) != "pong:hello-tailcat" {
		t.Fatalf("unexpected WebSocket reply %q", string(wsMsg))
	}
	_ = wsConn.Close(websocket.StatusNormalClosure, "ok")

	// 3. Real TURN-over-TCP allocation through local proxy -> Tailcat :3478 -> host pion/turn/v5.
	iceSrv, ok := hostMgr.ICEServerForPort(clientStatus.TURNPort)
	if !ok || len(iceSrv.URLs) == 0 {
		t.Fatalf("expected active Tailcat TURN ICE server, got ok=%v %+v", ok, iceSrv)
	}
	wantTURNURL := fmt.Sprintf("turn:127.0.0.1:%d?transport=tcp", clientStatus.TURNPort)
	if iceSrv.URLs[0] != wantTURNURL {
		t.Fatalf("unexpected TURN URL %q, want %q", iceSrv.URLs[0], wantTURNURL)
	}

	turnTCPConn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", clientStatus.TURNPort), 5*time.Second)
	if err != nil {
		t.Fatalf("dial local Tailcat TURN proxy: %v", err)
	}
	defer func() { _ = turnTCPConn.Close() }()

	turnClient, err := turn.NewClient(&turn.ClientConfig{
		Conn:           turn.NewSTUNConn(turnTCPConn),
		TURNServerAddr: fmt.Sprintf("127.0.0.1:%d", clientStatus.TURNPort),
		Username:       iceSrv.Username,
		Password:       iceSrv.Credential,
		Realm:          tailcatTURNRealm,
	})
	if err != nil {
		t.Fatalf("turn.NewClient: %v", err)
	}
	defer turnClient.Close()
	if err := turnClient.Listen(); err != nil {
		t.Fatalf("turnClient.Listen: %v", err)
	}
	relayConn, err := turnClient.Allocate()
	if err != nil {
		t.Fatalf("turnClient.Allocate through Tailcat WireGuard tunnel: %v", err)
	}
	defer func() { _ = relayConn.Close() }()

	// Verify TURN PermissionHandler blocks relaying to arbitrary external IPs.
	if err := turnClient.CreatePermission(&net.UDPAddr{IP: net.ParseIP("198.51.100.10"), Port: 9999}); err == nil {
		t.Fatal("expected TURN PermissionHandler to reject non-local IP 198.51.100.10")
	}

	// Verify host status reports the connected WireGuard peer.
	afterStatus := hostMgr.Status()
	if afterStatus.ConnectedPeers < 1 {
		t.Fatalf("expected at least 1 connected peer in HostManager.Status(), got %+v", afterStatus)
	}

	// 4. Rotating the address mints a new tc... address and revokes old peers.
	rotated, err := hostMgr.RotateAddress(ctx)
	if err != nil {
		t.Fatalf("RotateAddress: %v", err)
	}
	if !rotated.Enabled || rotated.Address == "" || rotated.Address == hostStatus.Address {
		t.Fatalf("expected rotated address to differ from %q, got %+v", hostStatus.Address, rotated)
	}
}

func TestResolveDERPSourceAndLoopbackValidation(t *testing.T) {
	// Empty spec uses default tailcat.dev.
	if u, r, err := resolveDERPSource(""); err != nil || u != "" || r != nil {
		t.Fatalf("empty spec: got (%q, %v, %v)", u, r, err)
	}
	// Valid HTTPS URL.
	if u, r, err := resolveDERPSource("https://derp.example.com/map.json"); err != nil || u != "https://derp.example.com/map.json" || r != nil {
		t.Fatalf("https spec: got (%q, %v, %v)", u, r, err)
	}
	// Invalid scheme rejected.
	if _, _, err := resolveDERPSource("ftp://derp.example.com/map.json"); err == nil {
		t.Fatal("expected ftp:// scheme to be rejected")
	}

	// Local DERPMap JSON file loads region cleanly.
	tmp := filepath.Join(t.TempDir(), "derp.json")
	dm := tailcfg.DERPMap{
		Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{
			900: {
				RegionID:   900,
				RegionCode: "corp",
				RegionName: "Corporate Self-Hosted",
				Nodes: []*tailcfg.DERPNode{{
					Name:     "900a",
					RegionID: 900,
					HostName: "derp.corp.internal",
					IPv4:     "10.0.0.5",
				}},
			},
		},
	}
	raw, _ := json.Marshal(dm)
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	u, r, err := resolveDERPSource(tmp)
	if err != nil || u != "" || r == nil || r.RegionCode != "corp" {
		t.Fatalf("local DERPMap file: got (%q, %+v, %v)", u, r, err)
	}

	// Loopback validation for ClientTunnel proxy listener.
	if err := validateLoopbackListenAddr("127.0.0.1:0"); err != nil {
		t.Fatalf("expected 127.0.0.1:0 valid, got %v", err)
	}
	if err := validateLoopbackListenAddr("[::1]:0"); err != nil {
		t.Fatalf("expected [::1]:0 valid, got %v", err)
	}
	if err := validateLoopbackListenAddr("0.0.0.0:8080"); err == nil {
		t.Fatal("expected 0.0.0.0:8080 to be rejected")
	}
}
