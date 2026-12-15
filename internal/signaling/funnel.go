package signaling

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

// FunnelServer manages the on-demand public Tailscale ListenFunnel HTTP server
// serving ONLY the guest-safe handler (GuestHandler + static UI), plus an
// embedded TURN-over-TLS media relay on Funnel port :10000 so WebRTC voice,
// camera, and screen-share traverse double Symmetric NAT with zero third-party
// TURN servers.
type FunnelServer struct {
	node         tailnet.Node
	guestHandler http.Handler
	addr         string
	logger       *slog.Logger

	mu        sync.Mutex
	server    *http.Server
	turnRelay *funnelTURNRelay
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
		FunnelOnly: false, // Accept both public Funnel guests and same-tailnet devices on the guest-safe :8443 invite URL.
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

	// Best-effort embedded TURN-over-TLS relay on Tailscale Funnel :10000 so
	// cross-account Funnel guests behind Symmetric NAT / CGNAT still get
	// reliable WebRTC voice, camera, and screen-share.
	if extraNode, ok := f.node.(tailnet.ExtraFunnelNode); ok && strings.TrimSpace(status.MagicDNSName) != "" {
		turnLn, turnLnErr := extraNode.ListenFunnelExtra(tailnet.FunnelConfig{
			Addr:       tailnet.DefaultFunnelTURNAddr,
			FunnelOnly: false, // Accept both public Funnel ingress and tailnet peers on :10000.
		})
		if turnLnErr != nil {
			if f.logger != nil {
				f.logger.Warn("embedded funnel TURN (:10000) unavailable; falling back to STUN/configured TURN", "error", turnLnErr)
			}
		} else {
			relay, turnErr := startFunnelTURN(turnLn, status.MagicDNSName, tailnet.DefaultFunnelTURNPort, "turns", f.logger)
			if turnErr != nil {
				if f.logger != nil {
					f.logger.Warn("embedded funnel TURN server failed to start", "error", turnErr)
				}
			} else {
				f.mu.Lock()
				if f.server == srv {
					f.turnRelay = relay
				} else {
					_ = relay.Close()
				}
				f.mu.Unlock()
			}
		}
	}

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

// FunnelICEServer returns the active embedded Funnel TURN-over-TLS ICE server
// entry when Funnel + embedded TURN (:10000) are running.
func (f *FunnelServer) FunnelICEServer() (protocol.ICEServer, bool) {
	if f == nil {
		return protocol.ICEServer{}, false
	}
	f.mu.Lock()
	relay := f.turnRelay
	f.mu.Unlock()
	if relay == nil {
		return protocol.ICEServer{}, false
	}
	srv := relay.ICEServer()
	return srv, len(srv.URLs) > 0
}

// Close shuts down the active Funnel HTTP server, embedded TURN relay, and Funnel listeners.
func (f *FunnelServer) Close(ctx context.Context) error {
	f.mu.Lock()
	srv := f.server
	relay := f.turnRelay
	f.server = nil
	f.turnRelay = nil
	f.mu.Unlock()

	var errs []error
	if relay != nil {
		if err := relay.Close(); err != nil {
			errs = append(errs, err)
		}
	}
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
