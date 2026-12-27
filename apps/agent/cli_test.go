package main

import (
	"bytes"
	"encoding/json"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"strconv"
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

func TestCLIUpdateApplyUsesReviewedVersionAndReportsFailure(t *testing.T) {
	for _, succeed := range []bool{true, false} {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/system/update" {
				_, _ = w.Write([]byte(`{"current_version":"1.0.0","latest_version":"2.0.0","update_available":true}`))
				return
			}
			if r.URL.Path != "/api/system/update/apply" || r.Method != "POST" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				w.WriteHeader(404)
				return
			}
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["expected_version"] != "2.0.0" || len(body) != 1 {
				t.Errorf("unbound update request: %v %v", body, err)
			}
			calls++
			if !succeed {
				w.WriteHeader(409)
				_, _ = w.Write([]byte(`{"error":"close active rooms"}`))
				return
			}
			w.WriteHeader(202)
			_, _ = w.Write([]byte(`{"state":"scheduled","restart_required":true}`))
		}))
		var out, errOut bytes.Buffer
		_, code := runCLI([]string{"update", "--apply"}, server.URL, "test", &out, &errOut)
		server.Close()
		if calls != 1 || (code == 0) != succeed {
			t.Fatalf("apply=%t code=%d calls=%d stderr=%s", succeed, code, calls, errOut.String())
		}
		if !succeed && strings.Contains(out.String(), "Installation:") {
			t.Fatal("failed update claimed installation")
		}
	}
}

func TestCLIServiceAndDriverInvalidArgumentsNeverReachAgent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Errorf("invalid command sent %s", r.URL.Path) }))
	defer server.Close()
	for _, args := range [][]string{{"update", "--unknown"}, {"update", "unexpected"}, {"secure-desktop", "arbitrary"}, {"secure-desktop", "install", "extra"}, {"display", "install-driver", "extra"}} {
		var out, errOut bytes.Buffer
		if _, code := runCLI(args, server.URL, "test", &out, &errOut); code != 2 {
			t.Fatalf("invalid command %v exited %d", args, code)
		}
	}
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
	if !strings.Contains(out.String(), "tailconnect-agent status") {
		t.Fatalf("help output missing usage: %q", out.String())
	}
}

func TestCLIStatusPrintsPlainTextKeyValues(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{
		"/api/health": map[string]any{
			"status":         "ok",
			"version":        "1.2.3",
			"mode":           "tailnet",
			"hostname":       "tailconnect",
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
			"hostname":       "tailconnect",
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
		var decoded map[string]string
		_ = json.NewDecoder(r.Body).Decode(&decoded)
		gotBody = decoded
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
			"artifact_name":    "tailconnect_1.3.0_linux_amd64.tar.gz",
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

func TestCLIURLUsesActualTailnetStatusCapabilities(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{
		"/api/health":         map[string]any{"status": "ok", "magic_dns_name": "studio.example.ts.net", "tailnet_ready": true, "input_ready": true, "mode": "tailnet"},
		"/api/tailnet/status": map[string]any{"magic_dns_name": "studio.example.ts.net", "listen_addr": ":443", "capabilities": map[string]bool{"https_enabled": true}},
	})
	var out, errBuf bytes.Buffer
	if _, code := runCLI([]string{"url"}, srv.URL, "test", &out, &errBuf); code != 0 {
		t.Fatalf("exit %d: %s", code, errBuf.String())
	}
	if strings.TrimSpace(out.String()) != "https://studio.example.ts.net" {
		t.Fatalf("URL %q", out.String())
	}
	out.Reset()
	if _, code := runCLI([]string{"status"}, srv.URL, "test", &out, &errBuf); code != 0 {
		t.Fatalf("exit %d: %s", code, errBuf.String())
	}
	if strings.Contains(out.String(), "Enable HTTPS certificates") {
		t.Fatalf("incorrect HTTPS hint: %s", out.String())
	}
}
func TestCLIURLIncludesNonDefaultListenerPort(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{
		"/api/health":         map[string]any{"magic_dns_name": "host.example.ts.net"},
		"/api/tailnet/status": map[string]any{"magic_dns_name": "host.example.ts.net.", "listen_addr": ":7443", "capabilities": map[string]bool{"https_enabled": true}},
	})
	var out, errBuf bytes.Buffer
	if _, code := runCLI([]string{"url"}, srv.URL, "test", &out, &errBuf); code != 0 {
		t.Fatal(errBuf.String())
	}
	if strings.TrimSpace(out.String()) != "https://host.example.ts.net:7443" {
		t.Fatal(out.String())
	}
}
func TestCLIDisplayCommandsUseValidatedAPIRequests(t *testing.T) {
	type request struct {
		method, path string
		body         map[string]any
	}
	var got []request
	mux := http.NewServeMux()
	mux.HandleFunc("/api/displays/", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
		}
		got = append(got, request{r.Method, r.URL.Path, body})
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/api/displays/virtual" {
			_, _ = w.Write([]byte(`{"id":"45","name":"TailConnect Virtual Display","virtual":true,"current":{"width":1920,"height":1080,"scale":2,"refresh_hz":120},"modes":[]}`))
		} else {
			_, _ = w.Write([]byte(`{"removed":true,"applied":true}`))
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	var out, errBuf bytes.Buffer
	for _, args := range [][]string{{"display", "add", "--width", "1920", "--height", "1080", "--hidpi", "--hz", "120"}, {"display", "mode", "45", "--width", "1280", "--height", "720"}, {"display", "remove", "45"}} {
		if handled, code := runCLI(args, srv.URL, "test", &out, &errBuf); !handled || code != 0 {
			t.Fatalf("%v: handled %v, code %d: %s", args, handled, code, errBuf.String())
		}
	}
	if len(got) != 3 {
		t.Fatalf("requests: %+v", got)
	}
	if got[0].path != "/api/displays/virtual" || got[0].body["scale"] != float64(2) || got[0].body["refresh_hz"] != float64(120) {
		t.Fatalf("add: %+v", got[0])
	}
	if got[1].path != "/api/displays/45/mode" || got[1].body["scale"] != float64(1) || got[1].body["width"] != float64(1280) {
		t.Fatalf("mode: %+v", got[1])
	}
	if got[2].method != http.MethodDelete || got[2].path != "/api/displays/virtual/45" {
		t.Fatalf("remove: %+v", got[2])
	}
	if !strings.Contains(out.String(), "Current mode: 1920x1080 @ 120.00 Hz, 2x") {
		t.Fatalf("output: %s", out.String())
	}
}
func TestCLIDisplayInvalidRequestsNeverReachAgent(t *testing.T) {
	count := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { count++ }))
	defer srv.Close()
	cases := [][]string{
		{"display", "add"}, {"display", "add", "--width", "1920", "--height", "1080", "--unknown"},
		{"display", "add", "--width", "5000", "--height", "500", "--hidpi"},
		{"display", "add", "--width", "1920", "--height", "1080", "--hz", "NaN"},
		{"display", "add", "--width", "1920", "--height", "1080", "extra"},
		{"display", "mode", "--width", "1920"}, {"display", "remove"}, {"display", "remove", "45", "46"}, {"display", "list", "extra"},
	}
	for _, args := range cases {
		var out, errBuf bytes.Buffer
		if _, code := runCLI(args, srv.URL, "test", &out, &errBuf); code != 2 {
			t.Fatalf("%v exit %d: %s", args, code, errBuf.String())
		}
	}
	if count != 0 {
		t.Fatalf("invalid commands made %d requests", count)
	}
}
func TestCLIDisplayFailureDoesNotClaimSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = w.Write([]byte(`{"error":"Virtual display driver is unavailable"}`))
	}))
	defer srv.Close()
	var out, errBuf bytes.Buffer
	if _, code := runCLI([]string{"display", "add", "--width", "1920", "--height", "1080"}, srv.URL, "test", &out, &errBuf); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if out.Len() != 0 || !strings.Contains(errBuf.String(), "driver is unavailable") {
		t.Fatalf("out %q stderr %q", out.String(), errBuf.String())
	}
}

func TestCLIDisplayListPrintsActualCapabilitiesAndModes(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{"/api/displays/manage": map[string]any{
		"backend": "coregraphics", "can_create": true, "can_set_mode": true,
		"displays": []map[string]any{{"id": "45", "name": "Virtual Monitor", "virtual": true, "current": map[string]any{"width": 1920, "height": 1080, "scale": 2, "refresh_hz": 60}, "modes": []map[string]any{{"width": 1920, "height": 1080, "scale": 2, "refresh_hz": 60}}}},
	}})
	var out, errBuf bytes.Buffer
	if _, code := runCLI([]string{"display", "list"}, srv.URL, "test", &out, &errBuf); code != 0 {
		t.Fatalf("%d: %s", code, errBuf.String())
	}
	for _, want := range []string{"Backend: coregraphics", "Virtual display creation: true", "Display: 45 (Virtual Monitor)", "Current mode: 1920x1080 @ 60.00 Hz, 2x"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q: %s", want, out.String())
		}
	}
}

func TestCLIDisplayListShowsDisplaysThatStartWhenShared(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{"/api/displays/manage": map[string]any{
		"backend": "gnome", "can_create": true, "can_set_mode": false,
		"displays": []map[string]any{{"id": "gnome-virtual-1", "name": "TailConnect virtual display 1", "virtual": true, "state": "active_when_shared", "current": map[string]any{"width": 2560, "height": 1440, "scale": 1, "refresh_hz": 60}, "modes": []map[string]any{}}},
	}})
	var out, errBuf bytes.Buffer
	if _, code := runCLI([]string{"display", "list"}, srv.URL, "test", &out, &errBuf); code != 0 {
		t.Fatalf("%d: %s", code, errBuf.String())
	}
	for _, want := range []string{"Backend: gnome", "Display: gnome-virtual-1 (TailConnect virtual display 1)", "State: starts when shared"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q: %s", want, out.String())
		}
	}
}

func TestCLIStatusReportsDisplaysSessionsAndActualPeerPaths(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{
		"/api/health":         map[string]any{"status": "ok", "mode": "dev-local", "input_ready": true},
		"/api/capture/status": map[string]any{"streaming": true, "active_codec": "h265", "active_display_id": "d1", "frames_sent": 120, "displays": []map[string]any{{"id": "d1", "name": "Main", "width": 1920, "height": 1080, "scale": 2}}},
		"/api/tailnet/peers":  map[string]any{"peers": []map[string]any{{"id": "p1", "machine_name": "Studio", "online": true, "direct_addr": "192.0.2.1:1234"}, {"id": "p2", "machine_name": "Workshop", "online": true, "relay": "blr"}}},
		"/api/rooms":          map[string]any{"rooms": []map[string]any{{"id": "r1", "approved_count": 2, "pending_count": 0}, {"id": "r2", "closed": true}}},
	})
	var out, errBuf bytes.Buffer
	if _, code := runCLI([]string{"status"}, srv.URL, "test", &out, &errBuf); code != 0 {
		t.Fatalf("%d: %s", code, errBuf.String())
	}
	for _, want := range []string{"Displays: 1", "Display: d1 (Main), 1920x1080, 2.0x", "Capture: streaming, h265", "Studio (online, direct)", "Workshop (online, DERP blr)", "Sessions: 1 open rooms", "Session: r1, 2 approved, 0 pending"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q: %s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "Session: r2") {
		t.Fatalf("closed room listed as active: %s", out.String())
	}
}
func TestCLIWakeUnknownFlagsNeverSendPacket(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	defer srv.Close()
	for _, args := range [][]string{{"wake", "workstation", "--brodcast", "192.0.2.255"}, {"wake", "workstation", "unexpected"}} {
		var out, errBuf bytes.Buffer
		if _, code := runCLI(args, srv.URL, "test", &out, &errBuf); code != 2 {
			t.Fatalf("%v exit %d", args, code)
		}
	}
	if calls != 0 {
		t.Fatalf("invalid wake command sent %d requests", calls)
	}
}

func TestCLIURLDoesNotInventHTTPWhenTransportStatusFails(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{"/api/health": map[string]any{"magic_dns_name": "host.example.ts.net", "tailnet_ready": true}})
	var out, errBuf bytes.Buffer
	if _, code := runCLI([]string{"url"}, srv.URL, "test", &out, &errBuf); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if out.Len() != 0 {
		t.Fatalf("invented URL: %s", out.String())
	}
}

func TestCLIBaseURLNormalizesWildcardBindAddrs(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{":7443", "http://127.0.0.1:7443"},
		{"0.0.0.0:7443", "http://127.0.0.1:7443"},
		{"[::]:7443", "http://127.0.0.1:7443"},
		{"127.0.0.1:9000", "http://127.0.0.1:9000"},
	} {
		if got := baseURL(tc.in); got != tc.want {
			t.Fatalf("baseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCLISessionsPrintsOneBlockPerOpenRoom(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{
		"/api/health": map[string]any{"status": "ok"},
		"/api/rooms": map[string]any{
			"rooms": []map[string]any{
				{"id": "room-a", "title": "Support call", "approved_count": 2, "pending_count": 1},
				{"id": "room-b", "approved_count": 0, "pending_count": 0},
				{"id": "room-closed", "closed": true, "approved_count": 5},
			},
		},
		"/api/capture/status": map[string]any{"streaming": true, "active_codec": "h264"},
	})

	var out, errBuf bytes.Buffer
	handled, code := runCLI([]string{"sessions"}, srv.URL, "1.2.3", &out, &errBuf)
	if !handled || code != 0 {
		t.Fatalf("sessions handled=%v code=%d stderr=%q", handled, code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{
		"Sessions: 2 open",
		"Session:  room-a\nName:     Support call\nApproved: 2\nPending:  1\nCapture:  streaming, h264\n",
		"Session:  room-b\nApproved: 0\nPending:  0\nCapture:  streaming, h264\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("sessions output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "room-closed") {
		t.Fatalf("closed rooms must not be listed:\n%s", got)
	}
}

func TestCLISessionsOmitsCaptureWhenUnavailable(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{
		"/api/health": map[string]any{"status": "ok"},
		"/api/rooms":  map[string]any{"rooms": []map[string]any{{"id": "room-a", "approved_count": 1}}},
	})
	var out, errBuf bytes.Buffer
	if _, code := runCLI([]string{"sessions"}, srv.URL, "1.2.3", &out, &errBuf); code != 0 {
		t.Fatalf("sessions exit=%d stderr=%q", code, errBuf.String())
	}
	if strings.Contains(out.String(), "Capture:") {
		t.Fatalf("capture line printed without capture status:\n%s", out.String())
	}
}

func TestCLIPeersPrintsOneLinePerPeer(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{
		"/api/health": map[string]any{"status": "ok"},
		"/api/tailnet/peers": map[string]any{
			"peers": []map[string]any{
				{"id": "n1", "hostname": "studio", "machine_name": "Studio Mac", "os": "macOS", "online": true, "direct_addr": "192.168.1.4:41641", "relay": "fra"},
				{"id": "n2", "hostname": "workshop", "dns_name": "workshop.tail.ts.net.", "os": "windows", "online": false, "relay": "fra"},
				{"id": "n3", "hostname": "phone", "online": true},
			},
		},
		"/api/wake/targets": map[string]any{
			"targets": []map[string]any{
				{"id": "other-id", "dns": "workshop.tail.ts.net", "name": "workshop", "mac": "AA:BB:CC:DD:EE:FF"},
			},
		},
	})

	var out, errBuf bytes.Buffer
	handled, code := runCLI([]string{"peers"}, srv.URL, "1.2.3", &out, &errBuf)
	if !handled || code != 0 {
		t.Fatalf("peers handled=%v code=%d stderr=%q", handled, code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{
		"Peers: 3\n",
		"Peer: Studio Mac (macOS, online, direct, not wakeable)\n",
		"Peer: workshop (windows, offline, relayed via DERP fra, wakeable)\n",
		"Peer: phone (online, not wakeable)\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("peers output missing %q:\n%s", want, got)
		}
	}
}

func TestCLISessionsAndPeersFailWhenAgentIsDown(t *testing.T) {
	for _, cmd := range []string{"sessions", "peers"} {
		var out, errBuf bytes.Buffer
		handled, code := runCLI([]string{cmd}, "127.0.0.1:1", "1.2.3", &out, &errBuf)
		if !handled || code != 1 {
			t.Fatalf("%s handled=%v code=%d", cmd, handled, code)
		}
		if !strings.Contains(errBuf.String(), "not running") {
			t.Fatalf("%s: expected a not-running error, got %q", cmd, errBuf.String())
		}
	}
}

func TestCLISessionsAndPeersRejectArguments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Errorf("invalid command sent %s", r.URL.Path) }))
	defer server.Close()
	for _, args := range [][]string{{"sessions", "extra"}, {"peers", "--all"}} {
		var out, errOut bytes.Buffer
		if _, code := runCLI(args, server.URL, "test", &out, &errOut); code != 2 {
			t.Fatalf("invalid command %v exited %d", args, code)
		}
	}
}

func TestCLILinuxSignInStatus(t *testing.T) {
	srv := newFakeAgent(t, map[string]any{"/api/system/secure-desktop": secureDesktopDoc{Platform: "linux", Supported: true, RemoteUnlockSupported: true, RemoteUnlockEnabled: true, ConsoleSession: "locked", LockedControl: "none"}})
	var out, errs bytes.Buffer
	_, code := runCLI([]string{"secure-desktop", "status"}, srv.URL, "test", &out, &errs)
	if code != 0 || strings.Contains(out.String(), "Installed") || !strings.Contains(out.String(), "Remote unlock: true\nLocked control: none\nConsole: locked") {
		t.Fatalf("status %q %q", out.String(), errs.String())
	}
}

func TestCLIDoesNotImportServerPackages(t *testing.T) {
	t.Parallel()

	forbiddenPrefixes := []string{
		"github.com/itsarvinddev/tailconnect/internal/audiomodels",
		"github.com/itsarvinddev/tailconnect/internal/capture",
		"github.com/itsarvinddev/tailconnect/internal/clipboard",
		"github.com/itsarvinddev/tailconnect/internal/directnet",
		"github.com/itsarvinddev/tailconnect/internal/files",
		"github.com/itsarvinddev/tailconnect/internal/input",
		"github.com/itsarvinddev/tailconnect/internal/notify",
		"github.com/itsarvinddev/tailconnect/internal/rtc",
		"github.com/itsarvinddev/tailconnect/internal/signaling",
		"github.com/itsarvinddev/tailconnect/internal/storage",
		"github.com/itsarvinddev/tailconnect/internal/tailcatp2p",
		"github.com/itsarvinddev/tailconnect/internal/tailnet",
		"github.com/itsarvinddev/tailconnect/internal/telemetry",
		"github.com/itsarvinddev/tailconnect/internal/updater",
		"github.com/itsarvinddev/tailconnect/internal/webui",
		"github.com/itsarvinddev/tailconnect/internal/wol",
	}

	fset := token.NewFileSet()
	for _, filename := range []string{"cli.go", "main_slim.go"} {
		file, err := parser.ParseFile(fset, filename, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", filename, err)
		}
		for _, spec := range file.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("unquote import in %s: %v", filename, err)
			}
			for _, prefix := range forbiddenPrefixes {
				if imp == prefix || strings.HasPrefix(imp, prefix+"/") {
					t.Errorf("%s must not import server package %q", filename, imp)
				}
			}
		}
	}
}
