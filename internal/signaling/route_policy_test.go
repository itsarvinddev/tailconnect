package signaling

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/directnet"
	"github.com/itsarvinddev/tailconnect/internal/privacy"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type policyRoute struct {
	method string
	path   string
	body   string
}

func newRoutePolicyServer(t *testing.T, cfg ServerConfig) *Server {
	t.Helper()
	if cfg.Manager == nil {
		cfg.Manager = NewManager(ManagerConfig{HostName: "policy-host"})
	}
	if cfg.Node == nil {
		cfg.Node = nodeReturning(malloryLogin)
	}
	srv := NewServer(cfg)
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

func assertJSONError(t *testing.T, label string, rec *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("%s: status = %d, want %d (body=%s)", label, rec.Code, wantStatus, rec.Body.String())
	}
	if wantCode != "" {
		var errResp protocol.ErrorResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
			t.Fatalf("%s: invalid JSON error body %q: %v", label, rec.Body.String(), err)
		}
		if errResp.Code != wantCode {
			t.Fatalf("%s: error code = %q, want %q (body=%s)", label, errResp.Code, wantCode, rec.Body.String())
		}
	}
}

func TestRoutePolicy_LoopbackLocalRoutes(t *testing.T) {
	srv := newRoutePolicyServer(t, ServerConfig{})
	ownerSrv := newRoutePolicyServer(t, ServerConfig{Node: nodeReturning(ownerLogin)})

	routes := []policyRoute{
		{http.MethodGet, "/api/remote/probe?target=http://127.0.0.1:9999", ""},
		{http.MethodGet, "/api/remote/http/127.0.0.1:9999/api/health", ""},
		{http.MethodPost, "/api/remote/http/127.0.0.1:9999/api/rooms", `{}`},
		{http.MethodGet, "/api/local/mac-unlock/session", ""},
		{http.MethodPost, "/api/local/mac-unlock/session", `{"disconnect":true}`},
		{http.MethodGet, "/api/local/mac-unlock", ""},
		{http.MethodPost, "/api/local/mac-unlock", `{"device_id":"fixture","approve":true}`},
		{http.MethodGet, "/api/local/input/ws", ""},
		{http.MethodPost, "/api/local/input/release", `{}`},
		{http.MethodGet, "/api/local/share/status", ""},
		{http.MethodPost, "/api/local/share/start", `{}`},
		{http.MethodPost, "/api/local/share/stop", `{}`},
		{http.MethodGet, "/api/local/clipboard/read", ""},
		{http.MethodPost, "/api/local/clipboard/write", `{"text":"hi"}`},
		{http.MethodGet, "/api/local/overlay/status", ""},
		{http.MethodPost, "/api/local/overlay/hud", `{}`},
		{http.MethodPost, "/api/local/overlay/annotation", `{}`},
		{http.MethodPost, "/api/local/overlay/cursor", `{}`},
		{http.MethodPost, "/api/local/overlay/clear", `{}`},
	}

	for _, rt := range routes {
		t.Run(rt.method+" "+rt.path, func(t *testing.T) {
			req := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			req.RemoteAddr = "198.51.100.42:12345"
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			assertJSONError(t, "non-loopback ServeHTTP", rec, http.StatusForbidden, "loopback_only")

			reqPeer := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqPeer.RemoteAddr = "198.51.100.42:12345"
			recPeer := httptest.NewRecorder()
			srv.PeerHandler(srv).ServeHTTP(recPeer, reqPeer)
			assertJSONError(t, "non-loopback PeerHandler", recPeer, http.StatusForbidden, "host_only")

			reqOwner := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqOwner.RemoteAddr = "100.64.0.9:12345"
			recOwner := httptest.NewRecorder()
			ownerSrv.PeerHandler(ownerSrv).ServeHTTP(recOwner, reqOwner)
			assertJSONError(t, "remote owner login PeerHandler", recOwner, http.StatusForbidden, "loopback_only")

			reqRebind := httptest.NewRequest(rt.method, "http://evil.example"+rt.path, strings.NewReader(rt.body))
			reqRebind.RemoteAddr = "127.0.0.1:12345"
			recRebind := httptest.NewRecorder()
			srv.ServeHTTP(recRebind, reqRebind)
			assertJSONError(t, "DNS rebinding Host", recRebind, http.StatusForbidden, "loopback_only")

			reqOrigin := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqOrigin.RemoteAddr = "127.0.0.1:12345"
			reqOrigin.Header.Set("Origin", "https://evil.example")
			recOrigin := httptest.NewRecorder()
			srv.ServeHTTP(recOrigin, reqOrigin)
			assertJSONError(t, "cross-origin Origin", recOrigin, http.StatusForbidden, "origin_rejected")

			reqSFS := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqSFS.RemoteAddr = "127.0.0.1:12345"
			reqSFS.Header.Set("Sec-Fetch-Site", "cross-site")
			recSFS := httptest.NewRecorder()
			srv.ServeHTTP(recSFS, reqSFS)
			assertJSONError(t, "Sec-Fetch-Site cross-site", recSFS, http.StatusForbidden, "origin_rejected")

			reqGuest := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqGuest.RemoteAddr = "127.0.0.1:12345"
			recGuest := httptest.NewRecorder()
			srv.GuestHandler().ServeHTTP(recGuest, reqGuest)
			assertJSONError(t, "GuestHandler isolation", recGuest, http.StatusForbidden, "funnel_forbidden")
		})
	}
}

func TestRoutePolicy_LocalAdminRoutes(t *testing.T) {
	srv := newRoutePolicyServer(t, ServerConfig{})
	ownerSrv := newRoutePolicyServer(t, ServerConfig{Node: nodeReturning(ownerLogin)})

	routes := []policyRoute{
		{http.MethodGet, "/api/system/secure-desktop", ""},
		{http.MethodPost, "/api/system/secure-desktop", `{"action":"install"}`},
		{http.MethodPost, "/api/system/open-url", `{"url":"https://login.tailscale.com/a/test"}`},
		{http.MethodPost, "/api/system/viewer-window", `{"target":"tailconnect-1.tailabc123.ts.net","label":"Laptop"}`},
		{http.MethodPost, "/api/system/viewer-ticket", `{"ticket":"00"}`},
		{http.MethodGet, "/api/network/direct", ""},
		{http.MethodPost, "/api/network/direct", `{"enabled":false}`},
		{http.MethodPost, "/api/displays/driver/install", `{"approve":true}`},
	}

	for _, rt := range routes {
		t.Run(rt.method+" "+rt.path, func(t *testing.T) {
			req := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			req.RemoteAddr = "198.51.100.42:12345"
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			assertJSONError(t, "non-loopback ServeHTTP", rec, http.StatusForbidden, "local_only")

			reqOwner := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqOwner.RemoteAddr = "100.64.0.9:12345"
			reqOwner.Header.Set("Content-Type", "application/json")
			recOwner := httptest.NewRecorder()
			ownerSrv.PeerHandler(ownerSrv).ServeHTTP(recOwner, reqOwner)
			assertJSONError(t, "remote owner login PeerHandler", recOwner, http.StatusForbidden, "local_only")

			reqRebind := httptest.NewRequest(rt.method, "http://evil.example"+rt.path, strings.NewReader(rt.body))
			reqRebind.RemoteAddr = "127.0.0.1:12345"
			reqRebind.Header.Set("Content-Type", "application/json")
			recRebind := httptest.NewRecorder()
			srv.ServeHTTP(recRebind, reqRebind)
			assertJSONError(t, "DNS rebinding Host", recRebind, http.StatusForbidden, "local_only")

			reqOrigin := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqOrigin.RemoteAddr = "127.0.0.1:12345"
			reqOrigin.Header.Set("Content-Type", "application/json")
			reqOrigin.Header.Set("Origin", "https://evil.example")
			recOrigin := httptest.NewRecorder()
			srv.ServeHTTP(recOrigin, reqOrigin)
			assertJSONError(t, "cross-origin Origin", recOrigin, http.StatusForbidden, "origin_rejected")

			reqSFS := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqSFS.RemoteAddr = "127.0.0.1:12345"
			reqSFS.Header.Set("Content-Type", "application/json")
			reqSFS.Header.Set("Sec-Fetch-Site", "cross-site")
			recSFS := httptest.NewRecorder()
			srv.ServeHTTP(recSFS, reqSFS)
			assertJSONError(t, "Sec-Fetch-Site cross-site", recSFS, http.StatusForbidden, "origin_rejected")

			if rt.method != http.MethodGet {
				reqText := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
				reqText.RemoteAddr = "127.0.0.1:12345"
				reqText.Header.Set("Content-Type", "text/plain")
				recText := httptest.NewRecorder()
				srv.ServeHTTP(recText, reqText)
				assertJSONError(t, "non-JSON Content-Type", recText, http.StatusUnsupportedMediaType, "json_required")
			}

			reqGuest := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqGuest.RemoteAddr = "127.0.0.1:12345"
			reqGuest.Header.Set("Content-Type", "application/json")
			recGuest := httptest.NewRecorder()
			srv.GuestHandler().ServeHTTP(recGuest, reqGuest)
			assertJSONError(t, "GuestHandler isolation", recGuest, http.StatusForbidden, "funnel_forbidden")
		})
	}

	root := http.NewServeMux()
	root.Handle("/api/", srv)
	root.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	if err := srv.ConfigureDirectNetwork(t.TempDir(), root, "127.0.0.1:0"); err != nil {
		t.Fatalf("ConfigureDirectNetwork: %v", err)
	}
	st := srv.directNetwork.Status()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New: %v", err)
	}
	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		Jar:       jar,
	}
	authResp, err := client.Get(st.URLs[0])
	if err != nil {
		t.Fatalf("direct auth GET: %v", err)
	}
	_ = authResp.Body.Close()

	for _, rt := range append(routes,
		policyRoute{http.MethodGet, "/api/local/clipboard/read", ""},
		policyRoute{http.MethodGet, "/api/remote/probe?target=http://127.0.0.1:9999", ""},
	) {
		req, err := http.NewRequest(rt.method, "https://"+st.Address+rt.path, strings.NewReader(rt.body))
		if err != nil {
			t.Fatalf("new direct request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("direct request %s %s: %v", rt.method, rt.path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("Direct Network %s %s = %d, want 403", rt.method, rt.path, resp.StatusCode)
		}
	}
}

func TestRoutePolicy_HostOnlyRoutesAndGuestIsolation(t *testing.T) {
	srv := newRoutePolicyServer(t, ServerConfig{})

	hostOnlyRoutes := []policyRoute{
		{http.MethodGet, "/api/rooms", ""},
		{http.MethodPost, "/api/rooms", `{}`},
		{http.MethodGet, "/api/rooms/rm_1", ""},
		{http.MethodPatch, "/api/rooms/rm_1/settings", `{}`},
		{http.MethodDelete, "/api/rooms/rm_1", ""},
		{http.MethodPost, "/api/rooms/rm_1/approve", `{}`},
		{http.MethodPost, "/api/rooms/rm_1/revoke", `{}`},
		{http.MethodPost, "/api/rooms/rm_1/permissions", `{}`},
		{http.MethodGet, "/api/rooms/rm_1/stats", ""},
		{http.MethodPost, "/api/direct-remote-access", `{}`},
		{http.MethodPost, "/api/input/panic", ""},
		{http.MethodGet, "/api/capture/status", ""},
		{http.MethodPost, "/api/capture/start", `{}`},
		{http.MethodPost, "/api/capture/stop", ""},
		{http.MethodGet, "/api/transfers/destinations", ""},
		{http.MethodGet, "/api/transfers", ""},
		{http.MethodPost, "/api/transfers", `{}`},
		{http.MethodPost, "/api/transfers/tr_1/approve", ""},
		{http.MethodPost, "/api/transfers/tr_1/reject", ""},
		{http.MethodPost, "/api/transfers/tr_1/cancel", ""},
		{http.MethodPost, "/api/transfers/tr_1/chunks", "x"},
		{http.MethodGet, "/api/transfers/tr_1/chunks", ""},
		{http.MethodPost, "/api/transfers/tr_1/finalize", ""},
		{http.MethodGet, "/api/clipboard", ""},
		{http.MethodPost, "/api/clipboard/sync", `{}`},
		{http.MethodGet, "/api/tailnet/status", ""},
		{http.MethodGet, "/api/tailnet/peers", ""},
		{http.MethodPost, "/api/tailnet/login", ""},
		{http.MethodPost, "/api/tailnet/funnel", `{}`},
		{http.MethodGet, "/api/tailnet/invites", ""},
		{http.MethodPost, "/api/tailnet/invites", `{}`},
		{http.MethodDelete, "/api/tailnet/invites/inv_1", ""},
		{http.MethodGet, "/api/audit", ""},
		{http.MethodGet, "/api/peers", ""},
		{http.MethodPost, "/api/peers", `{}`},
		{http.MethodPatch, "/api/peers/p_1", `{}`},
		{http.MethodDelete, "/api/peers/p_1", ""},
		{http.MethodGet, "/api/system/readiness", ""},
		{http.MethodPost, "/api/system/open-settings", `{"pane":"accessibility"}`},
		{http.MethodGet, "/api/system/update", ""},
		{http.MethodGet, "/api/system/update/download", ""},
		{http.MethodGet, "/api/system/update/apply", ""},
		{http.MethodPost, "/api/system/update/apply", `{"expected_version":"2.0.0"}`},
		{http.MethodPost, "/api/audio/models/deepfilternet3/install", ""},
		{http.MethodDelete, "/api/audio/models/deepfilternet3", ""},
		{http.MethodGet, "/api/settings/telemetry", ""},
		{http.MethodPatch, "/api/settings/telemetry", `{}`},
		{http.MethodPut, "/api/settings/telemetry", `{}`},
		{http.MethodPost, "/api/telemetry/crash", `{}`},
		{http.MethodGet, "/api/displays/manage", ""},
		{http.MethodPost, "/api/displays/virtual", `{}`},
		{http.MethodDelete, "/api/displays/virtual/disp_1", ""},
		{http.MethodPost, "/api/displays/disp_1/mode", `{}`},
		{http.MethodGet, "/api/wake/targets", ""},
		{http.MethodPost, "/api/wake", `{}`},
		{http.MethodGet, "/api/lan", ""},
	}

	for _, rt := range hostOnlyRoutes {
		t.Run(rt.method+" "+rt.path, func(t *testing.T) {
			reqPeer := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqPeer.RemoteAddr = "198.51.100.42:12345"
			recPeer := httptest.NewRecorder()
			srv.PeerHandler(srv).ServeHTTP(recPeer, reqPeer)
			assertJSONError(t, "non-loopback PeerHandler", recPeer, http.StatusForbidden, "host_only")

			reqGuest := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqGuest.RemoteAddr = "127.0.0.1:12345"
			recGuest := httptest.NewRecorder()
			srv.GuestHandler().ServeHTTP(recGuest, reqGuest)
			assertJSONError(t, "GuestHandler isolation", recGuest, http.StatusForbidden, "funnel_forbidden")

			if isStateChangingMethod(rt.method) {
				reqOrigin := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
				reqOrigin.RemoteAddr = "127.0.0.1:12345"
				reqOrigin.Header.Set("Content-Type", "application/json")
				reqOrigin.Header.Set("Origin", "https://evil.example")
				recOrigin := httptest.NewRecorder()
				srv.ServeHTTP(recOrigin, reqOrigin)
				assertJSONError(t, "cross-origin ServeHTTP", recOrigin, http.StatusForbidden, "origin_rejected")

				reqSFS := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
				reqSFS.RemoteAddr = "127.0.0.1:12345"
				reqSFS.Header.Set("Content-Type", "application/json")
				reqSFS.Header.Set("Sec-Fetch-Site", "cross-site")
				recSFS := httptest.NewRecorder()
				srv.PeerHandler(srv).ServeHTTP(recSFS, reqSFS)
				assertJSONError(t, "Sec-Fetch-Site PeerHandler", recSFS, http.StatusForbidden, "origin_rejected")
			}
		})
	}

	for _, rt := range []policyRoute{
		{http.MethodPost, "/api/system/open-settings", `{"pane":"accessibility"}`},
		{http.MethodPost, "/api/system/update/apply", `{"expected_version":"2.0.0"}`},
	} {
		reqRemote := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
		reqRemote.RemoteAddr = "198.51.100.42:12345"
		reqRemote.Header.Set("Content-Type", "application/json")
		recRemote := httptest.NewRecorder()
		srv.ServeHTTP(recRemote, reqRemote)
		assertJSONError(t, "withHostJSON non-loopback "+rt.path, recRemote, http.StatusForbidden, "host_only")

		reqText := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
		reqText.RemoteAddr = "127.0.0.1:12345"
		reqText.Header.Set("Content-Type", "text/plain")
		recText := httptest.NewRecorder()
		srv.ServeHTTP(recText, reqText)
		assertJSONError(t, "withHostJSON text/plain "+rt.path, recText, http.StatusUnsupportedMediaType, "json_required")
	}
}

func TestRoutePolicy_DirectHandlerGuardsEnforcedWithoutMux(t *testing.T) {
	srv := newRoutePolicyServer(t, ServerConfig{})

	for _, tc := range []struct {
		name, host, remote, origin, sfs, wantCode string
	}{
		{"non-loopback", "127.0.0.1:7443", "198.51.100.42:12345", "", "", "loopback_only"},
		{"dns-rebinding", "evil.example", "127.0.0.1:12345", "", "", "loopback_only"},
		{"cross-origin", "127.0.0.1:7443", "127.0.0.1:12345", "https://evil.example", "", "origin_rejected"},
		{"cross-site", "127.0.0.1:7443", "127.0.0.1:12345", "", "cross-site", "origin_rejected"},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/api/local/clipboard/read", nil)
		req.RemoteAddr = tc.remote
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if tc.sfs != "" {
			req.Header.Set("Sec-Fetch-Site", tc.sfs)
		}
		rec := httptest.NewRecorder()
		srv.handleLocalClipboardRead(rec, req)
		assertJSONError(t, "direct handleLocalClipboardRead/"+tc.name, rec, http.StatusForbidden, tc.wantCode)
	}

	for _, tc := range []struct {
		name, method, host, remote, origin, sfs, ct string
		wantStatus                                  int
		wantCode                                    string
	}{
		{"non-loopback", http.MethodGet, "127.0.0.1:7443", "198.51.100.42:12345", "", "", "", http.StatusForbidden, "local_only"},
		{"dns-rebinding", http.MethodGet, "evil.example", "127.0.0.1:12345", "", "", "", http.StatusForbidden, "local_only"},
		{"cross-origin", http.MethodGet, "127.0.0.1:7443", "127.0.0.1:12345", "https://evil.example", "", "", http.StatusForbidden, "origin_rejected"},
		{"cross-site", http.MethodGet, "127.0.0.1:7443", "127.0.0.1:12345", "", "cross-site", "", http.StatusForbidden, "origin_rejected"},
		{"non-json-post", http.MethodPost, "127.0.0.1:7443", "127.0.0.1:12345", "", "", "text/plain", http.StatusUnsupportedMediaType, "json_required"},
	} {
		req := httptest.NewRequest(tc.method, "http://"+tc.host+"/api/network/direct", strings.NewReader(`{"enabled":false}`))
		req.RemoteAddr = tc.remote
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if tc.sfs != "" {
			req.Header.Set("Sec-Fetch-Site", tc.sfs)
		}
		if tc.ct != "" {
			req.Header.Set("Content-Type", tc.ct)
		}
		rec := httptest.NewRecorder()
		srv.handleDirectNetwork(rec, req)
		assertJSONError(t, "direct handleDirectNetwork/"+tc.name, rec, tc.wantStatus, tc.wantCode)
	}
}

func TestRoutePolicy_GuestAccessibleRoutesReachableAndSanitized(t *testing.T) {
	srv := newRoutePolicyServer(t, ServerConfig{})
	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Guest Policy Room",
		Mode:  protocol.RoomModeGuestFunnel,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	hReq := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	hReq.RemoteAddr = "198.51.100.42:12345"
	hRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusOK {
		t.Fatalf("guest /api/health = %d, want 200", hRec.Code)
	}
	var health protocol.HealthResponse
	if err := json.Unmarshal(hRec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode guest health: %v", err)
	}
	if health.Mode != "guest_funnel" || health.AuthURL != "" || len(health.TailnetIPs) != 0 || len(health.LAN) != 0 {
		t.Fatalf("guest health leaked host internals: %+v", health)
	}

	guestRoutes := []policyRoute{
		{http.MethodGet, "/api/ice", ""},
		{http.MethodGet, "/api/rooms/" + room.ID + "/info?token=" + room.Token, ""},
		{http.MethodPost, "/api/rooms/join-by-pin", `{"pin":"` + room.PIN + `","display_name":"Guest"}`},
		{http.MethodPost, "/api/rooms/" + room.ID + "/join", `{"token":"` + room.Token + `","pin":"` + room.PIN + `","display_name":"Guest2"}`},
		{http.MethodGet, "/api/rooms/" + room.ID + "/meet", ""},
		{http.MethodGet, "/api/rooms/" + room.ID + "/chat", ""},
		{http.MethodPost, "/api/rooms/" + room.ID + "/chat", `{"body":"hi"}`},
		{http.MethodGet, "/api/rooms/" + room.ID + "/clipboard", ""},
		{http.MethodPost, "/api/rooms/" + room.ID + "/clipboard", `{}`},
		{http.MethodGet, "/api/rooms/" + room.ID + "/transfers", ""},
		{http.MethodGet, "/api/rooms/" + room.ID + "/transfers/destinations", ""},
		{http.MethodPost, "/api/rooms/" + room.ID + "/leave", ""},
		{http.MethodPost, "/api/rooms/" + room.ID + "/direct-disconnect", ""},
	}
	for _, rt := range guestRoutes {
		req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
		req.RemoteAddr = "198.51.100.42:12345"
		rec := httptest.NewRecorder()
		srv.GuestHandler().ServeHTTP(rec, req)
		if code := errorCode(t, rec); code == "funnel_forbidden" || code == "host_only" {
			t.Fatalf("guest route %s %s unexpectedly rejected with %q (%d)", rt.method, rt.path, code, rec.Code)
		}
	}
}

func TestRoutePolicy_FeatureModuleDisableFlags(t *testing.T) {
	srv := newRoutePolicyServer(t, ServerConfig{
		DisableB2BRelay:    true,
		DisableRemoteProxy: true,
	})

	if srv.b2b != nil {
		t.Fatal("expected s.b2b == nil when DisableB2BRelay is true")
	}

	b2bRoutes := []policyRoute{
		{http.MethodOptions, "/api/b2b/rooms", ""},
		{http.MethodPost, "/api/b2b/rooms", `{"host_name":"Browser"}`},
		{http.MethodPost, "/api/b2b/rooms/b2b_1/join", `{"token":"t","pin":"123456"}`},
		{http.MethodGet, "/api/b2b/rooms/b2b_1/ws?role=host&token=t", ""},
	}
	for _, rt := range b2bRoutes {
		req := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
		req.RemoteAddr = "127.0.0.1:12345"
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		assertJSONError(t, "ServeHTTP "+rt.method+" "+rt.path, rec, http.StatusServiceUnavailable, "b2b_disabled")

		gReq := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
		gReq.RemoteAddr = "198.51.100.42:12345"
		gRec := httptest.NewRecorder()
		srv.GuestHandler().ServeHTTP(gRec, gReq)
		assertJSONError(t, "GuestHandler "+rt.method+" "+rt.path, gRec, http.StatusServiceUnavailable, "b2b_disabled")
	}

	remoteRoutes := []policyRoute{
		{http.MethodGet, "/api/remote/probe?target=http://127.0.0.1:9999", ""},
		{http.MethodGet, "/api/remote/http/127.0.0.1:9999/api/health", ""},
		{http.MethodPost, "/api/remote/http/127.0.0.1:9999/api/rooms", `{}`},
	}
	for _, rt := range remoteRoutes {
		req := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
		req.RemoteAddr = "127.0.0.1:12345"
		req = ownerFixture(req)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		assertJSONError(t, "loopback disabled remote "+rt.path, rec, http.StatusServiceUnavailable, "remote_proxy_disabled")

		nonLoop := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
		nonLoop.RemoteAddr = "198.51.100.42:12345"
		nonLoopRec := httptest.NewRecorder()
		srv.ServeHTTP(nonLoopRec, nonLoop)
		assertJSONError(t, "non-loopback disabled remote "+rt.path, nonLoopRec, http.StatusForbidden, "loopback_only")

		rebind := httptest.NewRequest(rt.method, "http://evil.example"+rt.path, strings.NewReader(rt.body))
		rebind.RemoteAddr = "127.0.0.1:12345"
		rebindRec := httptest.NewRecorder()
		srv.ServeHTTP(rebindRec, rebind)
		assertJSONError(t, "rebind disabled remote "+rt.path, rebindRec, http.StatusForbidden, "loopback_only")
	}

	createReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/rooms", bytes.NewBufferString(`{"title":"Core Support","mode":"guest_funnel"}`))
	createReq.RemoteAddr = "127.0.0.1:12345"
	createRec := httptest.NewRecorder()
	srv.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("core POST /api/rooms with disabled modules = %d (%s), want 201", createRec.Code, createRec.Body.String())
	}
	var created protocol.CreateRoomResponse
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode room: %v", err)
	}
	joinBody, _ := json.Marshal(protocol.JoinRoomRequest{
		Token:       created.Room.Token,
		PIN:         created.Room.PIN,
		DisplayName: "Guest",
	})
	joinReq := httptest.NewRequest(http.MethodPost, "/api/rooms/"+created.Room.ID+"/join", bytes.NewReader(joinBody))
	joinReq.RemoteAddr = "198.51.100.42:12345"
	joinRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(joinRec, joinReq)
	if joinRec.Code != http.StatusAccepted {
		t.Fatalf("core guest join with disabled modules = %d (%s), want 202", joinRec.Code, joinRec.Body.String())
	}
}

type stubPrivacyDriver struct {
	mu        sync.Mutex
	supported bool
	enabled   bool
	backend   string
	hint      string
	closed    bool
}

func (d *stubPrivacyDriver) Status() privacy.Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	return privacy.Status{
		Supported: d.supported,
		Enabled:   d.enabled,
		Backend:   d.backend,
		Hint:      d.hint,
	}
}

func (d *stubPrivacyDriver) SetEnabled(enabled bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !enabled {
		d.enabled = false
		return nil
	}
	if !d.supported {
		return privacy.ErrUnsupported
	}
	d.enabled = true
	return nil
}

func (d *stubPrivacyDriver) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.enabled = false
	d.closed = true
	return nil
}

func TestRoutePolicy_PrivacyScreenAuthAndSafetyAutoDisable(t *testing.T) {
	drv := &stubPrivacyDriver{supported: true, backend: "test-curtain"}
	srv := newRoutePolicyServer(t, ServerConfig{
		Privacy: privacy.NewManagerWithDriver(drv),
	})

	for _, tc := range []struct {
		name    string
		handler http.Handler
		method  string
		body    string
	}{
		{"ServeHTTP GET", srv, http.MethodGet, ""},
		{"ServeHTTP POST", srv, http.MethodPost, `{"enabled":true}`},
		{"PeerHandler GET", srv.PeerHandler(srv), http.MethodGet, ""},
		{"PeerHandler POST", srv.PeerHandler(srv), http.MethodPost, `{"enabled":true}`},
		{"GuestHandler GET", srv.GuestHandler(), http.MethodGet, ""},
		{"GuestHandler POST", srv.GuestHandler(), http.MethodPost, `{"enabled":true}`},
	} {
		req := httptest.NewRequest(tc.method, "http://127.0.0.1:7443/api/system/privacy-screen", strings.NewReader(tc.body))
		req.RemoteAddr = "198.51.100.42:12345"
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		tc.handler.ServeHTTP(rec, req)
		assertJSONError(t, tc.name, rec, http.StatusForbidden, "local_only")
	}

	for _, tc := range []struct {
		name, origin, sfs, ct string
		wantStatus            int
		wantCode              string
	}{
		{"cross-origin POST", "https://evil.example", "", "application/json", http.StatusForbidden, "origin_rejected"},
		{"cross-site POST", "", "cross-site", "application/json", http.StatusForbidden, "origin_rejected"},
		{"non-json POST", "", "", "text/plain", http.StatusUnsupportedMediaType, "json_required"},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/system/privacy-screen", strings.NewReader(`{"enabled":true}`))
		req.RemoteAddr = "127.0.0.1:12345"
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if tc.sfs != "" {
			req.Header.Set("Sec-Fetch-Site", tc.sfs)
		}
		req.Header.Set("Content-Type", tc.ct)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		assertJSONError(t, tc.name, rec, tc.wantStatus, tc.wantCode)
	}

	room, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{
		Title: "Privacy Policy Room",
		Mode:  protocol.RoomModeGuestFunnel,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	joinBody, _ := json.Marshal(protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "Remote Helper",
	})
	joinReq := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/join", bytes.NewReader(joinBody))
	joinReq.RemoteAddr = "198.51.100.42:12345"
	joinRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(joinRec, joinReq)
	if joinRec.Code != http.StatusAccepted {
		t.Fatalf("guest join = %d (%s), want 202", joinRec.Code, joinRec.Body.String())
	}
	var joined protocol.JoinRoomResponse
	if err := json.Unmarshal(joinRec.Body.Bytes(), &joined); err != nil {
		t.Fatalf("decode join: %v", err)
	}

	appBody, _ := json.Marshal(protocol.ApproveParticipantRequest{
		ParticipantID: joined.Participant.ID,
		GrantInput:    false,
	})
	appReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/rooms/"+room.ID+"/approve", bytes.NewReader(appBody))
	appReq.RemoteAddr = "127.0.0.1:12345"
	appReq.Header.Set("Content-Type", "application/json")
	appRec := httptest.NewRecorder()
	srv.ServeHTTP(appRec, appReq)
	if appRec.Code != http.StatusOK {
		t.Fatalf("approve view-only = %d (%s)", appRec.Code, appRec.Body.String())
	}

	makeGuestPrivacyReq := func(method, body, sessToken string) *http.Request {
		req := httptest.NewRequest(method, "http://127.0.0.1:7443/api/system/privacy-screen", strings.NewReader(body))
		req.RemoteAddr = "198.51.100.42:12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Room-ID", room.ID)
		req.Header.Set("X-Room-Token", room.Token)
		req.Header.Set("X-Participant-ID", joined.Participant.ID)
		if sessToken != "" {
			req.Header.Set("X-Participant-Session", sessToken)
		}
		return req
	}

	rec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(rec, makeGuestPrivacyReq(http.MethodPost, `{"enabled":true}`, joined.SessionToken))
	assertJSONError(t, "view-only guest POST", rec, http.StatusForbidden, "control_required")

	grantBody, _ := json.Marshal(protocol.UpdatePermissionRequest{
		ParticipantID: joined.Participant.ID,
		GrantInput:    true,
	})
	grantReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/rooms/"+room.ID+"/permissions", bytes.NewReader(grantBody))
	grantReq = ownerFixture(grantReq)
	grantReq.RemoteAddr = "127.0.0.1:12345"
	grantReq.Header.Set("Content-Type", "application/json")
	grantRec := httptest.NewRecorder()
	srv.ServeHTTP(grantRec, grantReq)
	if grantRec.Code != http.StatusOK {
		t.Fatalf("grant input = %d (%s)", grantRec.Code, grantRec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(rec, makeGuestPrivacyReq(http.MethodPost, `{"enabled":true}`, "wrong-token"))
	assertJSONError(t, "bad session token", rec, http.StatusForbidden, "invalid_session_token")

	csrfCtrlReq := makeGuestPrivacyReq(http.MethodPost, `{"enabled":true}`, joined.SessionToken)
	csrfCtrlReq.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(rec, csrfCtrlReq)
	assertJSONError(t, "cross-origin controller POST", rec, http.StatusForbidden, "origin_rejected")

	rec = httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(rec, makeGuestPrivacyReq(http.MethodPost, `{"enabled":true}`, joined.SessionToken))
	if rec.Code != http.StatusOK {
		t.Fatalf("controller enable privacy = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var st privacy.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || !st.Enabled || !st.Supported {
		t.Fatalf("unexpected enabled status: %+v (err=%v)", st, err)
	}

	panicReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/input/panic", nil)
	panicReq.RemoteAddr = "127.0.0.1:12345"
	panicRec := httptest.NewRecorder()
	srv.ServeHTTP(panicRec, panicReq)
	if panicRec.Code != http.StatusOK {
		t.Fatalf("panic cut = %d (%s)", panicRec.Code, panicRec.Body.String())
	}
	if srv.privacy.Status().Enabled {
		t.Fatal("privacy screen remained enabled after POST /api/input/panic")
	}

	if _, err := srv.privacy.SetEnabled(true); err != nil {
		t.Fatalf("re-enable privacy: %v", err)
	}
	if _, _, err := srv.executePanicRevoke(context.Background(), "hotkey_test"); err != nil {
		t.Fatalf("executePanicRevoke: %v", err)
	}
	if srv.privacy.Status().Enabled {
		t.Fatal("privacy screen remained enabled after executePanicRevoke")
	}

	grantReq2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/rooms/"+room.ID+"/permissions", bytes.NewReader(grantBody))
	grantReq2 = ownerFixture(grantReq2)
	grantReq2.RemoteAddr = "127.0.0.1:12345"
	grantReq2.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(httptest.NewRecorder(), grantReq2)
	if _, err := srv.privacy.SetEnabled(true); err != nil {
		t.Fatalf("re-enable privacy: %v", err)
	}
	revokePermBody, _ := json.Marshal(protocol.UpdatePermissionRequest{
		ParticipantID: joined.Participant.ID,
		GrantInput:    false,
	})
	revokePermReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/rooms/"+room.ID+"/permissions", bytes.NewReader(revokePermBody))
	revokePermReq.RemoteAddr = "127.0.0.1:12345"
	revokePermReq.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(httptest.NewRecorder(), revokePermReq)
	if srv.privacy.Status().Enabled {
		t.Fatal("privacy screen remained enabled after last controller lost control")
	}

	if _, err := srv.privacy.SetEnabled(true); err != nil {
		t.Fatalf("re-enable privacy before room close: %v", err)
	}
	closeReq := httptest.NewRequest(http.MethodDelete, "http://127.0.0.1:7443/api/rooms/"+room.ID, nil)
	closeReq.RemoteAddr = "127.0.0.1:12345"
	closeRec := httptest.NewRecorder()
	srv.ServeHTTP(closeRec, closeReq)
	if closeRec.Code != http.StatusOK {
		t.Fatalf("close room = %d (%s)", closeRec.Code, closeRec.Body.String())
	}
	if srv.privacy.Status().Enabled {
		t.Fatal("privacy screen remained enabled after closing room")
	}

	unsupSrv := newRoutePolicyServer(t, ServerConfig{
		Privacy: privacy.NewManagerWithDriver(&stubPrivacyDriver{
			supported: false,
			backend:   "unsupported",
			hint:      "Privacy screen is supported on macOS and Windows desktop hosts.",
		}),
	})
	unsupReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/system/privacy-screen", strings.NewReader(`{"enabled":true}`))
	unsupReq.RemoteAddr = "127.0.0.1:12345"
	unsupReq.Header.Set("Content-Type", "application/json")
	unsupRec := httptest.NewRecorder()
	unsupSrv.ServeHTTP(unsupRec, unsupReq)
	assertJSONError(t, "unsupported privacy screen POST", unsupRec, http.StatusNotImplemented, "privacy_unsupported")
}

func TestRoutePolicy_DirectNetworkPassphraseAndRevokeSessions(t *testing.T) {
	srv := newRoutePolicyServer(t, ServerConfig{})
	root := http.NewServeMux()
	root.Handle("/api/", srv)
	root.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	if err := srv.ConfigureDirectNetwork(t.TempDir(), root, "127.0.0.1:0"); err != nil {
		t.Fatalf("ConfigureDirectNetwork: %v", err)
	}

	postDirect := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/network/direct", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	assertJSONError(t, "short passphrase", postDirect(`{"passphrase":"abc"}`), http.StatusBadRequest, "invalid_passphrase")
	assertJSONError(t, "whitespace passphrase", postDirect(`{"passphrase":"    "}`), http.StatusBadRequest, "invalid_passphrase")
	assertJSONError(t, "conflicting passphrase ops", postDirect(`{"passphrase":"validpass","clear_passphrase":true}`), http.StatusBadRequest, "invalid_request")

	room1, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{Mode: protocol.RoomModeDirectNetwork})
	if err != nil {
		t.Fatalf("CreateRoom #1: %v", err)
	}
	rec := postDirect(`{"passphrase":"secret-pass"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("set passphrase = %d (%s)", rec.Code, rec.Body.String())
	}
	var st directnet.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || !st.HasPassphrase || !st.RevokeOnDisable {
		t.Fatalf("unexpected direct status after passphrase: %+v (err=%v)", st, err)
	}
	if r1, err := srv.manager.GetRoom(room1.ID); err != nil || !r1.Closed {
		t.Fatal("setting passphrase must close existing Direct Network rooms")
	}

	room2, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{Mode: protocol.RoomModeDirectNetwork})
	if err != nil {
		t.Fatalf("CreateRoom #2: %v", err)
	}
	beforeURL := st.URLs[0]
	rec = postDirect(`{"revoke_sessions":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke_sessions = %d (%s)", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || st.URLs[0] != beforeURL {
		t.Fatalf("revoke_sessions changed share URL: %+v", st)
	}
	if r2, err := srv.manager.GetRoom(room2.ID); err != nil || !r2.Closed {
		t.Fatal("revoke_sessions must close existing Direct Network rooms")
	}

	room3, err := srv.manager.CreateRoom(protocol.CreateRoomRequest{Mode: protocol.RoomModeDirectNetwork})
	if err != nil {
		t.Fatalf("CreateRoom #3: %v", err)
	}
	rec = postDirect(`{"revoke_on_disable":false,"clear_passphrase":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear_passphrase + revoke_on_disable = %d (%s)", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || st.HasPassphrase || st.RevokeOnDisable {
		t.Fatalf("unexpected direct status after clear: %+v (err=%v)", st, err)
	}
	if r3, err := srv.manager.GetRoom(room3.ID); err != nil || !r3.Closed {
		t.Fatal("clear_passphrase must close existing Direct Network rooms")
	}
}

func TestRoutePolicy_GuestSafeRouteClassification(t *testing.T) {
	srv := newRoutePolicyServer(t, ServerConfig{})
	hostOnly := []policyRoute{
		{http.MethodGet, "/api/wake/targets", ""},
		{http.MethodPost, "/api/wake", ""},
		{http.MethodGet, "/api/lan", ""},
		{http.MethodGet, "/api/local/input/ws", ""},
		{http.MethodGet, "/api/local/clipboard/read", ""},
		{http.MethodPost, "/api/system/open-settings", ""},
		{http.MethodPost, "/api/system/open-url", ""},
		{http.MethodGet, "/api/system/secure-desktop", ""},
		{http.MethodGet, "/api/network/direct", ""},
		{http.MethodGet, "/api/rooms", ""},
		{http.MethodPost, "/api/rooms", ""},
		{http.MethodPost, "/api/rooms/rm_1/approve", ""},
		{http.MethodPost, "/api/rooms/rm_1/revoke", ""},
		{http.MethodPost, "/api/direct-remote-access", ""},
	}
	for _, rt := range hostOnly {
		req := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, nil)
		if srv.isGuestSafeRoute(req) {
			t.Errorf("isGuestSafeRoute(%s %s) = true, want false", rt.method, rt.path)
		}
	}

	guestSafe := []policyRoute{
		{http.MethodGet, "/api/health", ""},
		{http.MethodGet, "/api/ice", ""},
		{http.MethodPost, "/api/rooms/join-by-pin", ""},
		{http.MethodPost, "/api/rooms/rm_1/join", ""},
		{http.MethodGet, "/api/rooms/rm_1/ws", ""},
		{http.MethodPost, "/api/b2b/rooms", ""},
		{http.MethodGet, "/api/system/privacy-screen", ""},
		{http.MethodPost, "/api/system/privacy-screen", ""},
	}
	for _, rt := range guestSafe {
		req := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, nil)
		if !srv.isGuestSafeRoute(req) {
			t.Errorf("isGuestSafeRoute(%s %s) = false, want true", rt.method, rt.path)
		}
	}
}
