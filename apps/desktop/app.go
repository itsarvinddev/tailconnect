package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/itsarvinddev/tailassist/internal/capture"
	"github.com/itsarvinddev/tailassist/internal/clipboard"
	"github.com/itsarvinddev/tailassist/internal/config"
	"github.com/itsarvinddev/tailassist/internal/files"
	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/notify"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
	"github.com/itsarvinddev/tailassist/internal/signaling"
	"github.com/itsarvinddev/tailassist/internal/storage"
	"github.com/itsarvinddev/tailassist/internal/tailnet"
	"github.com/itsarvinddev/tailassist/internal/telemetry"
	"github.com/itsarvinddev/tailassist/internal/updater"
	"github.com/itsarvinddev/tailassist/internal/webui"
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
	Config    config.Config
	Node      tailnet.Node
	TsnetNode *tailnet.TsnetNode
	Funnel    *signaling.FunnelServer
	Store     storage.Repository
	Rooms     *signaling.Manager
	Input     *input.PermissionGuard
	Injector  input.Injector
	Capturer  capture.Capturer
	Files     *files.Manager
	Telemetry *telemetry.Client
	Notifier  notify.Notifier
	Updater   *updater.Checker
	API       *signaling.Server
	RootMux   *http.ServeMux
	GuestMux  *http.ServeMux
	// PeerMux wraps RootMux so host-only routes and host WebSocket identities
	// require loopback or a verified host login on every listener.
	PeerMux   http.Handler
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
	telemetryClient, err := telemetry.NewClient(telemetry.ClientConfig{
		StatePath:      cfg.TelemetryStatePath(),
		DefaultEnabled: cfg.TelemetryEnabled,
		AppVersion:     appVersion,
		Reporter:       reporter,
	})
	if err != nil {
		telemetryClient, _ = telemetry.NewClient(telemetry.ClientConfig{
			DefaultEnabled: false,
			AppVersion:     appVersion,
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

	var inviteClient tailnet.DeviceInviteClient
	if strings.TrimSpace(cfg.TailscaleAPIKey) != "" {
		if client, cErr := tailnet.NewHTTPDeviceInviteClient(cfg.TailscaleAPIKey, "", nil); cErr == nil {
			inviteClient = client
		}
	}

	notifier := notify.NewPlatformNotifier()
	updateChecker := updater.NewChecker(updater.Config{CurrentVersion: appVersion})

	api := signaling.NewServer(signaling.ServerConfig{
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
		EmbeddedUI:    webui.IsEmbedded(),
		StartedAt:     started,
		HostLogins:    cfg.HostLogins,
		DeviceInvites: inviteClient,
		Notifier:      notifier,
		Updater:       updateChecker,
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
		Injector:  injector,
		Capturer:  capturer,
		Files:     fileMgr,
		Telemetry: telemetryClient,
		Notifier:  notifier,
		Updater:   updateChecker,
		API:       api,
		RootMux:   mux,
		GuestMux:  guestMux,
		PeerMux:   api.PeerHandler(mux),
		StartedAt: started,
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
		{ID: "quit", Label: "Quit TailAssist"},
	}
}

// PermissionChecklist evaluates OS-specific capture, audio, and HID permissions
// so the native permission wizard can guide users cleanly without CLI steps.
func (a *DesktopApp) PermissionChecklist() []OSPermissionCheck {
	switch runtime.GOOS {
	case "darwin":
		return []OSPermissionCheck{
			{
				ID:       "screen_recording",
				Title:    "macOS Screen Recording (ScreenCaptureKit)",
				Granted:  false,
				Required: true,
				Guidance: "System Settings -> Privacy & Security -> Screen & System Audio Recording -> Enable TailAssist.",
			},
			{
				ID:       "accessibility_hid",
				Title:    "macOS Accessibility (Remote HID Control)",
				Granted:  false,
				Required: false,
				Guidance: "System Settings -> Privacy & Security -> Accessibility -> Enable TailAssist for remote mouse/keyboard.",
			},
		}
	case "windows":
		return []OSPermissionCheck{
			{
				ID:       "dxgi_capture",
				Title:    "Windows DXGI Desktop Duplication & WASAPI Audio",
				Granted:  true,
				Required: true,
				Guidance: "Available on Windows 10/11 user desktop sessions (Per-Monitor V2 DPI manifest bundled).",
			},
			{
				ID:       "sendinput_hid",
				Title:    "Windows SendInput HID Injection",
				Granted:  true,
				Required: false,
				Guidance: "Standard user apps work automatically; elevated UAC prompts require running TailAssist elevated.",
			},
		}
	default:
		uinputWritable := false
		if f, err := os.OpenFile("/dev/uinput", os.O_WRONLY, 0); err == nil {
			uinputWritable = true
			_ = f.Close()
		}
		_, ffmpegErr := exec.LookPath("ffmpeg")
		_, wlPasteErr := exec.LookPath("wl-paste")
		_, xclipErr := exec.LookPath("xclip")
		return []OSPermissionCheck{
			{
				ID:       "linux_capture_encoder",
				Title:    "Linux Screen Capture & VP8/VAAPI Encoder (ffmpeg)",
				Granted:  ffmpegErr == nil,
				Required: true,
				Guidance: "Install ffmpeg (with PipeWire/VAAPI support) for live hardware-accelerated desktop capture.",
			},
			{
				ID:       "linux_uinput",
				Title:    "Linux Virtual HID Input (/dev/uinput)",
				Granted:  uinputWritable,
				Required: false,
				Guidance: "Install apps/desktop/build/linux/99-tailassist-uinput.rules and join the 'input' group for remote mouse/keyboard.",
			},
			{
				ID:       "linux_clipboard",
				Title:    "Linux Clipboard Sync (wl-clipboard / xclip)",
				Granted:  wlPasteErr == nil || xclipErr == nil,
				Required: false,
				Guidance: "Install wl-clipboard (Wayland, supports passwordManagerHint filtering) or xclip (X11).",
			},
		}
	}
}

// CheckForUpdates queries the TailAssist release update manifest (honoring cache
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
