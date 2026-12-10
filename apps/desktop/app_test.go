package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itsarvinddev/tailassist/internal/config"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/tailnet"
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
	if len(app.TrayActions()) < 4 {
		t.Fatalf("expected declarative tray actions, got %d", len(app.TrayActions()))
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
}

func TestDesktopFilterLaunchArgsAndSingleInstanceProbe(t *testing.T) {
	filtered := filterLaunchArgs([]string{"-psn_0_123456", "--no-open", "--addr", "127.0.0.1:7443"})
	if len(filtered) != 3 || filtered[0] != "--no-open" {
		t.Fatalf("unexpected filtered args: %v", filtered)
	}

	if _, ok := probeExistingInstance("127.0.0.1:0"); ok {
		t.Fatal("ephemeral port :0 should not report an existing instance")
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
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
