package signaling

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestValidateExternalBrowserURL(t *testing.T) {
	allowed := []struct {
		url    string
		active string
	}{
		{"https://login.tailscale.com/a/12345abc", ""},
		{"https://login.tailscale.com/admin/dns", ""},
		{"https://controlplane.tailscale.com/a/xyz", ""},
		{"https://tailscale.com/download", ""},
		{"https://headscale.example.internal/register/mkey:abc", "https://headscale.example.internal/register/mkey:abc"},
	}
	for _, tc := range allowed {
		got, err := validateExternalBrowserURL(tc.url, tc.active)
		if err != nil || got != tc.url {
			t.Fatalf("validateExternalBrowserURL(%q) = (%q, %v), want allowed", tc.url, got, err)
		}
	}

	blocked := []string{
		"",
		"http://login.tailscale.com/a/123",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"https://evil.example.com/phish",
		"https://tailscale.com.evil.com/login",
		"https://user:pass@login.tailscale.com/a/1",
		"https://login.tailscale.com/a/1\nrm -rf /",
	}
	for _, bad := range blocked {
		if got, err := validateExternalBrowserURL(bad, ""); err == nil {
			t.Fatalf("expected %q to be rejected, got %q", bad, got)
		}
	}
}

func TestResolveDefaultBrowserCommand(t *testing.T) {
	fakeLook := func(name string) (string, error) {
		switch name {
		case "open", "rundll32", "xdg-open":
			return "/usr/bin/" + name, nil
		default:
			return "", errors.New("not found")
		}
	}

	u := "https://login.tailscale.com/a/test"
	if bin, args := resolveDefaultBrowserCommand("darwin", u, fakeLook); bin != "/usr/bin/open" || len(args) != 1 || args[0] != u {
		t.Fatalf("darwin default browser = (%q, %v)", bin, args)
	}
	if bin, args := resolveDefaultBrowserCommand("windows", u, fakeLook); bin != "/usr/bin/rundll32" || len(args) != 2 || args[1] != u {
		t.Fatalf("windows default browser = (%q, %v)", bin, args)
	}
	if bin, args := resolveDefaultBrowserCommand("linux", u, fakeLook); bin != "/usr/bin/xdg-open" || len(args) != 1 || args[0] != u {
		t.Fatalf("linux default browser = (%q, %v)", bin, args)
	}

	gioOnly := func(name string) (string, error) {
		if name == "gio" {
			return "/usr/bin/gio", nil
		}
		return "", errors.New("not found")
	}
	if bin, args := resolveDefaultBrowserCommand("linux", u, gioOnly); bin != "/usr/bin/gio" || len(args) != 2 || args[0] != "open" || args[1] != u {
		t.Fatalf("linux gio fallback = (%q, %v)", bin, args)
	}
}

func TestHandleOpenExternalURLRejectsUntrustedHostsAndGuests(t *testing.T) {
	srv := NewServer(ServerConfig{})

	body, _ := json.Marshal(openExternalURLRequest{URL: "https://evil.example.com/login"})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/system/open-url", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:43210"
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("untrusted URL status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// Non-loopback Host header (DNS rebinding) must be rejected with 403.
	rebindReq := httptest.NewRequest(http.MethodPost, "http://evil.example.com/api/system/open-url", bytes.NewReader(body))
	rebindReq.Header.Set("Content-Type", "application/json")
	rebindReq.RemoteAddr = "127.0.0.1:43210"
	rebindRec := httptest.NewRecorder()
	srv.ServeHTTP(rebindRec, rebindReq)
	if rebindRec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback Host status = %d, want 403", rebindRec.Code)
	}

	// Non-JSON Content-Type (simple cross-site POST) must be rejected with 415.
	textReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/system/open-url", bytes.NewReader(body))
	textReq.Header.Set("Content-Type", "text/plain")
	textReq.RemoteAddr = "127.0.0.1:43210"
	textRec := httptest.NewRecorder()
	srv.ServeHTTP(textRec, textReq)
	if textRec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain Content-Type status = %d, want 415", textRec.Code)
	}

	// Must never be exposed on guestMux.
	goodBody, _ := json.Marshal(openExternalURLRequest{URL: "https://login.tailscale.com/a/abc"})
	gReq := httptest.NewRequest(http.MethodPost, "/api/system/open-url", bytes.NewReader(goodBody))
	gRec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(gRec, gReq)
	if gRec.Code != http.StatusForbidden {
		t.Fatalf("guestMux /api/system/open-url status = %d, want 403", gRec.Code)
	}
}
