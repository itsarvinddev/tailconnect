package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/audiomodels"
	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/config"
	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/macunlock"
	"github.com/itsarvinddev/tailconnect/internal/notify"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/signaling"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
	"github.com/itsarvinddev/tailconnect/internal/telemetry"
	"github.com/itsarvinddev/tailconnect/internal/updater"
	"github.com/itsarvinddev/tailconnect/internal/webui"
	"github.com/itsarvinddev/tailconnect/internal/wol"
)

// appVersion is overridden at release build time via -ldflags "-X main.appVersion=vX.Y.Z".
var appVersion = "0.1.0-dev"

// OSPermissionCheck reports platform permission or capability readiness for the
// Wails v3 onboarding wizard and Settings diagnostics.
type OSPermissionCheck struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Granted  bool   `json:"granted"`
	Required bool   `json:"required"`
	Guidance string `json:"guidance"`
}

// TrayAction describes a declarative native system tray menu entry bound by the
// Wails v3 desktop shell.
type TrayAction struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Shortcut string `json:"shortcut,omitempty"`
}

// DesktopStatus is a Wails-bindable runtime snapshot for tray tooltips & windows.
type DesktopStatus struct {
	Version      string              `json:"version"`
	Mode         string              `json:"mode"`
	Hostname     string              `json:"hostname"`
	Ready        bool                `json:"ready"`
	FunnelActive bool                `json:"funnel_active"`
	ActiveRooms  int                 `json:"active_rooms"`
	PanicHotkey  string              `json:"panic_hotkey"`
	EmbeddedUI   bool                `json:"embedded_ui"`
	Permissions  []OSPermissionCheck `json:"permissions"`
}

// DesktopApp encapsulates the shared Go application state exposed both to
// Wails v3 native bindings (//go:build wails) and the headless fallback shell.
type DesktopApp struct {
	Config        config.Config
	Node          tailnet.Node
	TsnetNode     *tailnet.TsnetNode
	Funnel        *signaling.FunnelServer
	Store         storage.Repository
	Rooms         *signaling.Manager
	Input         *input.PermissionGuard
	Injector      input.Injector
	Capturer      capture.Capturer
	Files         *files.Manager
	Telemetry     *telemetry.Client
	Notifier      notify.Notifier
	Updater       *updater.Checker
	UpdateApplier *updater.Applier
	API           *signaling.Server
	NativeViewer  *nativeViewerManager
	RootMux       *http.ServeMux
	GuestMux      *http.ServeMux
	// PeerMux wraps RootMux so host-only routes and host WebSocket identities
	// require loopback or a verified host login on every listener.
	PeerMux   http.Handler
	StartedAt time.Time
}

type desktopAppOptions struct {
	OnUpdateReady     func()
	OpenViewerWindow  func(ctx context.Context, url, title string) error
	DisableTelemetry  bool
	DisableOverlay    bool
	EnableTailcat     bool
	TailcatUnattended bool
	TailcatDERPMap    string
}

// NewDesktopApp wires the TailConnect runtime (either --dev-local or embedded tsnet)
// for the desktop shell.
func NewDesktopApp(cfg config.Config) *DesktopApp {
	return newDesktopAppWithOptions(cfg, desktopAppOptions{})
}

func newDesktopApp(cfg config.Config, onUpdateReady func()) *DesktopApp {
	return newDesktopAppWithOptions(cfg, desktopAppOptions{OnUpdateReady: onUpdateReady})
}

func newDesktopAppWithOptions(cfg config.Config, opts desktopAppOptions) *DesktopApp {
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
	injector := input.NewPlatformInjector()
	capturer := capture.NewPlatformCapturer()

	reporter, err := telemetry.BuildReporter(
		cfg.TelemetryBackend,
		cfg.TelemetryEndpoint,
		cfg.PostHogAPIKey,
		cfg.PostHogHost,
		appVersion,
	)
	if err != nil {
		reporter = telemetry.NoopReporter{}
	}
	getenv := os.Getenv
	if opts.DisableTelemetry {
		getenv = func(key string) string {
			if key == "TAILASSIST_NO_TELEMETRY" {
				return "1"
			}
			return os.Getenv(key)
		}
	}
	telemetryClient, err := telemetry.NewClient(telemetry.ClientConfig{
		StatePath:      cfg.TelemetryStatePath(),
		DefaultEnabled: cfg.TelemetryEnabled,
		AppVersion:     appVersion,
		Reporter:       reporter,
		Getenv:         getenv,
	})
	if err != nil {
		telemetryClient, _ = telemetry.NewClient(telemetry.ClientConfig{
			DefaultEnabled: false,
			AppVersion:     appVersion,
			Reporter:       telemetry.NoopReporter{},
			Getenv:         getenv,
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

	fileMgr, fileErr := files.NewManagerWithPolicy(cfg.TransfersDir(), cfg.MaxFileBytes, cfg.Staging)
	if fileErr != nil {
		logger.Warn("file transfer staging disabled", "error", fileErr)
	} else {
		fileMgr.SetDestinationDirs(files.ResolveDestinationDirs())
	}

	var inviteClient tailnet.DeviceInviteClient
	if strings.TrimSpace(cfg.TailscaleAPIKey) != "" {
		if client, cErr := tailnet.NewHTTPDeviceInviteClient(cfg.TailscaleAPIKey, "", nil); cErr == nil {
			inviteClient = client
		}
	}

	notifier := notify.NewPlatformNotifier()
	updateChecker := updater.NewChecker(updater.Config{CurrentVersion: appVersion})
	updateApplier := updater.NewApplier(updater.ApplyConfig{Checker: updateChecker, RestartArgs: os.Args[1:]})
	audioModels := audiomodels.NewManager(audiomodels.ManagerConfig{RootDir: cfg.AudioModelsDir()})

	var macViewer macunlock.Viewer
	if !opts.DisableOverlay {
		macViewer = macunlock.New()
	}
	api := signaling.NewServer(signaling.ServerConfig{
		MacViewer:            macViewer,
		Version:              appVersion,
		Manager:              rooms,
		Node:                 node,
		Funnel:               funnelSrv,
		Store:                store,
		Telemetry:            telemetryClient,
		InputGuard:           guard,
		Injector:             injector,
		Capturer:             capturer,
		Files:                fileMgr,
		ClipboardGuard:       clipboard.NewLoopGuard(clipboard.LoopGuardConfig{MaxBytes: cfg.MaxClipboardBytes}),
		ClipboardSyncer:      clipboard.NewPlatformSyncer(),
		EnableClipboardWatch: true,
		EnableRTC:            true,
		ICE: rtc.ICEConfig{
			STUNURLs:     cfg.STUNURLs,
			TURNURLs:     cfg.TURNURLs,
			TURNUsername: cfg.TURNUsername,
			TURNCred:     cfg.TURNCredential,
			ForceRelay:   cfg.ForceRelay,
		},
		EmbeddedUI:          webui.IsEmbedded(),
		StartedAt:           started,
		HostLogins:          cfg.HostLogins,
		DeviceInvites:       inviteClient,
		Notifier:            notifier,
		Updater:             updateChecker,
		UpdateApplier:       updateApplier,
		OnUpdateReady:       opts.OnUpdateReady,
		OpenViewerWindow:    opts.OpenViewerWindow,
		EnableSecureDesktop: true,
		SettingsDir:         cfg.DataDir,
		AudioModels:         audioModels,
		EnableNativeOverlay: !opts.DisableOverlay,
	})
	wakeMgr := wol.NewManager()
	wakeMgr.Cache = wol.OpenPeerCache(wol.PeerCachePath(cfg.DataDir))
	api.AttachWakeManager(wakeMgr)

	guestMux.Handle("/api/", api.GuestHandler())
	guestMux.Handle("/", webui.Handler())

	mux := http.NewServeMux()
	nativeViewer := newNativeViewerManager(api)
	nativeViewer.registerRoutes(mux)
	mux.Handle("/api/", api)
	mux.Handle("/", webui.Handler())

	peerMux := api.PeerHandler(mux)

	if err := api.ConfigureDirectNetwork(cfg.DataDir, mux, os.Getenv("TAILASSIST_DIRECT_ADDR")); err != nil {
		logger.Warn("Direct Network unavailable", "error", err)
	}
	var tailcatRequireApproval *bool
	if opts.TailcatUnattended {
		reqApp := false
		tailcatRequireApproval = &reqApp
	}
	if err := api.ConfigureTailcat(cfg.DataDir, peerMux, opts.EnableTailcat, opts.TailcatDERPMap, tailcatRequireApproval); err != nil {
		logger.Warn("Tailcat P2P unavailable", "error", err)
	} else if tcSt := api.TailcatStatus(); tcSt.Enabled {
		logger.Info("Tailcat zero-account P2P active",
			"address", tcSt.Address,
			"region", tcSt.DERPRegion,
			"require_approval", tcSt.RequireApproval,
			"connect_cmd", tcSt.CLICommand,
		)
	}

	return &DesktopApp{
		Config:        cfg,
		Node:          node,
		TsnetNode:     tsNode,
		Funnel:        funnelSrv,
		Store:         store,
		Rooms:         rooms,
		Input:         guard,
		Injector:      injector,
		Capturer:      capturer,
		Files:         fileMgr,
		Telemetry:     telemetryClient,
		Notifier:      notifier,
		Updater:       updateChecker,
		UpdateApplier: updateApplier,
		API:           api,
		NativeViewer:  nativeViewer,
		RootMux:       mux,
		GuestMux:      guestMux,
		PeerMux:       peerMux,
		StartedAt:     started,
	}
}

// Status returns a Wails-bindable summary of desktop host health & permissions.
func (a *DesktopApp) Status() DesktopStatus {
	nodeSt := a.Node.Status()
	return DesktopStatus{
		Version:      appVersion,
		Mode:         nodeSt.Mode,
		Hostname:     nodeSt.Hostname,
		Ready:        nodeSt.Ready,
		FunnelActive: nodeSt.FunnelActive,
		ActiveRooms:  a.Rooms.ActiveRoomCount(),
		PanicHotkey:  input.DefaultPanicHotkey().String(),
		EmbeddedUI:   webui.IsEmbedded(),
		Permissions:  a.PermissionChecklist(),
	}
}

// TrayActions returns the system tray action schema bound by native desktop menus.
func (a *DesktopApp) TrayActions() []TrayAction {
	return []TrayAction{
		{ID: "new_private_room", Label: "New Private Tailnet Room"},
		{ID: "new_guest_room", Label: "New Guest Browser Meet Link"},
		{ID: "toggle_funnel", Label: "Toggle Guest Browser Funnel"},
		{ID: "panic_cut", Label: "Panic Cut Remote Input", Shortcut: input.DefaultPanicHotkey().String()},
		{ID: "quit", Label: "Quit TailConnect"},
	}
}

// PermissionChecklist evaluates OS-specific capture, audio, HID, clipboard, and
// tailnet readiness so the desktop shell and web Settings panel share one truth.
func (a *DesktopApp) PermissionChecklist() []OSPermissionCheck {
	if a.API == nil {
		return nil
	}
	readiness := a.API.BuildSystemReadiness(context.Background())
	out := make([]OSPermissionCheck, 0, len(readiness.Checks))
	for _, c := range readiness.Checks {
		guidance := c.Guidance
		if guidance == "" {
			guidance = c.Detail
		}
		out = append(out, OSPermissionCheck{
			ID:       c.ID,
			Title:    c.Title,
			Granted:  c.Ready,
			Required: c.Required,
			Guidance: guidance,
		})
	}
	return out
}

// CheckForUpdates queries the TailConnect release update manifest (honoring cache
// unless force is true) and returns the verified SHA-256 artifact metadata.
func (a *DesktopApp) CheckForUpdates(ctx context.Context, force bool) updater.CheckResult {
	if a.Updater == nil {
		return updater.CheckResult{CurrentVersion: appVersion, Disabled: true, CheckedAt: time.Now().UTC()}
	}
	return a.Updater.Check(ctx, force)
}

// CreateQuickRoom is a Wails-bindable convenience method for one-click room creation.
func (a *DesktopApp) CreateQuickRoom(title string, mode protocol.RoomMode) (protocol.Room, error) {
	if mode == "" {
		mode = protocol.RoomModeGuestFunnel
	}
	return a.Rooms.CreateRoom(protocol.CreateRoomRequest{
		Title: title,
		Mode:  mode,
	})
}

// ToggleFunnel enables or disables the on-demand Guest Browser Funnel listener.
func (a *DesktopApp) ToggleFunnel(ctx context.Context, enabled bool) (tailnet.NodeStatus, error) {
	if a.Funnel == nil {
		return a.Node.Status(), tailnet.ErrFunnelUnsupported
	}
	return a.Funnel.SetFunnelEnabled(ctx, enabled)
}

// PanicCut immediately revokes all remote input grants on the host and releases held keys.
func (a *DesktopApp) PanicCut(ctx context.Context) error {
	if a.API != nil {
		return a.API.PanicCut(ctx)
	}
	inj := a.Injector
	if inj == nil {
		inj = input.NewPlatformInjector()
	}
	err := a.Input.PanicRevoke(ctx, inj)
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

// Close releases active WebRTC PeerConnections, capture pipelines, Funnel listeners,
// SQLite handles, telemetry state, and embedded tsnet cleanly.
func (a *DesktopApp) Close(ctx context.Context) error {
	var errs []error
	if a.Funnel != nil {
		if err := a.Funnel.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if a.NativeViewer != nil {
		if err := a.NativeViewer.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if a.API != nil {
		if err := a.API.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if a.Telemetry != nil {
		if err := a.Telemetry.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if a.Store != nil {
		if err := a.Store.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if a.Node != nil {
		if err := a.Node.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
