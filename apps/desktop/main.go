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
	"net/http"
	"os"
	"os/signal"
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
	addr := fs.String("addr", cfg.Addr, "HTTP listen address for browser fallback shell")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg.Addr = *addr

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	app := NewDesktopApp(cfg)
	if app.Telemetry != nil {
		defer func() { _ = app.Telemetry.Close() }()
		app.Telemetry.TriggerHeartbeat()
	}
	if err := app.Node.Start(ctx); err != nil {
		return err
	}
	defer func() { _ = app.Node.Close() }()

	ln, err := app.Node.ListenTLS(tailnet.TLSConfig{Addr: cfg.Addr})
	if err != nil {
		return err
	}

	srv := &http.Server{
		Handler:           app.RootMux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	errCh := make(chan error, 1)
	go func() {
		logger.Info("tailassist-desktop fallback shell running (build with -tags wails for native WebView)",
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
		return srv.Shutdown(shutdownCtx)
	case serveErr := <-errCh:
		return serveErr
	}
}
