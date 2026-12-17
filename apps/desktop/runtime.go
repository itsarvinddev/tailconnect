package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/config"
	"github.com/itsarvinddev/tailconnect/internal/notify"
	"github.com/itsarvinddev/tailconnect/internal/sessionenv"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
	"github.com/itsarvinddev/tailconnect/internal/updater"
	"github.com/itsarvinddev/tailconnect/internal/webui"
)

type desktopShellOptions struct {
	ShellName       string
	AutoOpenBrowser bool
}

func envBoolTrue(name string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// runDesktopShell boots the shared TailConnect desktop runtime (embedded tsnet
// node, local 127.0.0.1 loopback DNS-bypass proxy, tailnet HTTPS :443, direct
// Tailscale IPv4 :80 fallback, and local Host Dashboard server) for both the
// fallback browser shell (!wails) and the Wails v3 desktop runtime (wails).
func runDesktopShell(args []string, opts desktopShellOptions) error {
	if handled, err := runWindowChild(args); handled {
		return err
	}
	// Started outside the desktop session (a service manager, a remote shell),
	// the process has no display variables; adopt the session's before any
	// backend reads them.
	if adopted := sessionenv.Repair(); len(adopted) > 0 {
		slog.Info("adopted the desktop session environment", "variables", adopted)
	}
	filteredArgs := filterLaunchArgs(args)
	// Standalone Tailcat P2P client tunnel mode (invoked directly or via slim tailassist-agent connect).
	if len(filteredArgs) > 0 && (filteredArgs[0] == "--tailcat-connect" || filteredArgs[0] == "-tailcat-connect") {
		connCtx, connStop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer connStop()
		return tailcatp2p.RunConnectCLI(connCtx, filteredArgs[1:], os.Stdout, os.Stderr, openBrowserAsync)
	}

	cfg, err := config.LoadFromEnv()
	if err != nil {
		return err
	}

	// Packaged desktop apps default to embedded Tailnet (tsnet) mode so double-
	// clicking the desktop icon launches with zero-CLI Tailscale
	// sign-in and peer discovery unless --dev-local or TAILASSIST_MODE=dev-local
	// is explicitly requested.
	defaultDevLocal := strings.EqualFold(strings.TrimSpace(os.Getenv("TAILASSIST_MODE")), string(config.ModeDevLocal))
	fs := flag.NewFlagSet("tailassist-desktop", flag.ContinueOnError)
	devLocal := fs.Bool("dev-local", defaultDevLocal, "run local HTTP server without embedded tsnet")
	addr := fs.String("addr", cfg.Addr, "local HTTP listen address for Host Dashboard bridge")
	hostname := fs.String("hostname", cfg.Hostname, "TailConnect host display name")
	enableFunnel := fs.Bool("enable-funnel", cfg.EnableFunnel, "enable on-demand Guest Browser Funnel once tailnet is ready")
	enableTailcat := fs.Bool("tailcat", envBoolTrue("TAILASSIST_TAILCAT"), "enable opt-in zero-account Tailcat P2P sharing at startup")
	tailcatUnattended := fs.Bool("tailcat-unattended", envBoolTrue("TAILASSIST_TAILCAT_UNATTENDED"), "allow unattended self-machine control over Tailcat P2P (skip host approval gate)")
	tailcatDERPMap := fs.String("tailcat-derp-map", strings.TrimSpace(os.Getenv("TAILASSIST_TAILCAT_DERP_MAP")), "custom DERP map URL or JSON file path for Tailcat P2P")
	noTelemetry := fs.Bool("no-telemetry", false, "disable anonymous proof-of-work telemetry for this run")
	noOpen := fs.Bool("no-open", false, "do not automatically open the Host Dashboard in the default browser")
	headless := fs.Bool("headless", false, "run in headless agent daemon mode (no browser auto-open, no desktop overlay)")
	showVersion := fs.Bool("version", false, "print tailassist-desktop version and exit")
	// Filter out macOS LaunchServices -psn_* process serial number arguments.
	if err := fs.Parse(filteredArgs); err != nil {
		return err
	}
	if *showVersion {
		fmt.Println(appVersion)
		return nil
	}
	if *headless {
		*noOpen = true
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

	// Single-instance UX (GUI desktop launches only): check BEFORE initializing
	// SQLite/tsnet whether an existing TailConnect desktop instance is already
	// serving cfg.Addr. Headless agent invocations bind strictly so port
	// conflicts surface cleanly to systemd/launchd/scripts.
	if !*headless {
		if existingURL, ok := probeExistingInstance(cfg.Addr); ok {
			if opts.AutoOpenBrowser && shouldAutoOpenBrowser(*noOpen, os.Getenv) {
				openBrowserSync(existingURL)
			}
			return nil
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	var viewerWindowHook func(context.Context, string, string) error
	if !*headless {
		viewerWindowHook = openViewerWindow
	}
	var app *DesktopApp
	app = newDesktopAppWithOptions(cfg, desktopAppOptions{
		OpenViewerWindow: viewerWindowHook,
		OnUpdateReady: func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := updater.RequestNativeShutdown(shutdownCtx); err != nil {
				logger.Error("native update shutdown failed", "error", err)
				_ = app.API.CancelPendingUpdate()
				return
			}
			stop()
		},
		DisableTelemetry:  *noTelemetry,
		DisableOverlay:    *headless,
		EnableTailcat:     *enableTailcat,
		TailcatUnattended: *tailcatUnattended,
		TailcatDERPMap:    *tailcatDERPMap,
	})
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = app.Close(shutdownCtx)
	}()

	if app.Telemetry != nil {
		app.Telemetry.TriggerHeartbeat()
	}
	if app.Updater != nil {
		go app.Updater.Watch(ctx, updater.DefaultWatchDelay, updater.DefaultWatchInterval, func(res updater.CheckResult) {
			logger.Info("update available", "version", res.LatestVersion, "artifact", res.ArtifactName)
			if app.Notifier == nil {
				return
			}
			_ = app.Notifier.Notify(ctx, notify.Message{
				Title:   "TailConnect update available",
				Body:    "Version " + strings.TrimPrefix(res.LatestVersion, "v") + " is ready to install. Open Settings, then Updates.",
				Urgency: notify.UrgencyLow,
				Key:     "update:" + res.LatestVersion,
			})
		})
	}
	if err := app.Node.Start(ctx); err != nil {
		return err
	}

	// Optional 127.0.0.1 loopback proxy bypassing broken OS DNS resolvers (e.g. NextDNS).
	var loopbackProxy *tailnet.LoopbackProxy
	if app.TsnetNode != nil && cfg.LoopbackProxy {
		loopbackProxy = tailnet.NewLoopbackProxy(app.Node, tailnet.LoopbackProxyConfig{
			Enabled:    true,
			ListenAddr: "127.0.0.1:0",
		})
		if proxyAddr, proxyErr := loopbackProxy.Start(); proxyErr != nil {
			logger.Warn("desktop loopback DNS-bypass proxy unavailable", "error", proxyErr)
		} else {
			app.TsnetNode.SetLoopbackProxyAddr(proxyAddr)
			logger.Info("desktop loopback DNS-bypass proxy listening", "addr", proxyAddr)
		}
	}

	var ln net.Listener
	if app.TsnetNode != nil {
		ln, err = net.Listen("tcp", cfg.Addr)
	} else {
		ln, err = app.Node.ListenTLS(tailnet.TLSConfig{Addr: cfg.Addr})
	}
	if err != nil {
		return err
	}

	var (
		tsMu   sync.Mutex
		tsSrv  *http.Server
		tsHTTP *http.Server
	)
	if app.TsnetNode != nil {
		go func() {
			if waitErr := app.TsnetNode.WaitReady(ctx); waitErr != nil {
				return
			}
			tsLn, listenErr := app.TsnetNode.ListenTLS(tailnet.TLSConfig{Addr: ":443"})
			if listenErr != nil {
				logger.Error("desktop tailnet HTTPS listener failed", "error", listenErr)
			} else {
				s := &http.Server{Handler: app.PeerMux, ReadHeaderTimeout: 10 * time.Second}
				tsMu.Lock()
				tsSrv = s
				tsMu.Unlock()
				go func() { _ = s.Serve(tsLn) }()
			}

			// Direct Tailscale IPv4 :80 fallback for clients with broken MagicDNS resolvers.
			if ipLn, ipErr := app.TsnetNode.ListenPlain(":80"); ipErr != nil {
				logger.Warn("desktop direct-IP :80 fallback unavailable", "error", ipErr)
			} else {
				hs := &http.Server{Handler: app.PeerMux, ReadHeaderTimeout: 10 * time.Second}
				tsMu.Lock()
				tsHTTP = hs
				tsMu.Unlock()
				go func() { _ = hs.Serve(ipLn) }()
			}

			if cfg.EnableFunnel && app.Funnel != nil {
				if _, funnelErr := app.Funnel.SetFunnelEnabled(ctx, true); funnelErr != nil {
					logger.Warn("desktop auto-enable guest funnel skipped", "error", funnelErr)
				}
			}
		}()
	}

	srv := &http.Server{
		Handler:           app.PeerMux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	dashboardURL := "http://" + ln.Addr().String()
	st := app.Status()
	shellName := opts.ShellName
	if shellName == "" {
		shellName = "desktop"
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("tailassist-desktop running",
			"shell", shellName,
			"version", st.Version,
			"mode", st.Mode,
			"url", dashboardURL,
			"panic_hotkey", st.PanicHotkey,
			"tray_actions", len(app.TrayActions()),
			"embedded_ui", webui.IsEmbedded(),
		)
		if opts.AutoOpenBrowser && shouldAutoOpenBrowser(*noOpen, os.Getenv) {
			go func() {
				time.Sleep(250 * time.Millisecond)
				openBrowserAsync(dashboardURL)
			}()
		}
		if serveErr := app.API.ServeDashboard(srv, ln, cfg.Mode); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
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
		if loopbackProxy != nil {
			_ = loopbackProxy.Close(shutdownCtx)
		}
		tsMu.Lock()
		s := tsSrv
		hs := tsHTTP
		tsMu.Unlock()
		if s != nil {
			_ = s.Shutdown(shutdownCtx)
		}
		if hs != nil {
			_ = hs.Shutdown(shutdownCtx)
		}
		return srv.Shutdown(shutdownCtx)
	case serveErr := <-errCh:
		return serveErr
	}
}

// filterLaunchArgs drops macOS LaunchServices process serial number flags
// (-psn_0_*) so flag.FlagSet does not reject GUI double-click launches.
func filterLaunchArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if strings.HasPrefix(a, "-psn_") {
			continue
		}
		out = append(out, a)
	}
	return out
}

// probeExistingInstance reports whether a healthy TailConnect server is already
// listening on addr and returns its local HTTP dashboard URL.
func probeExistingInstance(addr string) (string, bool) {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil || port == "" || port == "0" {
		return "", false
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	baseURL := "http://" + net.JoinHostPort(host, port)
	client := &http.Client{Timeout: 400 * time.Millisecond}
	resp, err := client.Get(baseURL + "/api/health")
	if err != nil {
		return "", false
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return "", false
	}
	var payload struct {
		Status  string `json:"status"`
		Version string `json:"version"`
		HostOS  string `json:"host_os"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 16*1024)).Decode(&payload)
	_ = resp.Body.Close()
	if err != nil || payload.Status != "ok" || (payload.Version == "" && payload.HostOS == "") {
		return "", false
	}
	return baseURL, true
}
