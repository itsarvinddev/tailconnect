package signaling

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/updater"
)

func TestUpdateApplyRejectsOriginSchemeDowngrade(t *testing.T) {
	s := &Server{updateApplier: updater.NewApplier(updater.ApplyConfig{}), onUpdateReady: func() { t.Error("cross-origin update reached shutdown") }}
	request := httptest.NewRequest(http.MethodPost, "https://localhost/api/system/update/apply", strings.NewReader(`{"expected_version":"2.0.0"}`))
	request.TLS = &tls.ConnectionState{}
	request.RemoteAddr = "127.0.0.1:1234"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "http://localhost")
	response := httptest.NewRecorder()
	s.handleSystemUpdateApply(response, request)
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "origin_not_allowed") {
		t.Fatalf("Origin scheme downgrade accepted: %d %s", response.Code, response.Body.String())
	}
}

func TestUpdateApplyRejectsUnauthorizedCrossOriginAndMalformedRequests(t *testing.T) {
	s := &Server{updateApplier: updater.NewApplier(updater.ApplyConfig{}), onUpdateReady: func() { t.Error("rejected request initiated shutdown") }}
	for _, test := range []struct {
		name, remote, contentType, origin, body string
		code                                    int
	}{
		{"remote host", "198.51.100.10:1234", "application/json", "", `{"expected_version":"2.0.0"}`, http.StatusForbidden},
		{"simple cross origin", "127.0.0.1:1234", "text/plain", "https://attacker.example", `{"expected_version":"2.0.0"}`, http.StatusUnsupportedMediaType},
		{"cross origin JSON", "127.0.0.1:1234", "application/json", "https://attacker.example", `{"expected_version":"2.0.0"}`, http.StatusForbidden},
		{"missing version", "127.0.0.1:1234", "application/json", "", `{}`, http.StatusBadRequest},
		{"caller command", "127.0.0.1:1234", "application/json", "", `{"expected_version":"2.0.0","command":"touch unsafe"}`, http.StatusBadRequest},
		{"multiple objects", "127.0.0.1:1234", "application/json", "", `{"expected_version":"2.0.0"}{}`, http.StatusBadRequest},
		{"disabled installation", "127.0.0.1:1234", "application/json", "", `{"expected_version":"2.0.0"}`, http.StatusServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "http://localhost/api/system/update/apply", strings.NewReader(test.body))
			request.RemoteAddr = test.remote
			request.Header.Set("Content-Type", test.contentType)
			if test.origin != "" {
				request.Header.Set("Origin", test.origin)
			}
			response := httptest.NewRecorder()
			s.handleSystemUpdateApply(response, request)
			if response.Code != test.code {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
}

func TestUpdateApplyProtectsActiveRoomsAndReportsCapability(t *testing.T) {
	manager := NewManager(ManagerConfig{})
	if _, err := manager.CreateRoom(protocol.CreateRoomRequest{Title: "Keep meeting connected"}); err != nil {
		t.Fatal(err)
	}
	s := &Server{manager: manager, updateApplier: updater.NewApplier(updater.ApplyConfig{}), onUpdateReady: func() { t.Error("active meeting stopped") }}
	request := httptest.NewRequest(http.MethodPost, "/api/system/update/apply", strings.NewReader(`{"expected_version":"2.0.0"}`))
	request.RemoteAddr = "127.0.0.1:1234"
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	s.handleSystemUpdateApply(response, request)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "active_sessions") {
		t.Fatalf("active room accepted update: %d %s", response.Code, response.Body.String())
	}
	request = httptest.NewRequest(http.MethodGet, "/api/system/update/apply", nil)
	request.RemoteAddr = "127.0.0.1:1234"
	response = httptest.NewRecorder()
	s.handleSystemUpdateApply(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"available":false`) || response.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("invalid capability response: %d %s", response.Code, response.Body.String())
	}
}
