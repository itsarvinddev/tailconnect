//go:build !wails

// Command tailassist-desktop runs the desktop shell fallback when compiled
// without the Wails v3 native WebView tag (`-tags wails`).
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

	"github.com/itsarvinddev/tailassist/internal/config"
	"github.com/itsarvinddev/tailassist/internal/tailnet"
	"github.com/itsarvinddev/tailassist/internal/webui"
)

func main() {
	if err := runFallback(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "tailassist-desktop: %v\n", err)
		os.Exit(1)
	}
}

func runFallback(args []string) error {
	cfg, err := config.LoadFromEnv()
	if err != nil {
		return err
	}

	fs := flag.NewFlagSet("tailassist-desktop", flag.ContinueOnError)
	devLocal := fs.Bool("dev-local", cfg.Mode == config.ModeDevLocal, "run local HTTP server without embedded tsnet")
	addr := fs.String("addr", cfg.Addr, "HTTP listen address for browser fallback shell")
	showVersion := fs.Bool("version", false, "print tailassist-desktop version and exit")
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
	cfg.Addr = *addr

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	app := NewDesktopApp(cfg)
	if app.API != nil {
		defer func() { _ = app.API.Close() }()
	}
	if app.Store != nil {
		defer func() { _ = app.Store.Close() }()
	}
	if app.Telemetry != nil {
		defer func() { _ = app.Telemetry.Close() }()
		app.Telemetry.TriggerHeartbeat()
	}
	if err := app.Node.Start(ctx); err != nil {
		return err
	}
	defer func() { _ = app.Node.Close() }()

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
		tsMu  sync.Mutex
		tsSrv *http.Server
	)
	if app.TsnetNode != nil {
		go func() {
			if waitErr := app.TsnetNode.WaitReady(ctx); waitErr != nil {
				return
			}
			tsLn, listenErr := app.TsnetNode.ListenTLS(tailnet.TLSConfig{Addr: ":443"})
			if listenErr != nil {
				logger.Error("desktop tailnet listener failed", "error", listenErr)
				return
			}
			s := &http.Server{Handler: app.PeerMux, ReadHeaderTimeout: 10 * time.Second}
			tsMu.Lock()
			tsSrv = s
			tsMu.Unlock()
			_ = s.Serve(tsLn)
		}()
	}

	srv := &http.Server{
		Handler:           app.PeerMux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("tailassist-desktop fallback shell running (build with -tags wails for native WebView)",
			"mode", cfg.Mode,
			"url", "http://"+ln.Addr().String(),
			"embedded_ui", webui.IsEmbedded(),
		)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if app.Funnel != nil {
			_ = app.Funnel.Close(shutdownCtx)
		}
		tsMu.Lock()
		s := tsSrv
		tsMu.Unlock()
		if s != nil {
			_ = s.Shutdown(shutdownCtx)
		}
		return srv.Shutdown(shutdownCtx)
	case serveErr := <-errCh:
		return serveErr
	}
}
