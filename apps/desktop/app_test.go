package main

import (
	"context"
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
