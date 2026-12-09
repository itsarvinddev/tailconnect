// Command tailassist-agent runs the headless TailAssist signaling, remote
// desktop, and Meet host daemon.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/itsarvinddev/tailassist/internal/config"
	"github.com/itsarvinddev/tailassist/internal/signaling"
	"github.com/itsarvinddev/tailassist/internal/tailnet"
	"github.com/itsarvinddev/tailassist/internal/telemetry"
	"github.com/itsarvinddev/tailassist/internal/webui"
)

const appVersion = "0.1.0-dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "tailassist-agent: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cfg, err := config.LoadFromEnv()
	if err != nil {
		return err
	}

	fs := flag.NewFlagSet("tailassist-agent", flag.ContinueOnError)
	devLocal := fs.Bool("dev-local", cfg.Mode == config.ModeDevLocal, "run local HTTP server without embedded tsnet")
	addr := fs.String("addr", cfg.Addr, "HTTP listen address in --dev-local mode")
	hostname := fs.String("hostname", cfg.Hostname, "TailAssist host display name")
	noTelemetry := fs.Bool("no-telemetry", false, "disable anonymous proof-of-work telemetry for this run")
	if err := fs.Parse(args); err != nil {
		return err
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

	if err := cfg.Validate(); err != nil {
		return err
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	if cfg.Mode == config.ModeTailnet {
		return errors.New("embedded tsnet mode is scheduled for Milestone 1; run with --dev-local for local development")
	}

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

	node := tailnet.NewLocalDevNode(cfg.Hostname, cfg.Addr)
	if err := node.Start(ctx); err != nil {
		return err
	}
	defer func() { _ = node.Close() }()

	ln, err := node.ListenTLS(tailnet.TLSConfig{Addr: cfg.Addr})
	if err != nil {
		return err
	}

	roomMgr := signaling.NewManager(signaling.ManagerConfig{
		HostName:   cfg.Hostname,
		DefaultTTL: cfg.RoomTTL,
	})
	apiSrv := signaling.NewServer(signaling.ServerConfig{
		Version:    appVersion,
		Manager:    roomMgr,
		Node:       node,
		Telemetry:  telemetryClient,
		EmbeddedUI: webui.IsEmbedded(),
		StartedAt:  time.Now().UTC(),
	})

	rootMux := http.NewServeMux()
	rootMux.Handle("/api/", apiSrv)
	rootMux.Handle("/", webui.Handler())

	httpSrv := &http.Server{
		Handler:           rootMux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("tailassist-agent listening",
			"mode", cfg.Mode,
			"addr", ln.Addr().String(),
			"url", "http://"+ln.Addr().String(),
			"embedded_ui", webui.IsEmbedded(),
		)
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		logger.Info("shutting down tailassist-agent")
		return httpSrv.Shutdown(shutdownCtx)
	case serveErr := <-errCh:
		return serveErr
	}
}
