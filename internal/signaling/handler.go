package signaling

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itsarvinddev/tailassist/internal/audiomodels"
	"github.com/itsarvinddev/tailassist/internal/capture"
	"github.com/itsarvinddev/tailassist/internal/clipboard"
	"github.com/itsarvinddev/tailassist/internal/directnet"
	"github.com/itsarvinddev/tailassist/internal/display"
	"github.com/itsarvinddev/tailassist/internal/files"
	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/notify"
	"github.com/itsarvinddev/tailassist/internal/overlay"
	"github.com/itsarvinddev/tailassist/internal/power"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
	"github.com/itsarvinddev/tailassist/internal/storage"
	"github.com/itsarvinddev/tailassist/internal/tailnet"
	"github.com/itsarvinddev/tailassist/internal/telemetry"
	"github.com/itsarvinddev/tailassist/internal/updater"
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
	// AudioModels manages optional SHA-256 verified voice enhancement packs (e.g. DeepFilterNet3).
	AudioModels *audiomodels.Manager
	// Overlay coordinates native OS floating control HUD, live desktop annotations,
	// and named virtual remote cursors on the controlled screen.
	Overlay *overlay.Manager
	// EnableNativeOverlay creates a platform native overlay driver when Overlay is nil.
	EnableNativeOverlay bool
}

// Server exposes the /api/* HTTP and WebSocket signaling routes.
type pinRateEntry struct {
	failures    int
	lockedUntil time.Time
}

type Server struct {
	updateShutdownTimer  *time.Timer
	updateShutdownSeq    uint64
	updateAdmissionMu    sync.RWMutex
	updateInstalling     bool
	directCreationGate   sync.RWMutex
	participantSessionMu sync.RWMutex
	participantSessions  map[string]participantSession
	clipboardExportMu    sync.Mutex
	clipboardExportKeys  map[string]map[string]clipboardFileExportState
	clipboardDeliveredMu sync.Mutex
	clipboardDelivered   map[string]time.Time
	clipboardGuardsMu    sync.Mutex
	clipboardGuards      map[string]*clipboard.LoopGuard
	directMu             sync.Mutex
	directNetwork        *directnet.Manager
	directListenAddr     string
	displayManager       *display.Manager
	displayDriverMu      sync.Mutex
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
	captureReq         protocol.StartCaptureRequest
	captureAllowTest   bool
	hostCursorOverride *bool
	streamNativeRes    *bool
	streamPrefCodec    string // "" / "auto" / "h265" / "h264"
	streamWantHDR      bool
	streamReconcileMu  sync.Mutex
	captureFrames      atomic.Uint64
	ice                rtc.ICEConfig
	adaptiveMu         sync.Mutex
	adaptive           map[string]*adaptiveRoomState
	adaptiveStop       chan struct{}
	lastCaptureTune    time.Time
	files              *files.Manager
	transferPacer      *files.Pacer
	fileDataMu         sync.Mutex
	fileDataLastPush   map[string]fileDataPushState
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
	hostLogins         []string
	deviceInvites      tailnet.DeviceInviteClient
	notifier           notify.Notifier
	updater            *updater.Checker
	updateApplier      *updater.Applier
	onUpdateReady      func()
	secureDesktop      secureDesktopController
	secureConfigMu     sync.Mutex
	secureLeaseMu      sync.Mutex
	secureTopology     string
	secureStop         chan struct{}
	secureDone         chan struct{}
	secureClose        sync.Once
	audioModels        *audiomodels.Manager
	overlay            *overlay.Manager
	rtc                *rtc.Manager
	setPeerRoom        func(peerID, roomID string)
	// dataRouter exposes the SCTP DataChannel router built by initRTCBridge so
	// inbound frame discrimination (binary HID vs JSON) can be exercised directly.
	dataRouter         *rtc.DataChannelRouter
	hub                *Hub
	b2b                *b2bRelay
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

type cachedPeerProbe struct {
	checkedAt        time.Time
	isTailAssist     bool
	machineName      string
	canRemoteControl bool
	lan              []protocol.LANInterface
}

var (
	localMachineNameOnce sync.Once
	localMachineNameVal  string
)

func resolveLocalMachineName() string {
	localMachineNameOnce.Do(func() {
		if runtime.GOOS == "darwin" {
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			out, err := exec.CommandContext(ctx, "scutil", "--get", "ComputerName").Output()
			cancel()
			if err == nil {
				if name := strings.TrimSpace(string(out)); name != "" {
					localMachineNameVal = name
					return
				}
			}
		}
		if host, err := os.Hostname(); err == nil {
			host = strings.TrimSpace(strings.TrimSuffix(host, ".local"))
			if host != "" {
				localMachineNameVal = host
				return
			}
		}
		localMachineNameVal = "TailAssist"
	})
	return localMachineNameVal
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

	s := &Server{
		version:          cfg.Version,
		displayManager:   display.NewManager(),
		manager:          cfg.Manager,
		node:             cfg.Node,
		funnel:           cfg.Funnel,
		store:            cfg.Store,
		telemetry:        cfg.Telemetry,
		inputGuard:       cfg.InputGuard,
		injector:         cfg.Injector,
		guardedInput:     input.NewGuardedInjector(cfg.InputGuard, cfg.Injector),
		capturer:         cfg.Capturer,
		ice:              cfg.ICE,
		files:            cfg.Files,
		transferPacer:    files.NewPacer(),
		clipboardGuard:   cfg.ClipboardGuard,
		clipboardSyncer:  cfg.ClipboardSyncer,
		chatByRoom:       make(map[string][]protocol.ChatMessage),
		roomCtrl:         make(map[string]*roomControlState),
		hostLogins:       append([]string(nil), cfg.HostLogins...),
		deviceInvites:    cfg.DeviceInvites,
		notifier:         cfg.Notifier,
		updater:          cfg.Updater,
		updateApplier:    cfg.UpdateApplier,
		onUpdateReady:    cfg.OnUpdateReady,
		secureDesktop:    secureDesktop,
		audioModels:      cfg.AudioModels,
		overlay:          overlayMgr,
		hub:              NewHub(cfg.WSPingInterval, cfg.WSPingTimeout),
		b2b:              newB2BRelay(),
		embeddedUI:       cfg.EmbeddedUI,
		startedAt:        cfg.StartedAt,
		remotePlainUntil: make(map[string]time.Time),
		funnelIPCache:    make(map[string]cachedFunnelIP),
		remoteTransports: make(map[string]*http.Transport),
		peerProbeCache:   make(map[string]cachedPeerProbe),
		mux:              http.NewServeMux(),
		guestMux:         http.NewServeMux(),
	}
	if s.overlay != nil {
		s.overlay.SetStopControlHandler(func() {
			ctx := context.Background()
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
			if s.rtc == nil || strings.TrimSpace(shape.Shape) == "" {
				return
			}
			raw, err := json.Marshal(protocol.ControlMessage{
				Kind:        "cursor_shape",
				CursorShape: &shape,
				SentAt:      time.Now().UTC(),
			})
			if err != nil {
				return
			}
			ctx := context.Background()
			for _, rm := range s.manager.ListRooms() {
				if rm.Closed || !s.hasActiveRemoteControl(rm.ID) {
					continue
				}
				s.rtc.BroadcastRoom(ctx, rm.ID, "", rtc.ChannelControl, raw)
			}
		})
	}
	if cfg.EnableRTC {
		s.initRTCBridge(cfg.ICE)
	}
	if cfg.EnableClipboardWatch && s.clipboardSyncer != nil {
		s.startClipboardWatcher()
	}

	s.registerDisplayRoutes()
	s.mux.HandleFunc("GET /api/network/direct", s.handleDirectNetwork)
	s.mux.HandleFunc("POST /api/network/direct", s.handleDirectNetwork)
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/ice", s.handleICEServers)
	s.mux.HandleFunc("GET /api/rooms", s.handleListRooms)
	s.mux.HandleFunc("POST /api/rooms", s.handleCreateRoom)
	s.mux.HandleFunc("POST /api/rooms/join-by-pin", s.handleJoinByPIN)
	s.mux.HandleFunc("POST /api/connect-request", s.handleDirectConnectRequest)
	s.mux.HandleFunc("POST /api/direct-remote-access", s.handleDirectRemoteAccess)
	s.mux.HandleFunc("GET /api/rooms/{id}", s.handleGetRoom)
	s.mux.HandleFunc("GET /api/rooms/{id}/info", s.handleGetRoomInfo)
	s.mux.HandleFunc("PATCH /api/rooms/{id}/settings", s.handleUpdateRoomSettings)
	s.mux.HandleFunc("DELETE /api/rooms/{id}", s.handleCloseRoom)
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
	s.mux.HandleFunc("POST /api/rooms/{id}/transfers/{tid}/cancel", s.handleRoomCancelTransfer)
	s.mux.HandleFunc("GET /api/rooms/{id}/ws", s.handleRoomWS)
	s.mux.HandleFunc("POST /api/input/panic", s.handlePanicRevoke)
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
	s.mux.HandleFunc("POST /api/system/open-settings", s.handleOpenSystemSettings)
	s.mux.HandleFunc("POST /api/system/open-url", s.handleOpenExternalURL)
	s.mux.HandleFunc("GET /api/system/update", s.handleSystemUpdateCheck)
	s.mux.HandleFunc("GET /api/system/update/download", s.handleSystemUpdateDownload)
	s.mux.HandleFunc("GET /api/system/update/apply", s.handleSystemUpdateApply)
	s.mux.HandleFunc("POST /api/system/update/apply", s.handleSystemUpdateApply)
	s.mux.HandleFunc("GET /api/system/secure-desktop", s.handleSecureDesktop)
	s.mux.HandleFunc("POST /api/system/secure-desktop", s.handleSecureDesktop)
	s.mux.HandleFunc("GET /api/audio/models/deepfilternet3", s.handleAudioModelStatus)
	s.mux.HandleFunc("POST /api/audio/models/deepfilternet3/install", s.handleAudioModelInstall)
	s.mux.HandleFunc("DELETE /api/audio/models/deepfilternet3", s.handleAudioModelRemove)
	s.mux.HandleFunc("GET /api/audio/models/deepfilternet3/assets/{file}", s.handleAudioModelAsset)
	s.mux.HandleFunc("GET /api/settings/telemetry", s.handleGetTelemetrySettings)
	s.mux.HandleFunc("PATCH /api/settings/telemetry", s.handleUpdateTelemetrySettings)
	s.mux.HandleFunc("PUT /api/settings/telemetry", s.handleUpdateTelemetrySettings)

	// Loopback-only same-origin App-to-App remote host proxy (dials tailnet peers via tsnet).
	s.mux.HandleFunc("GET /api/remote/probe", s.handleRemoteProbe)
	s.mux.HandleFunc("/api/remote/{scheme}/{target}/{rest...}", s.handleRemoteProxy)

	// Loopback-only local Desktop App bridge allowing a joined room member to
	// publish their native OS display, sync OS clipboard during remote control,
	// render native screen overlays, and accept explicitly granted remote HID input.
	s.mux.HandleFunc("GET /api/local/input/ws", s.handleLocalInputWS)
	s.mux.HandleFunc("POST /api/local/input/release", s.handleLocalInputRelease)
	s.mux.HandleFunc("GET /api/local/share/status", s.handleLocalShareStatus)
	s.mux.HandleFunc("POST /api/local/share/start", s.handleLocalShareStart)
	s.mux.HandleFunc("POST /api/local/share/stop", s.handleLocalShareStop)
	s.mux.HandleFunc("GET /api/local/clipboard/read", s.handleLocalClipboardRead)
	s.mux.HandleFunc("POST /api/local/clipboard/write", s.handleLocalClipboardWrite)
	s.mux.HandleFunc("GET /api/local/overlay/status", s.handleLocalOverlayStatus)
	s.mux.HandleFunc("POST /api/local/overlay/hud", s.handleLocalOverlayHUD)
	s.mux.HandleFunc("POST /api/local/overlay/annotation", s.handleLocalOverlayAnnotation)
	s.mux.HandleFunc("POST /api/local/overlay/cursor", s.handleLocalOverlayCursor)
	s.mux.HandleFunc("POST /api/local/overlay/clear", s.handleLocalOverlayClear)

	// Host-only Wake-on-LAN: magic packets and LAN topology. Never registered on
	// guestMux — a public Funnel guest must not be able to wake this machine.
	s.mux.HandleFunc("GET /api/wake/targets", s.handleListWakeTargets)
	s.mux.HandleFunc("POST /api/wake", s.handleWake)
	s.mux.HandleFunc("GET /api/lan", s.handleListLAN)

	// Ephemeral RAM-only Browser-to-Browser WebRTC signaling relay (zero media on server).
	s.mux.HandleFunc("OPTIONS /api/b2b/{rest...}", s.handleB2BOptions)
	s.mux.HandleFunc("POST /api/b2b/rooms", s.handleB2BCreateRoom)
	s.mux.HandleFunc("POST /api/b2b/rooms/{id}/join", s.handleB2BJoinRoom)
	s.mux.HandleFunc("GET /api/b2b/rooms/{id}/ws", s.handleB2BWS)

	// Guest-only Funnel mux: strictly isolates public Funnel traffic from host-only controls.
	s.guestMux.HandleFunc("GET /api/health", s.handleGuestHealth)
	s.guestMux.HandleFunc("GET /api/ice", s.handleICEServers)
	s.guestMux.HandleFunc("OPTIONS /api/b2b/{rest...}", s.handleB2BOptions)
	s.guestMux.HandleFunc("POST /api/b2b/rooms", s.handleB2BCreateRoom)
	s.guestMux.HandleFunc("POST /api/b2b/rooms/{id}/join", s.handleB2BJoinRoom)
	s.guestMux.HandleFunc("GET /api/b2b/rooms/{id}/ws", s.handleB2BWS)
	s.guestMux.HandleFunc("GET /api/audio/models/deepfilternet3", s.handleAudioModelStatus)
	s.guestMux.HandleFunc("GET /api/audio/models/deepfilternet3/assets/{file}", s.handleAudioModelAsset)
	s.guestMux.HandleFunc("POST /api/rooms/join-by-pin", s.handleJoinByPIN)
	s.guestMux.HandleFunc("POST /api/connect-request", s.handleDirectConnectRequest)
	s.guestMux.HandleFunc("GET /api/rooms/{id}/info", s.handleGetRoomInfo)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/direct-disconnect", s.handleDirectDisconnect)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/leave", s.handleLeaveRoom)
	s.guestMux.HandleFunc("POST /api/rooms/{id}/join", s.handleJoinRoom)
	s.guestMux.HandleFunc("GET /api/rooms/{id}/ws", s.handleRoomWS)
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
	s.guestMux.HandleFunc("POST /api/rooms/{id}/transfers/{tid}/cancel", s.handleRoomCancelTransfer)
	s.guestMux.HandleFunc(guestDenyPattern, func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusForbidden, "funnel_forbidden", "host-only endpoint is not exposed on public Funnel")
	})
	s.startSecureDesktop()

	return s
}

// Close releases active WebRTC PeerConnections, stops screen capture, and destroys
// any open virtual HID devices cleanly.
func (s *Server) Close() error {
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
	if s.displayManager != nil {
		_ = s.displayManager.Close()
	}
	s.DetachWakeManager()
	s.releasePowerInhibit()
	s.stopAdaptiveLoop()
	s.stopClipboardWatcher()
	s.stopLocalScreenPublisher()
	s.closeRemoteProxyTransports()
	if s.b2b != nil {
		s.b2b.closeAll()
	}
	var errs []error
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
	if s.capturer != nil && s.capturer.IsRunning() {
		if err := s.capturer.Stop(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.rtc != nil {
		if err := s.rtc.Close(); err != nil {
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

func (s *Server) cachedCaptureCapabilities(ctx context.Context) (capture.CaptureCapabilities, bool) {
	if s.capturer == nil {
		return capture.CaptureCapabilities{}, false
	}
	s.captureMu.RLock()
	if !s.captureCapsAt.IsZero() && time.Since(s.captureCapsAt) < 20*time.Second {
		caps := s.captureCapsCached
		s.captureMu.RUnlock()
		return caps, true
	}
	s.captureMu.RUnlock()

	caps := s.capturer.Capabilities(ctx)
	s.captureMu.Lock()
	s.captureCapsCached = caps
	s.captureCapsAt = time.Now()
	s.captureMu.Unlock()
	return caps, true
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	status := s.currentNodeStatus()
	inBackend, inReady, inHint := input.ProbeInjector(s.injector)

	var (
		captureReady         *bool
		audioReady           *bool
		screenRecordingReady *bool
		captureHint          string
	)
	if caps, ok := s.cachedCaptureCapabilities(r.Context()); ok {
		cr := caps.CaptureReady
		ar := caps.AudioReady
		captureReady = &cr
		audioReady = &ar
		captureHint = caps.PermissionsHint
	}
	if prober, ok := s.capturer.(capture.ScreenPermissionProber); ok {
		if sr, known := prober.ScreenRecordingReady(r.Context()); known {
			screenRecordingReady = &sr
		}
	}

	resp := protocol.HealthResponse{
		Status:               "ok",
		Version:              s.version,
		Mode:                 status.Mode,
		Hostname:             status.Hostname,
		MachineName:          resolveLocalMachineName(),
		HostOS:               runtime.GOOS + "/" + runtime.GOARCH,
		InputBackend:         inBackend,
		InputReady:           inReady,
		InputHint:            inHint,
		CaptureReady:         captureReady,
		AudioReady:           audioReady,
		ScreenRecordingReady: screenRecordingReady,
		CaptureHint:          captureHint,
		BackendState:         status.BackendState,
		TailnetReady:         status.Ready,
		FunnelActive:         status.FunnelActive,
		FunnelURL:            status.FunnelURL,
		MagicDNSName:         status.MagicDNSName,
		TailnetIPs:           status.TailnetIPs,
		AuthURL:              status.AuthURL,
		EmbeddedUI:           s.embeddedUI,
		ActiveRooms:          s.manager.ActiveRoomCount(),
		UptimeSec:            int64(time.Since(s.startedAt).Seconds()),
		LAN:                  localLANInterfaces(),
		Timestamp:            time.Now().UTC(),
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGuestHealth(w http.ResponseWriter, _ *http.Request) {
	status := s.currentNodeStatus()
	_, inReady, _ := input.ProbeInjector(s.injector)

	// Intentionally omit auth_url, tailnet_ips, and internal active_rooms count on public Funnel.
	resp := protocol.HealthResponse{
		Status:       "ok",
		Version:      s.version,
		Mode:         "guest_funnel",
		Hostname:     status.Hostname,
		MachineName:  resolveLocalMachineName(),
		HostOS:       runtime.GOOS + "/" + runtime.GOARCH,
		InputReady:   inReady,
		TailnetReady: status.Ready,
		FunnelActive: status.FunnelActive,
		EmbeddedUI:   s.embeddedUI,
		UptimeSec:    int64(time.Since(s.startedAt).Seconds()),
		Timestamp:    time.Now().UTC(),
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) currentNodeStatus() tailnet.NodeStatus {
	if s.node != nil {
		return s.node.Status()
	}
	return tailnet.NodeStatus{
		Mode:         "dev-local",
		Hostname:     s.manager.hostName,
		BackendState: "LocalDev",
		Ready:        true,
	}
}

func (s *Server) handleListRooms(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, protocol.ListRoomsResponse{
		Rooms: s.manager.ListRooms(),
	})
}

// resolveHostDisplayName returns the human-friendly host name derived from
// Tailscale SSO authentication (SelfDisplayName / SelfLogin) before falling
// back to the OS user or configured hostname.
func (s *Server) resolveHostDisplayName() string {
	status := s.currentNodeStatus()
	if name := strings.TrimSpace(status.SelfDisplayName); name != "" {
		return name
	}
	if login := strings.TrimSpace(status.SelfLogin); login != "" {
		if localPart, _, ok := strings.Cut(login, "@"); ok && strings.TrimSpace(localPart) != "" {
			return strings.TrimSpace(localPart)
		}
		return login
	}
	host := strings.TrimSpace(s.manager.hostName)
	if host != "" && !strings.EqualFold(host, "tailassist") {
		return host
	}
	if u, err := user.Current(); err == nil && u != nil {
		if name := strings.TrimSpace(u.Name); name != "" {
			return name
		}
		if uname := strings.TrimSpace(u.Username); uname != "" {
			return uname
		}
	}
	if host != "" {
		return host
	}
	return "Host"
}

func (s *Server) handleCreateRoom(w http.ResponseWriter, r *http.Request) {
	var req protocol.CreateRoomRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	unlock, ok := s.lockDirectCreation(w, r)
	if !ok {
		return
	}
	defer unlock()
	if directnet.Authenticated(r) {
		req.Mode = protocol.RoomModeDirectNetwork
	}
	if strings.TrimSpace(req.HostDisplayName) == "" {
		req.HostDisplayName = s.resolveHostDisplayName()
	}
	room, err := s.manager.CreateRoom(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if s.store != nil {
		_ = s.store.SaveSession(r.Context(), storage.SessionRecord{
			ID:               room.ID,
			RoomID:           room.ID,
			Mode:             string(room.Mode),
			HostName:         room.HostName,
			StartedAt:        room.CreatedAt,
			ParticipantCount: room.ApprovedCount,
		})
		s.recordAudit(r.Context(), room.ID, "p_host", "room.created", map[string]any{
			"title":       room.Title,
			"mode":        room.Mode,
			"require_pin": room.RequirePIN,
		})
	}
	writeJSON(w, http.StatusCreated, protocol.CreateRoomResponse{Room: room})
}

func (s *Server) handleGetRoom(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	room, err := s.manager.GetRoom(roomID)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.CreateRoomResponse{Room: room})
}

// handleGetRoomInfo returns sanitized room metadata (title, host_name,
// require_pin) plus Tailscale WhoIs caller identity so known Tailscale users
// skip redundant name prompts and open meetings skip the 6-digit code screen.
func (s *Server) handleGetRoomInfo(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	room, err := s.manager.GetRoom(roomID)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	if room.Closed {
		writeManagerError(w, ErrRoomClosed)
		return
	}
	if time.Now().UTC().After(room.ExpiresAt) {
		writeManagerError(w, ErrRoomExpired)
		return
	}
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(room.Token)) != 1 {
		writeError(w, http.StatusUnauthorized, "invalid_token", ErrInvalidToken.Error())
		return
	}

	callerKnown := false
	callerName := ""
	callerLogin := ""
	if s.node != nil {
		if who, wErr := s.node.WhoIs(r.Context(), r.RemoteAddr); wErr == nil && (who.DisplayName != "" || who.LoginName != "") {
			callerKnown = true
			callerLogin = who.LoginName
			if strings.TrimSpace(who.DisplayName) != "" {
				callerName = strings.TrimSpace(who.DisplayName)
			} else if localPart, _, ok := strings.Cut(who.LoginName, "@"); ok && localPart != "" {
				callerName = localPart
			} else {
				callerName = who.LoginName
			}
		}
	}
	if !callerKnown && isLoopbackCaller(r) {
		st := s.currentNodeStatus()
		if strings.TrimSpace(st.SelfDisplayName) != "" {
			callerKnown = true
			callerName = strings.TrimSpace(st.SelfDisplayName)
			callerLogin = st.SelfLogin
		}
	}

	writeJSON(w, http.StatusOK, protocol.RoomInfoResponse{
		RoomID:            room.ID,
		Title:             room.Title,
		HostName:          room.HostName,
		RequirePIN:        room.RequirePIN,
		DirectRemote:      room.DirectRemote,
		CallerKnown:       callerKnown,
		CallerDisplayName: callerName,
		CallerLogin:       callerLogin,
	})
}

func (s *Server) handleUpdateRoomSettings(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var req protocol.UpdateRoomSettingsRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	room, err := s.manager.GetRoom(roomID)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	if req.RequirePIN != nil {
		room, err = s.manager.SetRoomRequirePIN(roomID, *req.RequirePIN)
		if err != nil {
			writeManagerError(w, err)
			return
		}
		s.broadcastRoomShareState(r.Context(), roomID)
		s.recordAudit(r.Context(), roomID, "p_host", "room.settings_updated", map[string]any{
			"require_pin": room.RequirePIN,
		})
	}
	writeJSON(w, http.StatusOK, protocol.CreateRoomResponse{Room: room})
}

func (s *Server) handleCloseRoom(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var rtcConnected, rtcRelayed bool
	if s.rtc != nil {
		rtcConnected, rtcRelayed = s.rtc.RoomTransportSummary(roomID)
	}

	room, summary, err := s.manager.CloseRoomWithSummary(roomID)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	for _, p := range room.Participants {
		if p.Role != protocol.RoleHost {
			s.inputGuard.Revoke(p.ID)
		}
	}
	s.releaseInjectorIfIdle(r.Context())
	s.notifyRoomClosed(r.Context(), roomID, "Host ended the meeting")
	s.deleteRoomControlState(roomID)
	s.syncHostOverlayHUD()
	if s.rtc != nil {
		s.rtc.CloseRoom(roomID)
	}
	if s.capturer != nil && s.capturer.IsRunning() && s.manager.ActiveRoomCount() == 0 {
		_ = s.capturer.Stop()
	}
	if s.overlay != nil && s.manager.ActiveRoomCount() == 0 {
		s.overlay.ApplyAnnotation(protocol.AnnotationEvent{Kind: protocol.AnnotationClear})
		s.overlay.ClearCursors()
	}
	if s.store != nil && !summary.AlreadyClosed {
		ended := time.Now().UTC()
		_ = s.store.SaveSession(r.Context(), storage.SessionRecord{
			ID:               room.ID,
			RoomID:           room.ID,
			Mode:             string(room.Mode),
			HostName:         room.HostName,
			StartedAt:        room.CreatedAt,
			EndedAt:          &ended,
			ParticipantCount: summary.PeakApproved,
		})
		s.recordAudit(r.Context(), room.ID, "p_host", "room.closed", map[string]any{
			"peak_approved": summary.PeakApproved,
		})
	}
	if s.telemetry != nil && !summary.AlreadyClosed && summary.PeakApproved >= 2 {
		telSummary := telemetrySummaryFromRoom(summary)
		if rtcConnected {
			if rtcRelayed {
				telSummary.Connection = telemetry.ConnectionDERPRelay
			} else {
				telSummary.Connection = telemetry.ConnectionP2PDirect
			}
		}
		s.telemetry.RecordSessionEnd(telSummary)
	}
	writeJSON(w, http.StatusOK, protocol.CreateRoomResponse{Room: room})
}

func (s *Server) handleJoinRoom(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var req protocol.JoinRoomRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	var who tailnet.WhoIsIdentity
	if s.node != nil {
		if resolved, err := s.node.WhoIs(r.Context(), r.RemoteAddr); err == nil {
			who = resolved
		}
	}

	participant, err := s.manager.RequestJoin(roomID, req, who.LoginName)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	sessionToken, sessionOK := s.prepareParticipantSession(w, r, roomID, participant.ID)
	if !sessionOK {
		return
	}

	// Unattended own-device / trusted tailnet peer auto-approval.
	// Security invariant: ONLY applies when Tailscale WhoIs cryptographically
	// verified a non-empty tailnet_login AND the caller is not a public guest.
	autoApproved := false
	var existingStored storage.PeerRecord
	hasStored := false
	if who.LoginName != "" {
		existingStored, hasStored = s.findStoredPeerByLogin(r.Context(), who.LoginName)
		if hasStored && existingStored.Trusted && participant.Role != protocol.RoleGuest {
			if approved, appErr := s.manager.ApproveParticipant(roomID, protocol.ApproveParticipantRequest{
				ParticipantID: participant.ID,
				GrantInput:    existingStored.AllowInputDefault,
			}); appErr == nil {
				participant = approved
				autoApproved = true
				if existingStored.AllowInputDefault {
					s.inputGuard.Grant(participant.ID)
				}
			}
		}
	}

	s.notifyApprovalChange(roomID, participant, "")
	if autoApproved {
		s.syncHostOverlayHUD()
		s.broadcastRoomShareState(r.Context(), roomID)
		s.sendHostNotification(notify.Message{
			Title:   "TailAssist — Trusted Peer Connected",
			Body:    participant.DisplayName + " connected automatically (" + who.LoginName + ").",
			Urgency: notify.UrgencyNormal,
			Key:     "trusted:" + roomID + ":" + participant.ID,
		})
	} else if participant.ApprovalState == protocol.ApprovalPending {
		s.sendHostNotification(notify.Message{
			Title:   "TailAssist — Join Request",
			Body:    participant.DisplayName + " wants to join your session.",
			Urgency: notify.UrgencyNormal,
			Key:     "knock:" + roomID + ":" + participant.ID,
		})
	}
	if s.store != nil {
		peerID := participant.ID
		createdAt := participant.JoinedAt
		trusted := false
		allowInputDefault := false
		if who.LoginName != "" {
			peerID = canonicalTailnetPeerID(who.LoginName)
			if hasStored {
				peerID = existingStored.ID
				trusted = existingStored.Trusted
				allowInputDefault = existingStored.AllowInputDefault
				if !existingStored.CreatedAt.IsZero() {
					createdAt = existingStored.CreatedAt
				}
			}
		}
		_ = s.store.UpsertPeer(r.Context(), storage.PeerRecord{
			ID:                peerID,
			NodeStableID:      who.NodeStableID,
			DisplayName:       participant.DisplayName,
			TailnetLogin:      participant.TailnetLogin,
			Trusted:           trusted,
			AllowInputDefault: allowInputDefault,
			LastSeenAt:        participant.JoinedAt,
			CreatedAt:         createdAt,
		})
		action := "room.join_requested"
		if autoApproved {
			action = "room.participant_auto_approved"
		}
		s.recordAudit(r.Context(), roomID, participant.ID, action, map[string]any{
			"display_name":  participant.DisplayName,
			"role":          participant.Role,
			"tailnet_login": participant.TailnetLogin,
			"grant_input":   participant.InputGranted,
		})
	}
	statusCode := http.StatusAccepted
	if autoApproved {
		statusCode = http.StatusOK
	}
	s.writeParticipantJoinResponse(w, r, statusCode, protocol.JoinRoomResponse{
		SessionToken: sessionToken,
		RoomID:       roomID,
		Participant:  participant,
	})
}

func (s *Server) checkJoinByPINRateLimit(remoteIP string) bool {
	s.pinAttemptsMu.Lock()
	defer s.pinAttemptsMu.Unlock()
	now := time.Now()
	for _, key := range []string{"global", remoteIP} {
		if entry, ok := s.pinAttempts[key]; ok && !entry.lockedUntil.IsZero() && now.Before(entry.lockedUntil) {
			return false
		}
	}
	return true
}

func (s *Server) recordJoinByPINFailure(remoteIP string) bool {
	s.pinAttemptsMu.Lock()
	defer s.pinAttemptsMu.Unlock()
	if s.pinAttempts == nil {
		s.pinAttempts = make(map[string]pinRateEntry)
	}
	now := time.Now()
	if len(s.pinAttempts) > 1024 {
		for k, v := range s.pinAttempts {
			if k != "global" && now.After(v.lockedUntil) {
				delete(s.pinAttempts, k)
			}
		}
	}
	locked := false
	for _, item := range []struct {
		key   string
		limit int
	}{
		{remoteIP, maxFailedPINAttempts},
		{"global", maxFailedPINAttempts * 4},
	} {
		entry := s.pinAttempts[item.key]
		if !entry.lockedUntil.IsZero() && !now.Before(entry.lockedUntil) {
			entry = pinRateEntry{}
		}
		entry.failures++
		if entry.failures >= item.limit {
			entry.lockedUntil = now.Add(pinLockoutWindow)
			locked = true
		}
		s.pinAttempts[item.key] = entry
	}
	return locked
}

func (s *Server) clearJoinByPINFailures(remoteIP string) {
	s.pinAttemptsMu.Lock()
	defer s.pinAttemptsMu.Unlock()
	delete(s.pinAttempts, remoteIP)
	delete(s.pinAttempts, "global")
}

// handleJoinByPIN allows TeamViewer-style joining using only a 6-digit Session
// PIN (without needing to copy-paste a full room_id + token invite URL).
func (s *Server) handleJoinByPIN(w http.ResponseWriter, r *http.Request) {
	var req protocol.JoinByPINRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	cleanPIN := strings.TrimSpace(req.PIN)
	if len(cleanPIN) != 6 {
		writeError(w, http.StatusBadRequest, "invalid_pin", "pin must be a 6-digit code")
		return
	}
	remoteIP := remoteHost(r.RemoteAddr)
	if !s.checkJoinByPINRateLimit(remoteIP) {
		writeError(w, http.StatusTooManyRequests, "pin_locked", ErrTooManyPINAttempts.Error())
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = "Remote User"
	}

	var who tailnet.WhoIsIdentity
	if s.node != nil {
		if resolved, wErr := s.node.WhoIs(r.Context(), r.RemoteAddr); wErr == nil {
			who = resolved
		}
	}
	// Unauthenticated internet/Funnel callers may only discover guest_funnel rooms
	// via 6-digit PIN; private_tailnet and DirectRemote rooms are never exposed.
	isTailnetOrHost, _ := s.isHostRequest(r)
	if !isTailnetOrHost && who.LoginName != "" {
		isTailnetOrHost = true
	}
	room, err := s.manager.FindRoomByPIN(cleanPIN, !isTailnetOrHost)
	if err != nil {
		if s.recordJoinByPINFailure(remoteIP) {
			writeError(w, http.StatusTooManyRequests, "pin_locked", ErrTooManyPINAttempts.Error())
			return
		}
		writeError(w, http.StatusUnauthorized, "invalid_pin", "no active session matches that 6-digit PIN")
		return
	}
	s.clearJoinByPINFailures(remoteIP)

	role := req.Role
	if role == "" {
		if who.LoginName != "" {
			role = protocol.RolePeer
		} else {
			role = protocol.RoleGuest
		}
	}

	participant, err := s.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         cleanPIN,
		DisplayName: displayName,
		Role:        role,
	}, who.LoginName)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	sessionToken, sessionOK := s.prepareParticipantSession(w, r, room.ID, participant.ID)
	if !sessionOK {
		return
	}

	autoApproved := s.maybeAutoApproveTrustedPeer(r.Context(), room.ID, &participant, who)
	s.finalizeJoinNotificationAndAudit(r.Context(), room.ID, participant, who, autoApproved)

	statusCode := http.StatusAccepted
	if autoApproved {
		statusCode = http.StatusOK
	}
	s.writeParticipantJoinResponse(w, r, statusCode, protocol.JoinRoomResponse{
		SessionToken: sessionToken,
		RoomID:       room.ID,
		Token:        room.Token,
		PIN:          room.PIN,
		Participant:  participant,
	})
}

// handleDirectConnectRequest enables TeamViewer-style 1-click "Connect" between
// Desktop Apps on the same Tailscale tailnet. Strictly verifies Tailscale WhoIs
// (or local loopback in dev-local) — public Funnel guests are always rejected.
// Reuses the host's active room or automatically opens a private_tailnet room
// and notifies the host to approve Remote Control or View Only.
func (s *Server) handleDirectConnectRequest(w http.ResponseWriter, r *http.Request) {
	var req protocol.DirectConnectRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	unlock, ok := s.lockDirectCreation(w, r)
	if !ok {
		return
	}
	defer unlock()

	var who tailnet.WhoIsIdentity
	if s.node != nil && !directnet.IsDirectRequest(r) {
		if resolved, wErr := s.node.WhoIs(r.Context(), r.RemoteAddr); wErr == nil {
			who = resolved
		}
	}

	hostIP := net.ParseIP(remoteHost(r.RemoteAddr))
	isLoopback := hostIP != nil && hostIP.IsLoopback()
	isSelfIP := hostIP != nil && s.node != nil && s.isSelfTailnetIP(hostIP)
	if who.LoginName == "" && !isLoopback && !isSelfIP && !directnet.Authenticated(r) {
		writeError(w, http.StatusForbidden, "tailnet_identity_required", "direct connect requires a verified Tailscale tailnet peer; guests must join using a 6-digit PIN")
		return
	}

	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		if who.DisplayName != "" {
			displayName = who.DisplayName
		} else if who.NodeName != "" {
			displayName = who.NodeName
		} else if who.LoginName != "" {
			displayName = who.LoginName
		} else {
			displayName = "Tailnet Peer"
		}
	}

	mode := protocol.RoomModePrivateTailnet
	if directnet.Authenticated(r) {
		mode = protocol.RoomModeDirectNetwork
	}
	// Reuse the newest active non-direct room or automatically open a private_tailnet room.
	rooms := s.manager.ListRooms()
	var room protocol.Room
	for _, candidate := range rooms {
		if !candidate.DirectRemote && candidate.Mode == mode {
			room = candidate
			break
		}
	}
	if room.ID == "" {
		hostLabel := s.resolveHostDisplayName()
		var createErr error
		room, createErr = s.manager.CreateRoom(protocol.CreateRoomRequest{
			Title:           hostLabel + " Meeting",
			Mode:            mode,
			HostDisplayName: hostLabel,
		})
		if createErr != nil {
			writeManagerError(w, createErr)
			return
		}
		s.recordAudit(r.Context(), room.ID, "p_host", "room.created", map[string]any{
			"title":   room.Title,
			"mode":    room.Mode,
			"trigger": "direct_connect_request",
		})
	}

	participant, err := s.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: displayName,
		Role:        protocol.RolePeer,
	}, who.LoginName)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	sessionToken, sessionOK := s.prepareParticipantSession(w, r, room.ID, participant.ID)
	if !sessionOK {
		return
	}

	autoApproved := s.maybeAutoApproveTrustedPeer(r.Context(), room.ID, &participant, who)
	s.finalizeJoinNotificationAndAudit(r.Context(), room.ID, participant, who, autoApproved)

	statusCode := http.StatusAccepted
	if autoApproved {
		statusCode = http.StatusOK
	}
	s.writeParticipantJoinResponse(w, r, statusCode, protocol.JoinRoomResponse{
		SessionToken: sessionToken,
		RoomID:       room.ID,
		Token:        room.Token,
		PIN:          room.PIN,
		Participant:  participant,
	})
}

// handleDirectRemoteAccess allows the SAME Tailscale account owner (verified
// cryptographically via Tailscale WhoIs, never public Funnel) to take immediate
// direct remote access of their own device without creating or joining a meeting.
// Automatically starts screen capture, grants input, and shows the native OS
// floating & hideable Remote Control indicator on the controlled display.
func (s *Server) handleDirectRemoteAccess(w http.ResponseWriter, r *http.Request) {
	var req protocol.DirectConnectRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	unlock, ok := s.lockDirectCreation(w, r)
	if !ok {
		return
	}
	creationLocked := true
	defer func() {
		if creationLocked {
			unlock()
		}
	}()

	var who tailnet.WhoIsIdentity
	if s.node != nil && !directnet.IsDirectRequest(r) {
		if resolved, wErr := s.node.WhoIs(r.Context(), r.RemoteAddr); wErr == nil {
			who = resolved
		}
	}

	hostIP := net.ParseIP(remoteHost(r.RemoteAddr))
	isLoopback := hostIP != nil && hostIP.IsLoopback()
	isSelfIP := hostIP != nil && s.node != nil && s.isSelfTailnetIP(hostIP)
	isOwnLogin := who.LoginName != "" && s.isAllowedHostLogin(who.LoginName)
	if !isOwnLogin && !isLoopback && !isSelfIP && !directnet.Authenticated(r) {
		writeError(w, http.StatusForbidden, "own_device_required", "direct remote access is restricted to your own Tailscale account devices")
		return
	}

	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		if strings.TrimSpace(who.DisplayName) != "" {
			displayName = strings.TrimSpace(who.DisplayName)
		} else if strings.TrimSpace(who.NodeName) != "" {
			displayName = strings.TrimSpace(who.NodeName)
		} else {
			displayName = s.resolveHostDisplayName()
		}
	}

	mode := protocol.RoomModePrivateTailnet
	if directnet.Authenticated(r) {
		mode = protocol.RoomModeDirectNetwork
	}
	// Reuse an open DirectRemote room or create a fresh one without requiring a PIN.
	var room protocol.Room
	for _, existing := range s.manager.ListRooms() {
		if existing.DirectRemote && existing.Mode == mode {
			room = existing
			break
		}
	}
	if room.ID == "" {
		hostLabel := s.resolveHostDisplayName()
		requirePIN := false
		var createErr error
		room, createErr = s.manager.CreateRoom(protocol.CreateRoomRequest{
			Title:           hostLabel + " — Direct Remote Access",
			Mode:            mode,
			RequirePIN:      &requirePIN,
			HostDisplayName: hostLabel,
			DirectRemote:    true,
		})
		if createErr != nil {
			writeManagerError(w, createErr)
			return
		}
		s.recordAudit(r.Context(), room.ID, "p_host", "direct_remote.started", map[string]any{
			"caller":        displayName,
			"tailnet_login": who.LoginName,
		})
	}

	participant, err := s.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: displayName,
		Role:        protocol.RolePeer,
	}, who.LoginName)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	sessionToken, sessionOK := s.prepareParticipantSession(w, r, room.ID, participant.ID)
	if !sessionOK {
		return
	}

	approved, err := s.manager.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{
		ParticipantID: participant.ID,
		GrantInput:    true,
	})
	if err != nil {
		writeManagerError(w, err)
		return
	}
	participant = approved
	s.inputGuard.Grant(participant.ID)
	unlock()
	creationLocked = false

	// Automatically start native screen capture so the controlled display streams immediately.
	_, inReady, _ := input.ProbeInjector(s.injector)
	if s.capturer != nil && !s.capturer.IsRunning() {
		caps := s.capturer.Capabilities(r.Context())
		if caps.CaptureReady || caps.DisplayServer == "headless" {
			audioEnabled := true
			excludeSelf := true
			_ = s.startCapture(protocol.StartCaptureRequest{
				DisplayID:        "display-0",
				TargetFPS:        60,
				BitrateKbps:      20000,
				Codec:            "auto",
				AudioEnabled:     &audioEnabled,
				ExcludeSelfAudio: &excludeSelf,
				AllowTestPattern: caps.DisplayServer == "headless",
			}, caps.DisplayServer == "headless")
		}
	}

	if directnet.IsDirectRequest(r) && !directnet.Authenticated(r) {
		if s.capturer != nil && s.capturer.IsRunning() && s.manager.ActiveRoomCount() == 0 {
			_ = s.capturer.Stop()
		}
		writeError(w, 403, "direct_access_revoked", "the Direct Network session was revoked")
		return
	}
	if currentRoom, roomErr := s.manager.GetRoom(room.ID); roomErr != nil || currentRoom.Closed {
		writeError(w, http.StatusGone, "room_closed", "the Direct Remote session was closed")
		return
	}
	s.setRoomScreenShare(r.Context(), room.ID, hostParticipantID, true, inReady)
	s.syncHostOverlayHUD()
	s.notifyApprovalChange(room.ID, participant, "")

	s.sendHostNotification(notify.Message{
		Title:   "TailAssist — Direct Remote Access Active",
		Body:    displayName + " is now remotely controlling this computer.",
		Urgency: notify.UrgencyNormal,
		Key:     "direct_remote:" + room.ID,
	})

	s.writeParticipantJoinResponse(w, r, http.StatusOK, protocol.JoinRoomResponse{
		SessionToken: sessionToken,
		RoomID:       room.ID,
		Token:        room.Token,
		PIN:          room.PIN,
		DirectRemote: true,
		Participant:  participant,
	})
}

// notifyRoomClosed broadcasts a room_closed notification over both WebRTC
// control DataChannels and signaling WebSockets right before closing room sockets,
// so all joined participants transition cleanly with a closing countdown.
func (s *Server) notifyRoomClosed(ctx context.Context, roomID, reason string) {
	s.forgetRoomParticipantSessions(roomID)
	now := time.Now().UTC()
	if reason == "" {
		reason = "Host ended the meeting"
	}
	if s.rtc != nil {
		if raw, err := json.Marshal(protocol.ControlMessage{
			Kind:   "room_closed",
			Reason: reason,
			SentAt: now,
		}); err == nil {
			s.rtc.BroadcastRoom(ctx, roomID, "", rtc.ChannelControl, raw)
		}
	}
	var finalEnv *protocol.SignalEnvelope
	if payload, err := json.Marshal(map[string]any{
		"room_closed": true,
		"reason":      reason,
	}); err == nil {
		env := protocol.SignalEnvelope{
			Version:  protocol.Version,
			Type:     protocol.SignalApprovalUpdate,
			RoomID:   roomID,
			SenderID: hostParticipantID,
			SentAt:   now,
			Payload:  payload,
		}
		finalEnv = &env
	}
	s.hub.CloseRoomWithEnvelope(roomID, finalEnv, reason)
}

func (s *Server) handleLeaveRoom(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	if participant.Role == protocol.RoleHost {
		writeJSON(w, http.StatusOK, map[string]any{"left": false})
		return
	}
	s.removeDepartedParticipant(r.Context(), room.ID, participant.ID, "left")
	writeJSON(w, http.StatusOK, map[string]any{"left": true})
}

// removeDepartedParticipant removes a participant who explicitly left or whose
// connection did not return after the reconnect grace period, immediately
// updating active member lists, Meet avatar grids, SFU tracks, and input grants.
func (s *Server) removeDepartedParticipant(ctx context.Context, roomID, participantID, reason string) {
	if roomID == "" || participantID == "" || participantID == hostParticipantID {
		return
	}
	room, err := s.manager.GetRoom(roomID)
	if err != nil || room.Closed {
		return
	}
	left, existed := s.manager.LeaveParticipant(roomID, participantID)
	if !existed {
		return
	}
	s.forgetParticipantSession(roomID, participantID)
	s.inputGuard.Revoke(participantID)
	s.releaseInjectorIfIdle(ctx)
	s.clearSharerIfMatches(ctx, roomID, participantID)
	if s.rtc != nil {
		s.rtc.RemovePeer(roomID, participantID)
		s.rtc.RemovePeer(roomID, rtc.PeerScreenPublisherPrefix+participantID)
	}
	s.hub.DisconnectParticipant(roomID, participantID, nil, reason)
	s.broadcastPeerPresence(roomID, protocol.SignalPeerLeft, left)
	s.syncHostOverlayHUD()
	s.broadcastRoomShareState(ctx, roomID)

	if room.DirectRemote {
		s.cleanupDirectRemoteRoom(ctx, roomID)
	}
}

func (s *Server) handleDirectDisconnect(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	s.removeDepartedParticipant(r.Context(), room.ID, participant.ID, "direct_disconnect")
	writeJSON(w, http.StatusOK, map[string]any{"disconnected": true})
}

func (s *Server) cleanupDirectRemoteRoom(ctx context.Context, roomID string) {
	room, err := s.manager.GetRoom(roomID)
	if err != nil || !room.DirectRemote {
		return
	}
	for _, p := range room.Participants {
		if p.Role != protocol.RoleHost {
			s.inputGuard.Revoke(p.ID)
		}
	}
	_, _ = s.manager.CloseRoom(roomID)
	s.releaseInjectorIfIdle(ctx)
	s.notifyRoomClosed(ctx, roomID, "Direct remote session ended")
	s.deleteRoomControlState(roomID)
	if s.rtc != nil {
		s.rtc.CloseRoom(roomID)
	}
	if s.capturer != nil && s.capturer.IsRunning() && s.manager.ActiveRoomCount() == 0 {
		_ = s.capturer.Stop()
	}
	if s.overlay != nil && s.manager.ActiveRoomCount() == 0 {
		s.overlay.ApplyAnnotation(protocol.AnnotationEvent{Kind: protocol.AnnotationClear})
		s.overlay.ClearCursors()
	}
	// Stop native capture if no other open rooms exist.
	if s.capturer != nil && s.capturer.IsRunning() && s.manager.ActiveRoomCount() == 0 {
		_ = s.capturer.Stop()
	}
	if s.overlay != nil {
		s.overlay.ApplyAnnotation(protocol.AnnotationEvent{Kind: protocol.AnnotationClear})
		s.overlay.ClearCursors()
	}
	s.syncHostOverlayHUD()
}

func (s *Server) maybeAutoApproveTrustedPeer(ctx context.Context, roomID string, participant *protocol.Participant, who tailnet.WhoIsIdentity) bool {
	if who.LoginName == "" || participant.Role == protocol.RoleGuest {
		return false
	}
	existingStored, hasStored := s.findStoredPeerByLogin(ctx, who.LoginName)
	if !hasStored || !existingStored.Trusted {
		return false
	}
	approved, err := s.manager.ApproveParticipant(roomID, protocol.ApproveParticipantRequest{
		ParticipantID: participant.ID,
		GrantInput:    existingStored.AllowInputDefault,
	})
	if err != nil {
		return false
	}
	*participant = approved
	if existingStored.AllowInputDefault {
		s.inputGuard.Grant(participant.ID)
	}
	return true
}

func (s *Server) finalizeJoinNotificationAndAudit(ctx context.Context, roomID string, participant protocol.Participant, who tailnet.WhoIsIdentity, autoApproved bool) {
	s.notifyApprovalChange(roomID, participant, "")
	if autoApproved {
		s.syncHostOverlayHUD()
		s.broadcastRoomShareState(ctx, roomID)
	}
	if autoApproved {
		s.sendHostNotification(notify.Message{
			Title:   "TailAssist — Trusted Peer Connected",
			Body:    participant.DisplayName + " connected automatically (" + who.LoginName + ").",
			Urgency: notify.UrgencyNormal,
			Key:     "trusted:" + roomID + ":" + participant.ID,
		})
	} else if participant.ApprovalState == protocol.ApprovalPending {
		s.sendHostNotification(notify.Message{
			Title:   "TailAssist — Incoming Remote Assist Request",
			Body:    participant.DisplayName + " wants to connect to your computer.",
			Urgency: notify.UrgencyNormal,
			Key:     "knock:" + roomID + ":" + participant.ID,
		})
	}
	if s.store != nil {
		peerID := participant.ID
		createdAt := participant.JoinedAt
		trusted := false
		allowInputDefault := false
		if who.LoginName != "" {
			peerID = canonicalTailnetPeerID(who.LoginName)
			if existingStored, hasStored := s.findStoredPeerByLogin(ctx, who.LoginName); hasStored {
				peerID = existingStored.ID
				trusted = existingStored.Trusted
				allowInputDefault = existingStored.AllowInputDefault
				if !existingStored.CreatedAt.IsZero() {
					createdAt = existingStored.CreatedAt
				}
			}
		}
		_ = s.store.UpsertPeer(ctx, storage.PeerRecord{
			ID:                peerID,
			NodeStableID:      who.NodeStableID,
			DisplayName:       participant.DisplayName,
			TailnetLogin:      participant.TailnetLogin,
			Trusted:           trusted,
			AllowInputDefault: allowInputDefault,
			LastSeenAt:        participant.JoinedAt,
			CreatedAt:         createdAt,
		})
		action := "room.join_requested"
		if autoApproved {
			action = "room.participant_auto_approved"
		}
		s.recordAudit(ctx, roomID, participant.ID, action, map[string]any{
			"display_name":  participant.DisplayName,
			"role":          participant.Role,
			"tailnet_login": participant.TailnetLogin,
			"grant_input":   participant.InputGranted,
		})
	}
}

func (s *Server) handleApproveParticipant(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var req protocol.ApproveParticipantRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	participant, err := s.manager.ApproveParticipant(roomID, req)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	if req.GrantInput {
		s.inputGuard.Grant(participant.ID)
	} else {
		s.inputGuard.Revoke(participant.ID)
	}
	s.notifyApprovalChange(roomID, participant, "")
	s.syncHostOverlayHUD()
	s.broadcastRoomShareState(r.Context(), roomID)
	if s.store != nil {
		peerID := participant.ID
		trusted := false
		allowInputDefault := false
		createdAt := participant.JoinedAt
		if participant.TailnetLogin != "" {
			peerID = canonicalTailnetPeerID(participant.TailnetLogin)
			if existing, ok := s.findStoredPeerByLogin(r.Context(), participant.TailnetLogin); ok {
				peerID = existing.ID
				trusted = existing.Trusted
				allowInputDefault = existing.AllowInputDefault
				if !existing.CreatedAt.IsZero() {
					createdAt = existing.CreatedAt
				}
			}
		}
		_ = s.store.UpsertPeer(r.Context(), storage.PeerRecord{
			ID:                peerID,
			DisplayName:       participant.DisplayName,
			TailnetLogin:      participant.TailnetLogin,
			Trusted:           trusted,
			AllowInputDefault: allowInputDefault,
			LastSeenAt:        participant.UpdatedAt,
			CreatedAt:         createdAt,
		})
		if room, getErr := s.manager.GetRoom(roomID); getErr == nil {
			_ = s.store.SaveSession(r.Context(), storage.SessionRecord{
				ID:               room.ID,
				RoomID:           room.ID,
				Mode:             string(room.Mode),
				HostName:         room.HostName,
				StartedAt:        room.CreatedAt,
				ParticipantCount: room.ApprovedCount,
			})
		}
		s.recordAudit(r.Context(), roomID, "p_host", "room.participant_approved", map[string]any{
			"participant_id": participant.ID,
			"display_name":   participant.DisplayName,
			"grant_input":    req.GrantInput,
		})
	}
	writeJSON(w, http.StatusOK, protocol.JoinRoomResponse{
		RoomID:      roomID,
		Participant: participant,
	})
}

func (s *Server) handleRevokeParticipant(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var req protocol.RevokeParticipantRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	participant, err := s.manager.RevokeParticipant(roomID, req)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	s.inputGuard.Revoke(participant.ID)
	s.releaseInjectorIfIdle(r.Context())
	if s.rtc != nil {
		s.rtc.RemovePeer(roomID, participant.ID)
		s.rtc.RemovePeer(roomID, rtc.PeerScreenPublisherPrefix+participant.ID)
	}
	s.clearSharerIfMatches(r.Context(), roomID, participant.ID)
	s.notifyApprovalChange(roomID, participant, req.Reason)
	s.syncHostOverlayHUD()
	s.broadcastRoomShareState(r.Context(), roomID)
	if s.store != nil {
		s.recordAudit(r.Context(), roomID, "p_host", "room.participant_revoked", map[string]any{
			"participant_id": participant.ID,
			"display_name":   participant.DisplayName,
			"reason":         req.Reason,
		})
	}
	writeJSON(w, http.StatusOK, protocol.JoinRoomResponse{
		RoomID:      roomID,
		Participant: participant,
	})
}

func (s *Server) sendHostNotification(msg notify.Message) {
	if s.notifier == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.notifier.Notify(ctx, msg)
	}()
}

func (s *Server) handleSystemUpdateCheck(w http.ResponseWriter, r *http.Request) {
	checker := s.updater
	if checker == nil {
		checker = updater.NewChecker(updater.Config{
			CurrentVersion: s.version,
			Disabled:       true,
		})
	}
	force := r.URL.Query().Get("force") == "1" || strings.EqualFold(r.URL.Query().Get("force"), "true")
	res := checker.Check(r.Context(), force)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAuditLogs(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeJSON(w, http.StatusOK, protocol.AuditLogsResponse{Logs: []protocol.AuditLogEntry{}})
		return
	}
	limit := 25
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > 100 {
		limit = 100
	}
	records, err := s.store.RecentAuditLogs(r.Context(), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "audit_query_failed", err.Error())
		return
	}
	out := make([]protocol.AuditLogEntry, 0, len(records))
	for _, rec := range records {
		out = append(out, protocol.AuditLogEntry{
			ID:         rec.ID,
			SessionID:  rec.SessionID,
			ActorID:    rec.ActorID,
			Action:     rec.Action,
			DetailJSON: rec.DetailJSON,
			CreatedAt:  rec.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, protocol.AuditLogsResponse{Logs: out})
}

func (s *Server) recordAudit(ctx context.Context, sessionID, actorID, action string, detail map[string]any) {
	if s.store == nil {
		return
	}
	detailJSON := "{}"
	if detail != nil {
		if raw, err := json.Marshal(detail); err == nil {
			detailJSON = string(raw)
		}
	}
	_ = s.store.AppendAuditLog(ctx, storage.AuditLogRecord{
		SessionID:  sessionID,
		ActorID:    actorID,
		Action:     action,
		DetailJSON: detailJSON,
		CreatedAt:  time.Now().UTC(),
	})
}

func (s *Server) handleTailnetStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, toProtocolTailnetStatus(s.currentNodeStatus()))
}

func collectLocalInterfaceIPs() map[string]struct{} {
	ips := make(map[string]struct{})
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ips
	}
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil || ip.IsLoopback() {
			continue
		}
		ips[strings.ToLower(ip.String())] = struct{}{}
	}
	return ips
}

func normalizeMachineLabel(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(s, ".local")
	if dot := strings.IndexByte(s, '.'); dot > 0 {
		s = s[:dot]
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func peerMatchesCurrentOS(peerOS string) bool {
	p := strings.ToLower(strings.TrimSpace(peerOS))
	if p == "" {
		return true
	}
	switch runtime.GOOS {
	case "darwin":
		return p == "macos" || p == "darwin"
	case "linux":
		return p == "linux"
	case "windows":
		return p == "windows"
	default:
		return p == runtime.GOOS
	}
}

func isCurrentMachinePeer(p tailnet.PeerInfo, st tailnet.NodeStatus, localIPs map[string]struct{}, osHostNorm string) bool {
	if st.MagicDNSName != "" && p.DNSName != "" && strings.EqualFold(strings.TrimSuffix(p.DNSName, "."), strings.TrimSuffix(st.MagicDNSName, ".")) {
		return true
	}
	for _, ip := range p.TailnetIPs {
		norm := strings.ToLower(strings.TrimSpace(ip))
		if norm == "" {
			continue
		}
		if _, ok := localIPs[norm]; ok {
			return true
		}
		for _, selfIP := range st.TailnetIPs {
			if strings.EqualFold(norm, strings.TrimSpace(selfIP)) {
				return true
			}
		}
	}
	if osHostNorm != "" && peerMatchesCurrentOS(p.OS) {
		if normalizeMachineLabel(p.HostName) == osHostNorm {
			return true
		}
		if p.DNSName != "" && normalizeMachineLabel(p.DNSName) == osHostNorm {
			return true
		}
	}
	return false
}

func isLikelyTailAssistHostname(hostname, dnsName string) bool {
	h := strings.ToLower(strings.TrimSpace(hostname))
	d := strings.ToLower(strings.TrimSpace(dnsName))
	return h == "tailassist" || strings.HasPrefix(h, "tailassist-") || strings.HasPrefix(d, "tailassist.") || strings.HasPrefix(d, "tailassist-")
}

func (s *Server) probePeerTailAssistHealth(ctx context.Context, p tailnet.PeerInfo) cachedPeerProbe {
	const cacheTTL = 20 * time.Second
	now := time.Now()

	s.peerProbeMu.Lock()
	prev, hasPrev := s.peerProbeCache[p.ID]
	s.peerProbeMu.Unlock()

	if hasPrev && now.Sub(prev.checkedAt) < cacheTTL {
		return prev
	}

	if !p.Online || s.node == nil {
		return cachedPeerProbe{
			checkedAt:        now,
			isTailAssist:     prev.isTailAssist || isLikelyTailAssistHostname(p.HostName, p.DNSName),
			machineName:      prev.machineName,
			canRemoteControl: prev.canRemoteControl,
			lan:              prev.lan,
		}
	}

	var targetURLs []string
	for _, ip := range p.TailnetIPs {
		if !strings.Contains(ip, ":") {
			targetURLs = append(targetURLs, "http://"+ip+"/api/health")
			break
		}
	}
	if dns := strings.TrimSuffix(strings.TrimSpace(p.DNSName), "."); dns != "" {
		targetURLs = append(targetURLs, "https://"+dns+"/api/health")
	}

	probeCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()

	tr := &http.Transport{
		DialContext: s.node.DialContext,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Timeout:   750 * time.Millisecond,
		Transport: tr,
	}

	res := cachedPeerProbe{
		checkedAt:   now,
		machineName: prev.machineName,
		lan:         prev.lan,
	}
	for _, u := range targetURLs {
		req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, u, nil)
		if err != nil {
			continue
		}
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			continue
		}
		var health protocol.HealthResponse
		if json.Unmarshal(body, &health) == nil && health.Status == "ok" && health.Version != "" {
			res.isTailAssist = true
			if mn := strings.TrimSpace(health.MachineName); mn != "" {
				res.machineName = mn
			}
			res.canRemoteControl = health.InputReady
			res.lan = health.LAN
			break
		}
	}

	// Preserve TailAssist identity if a known tailassist node had a transient probe miss.
	if !res.isTailAssist && isLikelyTailAssistHostname(p.HostName, p.DNSName) {
		res.isTailAssist = true
	}

	s.peerProbeMu.Lock()
	s.peerProbeCache[p.ID] = res
	s.peerProbeMu.Unlock()
	return res
}

func (s *Server) handleTailnetPeers(w http.ResponseWriter, r *http.Request) {
	if s.node == nil {
		writeJSON(w, http.StatusOK, protocol.TailnetPeersResponse{Peers: []protocol.TailnetPeer{}})
		return
	}
	peers, err := s.node.Peers(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "peers_unavailable", err.Error())
		return
	}
	st := s.currentNodeStatus()
	localIPs := collectLocalInterfaceIPs()
	osHost, _ := os.Hostname()
	osHostNorm := normalizeMachineLabel(osHost)

	type peerResult struct {
		isSelf bool
		probe  cachedPeerProbe
	}
	results := make([]peerResult, len(peers))
	var wg sync.WaitGroup
	for i, p := range peers {
		isSelf := isCurrentMachinePeer(p, st, localIPs, osHostNorm)
		results[i].isSelf = isSelf
		if isSelf {
			continue
		}
		wg.Add(1)
		go func(idx int, peer tailnet.PeerInfo) {
			defer wg.Done()
			results[idx].probe = s.probePeerTailAssistHealth(r.Context(), peer)
		}(i, p)
	}
	wg.Wait()

	out := make([]protocol.TailnetPeer, 0, len(peers))
	for i, p := range peers {
		pr := results[i]
		out = append(out, protocol.TailnetPeer{
			ID:               p.ID,
			HostName:         p.HostName,
			MachineName:      pr.probe.machineName,
			DNSName:          p.DNSName,
			OS:               p.OS,
			LoginName:        p.LoginName,
			DisplayName:      p.DisplayName,
			TailnetIPs:       p.TailnetIPs,
			Tags:             p.Tags,
			Online:           p.Online,
			Active:           p.Active,
			IsCurrentMachine: pr.isSelf,
			IsTailAssist:     pr.probe.isTailAssist,
			CanRemoteControl: pr.probe.canRemoteControl,
			DirectAddr:       p.DirectAddr,
			Relay:            p.Relay,
			LastSeen:         p.LastSeen,
		})
	}
	writeJSON(w, http.StatusOK, protocol.TailnetPeersResponse{Peers: out})
}

func (s *Server) handleTailnetLogin(w http.ResponseWriter, r *http.Request) {
	if s.node == nil {
		writeError(w, http.StatusServiceUnavailable, "tailnet_unavailable", "tailnet node is not initialized")
		return
	}
	authURL, err := s.node.StartLogin(r.Context())
	if err != nil {
		if errors.Is(err, tailnet.ErrLoginNotRequired) {
			st := s.node.Status()
			writeJSON(w, http.StatusOK, protocol.TailnetLoginResponse{
				BackendState: st.BackendState,
				Ready:        st.Ready,
			})
			return
		}
		writeError(w, http.StatusBadGateway, "login_failed", err.Error())
		return
	}
	st := s.node.Status()
	if authURL == "" {
		authURL = st.AuthURL
	}
	writeJSON(w, http.StatusOK, protocol.TailnetLoginResponse{
		AuthURL:      authURL,
		BackendState: st.BackendState,
		Ready:        st.Ready,
	})
}

func (s *Server) handleTailnetFunnel(w http.ResponseWriter, r *http.Request) {
	var req protocol.TailnetFunnelRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if s.funnel == nil {
		writeError(w, http.StatusNotImplemented, "funnel_unsupported", tailnet.ErrFunnelUnsupported.Error())
		return
	}
	st, err := s.funnel.SetFunnelEnabled(r.Context(), req.Enabled)
	if err != nil {
		if errors.Is(err, tailnet.ErrFunnelUnsupported) {
			writeError(w, http.StatusNotImplemented, "funnel_unsupported", err.Error())
			return
		}
		if errors.Is(err, tailnet.ErrNodeNotReady) {
			writeError(w, http.StatusConflict, "node_not_ready", err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, "funnel_error", err.Error())
		return
	}
	if req.Enabled && s.manager != nil {
		if roomID := strings.TrimSpace(req.RoomID); roomID != "" {
			if _, err := s.manager.SetRoomMode(roomID, protocol.RoomModeGuestFunnel); err == nil {
				s.applyRoomTransportPolicy(roomID)
			}
		}
	}
	writeJSON(w, http.StatusOK, toProtocolTailnetStatus(st))
}

func toProtocolTailnetStatus(st tailnet.NodeStatus) protocol.TailnetStatusResponse {
	return protocol.TailnetStatusResponse{
		Mode:              st.Mode,
		Hostname:          st.Hostname,
		BackendState:      st.BackendState,
		Ready:             st.Ready,
		AuthURL:           st.AuthURL,
		TailnetName:       st.TailnetName,
		SelfLogin:         st.SelfLogin,
		SelfDisplayName:   st.SelfDisplayName,
		FunnelActive:      st.FunnelActive,
		FunnelURL:         st.FunnelURL,
		ListenAddr:        st.ListenAddr,
		LoopbackProxyAddr: st.LoopbackProxyAddr,
		TailnetIPs:        st.TailnetIPs,
		MagicDNSName:      st.MagicDNSName,
		Capabilities: protocol.TailnetCapabilities{
			MagicDNSEnabled: st.Capabilities.MagicDNSEnabled,
			HTTPSEnabled:    st.Capabilities.HTTPSEnabled,
			FunnelCapable:   st.Capabilities.FunnelCapable,
			CertDomains:     st.Capabilities.CertDomains,
			Warnings:        st.Capabilities.Warnings,
		},
		PeerCount:       st.PeerCount,
		OnlinePeerCount: st.OnlinePeerCount,
	}
}

func (s *Server) handleGetTelemetrySettings(w http.ResponseWriter, _ *http.Request) {
	if s.telemetry == nil {
		writeJSON(w, http.StatusOK, protocol.TelemetryStatus{
			Enabled: false,
			Backend: "noop",
		})
		return
	}
	writeJSON(w, http.StatusOK, toProtocolTelemetryStatus(s.telemetry.Status()))
}

func (s *Server) handleUpdateTelemetrySettings(w http.ResponseWriter, r *http.Request) {
	if s.telemetry == nil {
		writeError(w, http.StatusServiceUnavailable, "telemetry_unavailable", "telemetry subsystem is not initialized")
		return
	}
	var req protocol.UpdateTelemetryRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	st, err := s.telemetry.SetEnabled(req.Enabled)
	if err != nil {
		if errors.Is(err, telemetry.ErrLockedByEnv) {
			writeError(w, http.StatusConflict, "locked_by_env", "telemetry is locked off by "+st.LockReason)
			return
		}
		writeError(w, http.StatusInternalServerError, "persist_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, toProtocolTelemetryStatus(st))
}

func telemetrySummaryFromRoom(summary RoomCloseSummary) telemetry.SessionSummary {
	mode := telemetry.SessionModeMeetGuest
	conn := telemetry.ConnectionFunnelFallback
	if summary.Mode == protocol.RoomModePrivateTailnet {
		mode = telemetry.SessionModeOwnDevice
		conn = telemetry.ConnectionP2PDirect
	}
	if summary.PeakApproved >= 3 {
		mode = telemetry.SessionModeGroupMeet
	}
	return telemetry.SessionSummary{
		Mode:         mode,
		Connection:   conn,
		Participants: summary.PeakApproved,
		Duration:     summary.Duration,
	}
}

func toProtocolTelemetryStatus(st telemetry.Status) protocol.TelemetryStatus {
	return protocol.TelemetryStatus{
		Enabled:            st.Enabled,
		LockedByEnv:        st.LockedByEnv,
		LockReason:         st.LockReason,
		Backend:            st.Backend,
		Endpoint:           st.Endpoint,
		InstallHashPreview: st.InstallHashPreview,
		CurrentMonth:       st.CurrentMonth,
		LastHeartbeatDay:   st.LastHeartbeatDay,
		SampleHeartbeat:    toProtocolTelemetryEvent(st.SampleHeartbeat),
		SampleSessionEnd:   toProtocolTelemetryEvent(st.SampleSessionEnd),
	}
}

func toProtocolTelemetryEvent(ev telemetry.Event) protocol.TelemetryEvent {
	return protocol.TelemetryEvent{
		SchemaVersion:      ev.SchemaVersion,
		Type:               string(ev.Type),
		InstallHash:        ev.InstallHash,
		OS:                 ev.OS,
		Arch:               ev.Arch,
		AppVersion:         ev.AppVersion,
		Day:                ev.Day,
		Mode:               string(ev.Mode),
		Connection:         string(ev.Connection),
		ParticipantsBucket: string(ev.ParticipantsBucket),
		DurationBucket:     string(ev.DurationBucket),
	}
}

func decodeOptionalJSON(body io.Reader, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(body, 1<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return protocol.DecodeJSON(raw, dst)
}

func decodeStrictJSON(body io.Reader, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(body, 1<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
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
