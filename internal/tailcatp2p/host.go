package tailcatp2p

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

const (
	defaultStartTimeout = 20 * time.Second
	shutdownTimeout     = 2 * time.Second
)

// PeerStatus describes a currently connected Tailcat P2P peer.
type PeerStatus struct {
	NodeKey    string `json:"node_key"`
	Path       string `json:"path"` // "direct" | "relay" | "connecting"
	DirectAddr string `json:"direct_addr,omitempty"`
	Relay      string `json:"relay,omitempty"`
}

// HostStatus describes the current state of the host's Tailcat P2P listener.
type HostStatus struct {
	Enabled        bool         `json:"enabled"`
	Address        string       `json:"address,omitempty"`
	DERPMapURL     string       `json:"derp_map_url,omitempty"`
	DERPRegion     string       `json:"derp_region,omitempty"`
	ConnectedPeers int          `json:"connected_peers"`
	Peers          []PeerStatus `json:"peers"`
	TURNActive     bool         `json:"turn_active"`
	CLICommand     string       `json:"cli_command,omitempty"`
}

// StartOptions configures HostManager.Start.
type StartOptions struct {
	// DERPMapURL is an optional custom DERP map HTTP(S) URL or local JSON path.
	// When empty, tailcat uses its default public DERP map (tailcat.dev).
	DERPMapURL string
	// Region optionally injects an explicit DERPRegion (used by local tests
	// and offline/airgapped deployments). Takes precedence over DERPMapURL.
	Region *tailcfg.DERPRegion
}

// HostManager runs an opt-in, zero-account Tailcat P2P listener on the host
// alongside an embedded loopback-restricted TURN relay for double-NAT WebRTC.
type HostManager struct {
	epoch     atomic.Uint64
	lifecycle sync.Mutex

	mu          sync.RWMutex
	handler     http.Handler
	tcServer    *tailcat.Server
	httpServer  *http.Server
	httpLn      *trackedListener
	turnRelay   *tailcatTURNRelay
	addr        tailcat.Addr
	derpSpec    string
	derpRegion  string
	overrideReg *tailcfg.DERPRegion
}

// NewHostManager constructs a stopped HostManager wrapping handler.
func NewHostManager(handler http.Handler) *HostManager {
	return &HostManager{
		handler: handler,
	}
}

// Start brings up the Tailcat P2P WireGuard server, HTTP/WS signaling listener,
// and embedded TURN-over-TCP relay. Calling Start while already running returns
// the current status unless the DERP source changed.
func (m *HostManager) Start(ctx context.Context, opts StartOptions) (HostStatus, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()

	if m.handler == nil {
		return HostStatus{}, errors.New("tailcat host handler is required")
	}

	derpSpec := strings.TrimSpace(opts.DERPMapURL)
	var (
		derpURL string
		reg     = opts.Region
		err     error
	)
	if reg == nil && derpSpec != "" {
		derpURL, reg, err = resolveDERPSource(derpSpec)
		if err != nil {
			return HostStatus{}, err
		}
	}

	m.mu.RLock()
	alreadyRunning := m.tcServer != nil
	sameDERP := m.derpSpec == derpSpec && m.overrideReg == opts.Region
	m.mu.RUnlock()
	if alreadyRunning && sameDERP {
		return m.Status(), nil
	}
	if alreadyRunning {
		_ = m.closeLocked()
	}

	return m.startLocked(ctx, derpSpec, derpURL, reg, opts.Region)
}

// RotateAddress tears down the active Tailcat server, bumps the auth epoch to
// invalidate any in-flight requests, and starts a brand-new server with fresh
// ephemeral WireGuard keys and a fresh 256-bit pre-shared key.
func (m *HostManager) RotateAddress(ctx context.Context) (HostStatus, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()

	m.mu.RLock()
	running := m.tcServer != nil
	derpSpec := m.derpSpec
	overrideReg := m.overrideReg
	m.mu.RUnlock()

	if !running {
		return HostStatus{}, errors.New("Tailcat P2P sharing is not enabled")
	}

	var (
		derpURL string
		reg     = overrideReg
		err     error
	)
	if reg == nil && derpSpec != "" {
		derpURL, reg, err = resolveDERPSource(derpSpec)
		if err != nil {
			return HostStatus{}, err
		}
	}

	_ = m.closeLocked()
	return m.startLocked(ctx, derpSpec, derpURL, reg, overrideReg)
}

// Close shuts down the Tailcat listener, embedded TURN relay, and all active
// connections, incrementing the auth epoch immediately.
func (m *HostManager) Close() error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	return m.closeLocked()
}

func (m *HostManager) startLocked(
	ctx context.Context,
	derpSpec, derpURL string,
	reg, overrideReg *tailcfg.DERPRegion,
) (HostStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultStartTimeout)
		defer cancel()
	}

	tcSrv := &tailcat.Server{
		DERPMapURL: derpURL,
		Region:     reg,
		Logf:       func(string, ...any) {},
	}
	if err := tcSrv.StartContext(ctx); err != nil {
		_ = tcSrv.Close()
		return HostStatus{}, fmt.Errorf("start tailcat server: %w", err)
	}

	httpRawLn, err := tcSrv.Listen(ctx, "tcp", fmt.Sprintf(":%d", TailcatHTTPPort))
	if err != nil {
		_ = tcSrv.Close()
		return HostStatus{}, fmt.Errorf("listen tailcat http port %d: %w", TailcatHTTPPort, err)
	}
	turnRawLn, err := tcSrv.Listen(ctx, "tcp", fmt.Sprintf(":%d", TailcatTURNPort))
	if err != nil {
		_ = httpRawLn.Close()
		_ = tcSrv.Close()
		return HostStatus{}, fmt.Errorf("listen tailcat turn port %d: %w", TailcatTURNPort, err)
	}

	turnRelay, err := startTailcatTURN(turnRawLn)
	if err != nil {
		_ = turnRawLn.Close()
		_ = httpRawLn.Close()
		_ = tcSrv.Close()
		return HostStatus{}, err
	}

	trackedLn := newTrackedListener(httpRawLn)
	epoch := m.epoch.Add(1)
	tcAddr := tcSrv.TailcatAddr()

	regionLabel := ""
	if reg != nil {
		regionLabel = formatDERPRegionLabel(reg)
	} else if ci, parseErr := tailcat.ParseAddr(tcAddr); parseErr == nil && len(ci.Region) > 0 {
		regionLabel = formatDERPRegionLabel(ci.Region[0])
	}

	httpSrv := &http.Server{
		Handler:           m.wrapHandler(tcSrv, epoch),
		ReadHeaderTimeout: 10 * time.Second,
		ConnContext: func(connCtx context.Context, c net.Conn) context.Context {
			peer := ""
			if c != nil {
				if k, ok := tcSrv.PeerKey(c.RemoteAddr()); ok {
					peer = k.ShortString()
				}
			}
			return withRequestAuth(connCtx, requestAuth{
				manager: m,
				epoch:   epoch,
				peerKey: peer,
			})
		},
	}

	m.mu.Lock()
	m.tcServer = tcSrv
	m.httpServer = httpSrv
	m.httpLn = trackedLn
	m.turnRelay = turnRelay
	m.addr = tcAddr
	m.derpSpec = derpSpec
	m.derpRegion = regionLabel
	m.overrideReg = overrideReg
	m.mu.Unlock()

	go func() {
		_ = httpSrv.Serve(trackedLn)
	}()

	return m.Status(), nil
}

func (m *HostManager) wrapHandler(tcSrv *tailcat.Server, epoch uint64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m.epoch.Load() != epoch {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "the Tailcat P2P session was revoked or rotated",
				"code":  "tailcat_access_revoked",
			})
			return
		}
		if !IsTailcatRequest(r) {
			peer := ""
			if host, portStr, err := net.SplitHostPort(r.RemoteAddr); err == nil {
				if ip := net.ParseIP(host); ip != nil {
					if port, pErr := net.LookupPort("tcp", portStr); pErr == nil {
						if k, ok := tcSrv.PeerKey(&net.TCPAddr{IP: ip, Port: port}); ok {
							peer = k.ShortString()
						}
					}
				}
			}
			r = r.WithContext(withRequestAuth(r.Context(), requestAuth{
				manager: m,
				epoch:   epoch,
				peerKey: peer,
			}))
		}
		m.handler.ServeHTTP(w, r)
	})
}

func (m *HostManager) closeLocked() error {
	m.epoch.Add(1)

	m.mu.Lock()
	httpSrv := m.httpServer
	httpLn := m.httpLn
	turnRelay := m.turnRelay
	tcSrv := m.tcServer
	m.httpServer = nil
	m.httpLn = nil
	m.turnRelay = nil
	m.tcServer = nil
	m.addr = ""
	m.derpRegion = ""
	m.mu.Unlock()

	var errs []error
	if turnRelay != nil {
		if err := turnRelay.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	if httpSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		_ = httpSrv.Shutdown(ctx)
		cancel()
		_ = httpSrv.Close()
	}
	if httpLn != nil {
		httpLn.CloseAll()
	}
	if tcSrv != nil {
		if err := tcSrv.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ICEServerForPort returns a browser-usable loopback TURN ICE server entry
// targeting the viewer's local TURN proxy port when Tailcat TURN is active.
func (m *HostManager) ICEServerForPort(localTurnPort int) (protocol.ICEServer, bool) {
	if localTurnPort < 1 || localTurnPort > 65535 {
		return protocol.ICEServer{}, false
	}
	m.mu.RLock()
	relay := m.turnRelay
	m.mu.RUnlock()
	if relay == nil {
		return protocol.ICEServer{}, false
	}
	return relay.ICEServerForLocalPort(localTurnPort), true
}

// Status returns a snapshot of the host's Tailcat P2P sharing state and live
// connected WireGuard peers.
func (m *HostManager) Status() HostStatus {
	m.mu.RLock()
	tcSrv := m.tcServer
	addr := string(m.addr)
	derpSpec := m.derpSpec
	derpRegion := m.derpRegion
	turnActive := m.turnRelay != nil
	m.mu.RUnlock()

	st := HostStatus{
		Enabled:    tcSrv != nil,
		Address:    addr,
		DERPMapURL: derpSpec,
		DERPRegion: derpRegion,
		Peers:      []PeerStatus{},
		TURNActive: turnActive,
	}
	if tcSrv == nil {
		return st
	}
	if addr != "" {
		cmd := "tailassist-agent connect " + addr
		if derpSpec != "" && (strings.HasPrefix(derpSpec, "http://") || strings.HasPrefix(derpSpec, "https://")) {
			cmd += " --derp-map " + derpSpec
		}
		st.CLICommand = cmd
	}

	if ipnSt := tcSrv.Status(); ipnSt != nil && len(ipnSt.Peer) > 0 {
		peers := make([]PeerStatus, 0, len(ipnSt.Peer))
		for k, p := range ipnSt.Peer {
			if p == nil {
				continue
			}
			path := "connecting"
			if strings.TrimSpace(p.CurAddr) != "" {
				path = "direct"
			} else if strings.TrimSpace(p.Relay) != "" {
				path = "relay"
			}
			peers = append(peers, PeerStatus{
				NodeKey:    k.ShortString(),
				Path:       path,
				DirectAddr: strings.TrimSpace(p.CurAddr),
				Relay:      strings.TrimSpace(p.Relay),
			})
		}
		sort.Slice(peers, func(i, j int) bool { return peers[i].NodeKey < peers[j].NodeKey })
		st.Peers = peers
		st.ConnectedPeers = len(peers)
	}
	return st
}

type trackedListener struct {
	net.Listener
	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

func newTrackedListener(inner net.Listener) *trackedListener {
	return &trackedListener{
		Listener: inner,
		conns:    make(map[net.Conn]struct{}),
	}
}

func (l *trackedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tc := &trackedConn{Conn: c, parent: l}
	l.mu.Lock()
	l.conns[tc] = struct{}{}
	l.mu.Unlock()
	return tc, nil
}

func (l *trackedListener) remove(c net.Conn) {
	l.mu.Lock()
	delete(l.conns, c)
	l.mu.Unlock()
}

func (l *trackedListener) CloseAll() {
	_ = l.Listener.Close()
	l.mu.Lock()
	conns := make([]net.Conn, 0, len(l.conns))
	for c := range l.conns {
		conns = append(conns, c)
	}
	l.conns = make(map[net.Conn]struct{})
	l.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

type trackedConn struct {
	net.Conn
	parent *trackedListener
	once   sync.Once
}

func (c *trackedConn) Close() error {
	var err error
	c.once.Do(func() {
		c.parent.remove(c)
		err = c.Conn.Close()
	})
	return err
}
