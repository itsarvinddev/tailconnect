package main

import (
	"context"
	"net/http"
	"time"

	"github.com/itsarvinddev/tailassist/internal/config"
	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/signaling"
	"github.com/itsarvinddev/tailassist/internal/tailnet"
	"github.com/itsarvinddev/tailassist/internal/telemetry"
	"github.com/itsarvinddev/tailassist/internal/webui"
)

const desktopVersion = "0.1.0-dev"

// DesktopApp encapsulates the shared Go application state exposed both to
// Wails v3 native bindings (//go:build wails) and the headless fallback shell.
type DesktopApp struct {
	Config    config.Config
	Node      tailnet.Node
	Rooms     *signaling.Manager
	Input     *input.PermissionGuard
	Telemetry *telemetry.Client
	API       *signaling.Server
	RootMux   *http.ServeMux
	StartedAt time.Time
}

// NewDesktopApp wires the local TailAssist runtime for the desktop shell.
func NewDesktopApp(cfg config.Config) *DesktopApp {
	started := time.Now().UTC()
	node := tailnet.NewLocalDevNode(cfg.Hostname, cfg.Addr)
	rooms := signaling.NewManager(signaling.ManagerConfig{
		HostName:   cfg.Hostname,
		DefaultTTL: cfg.RoomTTL,
	})
	guard := input.NewPermissionGuard()
	reporter, err := telemetry.BuildReporter(
		cfg.TelemetryBackend,
		cfg.TelemetryEndpoint,
		cfg.PostHogAPIKey,
		cfg.PostHogHost,
		desktopVersion,
	)
	if err != nil {
		reporter = telemetry.NoopReporter{}
	}
	telemetryClient, err := telemetry.NewClient(telemetry.ClientConfig{
		StatePath:      cfg.TelemetryStatePath(),
		DefaultEnabled: cfg.TelemetryEnabled,
		AppVersion:     desktopVersion,
		Reporter:       reporter,
	})
	if err != nil {
		telemetryClient, _ = telemetry.NewClient(telemetry.ClientConfig{
			DefaultEnabled: false,
			AppVersion:     desktopVersion,
			Reporter:       telemetry.NoopReporter{},
		})
	}
	api := signaling.NewServer(signaling.ServerConfig{
		Version:    desktopVersion,
		Manager:    rooms,
		Node:       node,
		Telemetry:  telemetryClient,
		EmbeddedUI: webui.IsEmbedded(),
		StartedAt:  started,
	})

	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	mux.Handle("/", webui.Handler())

	return &DesktopApp{
		Config:    cfg,
		Node:      node,
		Rooms:     rooms,
		Input:     guard,
		Telemetry: telemetryClient,
		API:       api,
		RootMux:   mux,
		StartedAt: started,
	}
}

// CreateQuickRoom is a Wails-bindable convenience method for one-click room creation.
func (a *DesktopApp) CreateQuickRoom(title string) (protocol.Room, error) {
	return a.Rooms.CreateRoom(protocol.CreateRoomRequest{
		Title: title,
		Mode:  protocol.RoomModeGuestFunnel,
	})
}

// PanicCut immediately revokes all remote input grants on the host.
func (a *DesktopApp) PanicCut(ctx context.Context) error {
	return a.Input.PanicRevoke(ctx, input.NewPlatformInjector())
}
