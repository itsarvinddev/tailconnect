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

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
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

func doLocalAdmin(s *Server, method, path, body string) *httptest.ResponseRecorder {
	var bodyReader io.Reader
	if body != "" {
		bodyReader = bytes.NewBufferString(body)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:7443"+path, bodyReader)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:7443"
	req.Header.Set("Origin", "http://127.0.0.1:7443")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req = ownerFixture(req)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestTailcatGuestApprovalUnattendedPersistentKeyAndSameWindowProxy(t *testing.T) {
	reg := startLocalSignalingTestDERP(t)
	tcDir := t.TempDir()

	s := NewServer(ServerConfig{
		Manager: NewManager(ManagerConfig{HostName: "TailcatHost"}),
	})
	defer func() { _ = s.Close() }()

	root := http.NewServeMux()
	root.Handle("/api/", s)
	peerMux := s.PeerHandler(root)

	if err := s.ConfigureDirectNetwork(t.TempDir(), root, ""); err != nil {
		t.Fatalf("ConfigureDirectNetwork: %v", err)
	}
	if err := s.configureTailcat(tcDir, peerMux, true, tailcatp2p.StartOptions{Region: reg}); err != nil {
		t.Fatalf("configureTailcat: %v", err)
	}

	hostSt := s.TailcatStatus()
	if !hostSt.Enabled || !strings.HasPrefix(hostSt.Address, "tc") || !hostSt.TURNActive || !hostSt.RequireApproval {
		t.Fatalf("expected enabled Tailcat host in safe approval-required mode, got %+v", hostSt)
	}

	// Keep an independent Direct Network room open so we can verify Tailcat
	// rotation/tightening only closes Tailcat rooms.
	directRoom, err := s.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Direct KeepAlive",
		Mode:  protocol.RoomModeDirectNetwork,
	})
	if err != nil {
		t.Fatalf("create direct room: %v", err)
	}

	// Connect via local Desktop App's /api/network/tailcat/connect + same-window /api/tailcat/proxy/.
	connRec := doLocalAdmin(s, http.MethodPost, "/api/network/tailcat/connect", fmt.Sprintf(`{"address":%q}`, hostSt.Address))
	if connRec.Code != http.StatusOK {
		t.Fatalf("local admin tailcat connect expected 200, got %d: %s", connRec.Code, connRec.Body.String())
	}
	var clientSt tailcatp2p.ClientStatus
	if err := json.Unmarshal(connRec.Body.Bytes(), &clientSt); err != nil {
		t.Fatalf("decode client status: %v", err)
	}
	if !clientSt.Active || clientSt.ProxyPrefix != "/api/tailcat/proxy" || clientSt.TURNPort == 0 {
		t.Fatalf("unexpected desktop client status: %+v", clientSt)
	}

	// 1. Default Guest Approval Mode: health reports tailcat_guest via same-window proxy.
	healthRec := doLocalAdmin(s, http.MethodGet, "/api/tailcat/proxy/api/health", "")
	if healthRec.Code != http.StatusOK {
		t.Fatalf("GET /api/tailcat/proxy/api/health status %d: %s", healthRec.Code, healthRec.Body.String())
	}
	var remoteHealth protocol.HealthResponse
	if err := json.Unmarshal(healthRec.Body.Bytes(), &remoteHealth); err != nil {
		t.Fatalf("decode remote health: %v", err)
	}
	if remoteHealth.Mode != "tailcat_guest" {
		t.Fatalf("expected tailcat_guest health mode in approval mode, got %q", remoteHealth.Mode)
	}

	// 2. Same-window proxy blocks admin paths, and host PeerHandler blocks host-only routes in approval mode.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/tailcat/proxy/api/network/tailcat", ""},
		{http.MethodPost, "/api/tailcat/proxy/api/network/tailcat", `{"enabled":false}`},
		{http.MethodGet, "/api/tailcat/proxy/api/network/direct", ""},
		{http.MethodGet, "/api/tailcat/proxy/api/rooms", ""},
		{http.MethodPost, "/api/tailcat/proxy/api/rooms", `{"title":"Unauthorized"}`},
		{http.MethodPost, "/api/tailcat/proxy/api/direct-remote-access", `{"display_name":"Stranger"}`},
		{http.MethodGet, "/api/tailcat/proxy/api/audit", ""},
	} {
		rec := doLocalAdmin(s, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s in guest approval mode: expected 403, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 3. Stranger knocks via POST /api/connect-request -> enters pending_approval (NEVER auto-approved!).
	knockRec := doLocalAdmin(s, http.MethodPost, "/api/tailcat/proxy/api/connect-request", `{"display_name":"Helpful Friend"}`)
	if knockRec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/connect-request in approval mode: expected 202, got %d: %s", knockRec.Code, knockRec.Body.String())
	}
	var knocked protocol.JoinRoomResponse
	if err := json.Unmarshal(knockRec.Body.Bytes(), &knocked); err != nil {
		t.Fatalf("decode knock response: %v", err)
	}
	if knocked.Participant.ApprovalState != protocol.ApprovalPending || knocked.Participant.Role != protocol.RoleGuest {
		t.Fatalf("expected pending_approval guest, got %+v", knocked.Participant)
	}

	// 4. GET /api/ice through same-window proxy returns loopback TURN over WireGuard.
	icePath := fmt.Sprintf("/api/tailcat/proxy/api/ice?room=%s&token=%s", knocked.RoomID, knocked.Token)
	iceRec := doLocalAdmin(s, http.MethodGet, icePath, "")
	if iceRec.Code != http.StatusOK {
		t.Fatalf("GET %s status %d: %s", icePath, iceRec.Code, iceRec.Body.String())
	}
	var iceBody protocol.ICEServersResponse
	if err := json.Unmarshal(iceRec.Body.Bytes(), &iceBody); err != nil {
		t.Fatalf("decode /api/ice: %v", err)
	}
	wantTURN := fmt.Sprintf("turn:127.0.0.1:%d?transport=tcp", clientSt.TURNPort)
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

	// 5. Switch to Unattended Self-Machine Mode + Persistent Key -> instant direct-remote-access works.
	unattRec := doLocalAdmin(s, http.MethodPost, "/api/network/tailcat", `{"require_approval":false,"persist_key":true}`)
	if unattRec.Code != http.StatusOK {
		t.Fatalf("enable unattended mode: expected 200, got %d: %s", unattRec.Code, unattRec.Body.String())
	}
	var unattSt tailcatp2p.HostStatus
	if err := json.Unmarshal(unattRec.Body.Bytes(), &unattSt); err != nil {
		t.Fatalf("decode unattended status: %v", err)
	}
	if unattSt.RequireApproval || !unattSt.PersistKey {
		t.Fatalf("expected require_approval=false persist_key=true, got %+v", unattSt)
	}

	healthDirectRec := doLocalAdmin(s, http.MethodGet, "/api/tailcat/proxy/api/health", "")
	var directHealth protocol.HealthResponse
	_ = json.Unmarshal(healthDirectRec.Body.Bytes(), &directHealth)
	if directHealth.Mode != "tailcat_direct" {
		t.Fatalf("expected tailcat_direct health mode in unattended mode, got %q", directHealth.Mode)
	}

	draRec := doLocalAdmin(s, http.MethodPost, "/api/tailcat/proxy/api/direct-remote-access", `{"display_name":"My Laptop","direct_remote":true}`)
	if draRec.Code != http.StatusOK {
		t.Fatalf("POST /api/direct-remote-access in unattended mode: expected 200, got %d: %s", draRec.Code, draRec.Body.String())
	}
	var dra protocol.JoinRoomResponse
	if err := json.Unmarshal(draRec.Body.Bytes(), &dra); err != nil {
		t.Fatalf("decode direct remote access: %v", err)
	}
	if !dra.DirectRemote || dra.Participant.ApprovalState != protocol.ApprovalApproved {
		t.Fatalf("expected approved direct_remote participant, got %+v", dra)
	}

	// 6. Tightening back to approval-required immediately closes Tailcat rooms, preserving Direct Network room.
	tightenRec := doLocalAdmin(s, http.MethodPost, "/api/network/tailcat", `{"require_approval":true}`)
	if tightenRec.Code != http.StatusOK {
		t.Fatalf("tighten approval mode: expected 200, got %d: %s", tightenRec.Code, tightenRec.Body.String())
	}
	if rAfter, err := s.manager.GetRoom(dra.RoomID); err == nil && !rAfter.Closed {
		t.Fatal("expected Tailcat unattended room to be closed after tightening to approval-required mode")
	}
	if dAfter, err := s.manager.GetRoom(directRoom.ID); err != nil || dAfter.Closed {
		t.Fatalf("expected Direct Network room to remain open, got err=%v closed=%v", err, dAfter.Closed)
	}

	// 7. Persistent key survives HostManager restart (same tc... address!), then RotateAddress changes it.
	savedAddr := unattSt.Address
	_ = doLocalAdmin(s, http.MethodPost, "/api/network/tailcat", `{"enabled":false}`)
	restartMgr := tailcatp2p.NewHostManager(tcDir, peerMux)
	defer func() { _ = restartMgr.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	restartedSt, err := restartMgr.Start(ctx, tailcatp2p.StartOptions{Region: reg})
	if err != nil {
		t.Fatalf("restart HostManager with persisted key: %v", err)
	}
	if restartedSt.Address != savedAddr {
		t.Fatalf("expected persistent key to preserve address %q across restart, got %q", savedAddr, restartedSt.Address)
	}
	rotatedSt, err := restartMgr.RotateAddress(ctx)
	if err != nil {
		t.Fatalf("RotateAddress: %v", err)
	}
	if rotatedSt.Address == savedAddr {
		t.Fatalf("expected RotateAddress to mint a fresh tc... address different from %q", savedAddr)
	}
}
