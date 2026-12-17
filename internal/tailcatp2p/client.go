package tailcatp2p

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tailscale/tailcat"
)

const (
	defaultConnectTimeout = 20 * time.Second
	discoProbeInterval    = 15 * time.Second
)

type ConnectOptions struct {
	TargetAddress string
	ListenAddr    string
	DERPMapURL    string
}

type ClientStatus struct {
	Active         bool   `json:"active"`
	TargetAddress  string `json:"target_address,omitempty"`
	LocalURL       string `json:"local_url,omitempty"`
	ProxyPrefix    string `json:"proxy_prefix,omitempty"`
	TURNPort       int    `json:"turn_port,omitempty"`
	DirectUDPReady bool   `json:"direct_udp_ready,omitempty"`
	Path           string `json:"path,omitempty"`
	DirectAddr     string `json:"direct_addr,omitempty"`
	Relay          string `json:"relay,omitempty"`
	LatencyMs      int64  `json:"latency_ms,omitempty"`
}

type ClientTunnel struct {
	targetAddr string
	tcClient   *tailcat.Client
	httpLn     net.Listener
	turnLn     *trackedListener
	httpSrv    *http.Server
	proxy      *httputil.ReverseProxy
	localURL   string
	turnPort   int

	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu         sync.RWMutex
	path       string
	directAddr string
	relay      string
	latencyMs  int64
	closed     bool
}

func Connect(ctx context.Context, opts ConnectOptions) (*ClientTunnel, error) {
	target := strings.TrimSpace(opts.TargetAddress)
	if target == "" {
		return nil, errors.New("tailcat address is required")
	}
	if _, err := tailcat.ParseAddr(tailcat.Addr(target)); err != nil {
		return nil, fmt.Errorf("invalid tailcat address: %w", err)
	}

	listenAddr := strings.TrimSpace(opts.ListenAddr)
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	if err := validateLoopbackListenAddr(listenAddr); err != nil {
		return nil, err
	}

	var derpURL string
	if spec := strings.TrimSpace(opts.DERPMapURL); spec != "" {
		u, _, err := resolveDERPSource(spec)
		if err != nil {
			return nil, err
		}
		if u == "" {
			return nil, errors.New("client DERP map override must be an http:// or https:// URL (embedded server regions are already carried inside tc... addresses)")
		}
		derpURL = u
	}

	if ctx == nil {
		ctx = context.Background()
	}
	connectCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		connectCtx, cancel = context.WithTimeout(ctx, defaultConnectTimeout)
		defer cancel()
	}

	tcClient := &tailcat.Client{
		Server:     tailcat.Addr(target),
		DERPMapURL: derpURL,
		Logf:       func(string, ...any) {},
	}

	pingRes, err := tcClient.Ping(connectCtx)
	if err != nil {
		_ = tcClient.Close()
		return nil, fmt.Errorf("connect to tailcat host: %w", err)
	}

	httpLn, err := net.Listen("tcp", listenAddr)
	if err != nil {
		_ = tcClient.Close()
		return nil, fmt.Errorf("listen local proxy %s: %w", listenAddr, err)
	}
	turnRawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = httpLn.Close()
		_ = tcClient.Close()
		return nil, fmt.Errorf("listen local TURN proxy: %w", err)
	}

	turnPort := turnRawLn.Addr().(*net.TCPAddr).Port
	localURL := "http://" + httpLn.Addr().String()
	trackedTurnLn := newTrackedListener(turnRawLn)

	bgCtx, cancel := context.WithCancel(context.Background())

	transport := &http.Transport{
		DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
			return tcClient.DialTCPPort(dialCtx, TailcatHTTPPort)
		},
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}

	upstreamURL := &url.URL{Scheme: "http", Host: "tailcat.local"}
	proxy := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(upstreamURL)
			// Go net/http/httputil.ProxyRequest.SetURL overwrites Out.Host with upstreamURL.Host, so restore In.Host to match the browser Origin header.
			pr.Out.Host = pr.In.Host
			pr.Out.Header.Set(TURNPortHeader, strconv.Itoa(turnPort))
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, proxyErr error) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprintf(w, "Tailcat tunnel error: %v\n", proxyErr)
		},
	}

	httpSrv := &http.Server{
		Handler:           proxy,
		ReadHeaderTimeout: 10 * time.Second,
	}

	initialRelay := ""
	if reg := tcClient.DERPRegion(); reg != nil {
		initialRelay = formatDERPRegionLabel(reg)
	}

	tunnel := &ClientTunnel{
		targetAddr: target,
		tcClient:   tcClient,
		httpLn:     httpLn,
		turnLn:     trackedTurnLn,
		httpSrv:    httpSrv,
		proxy:      proxy,
		localURL:   localURL,
		turnPort:   turnPort,
		cancel:     cancel,
		path:       pathRelay,
		relay:      initialRelay,
		latencyMs:  pingRes.Latency.Milliseconds(),
	}

	tunnel.wg.Add(3)
	go tunnel.serveHTTP()
	go tunnel.serveTURN(bgCtx)
	go tunnel.discoLoop(bgCtx)

	return tunnel, nil
}

func (t *ClientTunnel) serveHTTP() {
	defer t.wg.Done()
	_ = t.httpSrv.Serve(t.httpLn)
}

func (t *ClientTunnel) serveTURN(ctx context.Context) {
	defer t.wg.Done()
	for {
		localConn, err := t.turnLn.Accept()
		if err != nil {
			return
		}
		go func(lc net.Conn) {
			dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			remoteConn, dialErr := t.tcClient.DialTCPPort(dialCtx, TailcatTURNPort)
			cancel()
			if dialErr != nil {
				_ = lc.Close()
				return
			}
			tailcat.ProxyConns(lc, remoteConn)
		}(localConn)
	}
}

func (t *ClientTunnel) discoLoop(ctx context.Context) {
	defer t.wg.Done()
	probe := func() {
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		res, err := t.tcClient.DiscoPing(probeCtx)
		cancel()
		if err != nil || res == nil {
			return
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		if ep := strings.TrimSpace(res.Endpoint); ep != "" {
			t.path = pathDirect
			t.directAddr = ep
		} else {
			t.path = pathRelay
			t.directAddr = ""
			if code := strings.TrimSpace(res.DERPRegionCode); code != "" {
				t.relay = code
			}
		}
		if res.LatencySeconds > 0 {
			t.latencyMs = int64(res.LatencySeconds * 1000)
		}
	}

	probe()
	ticker := time.NewTicker(discoProbeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			probe()
		}
	}
}

func (t *ClientTunnel) LocalURL() string {
	return t.localURL
}

func (t *ClientTunnel) TURNPort() int {
	return t.turnPort
}

func (t *ClientTunnel) DialMediaUDP(ctx context.Context) (tailcat.ConnPacketConn, error) {
	t.mu.RLock()
	closed := t.closed
	tc := t.tcClient
	t.mu.RUnlock()
	if closed || tc == nil {
		return nil, errors.New("tailcat tunnel is closed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return tc.DialUDPPort(ctx, TailcatMediaUDPPort)
}

func (t *ClientTunnel) ServeProxyHTTP(w http.ResponseWriter, r *http.Request, upstreamPath string) {
	if !strings.HasPrefix(upstreamPath, "/") {
		upstreamPath = "/" + upstreamPath
	}
	clone := r.Clone(r.Context())
	clone.URL.Path = upstreamPath
	clone.URL.RawPath = ""
	clone.RequestURI = ""
	t.proxy.ServeHTTP(w, clone)
}

func (t *ClientTunnel) Status() ClientStatus {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.closed {
		return ClientStatus{Active: false}
	}
	return ClientStatus{
		Active:         true,
		TargetAddress:  t.targetAddr,
		LocalURL:       t.localURL,
		ProxyPrefix:    "/api/tailcat/proxy",
		TURNPort:       t.turnPort,
		DirectUDPReady: true,
		Path:           t.path,
		DirectAddr:     t.directAddr,
		Relay:          t.relay,
		LatencyMs:      t.latencyMs,
	}
}

func (t *ClientTunnel) Close() error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	t.mu.Unlock()

	t.cancel()
	var errs []error
	if t.httpSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		_ = t.httpSrv.Shutdown(ctx)
		cancel()
		_ = t.httpSrv.Close()
	}
	if t.httpLn != nil {
		if err := t.httpLn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	if t.turnLn != nil {
		t.turnLn.CloseAll()
	}
	if t.tcClient != nil {
		if err := t.tcClient.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	done := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(shutdownTimeout):
	}
	return errors.Join(errs...)
}

type ClientManager struct {
	mu     sync.Mutex
	active *ClientTunnel
}

func NewClientManager() *ClientManager {
	return &ClientManager{}
}

func (m *ClientManager) Connect(ctx context.Context, opts ConnectOptions) (ClientStatus, error) {
	tunnel, err := Connect(ctx, opts)
	if err != nil {
		return ClientStatus{}, err
	}
	m.mu.Lock()
	prev := m.active
	m.active = tunnel
	m.mu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}
	return tunnel.Status(), nil
}

func (m *ClientManager) Disconnect() error {
	m.mu.Lock()
	prev := m.active
	m.active = nil
	m.mu.Unlock()
	if prev != nil {
		return prev.Close()
	}
	return nil
}

func (m *ClientManager) ServeProxyHTTP(w http.ResponseWriter, r *http.Request, upstreamPath string) bool {
	m.mu.Lock()
	active := m.active
	m.mu.Unlock()
	if active == nil {
		return false
	}
	active.ServeProxyHTTP(w, r, upstreamPath)
	return true
}

func (m *ClientManager) DialMediaUDP(ctx context.Context) (tailcat.ConnPacketConn, error) {
	m.mu.Lock()
	active := m.active
	m.mu.Unlock()
	if active == nil {
		return nil, errors.New("no active Tailcat P2P connection")
	}
	return active.DialMediaUDP(ctx)
}

func (m *ClientManager) Status() ClientStatus {
	m.mu.Lock()
	active := m.active
	m.mu.Unlock()
	if active == nil {
		return ClientStatus{Active: false}
	}
	return active.Status()
}

func (m *ClientManager) Close() error {
	return m.Disconnect()
}

func validateLoopbackListenAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid local listen address %q: %w", addr, err)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("tailcat local proxy must bind to loopback (127.0.0.1 or ::1), got %q", addr)
	}
	return nil
}
