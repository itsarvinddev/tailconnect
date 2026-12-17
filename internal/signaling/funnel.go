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

type FunnelServer struct {
	node         tailnet.Node
	guestHandler http.Handler
	addr         string
	logger       *slog.Logger

	mu        sync.Mutex
	server    *http.Server
	turnRelay *funnelTURNRelay
}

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
		FunnelOnly: false,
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

	if extraNode, ok := f.node.(tailnet.ExtraFunnelNode); ok && strings.TrimSpace(status.MagicDNSName) != "" {
		turnLn, turnLnErr := extraNode.ListenFunnelExtra(tailnet.FunnelConfig{
			Addr:       tailnet.DefaultFunnelTURNAddr,
			FunnelOnly: false,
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
