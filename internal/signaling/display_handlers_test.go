package signaling

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/display"
)

func displayTestServer(t *testing.T) *Server {
	t.Helper()
	s := &Server{mux: http.NewServeMux(), displayManager: display.NewManager()}
	s.registerDisplayRoutes()
	t.Cleanup(func() { _ = s.displayManager.Close() })
	return s
}
func TestDisplayManagementRejectsUnverifiedPeers(t *testing.T) {
	s := displayTestServer(t)
	for _, tc := range []struct{ method, path string }{{"GET", "/api/displays/manage"}, {"POST", "/api/displays/recover"}, {"POST", "/api/displays/prepare"}, {"POST", "/api/displays/virtual"}, {"DELETE", "/api/displays/virtual/123"}, {"POST", "/api/displays/123/mode"}} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"width":1920,"height":1080,"scale":1,"refresh_hz":60}`))
		req.RemoteAddr = "203.0.113.23:12345"
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "host_only") {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
func TestDisplayMutationRequiresSameOrigin(t *testing.T) {
	s := displayTestServer(t)
	for _, origin := range []string{"https://malicious.example", "https://localhost:7443", "null"} {
		req := httptest.NewRequest("POST", "http://localhost:7443/api/displays/virtual", strings.NewReader(`{"width":1920,"height":1080,"scale":1,"refresh_hz":60}`))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "origin_rejected") {
			t.Errorf("origin %q: %d %s", origin, rec.Code, rec.Body.String())
		}
	}
}
func TestDisplayMutationRejectsMalformedOrOversizedRequests(t *testing.T) {
	s := displayTestServer(t)
	for _, body := range []string{`{}`, `{"width":1920,"height":1080,"scale":3,"refresh_hz":60}`, `{"width":1920,"height":1080,"scale":1,"refresh_hz":60,"command":"bad"}`, `{"width":1920,"height":1080,"scale":1,"refresh_hz":60} {}`, `{"width":1920,"height":1080,"scale":1,"refresh_hz":60,"extra":"` + strings.Repeat("a", 5000) + `"}`} {
		req := httptest.NewRequest("POST", "http://localhost:7443/api/displays/virtual", strings.NewReader(body))
		req.RemoteAddr = "[::1]:12345"
		req.Header.Set("Origin", "http://localhost:7443")
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("body length %d: %d %s", len(body), rec.Code, rec.Body.String())
		}
	}
}
func TestDisplayRoutesAbsentOnPublicGuestHandler(t *testing.T) {
	s := NewServer(ServerConfig{Version: "test", Manager: NewManager(ManagerConfig{HostName: "display-test"})})
	t.Cleanup(func() { _ = s.Close() })
	for _, req := range []*http.Request{httptest.NewRequest("GET", "/api/displays/manage", nil), httptest.NewRequest("POST", "/api/displays/recover", strings.NewReader(approveDisplay)), httptest.NewRequest("POST", "/api/displays/prepare", strings.NewReader(approveDisplay))} {
		req.RemoteAddr = "127.0.0.1:12345"
		rec := httptest.NewRecorder()
		s.GuestHandler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("guest endpoint exposed: %d %s", rec.Code, rec.Body.String())
		}
	}
}
