package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newFakeAgent(t *testing.T, routes map[string]any) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for path, payload := range routes {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal fixture: %v", err)
		}
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestRunCLIDispatchesOnlyKnownSubcommands(t *testing.T) {
	var out, errBuf bytes.Buffer

	if handled, _ := runCLI(nil, "127.0.0.1:7443", "1.2.3", &out, &errBuf); handled {
		t.Fatal("no arguments must fall through to daemon flag parsing")
	}
	if handled, _ := runCLI([]string{"--dev-local"}, "127.0.0.1:7443", "1.2.3", &out, &errBuf); handled {
		t.Fatal("daemon flags must fall through to daemon flag parsing")
	}
	if handled, _ := runCLI([]string{"--addr", "127.0.0.1:9999"}, "127.0.0.1:7443", "1.2.3", &out, &errBuf); handled {
		t.Fatal("daemon flags must fall through to daemon flag parsing")
	}

	out.Reset()
	handled, code := runCLI([]string{"version"}, "127.0.0.1:7443", "1.2.3", &out, &errBuf)
	if !handled || code != 0 {
		t.Fatalf("version handled=%v code=%d", handled, code)
	}
	if !strings.Contains(out.String(), "Version:  1.2.3") {
		t.Fatalf("unexpected version output: %q", out.String())
	}

	out.Reset()
	handled, code = runCLI([]string{"help"}, "127.0.0.1:7443", "1.2.3", &out, &errBuf)
	if !handled || code != 0 {
		t.Fatalf("help handled=%v code=%d", handled, code)
	}
	if !strings.Contains(out.String(), "tailassist-agent status") {
		t.Fatalf("help output missing usage: %q", out.String())
	}
}

func TestCLIStatusPrintsPlainTextKeyValues(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{
		"/api/health": map[string]any{
			"status":         "ok",
			"version":        "1.2.3",
			"mode":           "tailnet",
			"hostname":       "tailassist",
			"machine_name":   "Studio Mac",
			"host_os":        "darwin/arm64",
			"input_ready":    true,
			"capture_ready":  true,
			"tailnet_ready":  true,
			"magic_dns_name": "studio.tailabc123.ts.net",
			"tailnet_ips":    []string{"100.64.1.53"},
			"active_rooms":   2,
			"uptime_sec":     120,
			"capabilities":   map[string]any{"https_enabled": true},
		},
		"/api/transfers/destinations": map[string]any{
			"destinations": []string{"downloads", "desktop"},
		},
		"/api/wake/targets": map[string]any{
			"targets": []map[string]any{
				{"id": "p1", "name": "Workshop PC", "mac": "AA:BB:CC:DD:EE:FF", "subnet": "192.168.1.0/24", "online": false},
			},
		},
	})

	var out, errBuf bytes.Buffer
	handled, code := runCLI([]string{"status"}, srv.URL, "1.2.3", &out, &errBuf)
	if !handled || code != 0 {
		t.Fatalf("status handled=%v code=%d stderr=%q", handled, code, errBuf.String())
	}

	got := out.String()
	for _, want := range []string{
		"Device:   Studio Mac",
		"Version:  1.2.3",
		"Platform: darwin/arm64",
		"Status:   Ready",
		"Rooms:    2 active",
		"URL:      https://studio.tailabc123.ts.net",
		"Drop zones: downloads, desktop",
		"Peers:    1 wakeable",
		"Workshop PC",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("status output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Action required:") {
		t.Fatalf("a healthy host must not print an action list:\n%s", got)
	}
}

func TestCLIStatusListsOnlyRealBlockers(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{
		"/api/health": map[string]any{
			"status":         "ok",
			"version":        "1.2.3",
			"mode":           "tailnet",
			"hostname":       "tailassist",
			"host_os":        "linux/amd64",
			"input_ready":    false,
			"input_hint":     "Grant write access to /dev/uinput.",
			"capture_ready":  true,
			"capture_hint":   "Wayland ScreenCast Portal ready.",
			"tailnet_ready":  true,
			"magic_dns_name": "host.tailabc123.ts.net",
			"capabilities":   map[string]any{"https_enabled": false},
		},
	})

	var out, errBuf bytes.Buffer
	if _, code := runCLI([]string{"status"}, srv.URL, "1.2.3", &out, &errBuf); code != 0 {
		t.Fatalf("status exit=%d stderr=%q", code, errBuf.String())
	}

	got := out.String()
	if !strings.Contains(got, "Status:   Action required") {
		t.Fatalf("expected an action-required status:\n%s", got)
	}
	if !strings.Contains(got, "Grant write access to /dev/uinput.") {
		t.Fatalf("expected the input hint:\n%s", got)
	}
	if strings.Contains(got, "Wayland ScreenCast Portal ready.") {
		t.Fatalf("a readiness hint must not be listed as a blocker:\n%s", got)
	}
	if !strings.Contains(got, "Enable HTTPS certificates") {
		t.Fatalf("expected the HTTPS hint:\n%s", got)
	}
}

func TestCLIStatusFailsWhenAgentIsDown(t *testing.T) {
	var out, errBuf bytes.Buffer
	handled, code := runCLI([]string{"status"}, "127.0.0.1:1", "1.2.3", &out, &errBuf)
	if !handled || code != 1 {
		t.Fatalf("handled=%v code=%d", handled, code)
	}
	if !strings.Contains(errBuf.String(), "not running") {
		t.Fatalf("expected a not-running error, got %q", errBuf.String())
	}
}

func TestCLIURL(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{
		"/api/health": map[string]any{
			"status":         "ok",
			"version":        "1.2.3",
			"magic_dns_name": "studio.tailabc123.ts.net",
			"capabilities":   map[string]any{"https_enabled": true},
		},
	})

	var out, errBuf bytes.Buffer
	if _, code := runCLI([]string{"url"}, srv.URL, "1.2.3", &out, &errBuf); code != 0 {
		t.Fatalf("url exit=%d stderr=%q", code, errBuf.String())
	}
	if strings.TrimSpace(out.String()) != "https://studio.tailabc123.ts.net" {
		t.Fatalf("url output = %q", out.String())
	}
}

func TestCLIWakeRoutesMACAndPeer(t *testing.T) {
	var gotBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/wake" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// Reset so a previous request's keys cannot leak into the next assertion.
		gotBody = nil
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"mac":"AA:BB:CC:DD:EE:FF","via":"en0 192.168.1.255","relayed":false}`))
	}))
	defer srv.Close()

	var out, errBuf bytes.Buffer
	if _, code := runCLI([]string{"wake", "AA:BB:CC:DD:EE:FF"}, srv.URL, "1.2.3", &out, &errBuf); code != 0 {
		t.Fatalf("wake exit=%d stderr=%q", code, errBuf.String())
	}
	if gotBody["mac"] != "AA:BB:CC:DD:EE:FF" || gotBody["peer"] != "" {
		t.Fatalf("MAC target should send mac, got %v", gotBody)
	}
	if !strings.Contains(out.String(), "Wake packet sent via en0 192.168.1.255 (AA:BB:CC:DD:EE:FF).") {
		t.Fatalf("unexpected wake output: %q", out.String())
	}

	out.Reset()
	if _, code := runCLI([]string{"wake", "workshop-pc", "--broadcast", "192.168.1.255"}, srv.URL, "1.2.3", &out, &errBuf); code != 0 {
		t.Fatalf("wake exit=%d stderr=%q", code, errBuf.String())
	}
	if gotBody["peer"] != "workshop-pc" || gotBody["mac"] != "" {
		t.Fatalf("named target should send peer, got %v", gotBody)
	}
	if gotBody["broadcast"] != "192.168.1.255" {
		t.Fatalf("broadcast flag not forwarded: %v", gotBody)
	}
}

func TestCLIWakeRequiresTarget(t *testing.T) {
	var out, errBuf bytes.Buffer
	handled, code := runCLI([]string{"wake"}, "127.0.0.1:7443", "1.2.3", &out, &errBuf)
	if !handled || code != 2 {
		t.Fatalf("handled=%v code=%d", handled, code)
	}
	if !strings.Contains(errBuf.String(), "requires a peer name or MAC") {
		t.Fatalf("unexpected error: %q", errBuf.String())
	}
}

func TestCLIUpdateReportsArtifact(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{
		"/api/system/update": map[string]any{
			"current_version":  "1.2.3",
			"latest_version":   "1.3.0",
			"update_available": true,
			"artifact_name":    "tailassist_1.3.0_linux_amd64.tar.gz",
			"artifact_sha256":  strings.Repeat("a", 64),
			"download_url":     "https://example.invalid/artifact",
		},
	})

	var out, errBuf bytes.Buffer
	if _, code := runCLI([]string{"update"}, srv.URL, "1.2.3", &out, &errBuf); code != 0 {
		t.Fatalf("update exit=%d stderr=%q", code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{"Current:  1.2.3", "Latest:   1.3.0", "Artifact:", "SHA-256:"} {
		if !strings.Contains(got, want) {
			t.Fatalf("update output missing %q:\n%s", want, got)
		}
	}
}

func TestLooksLikeMAC(t *testing.T) {
	t.Parallel()

	for _, in := range []string{"AA:BB:CC:DD:EE:FF", "aa:bb:cc:dd:ee:ff"} {
		if !looksLikeMAC(in) {
			t.Fatalf("%q should look like a MAC", in)
		}
	}
	for _, in := range []string{"", "workshop-pc", "AA-BB-CC-DD-EE-FF", "AA:BB:CC:DD:EE"} {
		if looksLikeMAC(in) {
			t.Fatalf("%q should not look like a MAC", in)
		}
	}
}
