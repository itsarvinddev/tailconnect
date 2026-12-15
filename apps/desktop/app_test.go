package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/config"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

func TestDesktopAppLifecycleBindingsAndPanicCut(t *testing.T) {
	cfg := config.Config{
		Mode:              config.ModeDevLocal,
		Addr:              "127.0.0.1:0",
		Hostname:          "desktop-test",
		DataDir:           t.TempDir(),
		TelemetryEnabled:  false,
		TelemetryBackend:  "noop",
		MaxClipboardBytes: 2 * 1024 * 1024,
		MaxFileBytes:      10 * 1024 * 1024,
	}

	app := NewDesktopApp(cfg)
	defer func() { _ = app.Close(context.Background()) }()

	st := app.Status()
	if st.Hostname != "desktop-test" || st.PanicHotkey == "" || len(st.Permissions) == 0 {
		t.Fatalf("unexpected desktop status: %+v", st)
	}
	actions := app.TrayActions()
	if len(actions) < 4 || !slices.ContainsFunc(actions, func(a TrayAction) bool {
		return a.ID == "quit" && a.Label == "Quit TailConnect"
	}) {
		t.Fatalf("expected tray actions including Quit TailConnect, got %+v", actions)
	}

	room, err := app.CreateQuickRoom("Desktop Quick Room", protocol.RoomModePrivateTailnet)
	if err != nil {
		t.Fatalf("CreateQuickRoom failed: %v", err)
	}
	if room.Title != "Desktop Quick Room" || room.Mode != protocol.RoomModePrivateTailnet {
		t.Fatalf("unexpected quick room: %+v", room)
	}
	if app.Status().ActiveRooms != 1 {
		t.Fatalf("expected 1 active room, got %d", app.Status().ActiveRooms)
	}

	// Funnel toggle on dev-local node returns ErrFunnelUnsupported cleanly.
	if _, err := app.ToggleFunnel(context.Background(), true); err != tailnet.ErrFunnelUnsupported {
		t.Fatalf("expected ErrFunnelUnsupported on dev-local, got %v", err)
	}

	// Grant remote input and trigger desktop PanicCut -> immediately revokes & logs audit entry.
	app.Input.Grant("p_guest_1")
	if !app.Input.CanInject("p_guest_1") {
		t.Fatal("expected p_guest_1 input grant active before PanicCut")
	}
	if err := app.PanicCut(context.Background()); err != nil {
		t.Fatalf("PanicCut failed: %v", err)
	}
	if app.Input.CanInject("p_guest_1") {
		t.Fatal("expected p_guest_1 input grant revoked after PanicCut")
	}

	logs, err := app.Store.RecentAuditLogs(context.Background(), 5)
	if err != nil || len(logs) == 0 || logs[0].Action != "input.panic_revoke" {
		t.Fatalf("expected input.panic_revoke audit record, got logs=%+v err=%v", logs, err)
	}
}

func TestDesktopBrowserAutoOpenDecisionAndCommands(t *testing.T) {
	guiEnv := func(k string) string {
		if k == "WAYLAND_DISPLAY" {
			return "wayland-0"
		}
		return ""
	}
	if !shouldAutoOpenBrowser(false, guiEnv) {
		t.Fatal("expected auto-open enabled in GUI desktop session")
	}
	if shouldAutoOpenBrowser(true, guiEnv) {
		t.Fatal("expected --no-open to suppress browser auto-open")
	}
	if shouldAutoOpenBrowser(false, func(k string) string {
		if k == "TAILASSIST_NO_OPEN" {
			return "1"
		}
		return guiEnv(k)
	}) {
		t.Fatal("expected TAILASSIST_NO_OPEN=1 to suppress browser auto-open")
	}
	if shouldAutoOpenBrowser(false, func(k string) string {
		if k == "CI" {
			return "true"
		}
		return guiEnv(k)
	}) {
		t.Fatal("expected CI env to suppress browser auto-open")
	}

	if bin, args := openBrowserCommand("darwin", "http://127.0.0.1:7443"); bin != "open" || len(args) != 1 {
		t.Fatalf("unexpected darwin open command: %s %v", bin, args)
	}
	if bin, args := openBrowserCommand("windows", "http://127.0.0.1:7443"); bin != "rundll32" || len(args) != 2 {
		t.Fatalf("unexpected windows open command: %s %v", bin, args)
	}
	if bin, args := openBrowserCommand("linux", "http://127.0.0.1:7443"); bin != "xdg-open" || len(args) != 1 {
		t.Fatalf("unexpected linux open command: %s %v", bin, args)
	}

	braveOrder := preferredLinuxChromiumCandidates("brave-browser.desktop")
	if len(braveOrder) == 0 || braveOrder[0] != "brave-browser" {
		t.Fatalf("expected brave-browser prioritized for brave default, got %v", braveOrder)
	}
	edgeOrder := preferredLinuxChromiumCandidates("com.microsoft.Edge.desktop")
	if len(edgeOrder) == 0 || edgeOrder[0] != "microsoft-edge" {
		t.Fatalf("expected microsoft-edge prioritized for edge default, got %v", edgeOrder)
	}
	bin, args := resolveDesktopWindowCommandForDesktop("linux", "http://127.0.0.1:7443", "brave-browser.desktop", func(name string) (string, error) {
		if name == "google-chrome" || name == "brave-browser" {
			return "/usr/bin/" + name, nil
		}
		return "", http.ErrMissingFile
	})
	if bin != "/usr/bin/brave-browser" {
		t.Fatalf("expected default Chromium browser /usr/bin/brave-browser, got %q", bin)
	}
	if !slices.Contains(args, "--name=TailConnect") || !slices.Contains(args, "--class=tailassist") {
		t.Fatalf("expected TailConnect with the existing launcher class, got %q", args)
	}
}

func TestDesktopFilterLaunchArgsAndSingleInstanceProbe(t *testing.T) {
	filtered := filterLaunchArgs([]string{"-psn_0_123456", "--no-open", "--addr", "127.0.0.1:7443"})
	if len(filtered) != 3 || filtered[0] != "--no-open" {
		t.Fatalf("unexpected filtered args: %v", filtered)
	}

	if _, ok := probeExistingInstance("127.0.0.1:0"); ok {
		t.Fatal("ephemeral port :0 should not report an existing instance")
	}

	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer foreign.Close()
	if _, ok := probeExistingInstance(strings.TrimPrefix(foreign.URL, "http://")); ok {
		t.Fatal("unrelated service returning generic /api/health must not be treated as TailConnect")
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok","version":"0.2.0","host_os":"linux"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ts.Close()

	addr := strings.TrimPrefix(ts.URL, "http://")
	gotURL, ok := probeExistingInstance(addr)
	if !ok || gotURL != ts.URL {
		t.Fatalf("expected healthy existing instance at %s, got ok=%v url=%q", ts.URL, ok, gotURL)
	}
}
