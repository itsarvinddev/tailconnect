package signaling

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itsarvinddev/tailassist/internal/protocol"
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
			// 1. Non-loopback RemoteAddr directly against ServeHTTP -> 403 loopback_only.
			req := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			req.RemoteAddr = "198.51.100.42:12345"
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			assertJSONError(t, "non-loopback ServeHTTP", rec, http.StatusForbidden, "loopback_only")

			// 2. Non-loopback RemoteAddr via PeerHandler -> 403 host_only.
			reqPeer := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqPeer.RemoteAddr = "198.51.100.42:12345"
			recPeer := httptest.NewRecorder()
			srv.PeerHandler(srv).ServeHTTP(recPeer, reqPeer)
			assertJSONError(t, "non-loopback PeerHandler", recPeer, http.StatusForbidden, "host_only")

			// 3. Even verified remote Tailscale host login is rejected on loopback-local bridges.
			reqOwner := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqOwner.RemoteAddr = "100.64.0.9:12345"
			recOwner := httptest.NewRecorder()
			ownerSrv.PeerHandler(ownerSrv).ServeHTTP(recOwner, reqOwner)
			assertJSONError(t, "remote owner login PeerHandler", recOwner, http.StatusForbidden, "loopback_only")

			// 4. DNS-rebinding non-loopback Host header on loopback -> 403 loopback_only.
			reqRebind := httptest.NewRequest(rt.method, "http://evil.example"+rt.path, strings.NewReader(rt.body))
			reqRebind.RemoteAddr = "127.0.0.1:12345"
			recRebind := httptest.NewRecorder()
			srv.ServeHTTP(recRebind, reqRebind)
			assertJSONError(t, "DNS rebinding Host", recRebind, http.StatusForbidden, "loopback_only")

			// 5. Cross-origin Origin header on loopback -> 403 origin_rejected.
			reqOrigin := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqOrigin.RemoteAddr = "127.0.0.1:12345"
			reqOrigin.Header.Set("Origin", "https://evil.example")
			recOrigin := httptest.NewRecorder()
			srv.ServeHTTP(recOrigin, reqOrigin)
			assertJSONError(t, "cross-origin Origin", recOrigin, http.StatusForbidden, "origin_rejected")

			// 6. Cross-site Sec-Fetch-Site header on loopback -> 403 origin_rejected.
			reqSFS := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqSFS.RemoteAddr = "127.0.0.1:12345"
			reqSFS.Header.Set("Sec-Fetch-Site", "cross-site")
			recSFS := httptest.NewRecorder()
			srv.ServeHTTP(recSFS, reqSFS)
			assertJSONError(t, "Sec-Fetch-Site cross-site", recSFS, http.StatusForbidden, "origin_rejected")

			// 7. GuestHandler isolation -> 403 funnel_forbidden.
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
		{http.MethodGet, "/api/network/direct", ""},
		{http.MethodPost, "/api/network/direct", `{"enabled":false}`},
		{http.MethodPost, "/api/displays/driver/install", `{"approve":true}`},
	}

	for _, rt := range routes {
		t.Run(rt.method+" "+rt.path, func(t *testing.T) {
			// 1. Non-loopback RemoteAddr -> 403 local_only.
			req := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			req.RemoteAddr = "198.51.100.42:12345"
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			assertJSONError(t, "non-loopback ServeHTTP", rec, http.StatusForbidden, "local_only")

			// 2. Even verified remote Tailscale host login is rejected on local-admin routes.
			reqOwner := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqOwner.RemoteAddr = "100.64.0.9:12345"
			reqOwner.Header.Set("Content-Type", "application/json")
			recOwner := httptest.NewRecorder()
			ownerSrv.PeerHandler(ownerSrv).ServeHTTP(recOwner, reqOwner)
			assertJSONError(t, "remote owner login PeerHandler", recOwner, http.StatusForbidden, "local_only")

			// 3. DNS-rebinding non-loopback Host header on loopback -> 403 local_only.
			reqRebind := httptest.NewRequest(rt.method, "http://evil.example"+rt.path, strings.NewReader(rt.body))
			reqRebind.RemoteAddr = "127.0.0.1:12345"
			reqRebind.Header.Set("Content-Type", "application/json")
			recRebind := httptest.NewRecorder()
			srv.ServeHTTP(recRebind, reqRebind)
			assertJSONError(t, "DNS rebinding Host", recRebind, http.StatusForbidden, "local_only")

			// 4. Cross-origin Origin header -> 403 origin_rejected.
			reqOrigin := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqOrigin.RemoteAddr = "127.0.0.1:12345"
			reqOrigin.Header.Set("Content-Type", "application/json")
			reqOrigin.Header.Set("Origin", "https://evil.example")
			recOrigin := httptest.NewRecorder()
			srv.ServeHTTP(recOrigin, reqOrigin)
			assertJSONError(t, "cross-origin Origin", recOrigin, http.StatusForbidden, "origin_rejected")

			// 5. Cross-site Sec-Fetch-Site header (including GET!) -> 403 origin_rejected.
			reqSFS := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqSFS.RemoteAddr = "127.0.0.1:12345"
			reqSFS.Header.Set("Content-Type", "application/json")
			reqSFS.Header.Set("Sec-Fetch-Site", "cross-site")
			recSFS := httptest.NewRecorder()
			srv.ServeHTTP(recSFS, reqSFS)
			assertJSONError(t, "Sec-Fetch-Site cross-site", recSFS, http.StatusForbidden, "origin_rejected")

			// 6. Write requests without application/json Content-Type -> 415 json_required.
			if rt.method != http.MethodGet {
				reqText := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
				reqText.RemoteAddr = "127.0.0.1:12345"
				reqText.Header.Set("Content-Type", "text/plain")
				recText := httptest.NewRecorder()
				srv.ServeHTTP(recText, reqText)
				assertJSONError(t, "non-JSON Content-Type", recText, http.StatusUnsupportedMediaType, "json_required")
			}

			// 7. GuestHandler isolation -> 403 funnel_forbidden.
			reqGuest := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqGuest.RemoteAddr = "127.0.0.1:12345"
			reqGuest.Header.Set("Content-Type", "application/json")
			recGuest := httptest.NewRecorder()
			srv.GuestHandler().ServeHTTP(recGuest, reqGuest)
			assertJSONError(t, "GuestHandler isolation", recGuest, http.StatusForbidden, "funnel_forbidden")
		})
	}

	// 8. Direct Network listener must NEVER expose local-admin or local-only routes.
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
	// Authenticate Direct Network session first so the jar holds the valid session cookie.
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
			// 1. Non-loopback RemoteAddr via PeerHandler -> 403 host_only.
			reqPeer := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqPeer.RemoteAddr = "198.51.100.42:12345"
			recPeer := httptest.NewRecorder()
			srv.PeerHandler(srv).ServeHTTP(recPeer, reqPeer)
			assertJSONError(t, "non-loopback PeerHandler", recPeer, http.StatusForbidden, "host_only")

			// 2. GuestHandler isolation -> MUST NEVER leak onto guestMux (403 funnel_forbidden).
			reqGuest := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
			reqGuest.RemoteAddr = "127.0.0.1:12345"
			recGuest := httptest.NewRecorder()
			srv.GuestHandler().ServeHTTP(recGuest, reqGuest)
			assertJSONError(t, "GuestHandler isolation", recGuest, http.StatusForbidden, "funnel_forbidden")

			// 3. Cross-origin Origin & Sec-Fetch-Site on state-changing routes -> 403 origin_rejected.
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

	// Verify withHostJSON routes enforce host identity + JSON Content-Type even directly on ServeHTTP.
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

	// Loopback-local direct handler call: non-loopback, DNS rebinding, cross-origin, cross-site.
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

	// Local-admin direct handler calls.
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

	// Sanitized guest health works for non-loopback guests and omits internal host fields.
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

	// 1. All /api/b2b/* routes return 503 b2b_disabled on BOTH ServeHTTP and GuestHandler.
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

	// 2. /api/remote/probe and /api/remote/* return 503 remote_proxy_disabled for loopback callers...
	remoteRoutes := []policyRoute{
		{http.MethodGet, "/api/remote/probe?target=http://127.0.0.1:9999", ""},
		{http.MethodGet, "/api/remote/http/127.0.0.1:9999/api/health", ""},
		{http.MethodPost, "/api/remote/http/127.0.0.1:9999/api/rooms", `{}`},
	}
	for _, rt := range remoteRoutes {
		req := httptest.NewRequest(rt.method, "http://127.0.0.1:7443"+rt.path, strings.NewReader(rt.body))
		req.RemoteAddr = "127.0.0.1:12345"
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		assertJSONError(t, "loopback disabled remote "+rt.path, rec, http.StatusServiceUnavailable, "remote_proxy_disabled")

		// ...while non-loopback and DNS-rebinding callers STILL get 403 (security guard runs first).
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

	// 3. Core 1-to-1 remote desktop / attended support rooms continue to work normally.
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
