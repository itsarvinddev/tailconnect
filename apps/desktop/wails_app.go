//go:build wails

// Wails v3 native desktop entrypoint.
//
// Keeps CGO_ENABLED=0 portability on headless build/CI environments while exposing
// the complete Wails-bindable DesktopApp runtime (Status, TrayActions,
// PermissionChecklist, CreateQuickRoom, ToggleFunnel, PanicCut) and serving the
// embedded React UI over the local loopback bridge.
//
// For native OS WebView packaging on developer workstations or macOS/Windows/Linux
// GUI builders with WebKitGTK / WebView2 / WKWebView installed, bind DesktopApp
// directly into github.com/wailsapp/wails/v3/pkg/application.New(...) using
// RootMux as the AssetServer Handler and TrayActions() for the system tray menu.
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
	"syscall"
	"time"

	"github.com/itsarvinddev/tailassist/internal/config"
	"github.com/itsarvinddev/tailassist/internal/tailnet"
)

func main() {
	if err := runWailsShell(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "tailassist-desktop (wails): %v\n", err)
		os.Exit(1)
	}
}

func runWailsShell(args []string) error {
	cfg, err := config.LoadFromEnv()
	if err != nil {
		return err
	}

	fs := flag.NewFlagSet("tailassist-desktop", flag.ContinueOnError)
	devLocal := fs.Bool("dev-local", cfg.Mode == config.ModeDevLocal, "run local HTTP server without embedded tsnet")
	addr := fs.String("addr", cfg.Addr, "local desktop WebView bridge address")
	showVersion := fs.Bool("version", false, "print tailassist-desktop version and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		fmt.Println(appVersion)
		return nil
	}
	if *devLocal {
		cfg.Mode = config.ModeDevLocal
	} else {
		cfg.Mode = config.ModeTailnet
	}
	cfg.Addr = *addr

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	app := NewDesktopApp(cfg)
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = app.Close(shutdownCtx)
	}()

	if app.Telemetry != nil {
		app.Telemetry.TriggerHeartbeat()
	}
	if err := app.Node.Start(ctx); err != nil {
		return err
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

	st := app.Status()
	logger.Info("tailassist-desktop (wails runtime) started",
		"version", st.Version,
		"mode", st.Mode,
		"url", "http://"+ln.Addr().String(),
		"panic_hotkey", st.PanicHotkey,
		"tray_actions", len(app.TrayActions()),
		"embedded_ui", st.EmbeddedUI,
	)

	srv := &http.Server{
		Handler:           app.PeerMux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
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
