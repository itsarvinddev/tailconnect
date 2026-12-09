package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/itsarvinddev/tailassist/internal/clipboard"
	"github.com/itsarvinddev/tailassist/internal/config"
	"github.com/itsarvinddev/tailassist/internal/files"
	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/signaling"
	"github.com/itsarvinddev/tailassist/internal/storage"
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
	TsnetNode *tailnet.TsnetNode
	Funnel    *signaling.FunnelServer
	Store     storage.Repository
	Rooms     *signaling.Manager
	Input     *input.PermissionGuard
	Telemetry *telemetry.Client
	API       *signaling.Server
	RootMux   *http.ServeMux
	GuestMux  *http.ServeMux
	StartedAt time.Time
}

// NewDesktopApp wires the TailAssist runtime (either --dev-local or embedded tsnet)
// for the desktop shell.
func NewDesktopApp(cfg config.Config) *DesktopApp {
	started := time.Now().UTC()
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	var (
		node   tailnet.Node
		tsNode *tailnet.TsnetNode
	)
	if cfg.Mode == config.ModeTailnet {
		if n, err := tailnet.NewTsnetNode(tailnet.TsnetConfig{
			Hostname:   cfg.Hostname,
			StateDir:   cfg.TsnetStateDir(),
			AuthKey:    cfg.TailscaleAuthKey,
			ControlURL: cfg.TailscaleControlURL,
			Ephemeral:  cfg.TailscaleEphemeral,
			Logger:     logger,
		}); err == nil {
			tsNode = n
			node = n
		}
	}
	if node == nil {
		node = tailnet.NewLocalDevNode(cfg.Hostname, cfg.Addr)
	}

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

	var store storage.Repository
	if sqliteStore, storeErr := storage.OpenSQLite(context.Background(), cfg.DatabasePath()); storeErr == nil {
		store = sqliteStore
	} else {
		store = storage.NewMemoryRepository()
	}

	guestMux := http.NewServeMux()
	var funnelSrv *signaling.FunnelServer
	if tsNode != nil {
		funnelSrv = signaling.NewFunnelServer(node, guestMux, tailnet.DefaultFunnelAddr, logger)
	}

	fileMgr, _ := files.NewManager(cfg.TransfersDir(), cfg.MaxFileBytes)

	api := signaling.NewServer(signaling.ServerConfig{
		Version:        desktopVersion,
		Manager:        rooms,
		Node:           node,
		Funnel:         funnelSrv,
		Store:          store,
		Telemetry:      telemetryClient,
		InputGuard:     guard,
		Injector:       input.NewPlatformInjector(),
		Files:          fileMgr,
		ClipboardGuard: clipboard.NewLoopGuard(clipboard.LoopGuardConfig{MaxBytes: cfg.MaxClipboardBytes}),
		EnableRTC:      true,
		EmbeddedUI:     webui.IsEmbedded(),
		StartedAt:      started,
	})

	guestMux.Handle("/api/", api.GuestHandler())
	guestMux.Handle("/", webui.Handler())

	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	mux.Handle("/", webui.Handler())

	return &DesktopApp{
		Config:    cfg,
		Node:      node,
		TsnetNode: tsNode,
		Funnel:    funnelSrv,
		Store:     store,
		Rooms:     rooms,
		Input:     guard,
		Telemetry: telemetryClient,
		API:       api,
		RootMux:   mux,
		GuestMux:  guestMux,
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
	err := a.Input.PanicRevoke(ctx, input.NewPlatformInjector())
	if a.Store != nil {
		_ = a.Store.AppendAuditLog(ctx, storage.AuditLogRecord{
			ActorID:    "p_host",
			Action:     "input.panic_revoke",
			DetailJSON: `{"source":"desktop_panic_cut"}`,
			CreatedAt:  time.Now().UTC(),
		})
	}
	return err
}
