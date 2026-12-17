package tailcatp2p

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const (
	defaultStartTimeout = 20 * time.Second
	shutdownTimeout     = 2 * time.Second
	configFileName      = "tailcat-config.json"
	serverKeyFileName   = "server-key.json"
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
	Enabled         bool         `json:"enabled"`
	Address         string       `json:"address,omitempty"`
	DERPMapURL      string       `json:"derp_map_url,omitempty"`
	DERPRegion      string       `json:"derp_region,omitempty"`
	RequireApproval bool         `json:"require_approval"`
	PersistKey      bool         `json:"persist_key"`
	ConnectedPeers  int          `json:"connected_peers"`
	Peers           []PeerStatus `json:"peers"`
	TURNActive      bool         `json:"turn_active"`
	DirectUDPActive bool         `json:"direct_udp_active,omitempty"`
	CLICommand      string       `json:"cli_command,omitempty"`
}

// MediaUDPHandler handles an authenticated direct UDP media flow arriving on
// TailcatMediaUDPPort inside the Tailcat WireGuard tunnel.
type MediaUDPHandler func(peerKey string, conn tailcat.ConnPacketConn)

// StartOptions configures HostManager.Start.
type StartOptions struct {
	// DERPMapURL is an optional custom DERP map HTTP(S) URL or local JSON path.
	// When empty, tailcat uses its default public DERP map (tailcat.dev).
	DERPMapURL string
	// RequireApproval overrides the host approval requirement when non-nil.
	// Defaults to true (safe Guest Approval Mode for strangers).
	RequireApproval *bool
	// PersistKey overrides whether the WireGuard identity + PSK are persisted
	// across restarts (useful for unattended self-machines).
	PersistKey *bool
	// Region optionally injects an explicit DERPRegion (used by local tests
	// and offline/airgapped deployments). Takes precedence over DERPMapURL.
	Region *tailcfg.DERPRegion
}

type persistedConfig struct {
	RequireApproval *bool  `json:"require_approval,omitempty"`
	PersistKey      *bool  `json:"persist_key,omitempty"`
	DERPMapURL      string `json:"derp_map_url,omitempty"`
}

type persistedKeypair struct {
	PrivateKey   key.NodePrivate      `json:"private_key"`
	PresharedKey tailcat.PresharedKey `json:"preshared_key"`
}

// HostManager runs an opt-in, zero-account Tailcat P2P listener on the host
// alongside an embedded loopback-restricted TURN relay for double-NAT WebRTC.
type HostManager struct {
	epoch           atomic.Uint64
	requireApproval atomic.Bool
	lifecycle       sync.Mutex

	mu              sync.RWMutex
	dir             string
	handler         http.Handler
	mediaUDPHandler MediaUDPHandler
	udpConns        map[tailcat.ConnPacketConn]struct{}
	tcServer        *tailcat.Server
	httpServer      *http.Server
	httpLn          *trackedListener
	turnRelay       *tailcatTURNRelay
	privKey         key.NodePrivate
	psk             tailcat.PresharedKey
	addr            tailcat.Addr
	derpSpec        string
	derpRegion      string
	persistKey      bool
	overrideReg     *tailcfg.DERPRegion
}

// SetMediaUDPHandler registers the callback invoked for incoming direct UDP
// media flows on TailcatMediaUDPPort (typically backed by internal/faststream).
func (m *HostManager) SetMediaUDPHandler(fn MediaUDPHandler) {
	m.mu.Lock()
	m.mediaUDPHandler = fn
	m.mu.Unlock()
}

// NewHostManager constructs a stopped HostManager wrapping handler. When dir is
// non-empty, settings (require_approval, persist_key, derp_map_url) and
// optional persistent WireGuard keys are stored in dir with 0700/0600 perms.
func NewHostManager(dir string, handler http.Handler) *HostManager {
	m := &HostManager{
		dir:     strings.TrimSpace(dir),
		handler: handler,
	}
	// Safe by default: strangers holding the tc... code must knock and be
	// explicitly approved by the host unless unattended self-machine mode is chosen.
	m.requireApproval.Store(true)
	if m.dir != "" {
		if cfg, err := loadPersistedConfig(m.dir); err == nil {
			m.applyConfigLocked(cfg)
		}
	}
	return m
}

func (m *HostManager) applyConfigLocked(cfg persistedConfig) {
	if cfg.RequireApproval != nil {
		m.requireApproval.Store(*cfg.RequireApproval)
	}
	if cfg.PersistKey != nil {
		m.persistKey = *cfg.PersistKey
	}
	if cfg.DERPMapURL != "" && m.derpSpec == "" {
		m.derpSpec = strings.TrimSpace(cfg.DERPMapURL)
	}
}

func (m *HostManager) saveConfigLocked() error {
	if m.dir == "" {
		return nil
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return err
	}
	reqApp := m.requireApproval.Load()
	persist := m.persistKey
	cfg := persistedConfig{
		RequireApproval: &reqApp,
		PersistKey:      &persist,
		DERPMapURL:      m.derpSpec,
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(m.dir, configFileName), raw, 0o600)
}

func loadPersistedConfig(dir string) (persistedConfig, error) {
	raw, err := os.ReadFile(filepath.Join(dir, configFileName))
	if err != nil {
		return persistedConfig{}, err
	}
	var cfg persistedConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return persistedConfig{}, err
	}
	return cfg, nil
}

func loadPersistedKeypair(dir string) (key.NodePrivate, tailcat.PresharedKey, bool, error) {
	raw, err := os.ReadFile(filepath.Join(dir, serverKeyFileName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return key.NodePrivate{}, tailcat.PresharedKey{}, false, nil
		}
		return key.NodePrivate{}, tailcat.PresharedKey{}, false, err
	}
	var kp persistedKeypair
	if err := json.Unmarshal(raw, &kp); err != nil {
		return key.NodePrivate{}, tailcat.PresharedKey{}, false, err
	}
	if kp.PrivateKey.IsZero() || kp.PresharedKey.IsZero() {
		return key.NodePrivate{}, tailcat.PresharedKey{}, false, nil
	}
	return kp.PrivateKey, kp.PresharedKey, true, nil
}

func savePersistedKeypair(dir string, priv key.NodePrivate, psk tailcat.PresharedKey) error {
	if dir == "" || priv.IsZero() || psk.IsZero() {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(persistedKeypair{
		PrivateKey:   priv,
		PresharedKey: psk,
	}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, serverKeyFileName), raw, 0o600)
}

func removePersistedKeypair(dir string) error {
	if dir == "" {
		return nil
	}
	err := os.Remove(filepath.Join(dir, serverKeyFileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// SetRequireApproval updates whether incoming Tailcat peers must knock and be
// approved by the host (true) or may take unattended direct access (false).
// Tightening from false -> true immediately bumps the auth epoch so prior
// unattended requests are revoked.
func (m *HostManager) SetRequireApproval(require bool) (HostStatus, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()

	prev := m.requireApproval.Swap(require)
	if !prev && require {
		m.epoch.Add(1)
	}
	m.mu.Lock()
	err := m.saveConfigLocked()
	m.mu.Unlock()
	if err != nil {
		return HostStatus{}, err
	}
	return m.Status(), nil
}

// SetPersistKey controls whether the host's WireGuard identity and PSK are
// saved across restarts so self-machines keep a stable tc... address.
func (m *HostManager) SetPersistKey(persist bool) (HostStatus, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()

	m.mu.Lock()
	m.persistKey = persist
	priv := m.privKey
	psk := m.psk
	dir := m.dir
	err := m.saveConfigLocked()
	m.mu.Unlock()
	if err != nil {
		return HostStatus{}, err
	}
	if persist {
		if !priv.IsZero() && !psk.IsZero() {
			if saveErr := savePersistedKeypair(dir, priv, psk); saveErr != nil {
				return HostStatus{}, saveErr
			}
		}
	} else {
		if rmErr := removePersistedKeypair(dir); rmErr != nil {
			return HostStatus{}, rmErr
		}
	}
	return m.Status(), nil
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

	if opts.RequireApproval != nil {
		prev := m.requireApproval.Swap(*opts.RequireApproval)
		if !prev && *opts.RequireApproval {
			m.epoch.Add(1)
		}
	}
	m.mu.Lock()
	if opts.PersistKey != nil {
		m.persistKey = *opts.PersistKey
	}
	m.mu.Unlock()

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
		m.mu.Lock()
		_ = m.saveConfigLocked()
		m.mu.Unlock()
		return m.Status(), nil
	}
	if alreadyRunning {
		_ = m.closeLocked()
	}

	return m.startLocked(ctx, derpSpec, derpURL, reg, opts.Region, false)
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
	return m.startLocked(ctx, derpSpec, derpURL, reg, overrideReg, true)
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
	forceFreshKey bool,
) (HostStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultStartTimeout)
		defer cancel()
	}

	m.mu.RLock()
	persist := m.persistKey
	dir := m.dir
	m.mu.RUnlock()

	var (
		priv key.NodePrivate
		psk  tailcat.PresharedKey
	)
	if persist && dir != "" && !forceFreshKey {
		loadedPriv, loadedPSK, ok, loadErr := loadPersistedKeypair(dir)
		if loadErr == nil && ok {
			priv = loadedPriv
			psk = loadedPSK
		}
	}
	if priv.IsZero() || psk.IsZero() {
		priv = key.NewNode()
		psk = tailcat.NewPresharedKey()
		if persist && dir != "" {
			if err := savePersistedKeypair(dir, priv, psk); err != nil {
				return HostStatus{}, fmt.Errorf("persist tailcat keypair: %w", err)
			}
		}
	}

	epoch := m.epoch.Add(1)

	tcSrv := &tailcat.Server{
		Key:          priv,
		PresharedKey: psk,
		DERPMapURL:   derpURL,
		Region:       reg,
		Logf:         func(string, ...any) {},
	}
	tcSrv.OnUDP = func(port uint16) func(tailcat.ConnPacketConn) {
		if port != TailcatMediaUDPPort {
			return nil
		}
		return func(conn tailcat.ConnPacketConn) {
			if m.epoch.Load() != epoch {
				_ = conn.Close()
				return
			}
			m.mu.Lock()
			cb := m.mediaUDPHandler
			if cb == nil {
				m.mu.Unlock()
				_ = conn.Close()
				return
			}
			if m.udpConns == nil {
				m.udpConns = make(map[tailcat.ConnPacketConn]struct{})
			}
			m.udpConns[conn] = struct{}{}
			m.mu.Unlock()

			defer func() {
				m.mu.Lock()
				delete(m.udpConns, conn)
				m.mu.Unlock()
				_ = conn.Close()
			}()

			peerKey := ""
			if k, ok := tcSrv.PeerKey(conn.RemoteAddr()); ok {
				peerKey = k.ShortString()
			}
			cb(peerKey, conn)
		}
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
	m.privKey = priv
	m.psk = psk
	m.addr = tcAddr
	m.derpSpec = derpSpec
	m.derpRegion = regionLabel
	m.overrideReg = overrideReg
	_ = m.saveConfigLocked()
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
	udpConns := make([]tailcat.ConnPacketConn, 0, len(m.udpConns))
	for c := range m.udpConns {
		udpConns = append(udpConns, c)
	}
	m.udpConns = nil
	m.httpServer = nil
	m.httpLn = nil
	m.turnRelay = nil
	m.tcServer = nil
	m.privKey = key.NodePrivate{}
	m.psk = tailcat.PresharedKey{}
	m.addr = ""
	m.derpRegion = ""
	m.mu.Unlock()

	var errs []error
	for _, c := range udpConns {
		_ = c.Close()
	}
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
	persistKey := m.persistKey
	turnActive := m.turnRelay != nil
	directUDP := tcSrv != nil && m.mediaUDPHandler != nil
	m.mu.RUnlock()

	st := HostStatus{
		Enabled:         tcSrv != nil,
		Address:         addr,
		DERPMapURL:      derpSpec,
		DERPRegion:      derpRegion,
		RequireApproval: m.requireApproval.Load(),
		PersistKey:      persistKey,
		Peers:           []PeerStatus{},
		TURNActive:      turnActive,
		DirectUDPActive: directUDP,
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
