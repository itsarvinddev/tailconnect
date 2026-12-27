package tailnet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg/nodecap"
	"tailscale.com/tsnet"
)

type TsnetConfig struct {
	Hostname   string
	StateDir   string
	AuthKey    string
	ControlURL string
	Ephemeral  bool
	Logger     *slog.Logger
	OnReady    func(NodeStatus)
}

type TsnetNode struct {
	cfg TsnetConfig

	mu                   sync.RWMutex
	srv                  *tsnet.Server
	lc                   *local.Client
	started              bool
	closed               bool
	readyOnce            sync.Once
	readyCh              chan struct{}
	backendState         string
	authURL              string
	tailnetName          string
	selfLogin            string
	selfDisplayName      string
	selfDeviceID         string
	magicDNSName         string
	tailnetIPs           []string
	capabilities         Capabilities
	peers                []PeerInfo
	listenAddr           string
	loopbackProxyAddr    string
	tlsListener          net.Listener
	funnelListener       net.Listener
	extraFunnelListeners []net.Listener
	funnelURL            string

	watchCtx    context.Context
	watchCancel context.CancelFunc
	wg          sync.WaitGroup
}

func NewTsnetNode(cfg TsnetConfig) (*TsnetNode, error) {
	if strings.TrimSpace(cfg.Hostname) == "" {
		return nil, errors.New("tsnet hostname is required")
	}
	if strings.TrimSpace(cfg.StateDir) == "" {
		return nil, errors.New("tsnet state dir is required")
	}
	return &TsnetNode{
		cfg:          cfg,
		readyCh:      make(chan struct{}),
		backendState: "NoState",
	}, nil
}

func (n *TsnetNode) Start(ctx context.Context) error {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return errors.New("tsnet node is closed")
	}
	if n.started {
		n.mu.Unlock()
		return nil
	}
	if err := os.MkdirAll(n.cfg.StateDir, 0o700); err != nil {
		n.mu.Unlock()
		return fmt.Errorf("create tsnet state dir: %w", err)
	}

	srv := &tsnet.Server{
		Dir:        n.cfg.StateDir,
		Hostname:   n.cfg.Hostname,
		AuthKey:    n.cfg.AuthKey,
		ControlURL: n.cfg.ControlURL,
		Ephemeral:  n.cfg.Ephemeral,
		UserLogf: func(format string, args ...any) {
			if n.cfg.Logger != nil {
				n.cfg.Logger.Info("tsnet", "msg", fmt.Sprintf(format, args...))
			}
		},
		// tsnet.Server leaves nil Logf defaulting to log.Printf and flooding stderr with verbose WireGuard/magicsock logs.
		Logf: func(string, ...any) {},
	}

	if err := srv.Start(); err != nil {
		n.mu.Unlock()
		return fmt.Errorf("start embedded tsnet: %w", err)
	}

	lc, err := srv.LocalClient()
	if err != nil {
		_ = srv.Close()
		n.mu.Unlock()
		return fmt.Errorf("obtain tsnet local client: %w", err)
	}

	watchCtx, cancel := context.WithCancel(context.Background())
	n.srv = srv
	n.lc = lc
	n.started = true
	n.backendState = "Starting"
	n.watchCtx = watchCtx
	n.watchCancel = cancel
	n.wg.Add(2)
	n.mu.Unlock()

	go n.watchIPNLoop(watchCtx, lc)
	go n.refreshStatusLoop(watchCtx, lc)

	initCtx, initCancel := context.WithTimeout(ctx, 2*time.Second)
	defer initCancel()
	if st, err := lc.Status(initCtx); err == nil && st != nil {
		n.applyIPNStatus(st)
	}
	return nil
}

func (n *TsnetNode) WaitReady(ctx context.Context) error {
	select {
	case <-n.readyCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (n *TsnetNode) SetLoopbackProxyAddr(addr string) {
	n.mu.Lock()
	n.loopbackProxyAddr = addr
	n.mu.Unlock()
}

func (n *TsnetNode) Close() error {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return nil
	}
	n.closed = true
	cancel := n.watchCancel
	tlsLn := n.tlsListener
	funnelLn := n.funnelListener
	extraFunnelLns := n.extraFunnelListeners
	srv := n.srv
	n.tlsListener = nil
	n.funnelListener = nil
	n.extraFunnelListeners = nil
	n.funnelURL = ""
	n.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	var errs []error
	for _, eln := range extraFunnelLns {
		if eln != nil {
			if err := eln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				errs = append(errs, err)
			}
		}
	}
	if funnelLn != nil {
		if err := funnelLn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	if tlsLn != nil {
		if err := tlsLn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	if srv != nil {
		if err := srv.Close(); err != nil {
			errs = append(errs, err)
		}
	}

	done := make(chan struct{})
	go func() {
		n.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	return errors.Join(errs...)
}

func (n *TsnetNode) ListenTLS(cfg TLSConfig) (net.Listener, error) {
	n.mu.RLock()
	srv := n.srv
	ready := n.backendState == "Running"
	caps := n.capabilities
	magicDNS := n.magicDNSName
	n.mu.RUnlock()

	if srv == nil || !ready {
		return nil, ErrNodeNotReady
	}
	addr := cfg.Addr
	if addr == "" {
		addr = ":443"
	}

	var (
		ln  net.Listener
		err error
	)
	if caps.HTTPSEnabled {
		ln, err = srv.ListenTLS("tcp", addr)
		if err == nil && magicDNS != "" {
			// ListenTLS issues Let's Encrypt certs lazily on the first handshake, so warm CertPair asynchronously to avoid cold-start handshake EOFs.
			go func(domain string) {
				lc, lcErr := srv.LocalClient()
				if lcErr != nil || lc == nil {
					return
				}
				warmCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				_, _, _ = lc.CertPair(warmCtx, domain)
			}(magicDNS)
		}
	} else {
		if addr == ":443" {
			addr = ":80"
		}
		ln, err = srv.Listen("tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("tsnet listen %s: %w", addr, err)
	}

	n.mu.Lock()
	n.tlsListener = ln
	n.listenAddr = addr
	n.mu.Unlock()
	return ln, nil
}

func (n *TsnetNode) ListenPlain(addr string) (net.Listener, error) {
	n.mu.RLock()
	srv := n.srv
	ready := n.backendState == "Running"
	n.mu.RUnlock()

	if srv == nil || !ready {
		return nil, ErrNodeNotReady
	}
	if addr == "" {
		addr = ":80"
	}
	ln, err := srv.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("tsnet plain listen %s: %w", addr, err)
	}
	return ln, nil
}

func (n *TsnetNode) ListenFunnel(cfg FunnelConfig) (net.Listener, error) {
	n.mu.Lock()
	srv := n.srv
	ready := n.backendState == "Running"
	caps := n.capabilities
	magicDNS := n.magicDNSName
	existing := n.funnelListener
	n.mu.Unlock()

	if srv == nil || !ready {
		return nil, ErrNodeNotReady
	}
	if existing != nil {
		return existing, nil
	}
	if !caps.FunnelCapable {
		return nil, errors.New("tailscale funnel capability is not enabled for this node in tailnet ACLs")
	}
	if !caps.HTTPSEnabled {
		return nil, errors.New("tailscale HTTPS certificates must be enabled on your tailnet before starting Funnel")
	}

	addr := cfg.Addr
	if addr == "" {
		addr = DefaultFunnelAddr
	}
	var opts []tsnet.FunnelOption
	if cfg.FunnelOnly {
		opts = append(opts, tsnet.FunnelOnly())
	}

	ln, err := srv.ListenFunnel("tcp", addr, opts...)
	if err != nil {
		return nil, fmt.Errorf("tsnet ListenFunnel %s: %w", addr, err)
	}

	funnelURL := buildFunnelURL(magicDNS, addr)
	n.mu.Lock()
	n.funnelListener = ln
	n.funnelURL = funnelURL
	n.mu.Unlock()
	return ln, nil
}

func (n *TsnetNode) FunnelSetup(ctx context.Context) (FunnelSetup, error) {
	n.mu.RLock()
	lc := n.lc
	running := n.backendState == "Running"
	caps := n.capabilities
	n.mu.RUnlock()

	if lc == nil || !running {
		return FunnelSetup{}, ErrNodeNotReady
	}
	if caps.HTTPSEnabled && caps.FunnelCapable {
		return FunnelSetup{Ready: true}, nil
	}
	info, err := lc.QueryFeature(ctx, "funnel")
	if err != nil {
		return FunnelSetup{}, fmt.Errorf("query funnel setup: %w", err)
	}
	if info == nil {
		return FunnelSetup{}, nil
	}
	if !info.Complete {
		return FunnelSetup{URL: strings.TrimSpace(info.URL)}, nil
	}
	if st, statusErr := lc.Status(ctx); statusErr == nil && st != nil {
		n.applyIPNStatus(st)
	}
	n.mu.RLock()
	caps = n.capabilities
	n.mu.RUnlock()
	return FunnelSetup{Ready: caps.HTTPSEnabled && caps.FunnelCapable}, nil
}

func (n *TsnetNode) ListenFunnelExtra(cfg FunnelConfig) (net.Listener, error) {
	n.mu.Lock()
	srv := n.srv
	ready := n.backendState == "Running"
	caps := n.capabilities
	n.mu.Unlock()

	if srv == nil || !ready {
		return nil, ErrNodeNotReady
	}
	if !caps.FunnelCapable {
		return nil, errors.New("tailscale funnel capability is not enabled for this node in tailnet ACLs")
	}
	if !caps.HTTPSEnabled {
		return nil, errors.New("tailscale HTTPS certificates must be enabled on your tailnet before starting Funnel")
	}

	addr := cfg.Addr
	if addr == "" {
		addr = DefaultFunnelTURNAddr
	}
	var opts []tsnet.FunnelOption
	if cfg.FunnelOnly {
		opts = append(opts, tsnet.FunnelOnly())
	}
	ln, err := srv.ListenFunnel("tcp", addr, opts...)
	if err != nil {
		return nil, fmt.Errorf("tsnet ListenFunnel %s: %w", addr, err)
	}
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		_ = ln.Close()
		return nil, errors.New("tsnet node is closed")
	}
	n.extraFunnelListeners = append(n.extraFunnelListeners, ln)
	n.mu.Unlock()
	return ln, nil
}

func (n *TsnetNode) StopFunnel() error {
	n.mu.Lock()
	ln := n.funnelListener
	extra := n.extraFunnelListeners
	n.funnelListener = nil
	n.extraFunnelListeners = nil
	n.funnelURL = ""
	n.mu.Unlock()

	var errs []error
	for _, eln := range extra {
		if eln != nil {
			if err := eln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				errs = append(errs, err)
			}
		}
	}
	if ln != nil {
		if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (n *TsnetNode) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	n.mu.RLock()
	srv := n.srv
	n.mu.RUnlock()
	if srv == nil {
		return nil, ErrNodeNotReady
	}
	return srv.Dial(ctx, network, addr)
}

func (n *TsnetNode) ListenPacket() (net.PacketConn, error) {
	n.mu.RLock()
	srv, ready := n.srv, n.backendState == "Running"
	n.mu.RUnlock()
	if srv == nil || !ready {
		return nil, ErrNodeNotReady
	}
	ip4, _ := srv.TailscaleIPs()
	if !ip4.IsValid() {
		return nil, ErrNodeNotReady
	}
	return srv.ListenPacket("udp4", netip.AddrPortFrom(ip4, 0).String())
}

func (n *TsnetNode) WhoIs(ctx context.Context, remoteAddr string) (WhoIsIdentity, error) {
	n.mu.RLock()
	lc := n.lc
	n.mu.RUnlock()
	if lc == nil {
		return WhoIsIdentity{}, ErrNodeNotReady
	}
	resp, err := lc.WhoIs(ctx, remoteAddr)
	if err != nil {
		return WhoIsIdentity{}, fmt.Errorf("tailscale whois %s: %w", remoteAddr, err)
	}
	return ExtractWhoIs(resp), nil
}

func (n *TsnetNode) Peers(ctx context.Context) ([]PeerInfo, error) {
	n.mu.RLock()
	lc := n.lc
	cached := append([]PeerInfo(nil), n.peers...)
	n.mu.RUnlock()

	if lc == nil {
		return cached, nil
	}
	st, err := lc.Status(ctx)
	if err != nil {
		return cached, nil
	}
	n.applyIPNStatus(st)

	n.mu.RLock()
	out := append([]PeerInfo(nil), n.peers...)
	n.mu.RUnlock()
	return out, nil
}

func (n *TsnetNode) StartLogin(ctx context.Context) (string, error) {
	n.mu.RLock()
	lc := n.lc
	existingURL := n.authURL
	state := n.backendState
	n.mu.RUnlock()

	if lc == nil {
		return "", ErrNodeNotReady
	}
	if state == "Running" {
		return "", nil
	}
	if existingURL != "" {
		return existingURL, nil
	}

	if err := lc.StartLoginInteractive(ctx); err != nil {
		return "", fmt.Errorf("start interactive tailscale login: %w", err)
	}

	// Tailscale LocalAPI StartLoginInteractive triggers SSO asynchronously without returning AuthURL, so poll Status/IPN briefly for BrowseToURL.
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-deadline.C:
			n.mu.RLock()
			url := n.authURL
			n.mu.RUnlock()
			return url, nil
		case <-ticker.C:
			if st, err := lc.Status(ctx); err == nil && st != nil {
				n.applyIPNStatus(st)
			}
			n.mu.RLock()
			url := n.authURL
			ready := n.backendState == "Running"
			n.mu.RUnlock()
			if url != "" || ready {
				return url, nil
			}
		}
	}
}

func (n *TsnetNode) Status() NodeStatus {
	n.mu.RLock()
	defer n.mu.RUnlock()

	onlinePeers := 0
	for _, p := range n.peers {
		if p.Online {
			onlinePeers++
		}
	}

	return NodeStatus{
		Mode:              "tailnet",
		Hostname:          n.cfg.Hostname,
		BackendState:      n.backendState,
		Ready:             n.backendState == "Running",
		AuthURL:           n.authURL,
		TailnetName:       n.tailnetName,
		SelfLogin:         n.selfLogin,
		SelfDisplayName:   n.selfDisplayName,
		SelfDeviceID:      n.selfDeviceID,
		FunnelActive:      n.funnelListener != nil,
		FunnelURL:         n.funnelURL,
		ListenAddr:        n.listenAddr,
		LoopbackProxyAddr: n.loopbackProxyAddr,
		TailnetIPs:        append([]string(nil), n.tailnetIPs...),
		MagicDNSName:      n.magicDNSName,
		Capabilities:      cloneCapabilities(n.capabilities),
		PeerCount:         len(n.peers),
		OnlinePeerCount:   onlinePeers,
	}
}

func (n *TsnetNode) watchIPNLoop(ctx context.Context, lc *local.Client) {
	defer n.wg.Done()

	for {
		if ctx.Err() != nil {
			return
		}
		watcher, err := lc.WatchIPNBus(ctx, ipn.NotifyInitialState|ipn.NotifyInitialStatus)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(1 * time.Second):
				continue
			}
		}

		for {
			notify, err := watcher.Next()
			if err != nil {
				_ = watcher.Close()
				break
			}
			if notify.InitialStatus != nil {
				n.applyIPNStatus(notify.InitialStatus)
			}
			if notify.BrowseToURL != nil && strings.TrimSpace(*notify.BrowseToURL) != "" {
				url := strings.TrimSpace(*notify.BrowseToURL)
				n.mu.Lock()
				n.authURL = url
				if n.backendState == "" || n.backendState == "Starting" || n.backendState == "NoState" {
					n.backendState = "NeedsLogin"
				}
				n.mu.Unlock()
				if n.cfg.Logger != nil {
					n.cfg.Logger.Info("tailscale SSO login required — open URL in browser or use the Host Dashboard", "auth_url", url)
				}
			}
			if notify.State != nil {
				stateStr := notify.State.String()
				n.mu.Lock()
				n.backendState = stateStr
				if stateStr == "Running" {
					n.authURL = ""
				}
				n.mu.Unlock()
				if stateStr == "Running" {
					statusCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
					if st, err := lc.Status(statusCtx); err == nil && st != nil {
						n.applyIPNStatus(st)
					}
					cancel()
				}
			}
			if notify.LoginFinished != nil {
				n.mu.Lock()
				n.authURL = ""
				n.mu.Unlock()
			}
		}
	}
}

func (n *TsnetNode) refreshStatusLoop(ctx context.Context, lc *local.Client) {
	defer n.wg.Done()

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			st, err := lc.Status(reqCtx)
			cancel()
			if err == nil && st != nil {
				n.applyIPNStatus(st)
			}
		}
	}
}

func (n *TsnetNode) applyIPNStatus(st *ipnstate.Status) {
	if st == nil {
		return
	}
	caps := ExtractCapabilities(st)
	peers := ExtractPeers(st)

	ips := make([]string, 0, len(st.TailscaleIPs))
	for _, ip := range st.TailscaleIPs {
		ips = append(ips, ip.String())
	}

	var magicDNS, tailnetName, selfLogin, selfDisplay, selfDeviceID string
	if st.CurrentTailnet != nil {
		tailnetName = st.CurrentTailnet.Name
	}
	if st.Self != nil {
		magicDNS = strings.TrimSuffix(st.Self.DNSName, ".")
		selfDeviceID = string(st.Self.ID)
		if profile, ok := st.User[st.Self.UserID]; ok {
			selfLogin = profile.LoginName
			selfDisplay = profile.DisplayName
		}
	}

	var becameReady bool
	n.mu.Lock()
	if st.BackendState != "" {
		n.backendState = st.BackendState
	}
	if st.AuthURL != "" {
		n.authURL = st.AuthURL
	} else if st.BackendState == "Running" {
		n.authURL = ""
	}
	n.tailnetName = tailnetName
	n.selfLogin = selfLogin
	n.selfDisplayName = selfDisplay
	n.selfDeviceID = selfDeviceID
	n.magicDNSName = magicDNS
	n.tailnetIPs = ips
	n.capabilities = caps
	n.peers = peers
	if st.BackendState == "Running" {
		n.readyOnce.Do(func() {
			close(n.readyCh)
			becameReady = true
		})
	}
	n.mu.Unlock()

	if becameReady && n.cfg.OnReady != nil {
		go n.cfg.OnReady(n.Status())
	}
}

func ExtractCapabilities(st *ipnstate.Status) Capabilities {
	if st == nil {
		return Capabilities{}
	}
	magicDNS := st.CurrentTailnet != nil && st.CurrentTailnet.MagicDNSEnabled

	certDomains := make([]string, 0, len(st.CertDomains))
	for _, d := range st.CertDomains {
		if trimmed := strings.TrimSuffix(strings.TrimSpace(d), "."); trimmed != "" {
			certDomains = append(certDomains, trimmed)
		}
	}
	sort.Strings(certDomains)

	httpsEnabled := len(certDomains) > 0 || (st.Self != nil && st.Self.HasCap(nodecap.HTTPS))
	funnelCapable := st.Self != nil && st.Self.HasCap(nodecap.Funnel)

	var warnings []string
	if st.BackendState == "Running" {
		if !magicDNS {
			warnings = append(warnings, "MagicDNS is disabled on this tailnet; enable MagicDNS in Tailscale Admin -> DNS for automatic HTTPS and Guest Funnel.")
		}
		if !httpsEnabled {
			warnings = append(warnings, "HTTPS certificates are disabled on this tailnet; enable HTTPS in Tailscale Admin -> DNS to use ListenTLS and Guest Funnel.")
		}
		if !funnelCapable {
			warnings = append(warnings, "Tailscale Funnel is not granted to this node by tailnet ACLs (nodeAttr \"funnel\"); Private Tailnet mode works, while Guest Browser Funnel requires the funnel ACL attribute.")
		}
	}
	for _, h := range st.Health {
		if trimmed := strings.TrimSpace(h); trimmed != "" && len(warnings) < 8 {
			warnings = append(warnings, trimmed)
		}
	}

	return Capabilities{
		MagicDNSEnabled: magicDNS,
		HTTPSEnabled:    httpsEnabled,
		FunnelCapable:   funnelCapable,
		CertDomains:     certDomains,
		Warnings:        warnings,
	}
}

// Tailscale control-plane netmaps include synthetic Funnel ingress and Mullvad exit peers (ShareeNode, funnel-ingress-node, *.mullvad.ts.net) that are not real user devices.
func isHiddenInfrastructurePeer(p *ipnstate.PeerStatus, login string) bool {
	if p == nil {
		return true
	}
	if p.ShareeNode {
		return true
	}
	dnsLower := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(p.DNSName), "."))
	hostLower := strings.ToLower(strings.TrimSpace(p.HostName))
	loginLower := strings.ToLower(strings.TrimSpace(login))

	if strings.HasSuffix(dnsLower, ".mullvad.ts.net") {
		return true
	}
	if strings.HasPrefix(hostLower, "funnel-ingress-node") || strings.Contains(dnsLower, "funnel-ingress-node") {
		return true
	}
	if loginLower == "services@tailscale.com" || loginLower == "funnel-ingress@tailscale.com" {
		return true
	}
	return false
}

func ExtractPeers(st *ipnstate.Status) []PeerInfo {
	if st == nil || len(st.Peer) == 0 {
		return []PeerInfo{}
	}

	out := make([]PeerInfo, 0, len(st.Peer))
	for _, p := range st.Peer {
		if p == nil {
			continue
		}
		var login, display string
		if profile, ok := st.User[p.UserID]; ok {
			login = profile.LoginName
			display = profile.DisplayName
		}
		if isHiddenInfrastructurePeer(p, login) {
			continue
		}
		ips := make([]string, 0, len(p.TailscaleIPs))
		for _, ip := range p.TailscaleIPs {
			ips = append(ips, ip.String())
		}
		var tags []string
		if p.Tags != nil && p.Tags.Len() > 0 {
			tags = make([]string, 0, p.Tags.Len())
			for i := 0; i < p.Tags.Len(); i++ {
				tags = append(tags, p.Tags.At(i))
			}
		}

		out = append(out, PeerInfo{
			ID:          string(p.ID),
			HostName:    p.HostName,
			DNSName:     strings.TrimSuffix(p.DNSName, "."),
			OS:          p.OS,
			LoginName:   login,
			DisplayName: display,
			TailnetIPs:  ips,
			Tags:        tags,
			Online:      p.Online,
			Active:      p.Active,
			DirectAddr:  p.CurAddr,
			Relay:       p.Relay,
			LastSeen:    p.LastSeen,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		li := strings.ToLower(out[i].DNSName + out[i].HostName)
		lj := strings.ToLower(out[j].DNSName + out[j].HostName)
		return li < lj
	})
	return out
}

// Tailscale reports every tagged node, and every Funnel ingress node that
// forwards a public visitor, under this one shared login, so it identifies no one.
const taggedDevicesLogin = "tagged-devices"

func ExtractWhoIs(resp *apitype.WhoIsResponse) WhoIsIdentity {
	if resp == nil {
		return WhoIsIdentity{}
	}
	var id WhoIsIdentity
	if resp.Node != nil {
		id.NodeStableID = string(resp.Node.StableID)
		id.NodeName = resp.Node.ComputedName
		if id.NodeName == "" {
			id.NodeName = strings.TrimSuffix(resp.Node.Name, ".")
		}
		for _, pfx := range resp.Node.Addresses {
			id.TailnetIPs = append(id.TailnetIPs, pfx.Addr().String())
		}
		if len(resp.Node.Tags) > 0 {
			id.Tags = append([]string(nil), resp.Node.Tags...)
			id.IsTagged = true
		}
	}
	if resp.UserProfile != nil && !id.IsTagged && resp.UserProfile.LoginName != taggedDevicesLogin {
		id.LoginName = resp.UserProfile.LoginName
		id.DisplayName = resp.UserProfile.DisplayName
	}
	return id
}

func buildFunnelURL(magicDNSName, addr string) string {
	host := strings.TrimSuffix(strings.TrimSpace(magicDNSName), ".")
	if host == "" {
		return ""
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" || port == "443" {
		return "https://" + host
	}
	return fmt.Sprintf("https://%s:%s", host, port)
}

func cloneCapabilities(c Capabilities) Capabilities {
	return Capabilities{
		MagicDNSEnabled: c.MagicDNSEnabled,
		HTTPSEnabled:    c.HTTPSEnabled,
		FunnelCapable:   c.FunnelCapable,
		CertDomains:     append([]string(nil), c.CertDomains...),
		Warnings:        append([]string(nil), c.Warnings...),
	}
}
