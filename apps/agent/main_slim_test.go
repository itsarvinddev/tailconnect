//go:build slim_agent

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestSlimAgentBuildHeadlessDesktopArgs(t *testing.T) {
	// Default (no flags, no TAILASSIST_MODE) preserves standalone agent's dev-local default.
	if got := buildHeadlessDesktopArgs(nil, ""); !reflect.DeepEqual(got, []string{"--headless", "--dev-local=true"}) {
		t.Fatalf("default args = %v, want [--headless --dev-local=true]", got)
	}

	// Explicit --dev-local=false (systemd service) must not be overridden.
	in := []string{"--dev-local=false", "--addr", "127.0.0.1:7443"}
	want := []string{"--headless", "--dev-local=false", "--addr", "127.0.0.1:7443"}
	if got := buildHeadlessDesktopArgs(in, ""); !reflect.DeepEqual(got, want) {
		t.Fatalf("explicit dev-local=false args = %v, want %v", got, want)
	}

	// TAILASSIST_MODE=tailnet suppresses implicit --dev-local=true.
	if got := buildHeadlessDesktopArgs([]string{"--addr", "127.0.0.1:8443"}, "tailnet"); !reflect.DeepEqual(got, []string{"--headless", "--addr", "127.0.0.1:8443"}) {
		t.Fatalf("env TAILASSIST_MODE args = %v", got)
	}
}

func TestSlimAgentPrivacyAndDirectNetworkCLI(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/system/privacy-screen":
			enabled := false
			if r.Method == http.MethodPost {
				var body map[string]bool
				_ = json.NewDecoder(r.Body).Decode(&body)
				enabled = body["enabled"]
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"supported": true,
				"enabled":   enabled,
				"backend":   "darwin-curtain",
			})
		case "/api/network/direct":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"enabled":           true,
				"address":           "127.0.0.1:7444",
				"urls":              []string{"https://127.0.0.1:7444/?token=abc"},
				"has_passphrase":    true,
				"revoke_on_disable": true,
			})
		case "/api/network/tailcat":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"enabled":          true,
				"address":          "tcSampleAddr123",
				"derp_region":      "New York (nyc)",
				"require_approval": true,
				"persist_key":      false,
				"connected_peers":  1,
				"turn_active":      true,
				"cli_command":      "tailassist-agent connect tcSampleAddr123",
				"peers": []map[string]any{
					{"node_key": "nodekey:1234", "path": "direct", "direct_addr": "192.0.2.1:41641"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var out, errBuf bytes.Buffer
	if handled, code := runCLI([]string{"privacy", "on"}, srv.URL, "1.0.0", &out, &errBuf); !handled || code != 0 {
		t.Fatalf("privacy on: handled=%v code=%d stderr=%q", handled, code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Enabled:   true") {
		t.Fatalf("unexpected privacy output: %q", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if handled, code := runCLI([]string{"privacy", "bad-arg"}, srv.URL, "1.0.0", &out, &errBuf); !handled || code != 2 {
		t.Fatalf("invalid privacy arg: handled=%v code=%d", handled, code)
	}

	out.Reset()
	errBuf.Reset()
	if handled, code := runCLI([]string{"direct-network", "revoke-sessions"}, srv.URL, "1.0.0", &out, &errBuf); !handled || code != 0 {
		t.Fatalf("direct-network revoke-sessions: handled=%v code=%d stderr=%q", handled, code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Passphrase:        true") {
		t.Fatalf("unexpected direct-network output: %q", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if handled, code := runCLI([]string{"tailcat", "on"}, srv.URL, "1.0.0", &out, &errBuf); !handled || code != 0 {
		t.Fatalf("tailcat on: handled=%v code=%d stderr=%q", handled, code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Address:   tcSampleAddr123") || !strings.Contains(out.String(), "direct 192.0.2.1:41641") {
		t.Fatalf("unexpected tailcat output: %q", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if handled, code := runCLI([]string{"tailcat", "bogus"}, srv.URL, "1.0.0", &out, &errBuf); !handled || code != 2 {
		t.Fatalf("invalid tailcat arg: handled=%v code=%d", handled, code)
	}
}
