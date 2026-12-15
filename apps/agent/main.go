//go:build !slim_agent

// Command tailassist-agent runs the headless TailConnect signaling, remote
// desktop, and Meet host daemon.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/audiomodels"
	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/config"
	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/notify"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/sessionenv"
	"github.com/itsarvinddev/tailconnect/internal/signaling"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
	"github.com/itsarvinddev/tailconnect/internal/telemetry"
	"github.com/itsarvinddev/tailconnect/internal/updater"
	"github.com/itsarvinddev/tailconnect/internal/webui"
	"github.com/itsarvinddev/tailconnect/internal/wol"
)

var appVersion = "0.1.0-dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "tailassist-agent: %v\n", err)
		os.Exit(1)
	}
}

func envBoolTrue(name string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func run(args []string) error {
	cfg, err := config.LoadFromEnv()
	if err != nil {
		return err
	}

	// Subcommands talk to an already-running local agent and never start one.
	if handled, code := runCLI(args, cfg.Addr, appVersion, os.Stdout, os.Stderr); handled {
		if code != 0 {
			os.Exit(code)
		}
		return nil
	}

	if adopted := sessionenv.Repair(); len(adopted) > 0 {
		slog.Info("adopted the desktop session environment", "variables", adopted)
	}

	// Standalone Tailcat P2P client tunnel (`tailassist-agent connect tc...`).
	if len(args) > 0 && args[0] == "connect" {
		connCtx, connStop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer connStop()
		return tailcatp2p.RunConnectCLI(connCtx, args[1:], os.Stdout, os.Stderr, nil)
	}

	fs := flag.NewFlagSet("tailassist-agent", flag.ContinueOnError)
	devLocal := fs.Bool("dev-local", cfg.Mode == config.ModeDevLocal, "run local HTTP server without embedded tsnet")
	addr := fs.String("addr", cfg.Addr, "local host dashboard HTTP listen address")
	hostname := fs.String("hostname", cfg.Hostname, "TailConnect host display name")
	enableFunnel := fs.Bool("enable-funnel", cfg.EnableFunnel, "enable on-demand Guest Browser Funnel once tailnet is ready")
	enableTailcat := fs.Bool("tailcat", envBoolTrue("TAILASSIST_TAILCAT"), "enable opt-in zero-account Tailcat P2P sharing at startup")
	tailcatUnattended := fs.Bool("tailcat-unattended", envBoolTrue("TAILASSIST_TAILCAT_UNATTENDED"), "allow unattended self-machine control over Tailcat P2P (skip host approval gate)")
	tailcatDERPMap := fs.String("tailcat-derp-map", strings.TrimSpace(os.Getenv("TAILASSIST_TAILCAT_DERP_MAP")), "custom DERP map URL or JSON file path for Tailcat P2P")
	noTelemetry := fs.Bool("no-telemetry", false, "disable anonymous proof-of-work telemetry for this run")
	showVersion := fs.Bool("version", false, "print tailassist-agent version and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		fmt.Println(appVersion)
		return nil
	}

	explicitTelemetry := strings.TrimSpace(os.Getenv("TAILASSIST_TELEMETRY")) != ""
	explicitEndpoint := strings.TrimSpace(os.Getenv("TAILASSIST_TELEMETRY_ENDPOINT")) != ""
	explicitBackend := strings.TrimSpace(os.Getenv("TAILASSIST_TELEMETRY_BACKEND")) != ""

	if *devLocal {
		cfg.Mode = config.ModeDevLocal
		if !explicitTelemetry {
			cfg.TelemetryEnabled = false
		}
		if !explicitBackend && !explicitEndpoint {
			cfg.TelemetryBackend = "noop"
			cfg.TelemetryEndpoint = ""
		}
	} else {
		cfg.Mode = config.ModeTailnet
		if !explicitTelemetry {
			cfg.TelemetryEnabled = true
		}
		if !explicitBackend && !explicitEndpoint {
			cfg.TelemetryBackend = "worker"
			cfg.TelemetryEndpoint = config.DefaultTelemetryEndpoint
		}
	}
	if *noTelemetry {
		cfg.TelemetryEnabled = false
	}
	cfg.Addr = *addr
	cfg.Hostname = *hostname
	cfg.EnableFunnel = *enableFunnel

	if err := cfg.Validate(); err != nil {
		return err
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	reporter, err := telemetry.BuildReporter(
		cfg.TelemetryBackend,
		cfg.TelemetryEndpoint,
		cfg.PostHogAPIKey,
		cfg.PostHogHost,
		appVersion,
	)
	if err != nil {
		logger.Warn("telemetry reporter disabled due to config error", "error", err)
		reporter = telemetry.NoopReporter{}
	}

	getenv := os.Getenv
	if *noTelemetry {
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
		Logger:         logger,
	})
	if err != nil {
		logger.Warn("falling back to ephemeral telemetry state", "error", err)
		telemetryClient, _ = telemetry.NewClient(telemetry.ClientConfig{
			DefaultEnabled: false,
			AppVersion:     appVersion,
			Reporter:       telemetry.NoopReporter{},
			Getenv:         getenv,
			Logger:         logger,
		})
	}
	if telemetryClient != nil {
		defer func() { _ = telemetryClient.Close() }()
		telemetryClient.TriggerHeartbeat()
	}

	var (
		node   tailnet.Node
		tsNode *tailnet.TsnetNode
	)
	if cfg.Mode == config.ModeTailnet {
		tsNode, err = tailnet.NewTsnetNode(tailnet.TsnetConfig{
			Hostname:   cfg.Hostname,
			StateDir:   cfg.TsnetStateDir(),
			AuthKey:    cfg.TailscaleAuthKey,
			ControlURL: cfg.TailscaleControlURL,
			Ephemeral:  cfg.TailscaleEphemeral,
			Logger:     logger,
		})
		if err != nil {
			return err
		}
		node = tsNode
	} else {
		node = tailnet.NewLocalDevNode(cfg.Hostname, cfg.Addr)
	}

	if err := node.Start(ctx); err != nil {
		return err
	}
	defer func() { _ = node.Close() }()

	// Optional 127.0.0.1 loopback proxy bypassing broken OS DNS resolvers (e.g. NextDNS).
	var loopbackProxy *tailnet.LoopbackProxy
	if cfg.Mode == config.ModeTailnet && cfg.LoopbackProxy {
		loopbackProxy = tailnet.NewLoopbackProxy(node, tailnet.LoopbackProxyConfig{
			Enabled:    true,
			ListenAddr: "127.0.0.1:0",
		})
		if proxyAddr, proxyErr := loopbackProxy.Start(); proxyErr != nil {
			logger.Warn("failed to start loopback DNS-bypass proxy", "error", proxyErr)
		} else {
			tsNode.SetLoopbackProxyAddr(proxyAddr)
			logger.Info("loopback DNS-bypass proxy listening", "addr", proxyAddr)
		}
	}

	roomMgr := signaling.NewManager(signaling.ManagerConfig{
		HostName:   cfg.Hostname,
		DefaultTTL: cfg.RoomTTL,
	})

	var store storage.Repository
	sqliteStore, storeErr := storage.OpenSQLite(ctx, cfg.DatabasePath())
	if storeErr != nil {
		logger.Warn("falling back to in-memory storage", "path", cfg.DatabasePath(), "error", storeErr)
		store = storage.NewMemoryRepository()
	} else {
		store = sqliteStore
		logger.Info("sqlite storage ready", "path", cfg.DatabasePath())
	}
	defer func() { _ = store.Close() }()

	guestMux := http.NewServeMux()
	var funnelSrv *signaling.FunnelServer
	if cfg.Mode == config.ModeTailnet {
		funnelSrv = signaling.NewFunnelServer(node, guestMux, tailnet.DefaultFunnelAddr, logger)
	}

	fileMgr, fileErr := files.NewManagerWithPolicy(cfg.TransfersDir(), cfg.MaxFileBytes, cfg.Staging)
	if fileErr != nil {
		logger.Warn("file transfer staging disabled", "error", fileErr)
	} else {
		fileMgr.SetDestinationDirs(files.ResolveDestinationDirs())
	}

	// One-click cross-tailnet sharing needs a Tailscale API key; without one the
	// invite endpoints stay disabled rather than failing at request time.
	var inviteClient tailnet.DeviceInviteClient
	if strings.TrimSpace(cfg.TailscaleAPIKey) != "" {
		if client, cErr := tailnet.NewHTTPDeviceInviteClient(cfg.TailscaleAPIKey, "", nil); cErr == nil {
			inviteClient = client
		} else {
			logger.Warn("device-invites disabled", "error", cErr)
		}
	}

	updateChecker := updater.NewChecker(updater.Config{CurrentVersion: appVersion})
	updateApplier := updater.NewApplier(updater.ApplyConfig{Checker: updateChecker, RestartArgs: os.Args[1:]})
	var apiSrv *signaling.Server
	apiSrv = signaling.NewServer(signaling.ServerConfig{
		Version:              appVersion,
		Manager:              roomMgr,
		Node:                 node,
		Funnel:               funnelSrv,
		Store:                store,
		Telemetry:            telemetryClient,
		InputGuard:           input.NewPermissionGuard(),
		Injector:             input.NewPlatformInjector(),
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
		StartedAt:     time.Now().UTC(),
		HostLogins:    cfg.HostLogins,
		DeviceInvites: inviteClient,
		Notifier:      notify.NewPlatformNotifier(),
		Updater:       updateChecker,
		UpdateApplier: updateApplier,
		OnUpdateReady: func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := updater.RequestNativeShutdown(shutdownCtx); err != nil {
				logger.Error("native update shutdown failed", "error", err)
				_ = apiSrv.CancelPendingUpdate()
				return
			}
			stop()
		},
		EnableSecureDesktop: true,
		SettingsDir:         cfg.DataDir,
		AudioModels:         audiomodels.NewManager(audiomodels.ManagerConfig{RootDir: cfg.AudioModelsDir()}),
	})
	defer func() { _ = apiSrv.Close() }()
	wakeMgr := wol.NewManager()
	wakeMgr.Cache = wol.OpenPeerCache(wol.PeerCachePath(cfg.DataDir))
	apiSrv.AttachWakeManager(wakeMgr)
	defer func() { _ = wakeMgr.Cache.Flush() }()

	guestMux.Handle("/api/", apiSrv.GuestHandler())
	guestMux.Handle("/", webui.Handler())

	rootMux := http.NewServeMux()
	rootMux.Handle("/api/", apiSrv)
	rootMux.Handle("/", webui.Handler())

	if err := apiSrv.ConfigureDirectNetwork(cfg.DataDir, rootMux, os.Getenv("TAILASSIST_DIRECT_ADDR")); err != nil {
		return fmt.Errorf("Direct Network: %w", err)
	}

	// Every listener that a peer can reach is wrapped so host-only routes and
	// host WebSocket identities require loopback or a verified host login.
	peerMux := apiSrv.PeerHandler(rootMux)

	var tailcatRequireApproval *bool
	if *tailcatUnattended {
		reqApp := false
		tailcatRequireApproval = &reqApp
	}
	if err := apiSrv.ConfigureTailcat(cfg.DataDir, peerMux, *enableTailcat, *tailcatDERPMap, tailcatRequireApproval); err != nil {
		return fmt.Errorf("Tailcat P2P: %w", err)
	}
	if tcSt := apiSrv.TailcatStatus(); tcSt.Enabled {
		logger.Info("Tailcat zero-account P2P active",
			"address", tcSt.Address,
			"region", tcSt.DERPRegion,
			"require_approval", tcSt.RequireApproval,
			"connect_cmd", tcSt.CLICommand,
		)
	}

	// Always bind the local Host Dashboard listener immediately so users can
	// complete zero-CLI Tailscale SSO login right in the browser UI.
	var localLn net.Listener
	if cfg.Mode == config.ModeDevLocal {
		localLn, err = node.ListenTLS(tailnet.TLSConfig{Addr: cfg.Addr})
	} else {
		localLn, err = net.Listen("tcp", cfg.Addr)
	}
	if err != nil {
		return fmt.Errorf("listen local dashboard %s: %w", cfg.Addr, err)
	}

	localSrv := &http.Server{
		Handler:           peerMux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	var (
		tailnetMu       sync.Mutex
		tailnetSrv      *http.Server
		tailnetPlainSrv *http.Server
	)

	// In embedded tsnet mode, automatically bring up Private Tailnet ListenTLS
	// (and optional Funnel) as soon as the node finishes SSO login and enters Running.
	if tsNode != nil {
		go func() {
			if waitErr := tsNode.WaitReady(ctx); waitErr != nil {
				return
			}
			status := tsNode.Status()
			logger.Info("embedded tailnet node ready",
				"tailnet", status.TailnetName,
				"magic_dns", status.MagicDNSName,
				"tailnet_ips", status.TailnetIPs,
				"https_enabled", status.Capabilities.HTTPSEnabled,
				"funnel_capable", status.Capabilities.FunnelCapable,
			)

			tsLn, listenErr := tsNode.ListenTLS(tailnet.TLSConfig{Addr: ":443"})
			if listenErr != nil {
				logger.Error("failed to start Private Tailnet listener", "error", listenErr)
				return
			}

			srv := &http.Server{
				Handler:           peerMux,
				ReadHeaderTimeout: 10 * time.Second,
			}
			tailnetMu.Lock()
			tailnetSrv = srv
			tailnetMu.Unlock()

			scheme := "http"
			if status.Capabilities.HTTPSEnabled {
				scheme = "https"
			}
			logger.Info("private tailnet listener active",
				"url", fmt.Sprintf("%s://%s", scheme, status.MagicDNSName),
				"listen_addr", tsNode.Status().ListenAddr,
			)

			// When HTTPS is active on :443, also bind a WireGuard-only HTTP :80
			// listener so peers with broken OS/Chrome DNS (NXDOMAIN on *.ts.net)
			// can connect directly via http://<tailnet-ip>/ with full WhoIs auth.
			if status.Capabilities.HTTPSEnabled {
				if plainLn, plainErr := tsNode.ListenPlain(":80"); plainErr == nil {
					pSrv := &http.Server{
						Handler:           peerMux,
						ReadHeaderTimeout: 10 * time.Second,
					}
					tailnetMu.Lock()
					tailnetPlainSrv = pSrv
					tailnetMu.Unlock()
					if len(status.TailnetIPs) > 0 {
						logger.Info("direct-IP tailnet fallback active (DNS-bypass)",
							"url", fmt.Sprintf("http://%s", status.TailnetIPs[0]),
							"listen_addr", ":80",
						)
					}
					go func() {
						if err := pSrv.Serve(plainLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
							logger.Warn("direct-IP tailnet HTTP server stopped", "error", err)
						}
					}()
				}
			}

			if cfg.EnableFunnel && funnelSrv != nil {
				if _, funnelErr := funnelSrv.SetFunnelEnabled(ctx, true); funnelErr != nil {
					logger.Warn("auto-enable guest funnel skipped", "error", funnelErr)
				}
			}

			if serveErr := srv.Serve(tsLn); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				logger.Warn("private tailnet HTTP server stopped", "error", serveErr)
			}
		}()
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("tailassist-agent host dashboard listening",
			"mode", cfg.Mode,
			"addr", localLn.Addr().String(),
			"url", "http://"+localLn.Addr().String(),
			"embedded_ui", webui.IsEmbedded(),
		)
		if serveErr := apiSrv.ServeDashboard(localSrv, localLn, cfg.Mode); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()
	if err := updater.NotifyReady(); err != nil {
		logger.Warn("update readiness acknowledgement failed", "error", err)
	}

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		logger.Info("shutting down tailassist-agent")

		var errs []error
		if funnelSrv != nil {
			if err := funnelSrv.Close(shutdownCtx); err != nil {
				errs = append(errs, err)
			}
		}
		tailnetMu.Lock()
		tsSrv := tailnetSrv
		tsPlainSrv := tailnetPlainSrv
		tailnetMu.Unlock()
		if tsPlainSrv != nil {
			if err := tsPlainSrv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs = append(errs, err)
			}
		}
		if tsSrv != nil {
			if err := tsSrv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs = append(errs, err)
			}
		}
		if loopbackProxy != nil {
			if err := loopbackProxy.Close(shutdownCtx); err != nil {
				errs = append(errs, err)
			}
		}
		if err := localSrv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	case serveErr := <-errCh:
		return serveErr
	}
}
