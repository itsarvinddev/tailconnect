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
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/applog"
	"github.com/itsarvinddev/tailconnect/internal/appname"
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

func asksForVersion(args []string) bool {
	return len(args) == 1 && args[0] == "version"
}

func runDesktopShell(args []string, opts desktopShellOptions) error {
	if handled, err := runWindowChild(args); handled {
		return err
	}
	if adopted := sessionenv.Repair(); len(adopted) > 0 {
		slog.Info("adopted the desktop session environment", "variables", adopted)
	}
	filteredArgs := filterLaunchArgs(args)
	if len(filteredArgs) > 0 && (filteredArgs[0] == "--tailcat-connect" || filteredArgs[0] == "-tailcat-connect") {
		connCtx, connStop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer connStop()
		return tailcatp2p.RunConnectCLI(connCtx, filteredArgs[1:], os.Stdout, os.Stderr, openBrowserAsync)
	}
	if asksForVersion(filteredArgs) {
		fmt.Println(appVersion)
		return nil
	}

	cfg, err := config.LoadFromEnv()
	if err != nil {
		return err
	}

	defaultDevLocal := strings.EqualFold(strings.TrimSpace(os.Getenv("TAILCONNECT_MODE")), string(config.ModeDevLocal))
	fs := flag.NewFlagSet(appname.Local("tailconnect-desktop"), flag.ContinueOnError)
	devLocal := fs.Bool("dev-local", defaultDevLocal, "run local HTTP server without embedded tsnet")
	addr := fs.String("addr", cfg.Addr, "local HTTP listen address for Host Dashboard bridge")
	hostname := fs.String("hostname", cfg.Hostname, "TailConnect host display name")
	enableFunnel := fs.Bool("enable-funnel", cfg.EnableFunnel, "enable on-demand Guest Browser Funnel once tailnet is ready")
	enableTailcat := fs.Bool("tailcat", envBoolTrue("TAILCONNECT_TAILCAT"), "enable opt-in zero-account Tailcat P2P sharing at startup")
	tailcatUnattended := fs.Bool("tailcat-unattended", envBoolTrue("TAILCONNECT_TAILCAT_UNATTENDED"), "allow unattended self-machine control over Tailcat P2P (skip host approval gate)")
	tailcatDERPMap := fs.String("tailcat-derp-map", strings.TrimSpace(os.Getenv("TAILCONNECT_TAILCAT_DERP_MAP")), "custom DERP map URL or JSON file path for Tailcat P2P")
	noTelemetry := fs.Bool("no-telemetry", false, "disable anonymous proof-of-work telemetry for this run")
	noOpen := fs.Bool("no-open", false, "do not automatically open the Host Dashboard in the default browser")
	headless := fs.Bool("headless", false, "run in headless agent daemon mode (no browser auto-open, no desktop overlay)")
	showVersion := fs.Bool("version", false, "print the version and exit")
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

	explicitTelemetry := strings.TrimSpace(os.Getenv("TAILCONNECT_TELEMETRY")) != ""
	explicitEndpoint := strings.TrimSpace(os.Getenv("TAILCONNECT_TELEMETRY_ENDPOINT")) != ""
	explicitBackend := strings.TrimSpace(os.Getenv("TAILCONNECT_TELEMETRY_BACKEND")) != ""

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

	adoptErr := cfg.AdoptDataDir()
	logger, closeLog := applog.Setup(cfg.DataDir, "desktop", slog.LevelInfo)
	defer closeLog()
	if adoptErr != nil {
		logger.Warn("settings folder was not renamed", "error", adoptErr)
	}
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
		CaptureCrashes:    true,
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

			// OS or browser DNS resolvers can return NXDOMAIN for *.ts.net and Tailscale certificates do not cover raw IPs, so also bind a WireGuard-only HTTP :80 fallback.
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
	autoOpen := opts.AutoOpenBrowser && shouldAutoOpenBrowser(*noOpen, os.Getenv)
	if runtime.GOOS == "linux" && opts.ShellName == "browser-fallback" {
		windowCommand, _ := resolveDesktopWindowCommand(runtime.GOOS, dashboardURL, exec.LookPath)
		shellName = linuxShellName(*headless, windowCommand)
	}
	if !*headless {
		defer closeAppWindows(logger)
		defer startTray(logger, func() { openBrowserAsync(dashboardURL) }, stop)()
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("tailconnect-desktop running",
			"shell", shellName,
			"version", st.Version,
			"mode", st.Mode,
			"url", dashboardURL,
			"panic_hotkey", st.PanicHotkey,
			"tray_actions", len(app.TrayActions()),
			"embedded_ui", webui.IsEmbedded(),
		)
		if autoOpen {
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

// Finder app launches inject -psn_* arguments that Go's flag parser rejects.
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
