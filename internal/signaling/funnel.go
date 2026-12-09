package signaling

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/itsarvinddev/tailassist/internal/tailnet"
)

// FunnelServer manages the on-demand public Tailscale ListenFunnel HTTP server
// serving ONLY the guest-safe handler (GuestHandler + static UI).
type FunnelServer struct {
	node         tailnet.Node
	guestHandler http.Handler
	addr         string
	logger       *slog.Logger

	mu     sync.Mutex
	server *http.Server
}

// NewFunnelServer builds a FunnelController bound to node and guestHandler.
func NewFunnelServer(node tailnet.Node, guestHandler http.Handler, addr string, logger *slog.Logger) *FunnelServer {
	if addr == "" {
		addr = tailnet.DefaultFunnelAddr
	}
	return &FunnelServer{
		node:         node,
		guestHandler: guestHandler,
		addr:         addr,
		logger:       logger,
	}
}

// SetFunnelEnabled starts or stops the public Guest Browser Funnel listener.
func (f *FunnelServer) SetFunnelEnabled(ctx context.Context, enabled bool) (tailnet.NodeStatus, error) {
	if f.node == nil {
		return tailnet.NodeStatus{}, tailnet.ErrNodeNotReady
	}
	if !enabled {
		if err := f.Close(ctx); err != nil {
			return f.node.Status(), err
		}
		return f.node.Status(), nil
	}

	f.mu.Lock()
	if f.server != nil {
		f.mu.Unlock()
		return f.node.Status(), nil
	}
	f.mu.Unlock()

	ln, err := f.node.ListenFunnel(tailnet.FunnelConfig{
		Addr:       f.addr,
		FunnelOnly: true,
	})
	if err != nil {
		return f.node.Status(), err
	}

	srv := &http.Server{
		Handler:           f.guestHandler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	f.mu.Lock()
	if f.server != nil {
		f.mu.Unlock()
		_ = ln.Close()
		return f.node.Status(), nil
	}
	f.server = srv
	f.mu.Unlock()

	status := f.node.Status()
	if f.logger != nil {
		f.logger.Info("guest browser funnel active", "addr", f.addr, "funnel_url", status.FunnelURL)
	}

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			if f.logger != nil {
				f.logger.Warn("guest funnel server stopped", "error", serveErr)
			}
		}
	}()

	return status, nil
}

// Close shuts down the active Funnel HTTP server and closes the Funnel listener.
func (f *FunnelServer) Close(ctx context.Context) error {
	f.mu.Lock()
	srv := f.server
	f.server = nil
	f.mu.Unlock()

	var errs []error
	if srv != nil {
		shutCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs = append(errs, err)
		}
	}
	if f.node != nil {
		if err := f.node.StopFunnel(); err != nil {
			errs = append(errs, err)
		}
	}
	if f.logger != nil && srv != nil {
		f.logger.Info("guest browser funnel stopped")
	}
	return errors.Join(errs...)
}
