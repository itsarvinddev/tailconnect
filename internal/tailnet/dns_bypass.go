package tailnet

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/localowner"
)

// DialPeerTLS dials a remote TailConnect peer directly by Tailscale IP over
// node.DialContext while setting TLS ServerName to the peer's MagicDNS FQDN.
// This completely bypasses broken OS DNS stub resolvers (e.g. NextDNS or
// Pi-hole hijacking *.ts.net lookups) without disabling TLS verification.
func DialPeerTLS(
	ctx context.Context,
	node Node,
	peerIP string,
	magicDNSFQDN string,
	port string,
	tlsCfg *tls.Config,
) (*tls.Conn, error) {
	if node == nil {
		return nil, ErrNodeNotReady
	}
	peerIP = strings.TrimSpace(peerIP)
	if peerIP == "" {
		return nil, errors.New("peer IP is required for direct-IP dialing")
	}
	if port == "" {
		port = "443"
	}

	rawConn, err := node.DialContext(ctx, "tcp", net.JoinHostPort(peerIP, port))
	if err != nil {
		return nil, fmt.Errorf("dial peer %s:%s via tailnet: %w", peerIP, port, err)
	}

	var cfg *tls.Config
	if tlsCfg != nil {
		cfg = tlsCfg.Clone()
	} else {
		cfg = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	if cfg.MinVersion == 0 {
		cfg.MinVersion = tls.VersionTLS12
	}
	fqdn := strings.TrimSuffix(strings.TrimSpace(magicDNSFQDN), ".")
	if fqdn != "" {
		cfg.ServerName = fqdn
	}

	tlsConn := tls.Client(rawConn, cfg)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("tls handshake with %s (%s): %w", peerIP, cfg.ServerName, err)
	}
	return tlsConn, nil
}

// LoopbackProxy runs a local 127.0.0.1 HTTP reverse proxy that routes requests
// to TailConnect peers via node.DialContext and direct Tailscale IP lookup from
// the embedded node's peer table, bypassing broken OS DNS resolvers.
//
// Usage: requests to http://127.0.0.1:<port>/peer/<magic-dns-or-ip>/<path>
// are forwarded directly over the embedded tailnet transport.
type LoopbackProxy struct {
	node   Node
	addr   string
	scheme string
	tlsCfg *tls.Config

	mu       sync.Mutex
	listener net.Listener
	server   *http.Server
}

// NewLoopbackProxy constructs a DNS-bypassing local loopback proxy.
func NewLoopbackProxy(node Node, cfg LoopbackProxyConfig) *LoopbackProxy {
	listenAddr := strings.TrimSpace(cfg.ListenAddr)
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	return &LoopbackProxy{
		node:   node,
		addr:   listenAddr,
		scheme: "https",
	}
}

// Start binds the 127.0.0.1 listener and starts serving peer proxy requests.
func (p *LoopbackProxy) Start() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.listener != nil {
		return p.listener.Addr().String(), nil
	}

	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		return "", fmt.Errorf("loopback proxy listen %s: %w", p.addr, err)
	}

	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return p.dialResolvingPeer(ctx, network, addr)
		},
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				host = addr
				port = "443"
			}
			dialIP, serverName := p.resolvePeerTarget(ctx, host)
			return DialPeerTLS(ctx, p.node, dialIP, serverName, port, p.tlsCfg)
		},
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/peer/", p.handlePeerProxy(transport))
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","proxy":"loopback-dns-bypass"}`))
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		// This proxy speaks to peers as the owner's tailnet node, so only the
		// account running TailConnect may use it (see handlePeerProxy).
		ConnContext: localowner.ConnContext(nil),
	}
	p.listener = ln
	p.server = srv

	go func() {
		_ = srv.Serve(ln)
	}()
	return ln.Addr().String(), nil
}

// Addr returns the bound loopback listen address or empty string if stopped.
func (p *LoopbackProxy) Addr() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.listener == nil {
		return ""
	}
	return p.listener.Addr().String()
}

// Close shuts down the loopback proxy listener gracefully.
func (p *LoopbackProxy) Close(ctx context.Context) error {
	p.mu.Lock()
	srv := p.server
	p.server = nil
	p.listener = nil
	p.mu.Unlock()

	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

func (p *LoopbackProxy) handlePeerProxy(transport *http.Transport) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !localowner.Verified(r) {
			http.Error(w, "this proxy is only available to the account running TailConnect", http.StatusForbidden)
			return
		}
		// Path format: /peer/<host[:port]>/<rest...>
		trimmed := strings.TrimPrefix(r.URL.Path, "/peer/")
		targetHost, restPath, hasSlash := strings.Cut(trimmed, "/")
		targetHost = strings.TrimSpace(targetHost)
		if targetHost == "" {
			http.Error(w, "missing peer target host", http.StatusBadRequest)
			return
		}
		hostOnly := targetHost
		if h, _, splitErr := net.SplitHostPort(targetHost); splitErr == nil {
			hostOnly = h
		}
		if !p.isAllowedPeerTarget(r.Context(), hostOnly) {
			http.Error(w, "target host is not a known tailnet peer", http.StatusForbidden)
			return
		}
		if !hasSlash {
			restPath = ""
		}

		targetURL := &url.URL{
			Scheme: p.scheme,
			Host:   targetHost,
		}
		proxy := httputil.NewSingleHostReverseProxy(targetURL)
		proxy.Transport = transport
		origDirector := proxy.Director
		proxy.Director = func(req *http.Request) {
			origDirector(req)
			req.URL.Path = "/" + restPath
			req.Host = targetHost
		}
		proxy.ServeHTTP(w, r)
	}
}

func (p *LoopbackProxy) dialResolvingPeer(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return p.node.DialContext(ctx, network, addr)
	}
	dialIP, _ := p.resolvePeerTarget(ctx, host)
	return p.node.DialContext(ctx, network, net.JoinHostPort(dialIP, port))
}

// resolvePeerTarget maps a peer's MagicDNS FQDN or hostname to its direct
// Tailscale IP using the embedded node's peer table so OS DNS is never queried.
func (p *LoopbackProxy) resolvePeerTarget(ctx context.Context, host string) (dialIP string, serverName string) {
	clean := strings.TrimSuffix(strings.TrimSpace(host), ".")
	if ip := net.ParseIP(clean); ip != nil {
		return clean, ""
	}
	peers, err := p.node.Peers(ctx)
	if err == nil {
		lower := strings.ToLower(clean)
		for _, peer := range peers {
			if len(peer.TailnetIPs) == 0 {
				continue
			}
			if strings.ToLower(peer.DNSName) == lower || strings.ToLower(peer.HostName) == lower {
				return peer.TailnetIPs[0], peer.DNSName
			}
		}
	}
	return clean, clean
}

var (
	tailscaleCGNAT = netip.MustParsePrefix("100.64.0.0/10")
	tailscaleULA   = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

// isAllowedPeerTarget prevents SSRF through LoopbackProxy by permitting only
// targets present in the embedded node's peer table or inside Tailscale IP space.
func (p *LoopbackProxy) isAllowedPeerTarget(ctx context.Context, host string) bool {
	clean := strings.TrimSuffix(strings.TrimSpace(host), ".")
	if clean == "" {
		return false
	}
	if addr, err := netip.ParseAddr(clean); err == nil {
		if tailscaleCGNAT.Contains(addr) || tailscaleULA.Contains(addr) {
			return true
		}
	}
	peers, err := p.node.Peers(ctx)
	if err != nil {
		return false
	}
	lower := strings.ToLower(clean)
	for _, peer := range peers {
		if strings.ToLower(peer.DNSName) == lower || strings.ToLower(peer.HostName) == lower {
			return true
		}
		for _, ip := range peer.TailnetIPs {
			if ip == clean {
				return true
			}
		}
	}
	return false
}
