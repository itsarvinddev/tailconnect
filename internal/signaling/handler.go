package signaling

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/audiomodels"
	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/directnet"
	"github.com/itsarvinddev/tailconnect/internal/display"
	"github.com/itsarvinddev/tailconnect/internal/faststream"
	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/macunlock"
	"github.com/itsarvinddev/tailconnect/internal/notify"
	"github.com/itsarvinddev/tailconnect/internal/overlay"
	"github.com/itsarvinddev/tailconnect/internal/power"
	"github.com/itsarvinddev/tailconnect/internal/privacy"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
	"github.com/itsarvinddev/tailconnect/internal/telemetry"
	"github.com/itsarvinddev/tailconnect/internal/updater"
	"golang.org/x/sync/semaphore"
	"tailscale.com/tailcfg"
)

// FunnelController manages the lifecycle of the on-demand public ListenFunnel
// HTTP server for Guest Browser Meet/Support sessions.
type FunnelController interface {
	SetFunnelEnabled(ctx context.Context, enabled bool) (tailnet.NodeStatus, error)
}

// ServerConfig configures the signaling HTTP/WS API handler.
type ServerConfig struct {
	Version              string
	Manager              *Manager
	Node                 tailnet.Node
	Funnel               FunnelController
	Store                storage.Repository
	Telemetry            *telemetry.Client
	InputGuard           *input.PermissionGuard
	Injector             input.Injector
	Capturer             capture.Capturer
	Files                *files.Manager
	ClipboardGuard       *clipboard.LoopGuard
	ClipboardSyncer      clipboard.Syncer
	EnableClipboardWatch bool
	EnableRTC            bool
	ICE                  rtc.ICEConfig
	EmbeddedUI           bool
	StartedAt            time.Time
	WSPingInterval       time.Duration
	WSPingTimeout        time.Duration
	// HostLogins lists extra Tailscale logins allowed to exercise host-only
	// routes and host WebSocket identities, beyond the node's own login.
	HostLogins []string
	// DeviceInvites mints one-click cross-tailnet share invites (nil when no
	// Tailscale API key is configured).
	DeviceInvites tailnet.DeviceInviteClient
	// Notifier dispatches optional host OS desktop notifications (knocks, file offers, panic cut).
	Notifier notify.Notifier
	// Updater checks release update manifests for GET /api/system/update.
	Updater       *updater.Checker
	UpdateApplier *updater.Applier
	OnUpdateReady func()
	// EnableSecureDesktop exposes optional, locally approved native helpers.
	EnableSecureDesktop bool
	// SettingsDir holds persisted host settings such as the Remote unlock
	// switch. Empty keeps them in memory only (default off).
	SettingsDir string
	// MacViewer is provided only by an interactive Linux desktop.
	MacViewer macunlock.Viewer
	// AudioModels manages optional SHA-256 verified voice enhancement packs (e.g. DeepFilterNet3).
	AudioModels *audiomodels.Manager
	// Overlay coordinates native OS floating control HUD, live desktop annotations,
	// and named virtual remote cursors on the controlled screen.
	Overlay *overlay.Manager
	// EnableNativeOverlay creates a platform native overlay driver when Overlay is nil.
	EnableNativeOverlay bool
	// Privacy manages the local host Privacy Screen curtain (excluded from remote capture).
	Privacy *privacy.Manager
	// DisableB2BRelay disables the ephemeral Browser-to-Browser WebRTC signaling
	// relay (/api/b2b/*) so no B2B relay state is allocated and B2B routes return
	// 503 b2b_disabled.
	DisableB2BRelay bool
	// DisableRemoteProxy disables the loopback-only App-to-App remote peer proxy
	// (/api/remote/* and /api/remote/probe), returning 503 remote_proxy_disabled.
	DisableRemoteProxy bool
	// OpenViewerWindow is provided by a desktop shell that can open a separate
	// viewer window for a local dashboard URL. It returns
	// ErrViewerWindowUnsupported when no such window can be opened here.
	OpenViewerWindow func(ctx context.Context, url, title string) error
}

// Server exposes the /api/* HTTP and WebSocket signaling routes.
type Server struct {
	macViewer            *macOwnerViewer
	updateShutdownTimer  *time.Timer
	updateShutdownSeq    uint64
	updateAdmissionMu    sync.RWMutex
	updateInstalling     bool
	directCreationGate   sync.RWMutex
	participantSessionMu sync.RWMutex
	participantSessions  map[string]participantSession
	browserTickets       map[[32]byte]browserDownloadTicket // protected by participantSessionMu
	clipboardExportMu    sync.Mutex
	clipboardExportKeys  map[string]map[string]clipboardFileExportState
	clipboardDeliveredMu sync.Mutex
	clipboardDelivered   map[string]time.Time
	clipboardGuardsMu    sync.Mutex
	clipboardGuards      map[string]*clipboard.LoopGuard
	directMu             sync.Mutex
	directNetwork        *directnet.Manager
	directListenAddr     string
	tailcatCreationGate  sync.RWMutex
	tailcatMu            sync.Mutex
	tailcatHost          *tailcatp2p.HostManager
	tailcatClient        *tailcatp2p.ClientManager
	tailcatDERPURL       string
	tailcatTestReg       *tailcfg.DERPRegion
	displayManager       managedDisplays
	displayDriverMu      sync.RWMutex
	displayMatchMu       sync.Mutex
	displayMatches       map[string]*displayMatchRecord // by display-manager ID
	wakeMu               sync.Mutex
	wakeRelayManaged     bool
	pinAttemptsMu        sync.Mutex
	pinAttempts          map[string]pinRateEntry
	version              string
	manager              *Manager
	node                 tailnet.Node
	funnel               FunnelController
	store                storage.Repository
	telemetry            *telemetry.Client
	inputGuard           *input.PermissionGuard
	injector             input.Injector
	guardedInput         *input.GuardedInjector
	inputInjected        atomic.Uint64
	inputErrMu           sync.RWMutex
	lastInputErr         string
	capturer             capture.Capturer
	captureMu            sync.RWMutex
	activeDisplay        string
	activeCodec          string
	activeHDR            bool
	captureCapsCached    capture.CaptureCapabilities
	captureCapsAt        time.Time
	// Last capture request, replayed when the adaptive ladder reconfigures the encoder.
	captureReq       protocol.StartCaptureRequest
	captureAllowTest bool
	// An unsupported preset must not restart a working display on each tick.
	// Cleared on a successful start. Protected by captureMu.
	rejectedCaptureProfile string
	hostCursorOverride     *bool
	streamNativeRes        *bool
	streamPrefCodec        string // "" / "auto" / "av1" / "h265" / "h264"
	streamWantHDR          bool
	streamWantChroma444    bool
	streamReconcileMu      sync.Mutex
	captureFrames          atomic.Uint64
	ice                    rtc.ICEConfig
	adaptiveMu             sync.Mutex
	adaptive               map[string]*adaptiveRoomState
	adaptiveStop           chan struct{}
	adaptiveDone           chan struct{}
	lastCaptureTune        time.Time
	steer                  bitrateSteer
	hostRefreshMu          sync.Mutex
	hostRefreshHz          int
	hostRefreshAt          time.Time
	staticRefineMu         sync.Mutex
	staticRefineTimer      *time.Timer
	staticRefineSeq        uint64
	staticRefineClosed     bool
	lastStaticRefine       time.Time
	staticRefineDelay      time.Duration
	staticRefineCooldown   time.Duration
	files                  *files.Manager
	transferPacer          *files.Pacer
	uploadBudget           *semaphore.Weighted
	fileDataDownloads      map[fileDownloadKey]*rtcFileDownload
	fileHTTPDownloads      map[fileDownloadKey]int
	fileDataMu             sync.Mutex
	fileDataLastPush       map[string]fileDataPushState
	fileDataLastSweep      time.Time
	// powerInhibitor keeps the machine awake while at least one room is open.
	powerInhibitor     power.Inhibitor
	clipboardGuard     *clipboard.LoopGuard
	clipboardSyncer    clipboard.Syncer
	clipWatchCancel    context.CancelFunc
	clipWatchDone      chan struct{}
	clipboardMu        sync.RWMutex
	clipboardHistory   []protocol.ClipboardEvent
	lastClipboardHash  string
	clipboardLoops     atomic.Uint64
	clipboardSensitive atomic.Uint64
	chatMu             sync.RWMutex
	chatByRoom         map[string][]protocol.ChatMessage
	roomCtrlMu         sync.RWMutex
	roomCtrl           map[string]*roomControlState
	localShareOpMu     sync.Mutex
	localShareMu       sync.Mutex
	localShare         *localScreenPublisher
	// localShareCount counts publications of this computer's screen into
	// another host's room, from before capture starts until it has ended.
	localShareCount    atomic.Int32
	hostLogins         []string
	deviceInvites      tailnet.DeviceInviteClient
	notifier           notify.Notifier
	updater            *updater.Checker
	updateApplier      *updater.Applier
	onUpdateReady      func()
	openViewerWindow   func(ctx context.Context, url, title string) error
	viewerTickets      *viewerTicketStore
	secureDesktop      secureDesktopController
	signIn             *signInGate
	secureConfigMu     sync.Mutex
	secureLeaseMu      sync.Mutex
	secureTopology     string
	secureAttention    secureAttentionCache
	secureStop         chan struct{}
	secureDone         chan struct{}
	secureClose        sync.Once
	settingsDir        string
	remoteUnlockMu     sync.Mutex
	audioModels        *audiomodels.Manager
	overlay            *overlay.Manager
	cursorShapes       cursorShapeTracker
	windowDrop         windowDropState
	privacy            *privacy.Manager
	rtc                *rtc.Manager
	fastStream         *faststream.Hub
	fastStreamMu       sync.Mutex
	fastStreamListener *faststream.PacketListener
	fastStreamGrants   map[uint64]fastStreamGrant
	hub                *Hub
	b2b                *b2bRelay
	disableB2BRelay    bool
	disableRemoteProxy bool
	embeddedUI         bool
	startedAt          time.Time
	remotePlainMu      sync.RWMutex
	remotePlainUntil   map[string]time.Time
	funnelIPMu         sync.RWMutex
	funnelIPCache      map[string]cachedFunnelIP
	remoteTransportsMu sync.Mutex
	remoteTransports   map[string]*http.Transport
	peerProbeMu        sync.Mutex
	peerProbeCache     map[string]cachedPeerProbe
	mux                *http.ServeMux
	guestMux           *http.ServeMux
}

// NewServer builds a signaling HTTP Server using Go's stdlib ServeMux.
func NewServer(cfg ServerConfig) *Server {
	if cfg.Version == "" {
		cfg.Version = "0.1.0-dev"
	}
	if cfg.Manager == nil {
		cfg.Manager = NewManager(ManagerConfig{})
	}
	if cfg.StartedAt.IsZero() {
		cfg.StartedAt = time.Now().UTC()
	}
	if cfg.InputGuard == nil {
		cfg.InputGuard = input.NewPermissionGuard()
	}
	if cfg.Injector == nil {
		cfg.Injector = input.NewPlatformInjector()
	}
	if cfg.Capturer == nil && cfg.EnableRTC {
		cfg.Capturer = capture.NewPlatformCapturer()
	}
	var secureDesktop secureDesktopController
	if cfg.EnableSecureDesktop {
		secureDesktop = newSecureDesktopController()
		if secureDesktop != nil {
			if binder, ok := secureDesktop.(interface{ bindGuard(*input.PermissionGuard) }); ok {
				binder.bindGuard(cfg.InputGuard)
			}
			cfg.Injector = secureDesktop.wrapInjector(cfg.Injector)
			if cfg.Capturer != nil {
				cfg.Capturer = secureDesktop.wrapCapturer(cfg.Capturer)
			}
		}
	}
	if cfg.ClipboardGuard == nil {
		cfg.ClipboardGuard = clipboard.NewLoopGuard(clipboard.LoopGuardConfig{
			MaxBytes: 2 * 1024 * 1024,
			TTL:      10 * time.Second,
		})
	}

	overlayMgr := cfg.Overlay
	if overlayMgr == nil {
		if cfg.EnableNativeOverlay {
			overlayMgr = overlay.NewManager(nil)
		} else {
			overlayMgr = overlay.NewManager(overlay.NoopDriver{})
		}
	}

	privacyMgr := cfg.Privacy
	if privacyMgr == nil {
		privacyMgr = privacy.NewManager()
	}

	var b2b *b2bRelay
	if !cfg.DisableB2BRelay {
		b2b = newB2BRelay()
	}

	displays := display.NewManager()
	s := &Server{
		version:            cfg.Version,
		displayManager:     displays,
		manager:            cfg.Manager,
		node:               cfg.Node,
		funnel:             cfg.Funnel,
		store:              cfg.Store,
		telemetry:          cfg.Telemetry,
		inputGuard:         cfg.InputGuard,
		injector:           cfg.Injector,
		guardedInput:       input.NewGuardedInjector(cfg.InputGuard, cfg.Injector),
		capturer:           cfg.Capturer,
		ice:                cfg.ICE,
		files:              cfg.Files,
		transferPacer:      files.NewPacer(),
		uploadBudget:       semaphore.NewWeighted(4 * maxChunkUploadBytes),
		clipboardGuard:     cfg.ClipboardGuard,
		clipboardSyncer:    cfg.ClipboardSyncer,
		chatByRoom:         make(map[string][]protocol.ChatMessage),
		roomCtrl:           make(map[string]*roomControlState),
		hostLogins:         append([]string(nil), cfg.HostLogins...),
		deviceInvites:      cfg.DeviceInvites,
		notifier:           cfg.Notifier,
		updater:            cfg.Updater,
		updateApplier:      cfg.UpdateApplier,
		onUpdateReady:      cfg.OnUpdateReady,
		openViewerWindow:   cfg.OpenViewerWindow,
		viewerTickets:      newViewerTicketStore(nil),
		secureDesktop:      secureDesktop,
		settingsDir:        cfg.SettingsDir,
		audioModels:        cfg.AudioModels,
		overlay:            overlayMgr,
		privacy:            privacyMgr,
		fastStream:         faststream.NewHub(),
		hub:                NewHub(cfg.Manager, cfg.WSPingInterval, cfg.WSPingTimeout),
		b2b:                b2b,
		disableB2BRelay:    cfg.DisableB2BRelay,
		disableRemoteProxy: cfg.DisableRemoteProxy,
		embeddedUI:         cfg.EmbeddedUI,
		startedAt:          cfg.StartedAt,
		remotePlainUntil:   make(map[string]time.Time),
		funnelIPCache:      make(map[string]cachedFunnelIP),
		remoteTransports:   make(map[string]*http.Transport),
		peerProbeCache:     make(map[string]cachedPeerProbe),
		mux:                http.NewServeMux(),
		guestMux:           http.NewServeMux(),
	}
	if controller, ok := s.secureDesktop.(nativeSignIn); ok {
		s.signIn = &signInGate{Injector: cfg.Injector, controller: controller, server: s}
		s.guardedInput = input.NewGuardedInjector(cfg.InputGuard, s.signIn)
	}
	s.hub.dropLockedGrant = s.dropLockedGrantOnTransportEnd
	s.hub.refreshLease = s.refreshSecureDesktopLease
	if cfg.MacViewer != nil {
		ctx, cancel := context.WithCancel(context.Background())
		s.macViewer = &macOwnerViewer{viewer: cfg.MacViewer, ctx: ctx, cancel: cancel}
	}
	s.injector = wrapPrivacySafetyInjector(s.injector, s)
	s.loadRemoteUnlockSetting()
	go displays.RestoreVirtualDisplays(context.Background(), cfg.SettingsDir)
	if s.overlay != nil {
		s.overlay.SetStopControlHandler(func() {
			ctx := context.Background()
			s.disablePrivacyScreen()
			_, _, _ = s.executePanicRevoke(ctx, "floating_hud")
			for _, rm := range s.manager.ListRooms() {
				if rm.DirectRemote && !rm.Closed {
					s.cleanupDirectRemoteRoom(ctx, rm.ID)
				}
			}
		})
		s.overlay.SetActionHandler(func(action string) {
			ctx := context.Background()
			switch action {
			case "pause_control":
				nextPaused := !s.overlay.IsPaused()
				s.overlay.SetPaused(nextPaused)
				if nextPaused && s.injector != nil {
					_ = s.injector.ReleaseAll(ctx)
				}
			case "clear_annotations":
				clearEv := protocol.AnnotationEvent{Kind: protocol.AnnotationClear}
				s.overlay.ApplyAnnotation(clearEv)
				for _, rm := range s.manager.ListRooms() {
					if !rm.Closed {
						_ = s.handleAndBroadcastAnnotation(ctx, rm.ID, hostParticipantID, clearEv)
					}
				}
			}
		})
		s.overlay.SetCursorShapeHandler(func(shape protocol.CursorShapeEvent) {
			s.publishCursorShape(context.Background(), shape)
		})
	}
	if cfg.EnableRTC {
		s.initRTCBridge(cfg.ICE)
	}
	if cfg.EnableClipboardWatch && s.clipboardSyncer != nil {
		s.startClipboardWatcher()
	}

	s.registerRoutes()
	s.registerGuestRoutes()
	s.startSecureDesktop()

	return s
}

// FastStreamHub returns the host's dual-plane UDP+FEC fan-out hub fed directly
// from the single native hardware encode alongside Pion WebRTC.
func (s *Server) FastStreamHub() *faststream.Hub {
	return s.fastStream
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /api/local/mac-unlock/session", s.withLoopbackLocal(s.handleMacViewerSession))
	s.mux.HandleFunc("POST /api/local/mac-unlock/session", s.withLoopbackLocal(s.handleMacViewerSession))
	s.mux.HandleFunc("GET /api/local/mac-unlock", s.withLoopbackLocal(s.handleMacUnlock))
	s.mux.HandleFunc("POST /api/local/mac-unlock", s.withLoopbackLocal(s.handleMacUnlock))
	s.registerDisplayRoutes()

	// Local-admin routes: strictly loopback + loopback Host + same-origin + JSON on writes.
	s.mux.HandleFunc("GET /api/network/direct", s.withLocalAdmin(true, s.handleDirectNetwork))
	s.mux.HandleFunc("POST /api/network/direct", s.withLocalAdmin(true, s.handleDirectNetwork))
	s.mux.HandleFunc("GET /api/network/tailcat", s.withLocalAdmin(true, s.handleTailcat))
	s.mux.HandleFunc("POST /api/network/tailcat", s.withLocalAdmin(true, s.handleTailcat))
	s.mux.HandleFunc("GET /api/network/tailcat/connect", s.withLocalAdmin(true, s.handleTailcatConnect))
	s.mux.HandleFunc("POST /api/network/tailcat/connect", s.withLocalAdmin(true, s.handleTailcatConnect))
	s.mux.HandleFunc("POST /api/system/open-url", s.withLocalAdmin(true, s.handleOpenExternalURL))
	s.mux.HandleFunc("POST /api/system/viewer-window", s.withLocalAdmin(true, s.handleViewerWindow))
	s.mux.HandleFunc("POST /api/system/viewer-ticket", s.withLocalAdmin(true, s.handleViewerTicket))
	s.mux.HandleFunc("GET /api/system/secure-desktop", s.withLocalAdmin(true, s.handleSecureDesktop))
	s.mux.HandleFunc("POST /api/system/secure-desktop", s.withLocalAdmin(true, s.handleSecureDesktop))

	// Core signaling, rooms, media capture, transfers, clipboard, and system routes.
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/rooms/{id}/input-status", s.handleRoomInputStatus)
	s.mux.HandleFunc("GET /api/ice", s.handleICEServers)
	s.mux.HandleFunc("GET /api/rooms", s.handleListRooms)
	s.mux.HandleFunc("POST /api/rooms", s.handleCreateRoom)
	s.mux.HandleFunc("POST /api/rooms/join-by-pin", s.handleJoinByPIN)
	s.mux.HandleFunc("POST /api/connect-request", s.handleDirectConnectRequest)
	s.mux.HandleFunc("POST /api/direct-remote-access", s.handleDirectRemoteAccess)
	s.mux.HandleFunc("GET /api/rooms/{id}", s.handleGetRoom)
	s.mux.HandleFunc("GET /api/rooms/{id}/info", s.handleGetRoomInfo)
	s.mux.HandleFunc("PATCH /api/rooms/{id}/settings", s.handleUpdateRoomSettings)
	s.mux.HandleFunc("DELETE /api/rooms/{id}", s.handleCloseRoomWithPrivacy)
	s.mux.HandleFunc("POST /api/rooms/{id}/direct-disconnect", s.handleDirectDisconnect)
	s.mux.HandleFunc("POST /api/rooms/{id}/leave", s.handleLeaveRoom)
	s.mux.HandleFunc("POST /api/rooms/{id}/join", s.handleJoinRoom)
	s.mux.HandleFunc("POST /api/rooms/{id}/approve", s.handleApproveParticipant)
	s.mux.HandleFunc("POST /api/rooms/{id}/revoke", s.handleRevokeParticipant)
	s.mux.HandleFunc("POST /api/rooms/{id}/permissions", s.handleUpdatePermissions)
	s.mux.HandleFunc("GET /api/rooms/{id}/stats", s.handleRoomStats)
	s.mux.HandleFunc("GET /api/rooms/{id}/meet", s.handleGetMeetStatus)
	s.mux.HandleFunc("GET /api/rooms/{id}/chat", s.handleGetRoomChat)
	s.mux.HandleFunc("POST /api/rooms/{id}/chat", s.handleSendRoomChat)
	s.mux.HandleFunc("GET /api/rooms/{id}/clipboard", s.handleRoomClipboardGet)
	s.mux.HandleFunc("POST /api/rooms/{id}/clipboard", s.handleRoomClipboardSync)
	s.mux.HandleFunc("GET /api/rooms/{id}/transfers/destinations", s.handleRoomTransferDestinations)
	s.mux.HandleFunc("GET /api/rooms/{id}/transfers", s.handleRoomListTransfers)
	s.mux.HandleFunc("POST /api/rooms/{id}/transfers", s.handleRoomCreateTransfer)
	s.mux.HandleFunc("POST /api/rooms/{id}/transfers/{tid}/chunks", s.handleRoomUploadTransferChunk)
	s.mux.HandleFunc("GET /api/rooms/{id}/transfers/{tid}/chunks", s.handleRoomDownloadTransferChunk)
	s.mux.HandleFunc("POST /api/rooms/{id}/transfers/{tid}/ticket", s.handleBrowserDownloadTicket)
	s.mux.HandleFunc("POST /api/rooms/{id}/transfers/{tid}/download", s.handleBrowserDownload)
	s.mux.HandleFunc("POST /api/rooms/{id}/transfers/{tid}/cancel", s.handleRoomCancelTransfer)
	s.mux.HandleFunc("POST /api/rooms/{id}/window-drop/probe", s.handleRoomWindowProbe)
	s.mux.HandleFunc("POST /api/rooms/{id}/window-drop", s.handleRoomWindowDrop)
	s.mux.HandleFunc("GET /api/rooms/{id}/ws", s.handleRoomWS)
	s.mux.HandleFunc("POST /api/rooms/{id}/faststream", s.handleFastStreamNegotiate)
	s.mux.HandleFunc("POST /api/input/panic", s.handlePanicRevokeWithPrivacy)
	s.mux.HandleFunc("GET /api/system/privacy-screen", s.handlePrivacyScreen)
	s.mux.HandleFunc("POST /api/system/privacy-screen", s.handlePrivacyScreen)
	s.mux.HandleFunc("GET /api/capture/status", s.handleCaptureStatus)
	s.mux.HandleFunc("POST /api/capture/start", s.handleCaptureStart)
	s.mux.HandleFunc("POST /api/capture/stop", s.handleCaptureStop)
	s.mux.HandleFunc("GET /api/transfers/destinations", s.handleListTransferDestinations)
	s.mux.HandleFunc("GET /api/transfers", s.handleListTransfers)
	s.mux.HandleFunc("POST /api/transfers", s.handleCreateTransfer)
	s.mux.HandleFunc("POST /api/transfers/{id}/approve", s.handleApproveTransfer)
	s.mux.HandleFunc("POST /api/transfers/{id}/reject", s.handleRejectTransfer)
	s.mux.HandleFunc("POST /api/transfers/{id}/cancel", s.handleCancelTransfer)
	s.mux.HandleFunc("POST /api/transfers/{id}/chunks", s.handleUploadTransferChunk)
	s.mux.HandleFunc("GET /api/transfers/{id}/chunks", s.handleDownloadTransferChunk)
	s.mux.HandleFunc("POST /api/transfers/{id}/finalize", s.handleFinalizeTransfer)
	s.mux.HandleFunc("GET /api/clipboard", s.handleGetClipboardStatus)
	s.mux.HandleFunc("POST /api/clipboard/sync", s.handleSyncClipboard)
	s.mux.HandleFunc("GET /api/tailnet/status", s.handleTailnetStatus)
	s.mux.HandleFunc("GET /api/tailnet/peers", s.handleTailnetPeers)
	s.mux.HandleFunc("POST /api/tailnet/login", s.handleTailnetLogin)
	s.mux.HandleFunc("POST /api/tailnet/funnel", s.handleTailnetFunnel)
	s.mux.HandleFunc("GET /api/tailnet/invites", s.handleListDeviceInvites)
	s.mux.HandleFunc("POST /api/tailnet/invites", s.handleCreateDeviceInvite)
	s.mux.HandleFunc("DELETE /api/tailnet/invites/{id}", s.handleDeleteDeviceInvite)
	s.mux.HandleFunc("GET /api/audit", s.handleAuditLogs)
	s.mux.HandleFunc("GET /api/peers", s.handleListStoredPeers)
	s.mux.HandleFunc("POST /api/peers", s.handleUpsertTrustedPeer)
	s.mux.HandleFunc("PATCH /api/peers/{id}", s.handleUpdatePeerTrust)
	s.mux.HandleFunc("DELETE /api/peers/{id}", s.handleDeleteStoredPeer)
	s.mux.HandleFunc("GET /api/system/readiness", s.handleSystemReadiness)
	s.mux.HandleFunc("POST /api/system/open-settings", s.withHostJSON(s.handleOpenSystemSettings))
	s.mux.HandleFunc("GET /api/system/update", s.handleSystemUpdateCheck)
	s.mux.HandleFunc("GET /api/system/update/download", s.withHostJSON(s.handleSystemUpdateDownload))
	s.mux.HandleFunc("GET /api/system/update/apply", s.withHostJSON(s.handleSystemUpdateApply))
	s.mux.HandleFunc("POST /api/system/update/apply", s.withHostJSON(s.handleSystemUpdateApply))
	s.mux.HandleFunc("GET /api/audio/models/deepfilternet3", s.handleAudioModelStatus)
	s.mux.HandleFunc("POST /api/audio/models/deepfilternet3/install", s.handleAudioModelInstall)
	s.mux.HandleFunc("DELETE /api/audio/models/deepfilternet3", s.handleAudioModelRemove)
	s.mux.HandleFunc("GET /api/audio/models/deepfilternet3/assets/{file}", s.handleAudioModelAsset)
	s.mux.HandleFunc("GET /api/settings/telemetry", s.handleGetTelemetrySettings)
	s.mux.HandleFunc("PATCH /api/settings/telemetry", s.handleUpdateTelemetrySettings)
	s.mux.HandleFunc("PUT /api/settings/telemetry", s.handleUpdateTelemetrySettings)

	// Loopback-only same-origin App-to-App remote host proxy (dials tailnet peers via tsnet).
	s.mux.HandleFunc("GET /api/remote/probe", s.withLocalOwner(s.withRemoteProxyEnabled(s.handleRemoteProbe)))
	s.mux.HandleFunc("/api/remote/{scheme}/{target}/{rest...}", s.withLocalOwner(s.withRemoteProxyEnabled(s.handleRemoteProxy)))
	s.mux.HandleFunc("/api/tailcat/proxy/{rest...}", s.withLocalOwner(s.handleTailcatProxy))

	// Loopback-only local Desktop App bridge allowing a joined room member to
	// publish their native OS display, sync OS clipboard during remote control,
	// render native screen overlays, and accept explicitly granted remote HID input.
	s.mux.HandleFunc("GET /api/local/input/ws", s.withLoopbackLocal(s.handleLocalInputWS))
	s.mux.HandleFunc("POST /api/local/input/release", s.withLoopbackLocal(s.handleLocalInputRelease))
	s.mux.HandleFunc("GET /api/local/share/status", s.withLoopbackLocal(s.handleLocalShareStatus))
	s.mux.HandleFunc("POST /api/local/share/start", s.withLoopbackLocal(s.handleLocalShareStart))
	s.mux.HandleFunc("POST /api/local/share/stop", s.withLoopbackLocal(s.handleLocalShareStop))
	s.mux.HandleFunc("POST /api/local/share/quality", s.withLoopbackLocal(s.handleLocalShareQuality))
	s.mux.HandleFunc("GET /api/local/clipboard/read", s.withLoopbackLocal(s.handleLocalClipboardRead))
	s.mux.HandleFunc("POST /api/local/clipboard/write", s.withLoopbackLocal(s.handleLocalClipboardWrite))
	s.mux.HandleFunc("GET /api/local/overlay/status", s.withLoopbackLocal(s.handleLocalOverlayStatus))
	s.mux.HandleFunc("POST /api/local/overlay/hud", s.withLoopbackLocal(s.handleLocalOverlayHUD))
	s.mux.HandleFunc("POST /api/local/overlay/annotation", s.withLoopbackLocal(s.handleLocalOverlayAnnotation))
	s.mux.HandleFunc("POST /api/local/overlay/cursor", s.withLoopbackLocal(s.handleLocalOverlayCursor))
	s.mux.HandleFunc("POST /api/local/overlay/clear", s.withLoopbackLocal(s.handleLocalOverlayClear))

	// Host-only Wake-on-LAN: magic packets and LAN topology. Never registered on
	// guestMux — a public Funnel guest must not be able to wake this machine.
	s.mux.HandleFunc("GET /api/wake/targets", s.withHost(s.handleListWakeTargets))
	s.mux.HandleFunc("POST /api/wake", s.handleWake)
	s.mux.HandleFunc("GET /api/lan", s.withHost(s.handleListLAN))

	// Ephemeral RAM-only Browser-to-Browser WebRTC signaling relay (zero media on server).
	s.mux.HandleFunc("OPTIONS /api/b2b/{rest...}", s.withB2BEnabled(s.handleB2BOptions))
	s.mux.HandleFunc("POST /api/b2b/rooms", s.withB2BEnabled(s.handleB2BCreateRoom))
	s.mux.HandleFunc("POST /api/b2b/rooms/{id}/join", s.withB2BEnabled(s.handleB2BJoinRoom))
	s.mux.HandleFunc("GET /api/b2b/rooms/{id}/ws", s.withB2BEnabled(s.handleB2BWS))
}

func (s *Server) registerGuestRoutes() {
	// Guest-only Funnel mux: strictly isolates public Funnel traffic from host-only controls.
	s.guestMux.HandleFunc("GET /api/health", s.handleGuestHealth)
	s.guestMux.HandleFunc("GET /api/rooms/{id}/input-status", s.handleRoomInputStatus)
	s.guestMux.HandleFunc("GET /api/ice", s.handleICEServers)
	s.guestMux.HandleFunc("OPTIONS /api/b2b/{rest...}", s.withB2BEnabled(s.handleB2BOptions))
	s.guestMux.HandleFunc("POST /api/b2b/rooms", s.withB2BEnabled(s.handleB2BCreateRoom))
	s.guestMux.HandleFunc("POST /api/b2b/rooms/{id}/join", s.withB2BEnabled(s.handleB2BJoinRoom))
	s.guestMux.HandleFunc("GET /api/b2b/rooms/{id}/ws", s.withB2BEnabled(s.handleB2BWS))
	s.guestMux.HandleFunc("GET /api/audio/models/deepfilternet3", s.handleAudioModelStatus)
	s.guestMux.HandleFunc("GET /api/audio/models/deepfilternet3/assets/{file}", s.handleAudioModelAsset)
	s.guestMux.HandleFunc("POST /api/rooms/join-by-pin", s.handleJoinByPIN)
	s.guestMux.HandleFunc("POST /api/connect-request", s.handleDirectConnectRequest)
	s.guestMux.HandleFunc("GET /api/rooms/{id}/info", s.handleGetRoomInfo)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/direct-disconnect", s.handleDirectDisconnect)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/leave", s.handleLeaveRoom)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/join", s.handleJoinRoom)
	s.guestMux.HandleFunc("GET /api/rooms/{id}/ws", s.handleRoomWS)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/faststream", s.handleFastStreamNegotiate)
	s.guestMux.HandleFunc("GET /api/rooms/{id}/meet", s.handleGuestMeetStatus)
	s.guestMux.HandleFunc("GET /api/rooms/{id}/chat", s.handleGuestRoomChatGet)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/chat", s.handleGuestRoomChatPost)
	s.guestMux.HandleFunc("GET /api/rooms/{id}/clipboard", s.handleGuestRoomClipboardGet)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/clipboard", s.handleGuestRoomClipboardSync)
	s.guestMux.HandleFunc("GET /api/rooms/{id}/transfers/destinations", s.handleRoomTransferDestinations)
	s.guestMux.HandleFunc("GET /api/rooms/{id}/transfers", s.handleRoomListTransfers)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/transfers", s.handleRoomCreateTransfer)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/transfers/{tid}/chunks", s.handleRoomUploadTransferChunk)
	s.guestMux.HandleFunc("GET /api/rooms/{id}/transfers/{tid}/chunks", s.handleRoomDownloadTransferChunk)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/transfers/{tid}/ticket", s.handleBrowserDownloadTicket)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/transfers/{tid}/download", s.handleBrowserDownload)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/transfers/{tid}/cancel", s.handleRoomCancelTransfer)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/window-drop/probe", s.handleRoomWindowProbe)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/window-drop", s.handleRoomWindowDrop)
	s.guestMux.HandleFunc("GET /api/system/privacy-screen", s.handlePrivacyScreen)
	s.guestMux.HandleFunc("POST /api/system/privacy-screen", s.handlePrivacyScreen)
	s.guestMux.HandleFunc(guestDenyPattern, func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusForbidden, "funnel_forbidden", "host-only endpoint is not exposed on public Funnel")
	})
}

// Close releases active WebRTC PeerConnections, stops screen capture, and destroys
// any open virtual HID devices cleanly.
func (s *Server) Close() error {
	var errs []error
	if s.macViewer != nil {
		if err := s.macViewer.close(); err != nil {
			errs = append(errs, err)
		}
	}
	s.stopAdaptiveLoop()
	if s.privacy != nil {
		if err := s.privacy.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	s.updateAdmissionMu.Lock()
	if s.updateShutdownTimer != nil {
		s.updateShutdownTimer.Stop()
	}
	s.updateAdmissionMu.Unlock()
	s.closeSecureDesktop()
	s.directMu.Lock()
	if s.directNetwork != nil {
		_ = s.directNetwork.Close()
	}
	s.directCreationGate.Lock()
	s.directCreationGate.Unlock()
	s.directMu.Unlock()
	s.tailcatMu.Lock()
	if s.tailcatHost != nil {
		_ = s.tailcatHost.Close()
	}
	if s.tailcatClient != nil {
		_ = s.tailcatClient.Close()
	}
	s.tailcatCreationGate.Lock()
	s.tailcatCreationGate.Unlock()
	s.tailcatMu.Unlock()
	s.restoreDisplayMatchesOnShutdown()
	if s.displayManager != nil {
		_ = s.displayManager.Close()
	}
	s.DetachWakeManager()
	s.releasePowerInhibit()
	s.stopStaticRefinement()
	s.stopClipboardWatcher()
	s.stopLocalScreenPublisher()
	s.closeRemoteProxyTransports()
	if s.b2b != nil {
		s.b2b.closeAll()
	}
	if s.overlay != nil {
		if err := s.overlay.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.injector != nil {
		_ = s.injector.ReleaseAll(context.Background())
		if closer, ok := s.injector.(io.Closer); ok {
			if err := closer.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if capture.HasSession(s.capturer) {
		if err := s.capturer.Stop(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.rtc != nil {
		if err := s.rtc.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	s.closeFastStream()
	if s.files != nil {
		if err := s.files.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ServeHTTP dispatches signaling API requests with clean JSON defaults.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if directnet.IsDirectRequest(r) && !directnet.Authenticated(r) {
		writeError(w, 403, "direct_access_revoked", "the Direct Network session was revoked")
		return
	}
	if tailcatp2p.IsTailcatRequest(r) && !tailcatp2p.Authenticated(r) {
		writeError(w, 403, "tailcat_access_revoked", "the Tailcat P2P session was revoked or rotated")
		return
	}

	w.Header().Set("X-Content-Type-Options", "nosniff")
	if strings.HasPrefix(r.URL.Path, "/api/") && !rejectCrossOriginStateChange(w, r) {
		return
	}
	s.mux.ServeHTTP(w, r)
}

// GuestHandler returns an HTTP handler restricted strictly to guest-safe
// signaling routes (POST /api/rooms/{id}/join, GET /api/rooms/{id}/ws, and
// sanitized GET /api/health) for binding onto public tsnet.ListenFunnel listeners.
func (s *Server) GuestHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		s.guestMux.ServeHTTP(w, r)
	})
}

func decodeOptionalJSON(body io.Reader, dst any) error {
	return decodeJSONBody(body, dst, true)
}

func decodeStrictJSON(body io.Reader, dst any) error {
	return decodeJSONBody(body, dst, false)
}

func decodeJSONBody(body io.Reader, dst any, optional bool) error {
	const maxBody = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(body, maxBody+1))
	if err != nil {
		return err
	}
	if len(raw) > maxBody {
		return errors.New("request body exceeds 1 MiB limit")
	}
	if len(bytes.Trim(raw, " \t\r\n")) == 0 {
		if optional {
			return nil
		}
		return errors.New("request body is required")
	}
	return protocol.DecodeJSON(raw, dst)
}

func writeManagerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrRoomNotFound), errors.Is(err, ErrParticipantNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrInvalidToken):
		writeError(w, http.StatusUnauthorized, "invalid_token", err.Error())
	case errors.Is(err, ErrInvalidPIN):
		writeError(w, http.StatusForbidden, "invalid_pin", err.Error())
	case errors.Is(err, ErrTooManyPINAttempts):
		writeError(w, http.StatusTooManyRequests, "pin_locked", err.Error())
	case errors.Is(err, ErrRoomClosed), errors.Is(err, ErrRoomExpired):
		writeError(w, http.StatusGone, "room_inactive", err.Error())
	default:
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
	}
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, protocol.ErrorResponse{
		Error: msg,
		Code:  code,
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
