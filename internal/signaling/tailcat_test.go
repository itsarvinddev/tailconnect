package signaling

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"tailscale.com/derp/derpserver"
	"tailscale.com/envknob"
	"tailscale.com/net/netcheck"
	"tailscale.com/syncs"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"

	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/tailcatp2p"
)

func startLocalSignalingTestDERP(t *testing.T) *tailcfg.DERPRegion {
	t.Helper()
	envknob.Setenv("IN_TS_TEST", "true")
	netcheck.HookStartCaptivePortalDetection.SetForTest(func(ctx context.Context, c *netcheck.Client, dm *tailcfg.DERPMap, preferredDERP tailcfg.DERPRegionID, setCaptivePortal func(bool)) (done <-chan struct{}, stop func()) {
		return syncs.ClosedChan(), func() {}
	})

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
		t.Fatalf("split DERP addr: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse DERP port: %v", err)
	}
	return &tailcfg.DERPRegion{
		RegionID:   1,
		RegionCode: "local",
		RegionName: "Local Signaling Test DERP",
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

func TestTailcatSignalingRoutePolicyICETURNAndRevocation(t *testing.T) {
	reg := startLocalSignalingTestDERP(t)

	s := NewServer(ServerConfig{
		Manager: NewManager(ManagerConfig{HostName: "TailcatHost"}),
	})
	defer func() { _ = s.Close() }()

	root := http.NewServeMux()
	root.Handle("/api/", s)
	if err := s.ConfigureDirectNetwork(t.TempDir(), root, ""); err != nil {
		t.Fatalf("ConfigureDirectNetwork: %v", err)
	}
	if err := s.configureTailcat(root, true, tailcatp2p.StartOptions{Region: reg}); err != nil {
		t.Fatalf("configureTailcat: %v", err)
	}

	hostSt := s.TailcatStatus()
	if !hostSt.Enabled || !strings.HasPrefix(hostSt.Address, "tc") || !hostSt.TURNActive {
		t.Fatalf("expected enabled Tailcat host status, got %+v", hostSt)
	}

	// Keep an independent Direct Network room open so we can verify Tailcat
	// rotation/disable only closes Tailcat rooms.
	directRoom, err := s.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Direct KeepAlive",
		Mode:  protocol.RoomModeDirectNetwork,
	})
	if err != nil {
		t.Fatalf("create direct room: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tunnel, err := tailcatp2p.Connect(ctx, tailcatp2p.ConnectOptions{
		TargetAddress: hostSt.Address,
		ListenAddr:    "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("tailcatp2p.Connect: %v", err)
	}
	defer func() { _ = tunnel.Close() }()

	// 1. Remote Tailcat peer creates a room -> mode forced to RoomModeTailcat.
	createReq, err := http.NewRequestWithContext(ctx, http.MethodPost, tunnel.LocalURL()+"/api/rooms", strings.NewReader(`{"title":"P2P Desk"}`))
	if err != nil {
		t.Fatal(err)
	}
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("Origin", tunnel.LocalURL())
	resp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatalf("POST /api/rooms over Tailcat: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/rooms status %d: %s", resp.StatusCode, string(raw))
	}
	var created protocol.CreateRoomResponse
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("decode created room: %v", err)
	}
	if created.Room.Mode != protocol.RoomModeTailcat {
		t.Fatalf("expected room mode %q, got %q", protocol.RoomModeTailcat, created.Room.Mode)
	}

	// 2. GET /api/ice over Tailcat returns turn:127.0.0.1:<tunnel.TURNPort()>?transport=tcp.
	iceURL := fmt.Sprintf("%s/api/ice?room=%s&token=%s", tunnel.LocalURL(), created.Room.ID, created.Room.Token)
	iceResp, err := http.Get(iceURL)
	if err != nil {
		t.Fatalf("GET /api/ice over Tailcat: %v", err)
	}
	iceRaw, _ := io.ReadAll(iceResp.Body)
	_ = iceResp.Body.Close()
	if iceResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/ice status %d: %s", iceResp.StatusCode, string(iceRaw))
	}
	var iceBody protocol.ICEServersResponse
	if err := json.Unmarshal(iceRaw, &iceBody); err != nil {
		t.Fatalf("decode /api/ice: %v", err)
	}
	wantTURN := fmt.Sprintf("turn:127.0.0.1:%d?transport=tcp", tunnel.TURNPort())
	foundTURN := false
	for _, srv := range iceBody.ICEServers {
		for _, u := range srv.URLs {
			if u == wantTURN && srv.Username != "" && srv.Credential != "" {
				foundTURN = true
			}
		}
	}
	if !foundTURN {
		t.Fatalf("expected %q with credentials in /api/ice response, got %+v", wantTURN, iceBody.ICEServers)
	}

	// 3. Remote Tailcat peer is strictly blocked from local-only admin endpoints.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/network/tailcat", ""},
		{http.MethodPost, "/api/network/tailcat", `{"enabled":false}`},
		{http.MethodGet, "/api/network/tailcat/connect", ""},
		{http.MethodPost, "/api/network/tailcat/connect", `{"disconnect":true}`},
		{http.MethodGet, "/api/network/direct", ""},
		{http.MethodGet, "/api/system/secure-desktop", ""},
	} {
		var bodyReader io.Reader
		if tc.body != "" {
			bodyReader = strings.NewReader(tc.body)
		}
		adminReq, _ := http.NewRequestWithContext(ctx, tc.method, tunnel.LocalURL()+tc.path, bodyReader)
		if tc.body != "" {
			adminReq.Header.Set("Content-Type", "application/json")
		}
		adminReq.Header.Set("Origin", tunnel.LocalURL())
		adminResp, err := http.DefaultClient.Do(adminReq)
		if err != nil {
			t.Fatalf("%s %s over Tailcat: %v", tc.method, tc.path, err)
		}
		adminRaw, _ := io.ReadAll(adminResp.Body)
		_ = adminResp.Body.Close()
		if adminResp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s %s over Tailcat: expected 403, got %d: %s", tc.method, tc.path, adminResp.StatusCode, string(adminRaw))
		}
	}

	// 4. Local loopback admin rotates Tailcat address -> closes Tailcat room only.
	rotReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/network/tailcat", bytes.NewBufferString(`{"rotate_address":true}`))
	rotReq.RemoteAddr = "127.0.0.1:54321"
	rotReq.Host = "127.0.0.1:7443"
	rotReq.Header.Set("Origin", "http://127.0.0.1:7443")
	rotReq.Header.Set("Content-Type", "application/json")
	rotRec := httptest.NewRecorder()
	s.ServeHTTP(rotRec, rotReq)
	if rotRec.Code != http.StatusOK {
		t.Fatalf("local admin rotate expected 200, got %d: %s", rotRec.Code, rotRec.Body.String())
	}
	var rotated tailcatp2p.HostStatus
	if err := json.Unmarshal(rotRec.Body.Bytes(), &rotated); err != nil {
		t.Fatalf("decode rotated status: %v", err)
	}
	if !rotated.Enabled || rotated.Address == hostSt.Address {
		t.Fatalf("expected new Tailcat address after rotation, got %+v", rotated)
	}

	if rAfter, err := s.manager.GetRoom(created.Room.ID); err == nil && !rAfter.Closed {
		t.Fatal("expected Tailcat room to be closed after Tailcat address rotation")
	}
	if dAfter, err := s.manager.GetRoom(directRoom.ID); err != nil || dAfter.Closed {
		t.Fatalf("expected Direct Network room to remain open after Tailcat rotation, got err=%v closed=%v", err, dAfter.Closed)
	}

	// 5. Local admin connect API connects to rotated host and disconnects cleanly.
	connBody := fmt.Sprintf(`{"address":%q}`, rotated.Address)
	connReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/network/tailcat/connect", strings.NewReader(connBody))
	connReq.RemoteAddr = "127.0.0.1:54321"
	connReq.Host = "127.0.0.1:7443"
	connReq.Header.Set("Origin", "http://127.0.0.1:7443")
	connReq.Header.Set("Content-Type", "application/json")
	connRec := httptest.NewRecorder()
	s.ServeHTTP(connRec, connReq)
	if connRec.Code != http.StatusOK {
		t.Fatalf("local admin tailcat connect expected 200, got %d: %s", connRec.Code, connRec.Body.String())
	}
	var clientSt tailcatp2p.ClientStatus
	if err := json.Unmarshal(connRec.Body.Bytes(), &clientSt); err != nil {
		t.Fatalf("decode client status: %v", err)
	}
	if !clientSt.Active || !strings.HasPrefix(clientSt.LocalURL, "http://127.0.0.1:") {
		t.Fatalf("expected active desktop Tailcat client tunnel, got %+v", clientSt)
	}

	discReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/network/tailcat/connect", strings.NewReader(`{"disconnect":true}`))
	discReq.RemoteAddr = "127.0.0.1:54321"
	discReq.Host = "127.0.0.1:7443"
	discReq.Header.Set("Origin", "http://127.0.0.1:7443")
	discReq.Header.Set("Content-Type", "application/json")
	discRec := httptest.NewRecorder()
	s.ServeHTTP(discRec, discReq)
	if discRec.Code != http.StatusOK {
		t.Fatalf("local admin tailcat disconnect expected 200, got %d: %s", discRec.Code, discRec.Body.String())
	}
}
