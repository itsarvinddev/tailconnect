package signaling

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/itsarvinddev/tailassist/internal/tailnet"
)

var (
	proxyTailscaleCGNAT = netip.MustParsePrefix("100.64.0.0/10")
	proxyTailscaleULA   = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	proxyLinkLocalV4    = netip.MustParsePrefix("169.254.0.0/16")
	proxyLinkLocalV6    = netip.MustParsePrefix("fe80::/10")
)

func isLoopbackCaller(r *http.Request) bool {
	ip := net.ParseIP(remoteHost(r.RemoteAddr))
	return ip != nil && ip.IsLoopback()
}

// validateRemoteTarget parses and validates target host[:port] for the local
// Desktop App's same-origin App-to-App proxy, blocking SSRF toward cloud
// metadata / link-local endpoints and malformed host strings.
func validateRemoteTarget(scheme, target string) (cleanScheme, cleanHost, hostOnly string, err error) {
	cleanScheme = strings.ToLower(strings.TrimSpace(scheme))
	if cleanScheme != "http" && cleanScheme != "https" {
		return "", "", "", errors.New("scheme must be http or https")
	}
	cleanHost = strings.TrimSpace(target)
	if cleanHost == "" || strings.ContainsAny(cleanHost, "/\\@? #") {
		return "", "", "", errors.New("invalid remote host")
	}
	hostOnly = cleanHost
	if h, portStr, splitErr := net.SplitHostPort(cleanHost); splitErr == nil {
		hostOnly = h
		if portStr == "" {
			return "", "", "", errors.New("invalid remote port")
		}
	} else if strings.HasPrefix(cleanHost, "[") && strings.HasSuffix(cleanHost, "]") {
		hostOnly = strings.Trim(cleanHost, "[]")
	}
	hostOnly = strings.TrimSuffix(strings.TrimSpace(hostOnly), ".")
	if hostOnly == "" {
		return "", "", "", errors.New("empty remote host")
	}
	if addr, parseErr := netip.ParseAddr(hostOnly); parseErr == nil {
		if proxyLinkLocalV4.Contains(addr) || proxyLinkLocalV6.Contains(addr) || addr.IsUnspecified() {
			return "", "", "", errors.New("link-local and unspecified addresses are blocked")
		}
	}
	return cleanScheme, cleanHost, hostOnly, nil
}

func isFunnelPort(targetHost string) bool {
	_, port, err := net.SplitHostPort(targetHost)
	return err == nil && (port == "8443" || port == "10000")
}

func ownTailnetDomainSuffix(magicDNSName string) string {
	clean := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(magicDNSName), "."))
	if !strings.HasSuffix(clean, ".ts.net") {
		return ""
	}
	dot := strings.IndexByte(clean, '.')
	if dot <= 0 || dot+1 >= len(clean) {
		return ""
	}
	return clean[dot:] // e.g. ".tailabc123.ts.net"
}

// shouldDialViaTsnet reports whether targetHost/hostOnly should be dialed
// through the embedded tsnet node (enabling App-to-App over private WireGuard
// even without system Tailscale or OS MagicDNS).
//
// Cross-account Funnel URLs (explicit Funnel ports :8443/:10000, or foreign
// *.ts.net domains not present in our own tailnet or shared Peers list) return
// false so they dial cleanly over public HTTPS instead of failing inside the
// local private tsnet dialer.
func (s *Server) shouldDialViaTsnet(ctx context.Context, targetHost, hostOnly string) (useTsnet bool, dialIP string, tlsServerName string) {
	if isFunnelPort(targetHost) {
		return false, "", ""
	}
	if s.node == nil {
		return false, "", ""
	}
	st := s.node.Status()
	if !st.Ready || st.Mode != "tailnet" {
		return false, "", ""
	}
	if addr, err := netip.ParseAddr(hostOnly); err == nil {
		if proxyTailscaleCGNAT.Contains(addr) || proxyTailscaleULA.Contains(addr) {
			return true, hostOnly, ""
		}
		return false, "", ""
	}
	lower := strings.ToLower(hostOnly)
	if peers, err := s.node.Peers(ctx); err == nil {
		for _, peer := range peers {
			if len(peer.TailnetIPs) == 0 {
				continue
			}
			dns := strings.ToLower(strings.TrimSuffix(peer.DNSName, "."))
			hn := strings.ToLower(strings.TrimSpace(peer.HostName))
			if dns == lower || hn == lower {
				return true, peer.TailnetIPs[0], strings.TrimSuffix(peer.DNSName, ".")
			}
		}
	}
	// Only route unresolved *.ts.net hosts through private tsnet when they
	// belong to our own tailnet domain (e.g. ".tailabc123.ts.net"); foreign
	// tailnets' *.ts.net hostnames are public Funnel endpoints dialed via HTTPS.
	if suffix := ownTailnetDomainSuffix(st.MagicDNSName); suffix != "" && strings.HasSuffix(lower, suffix) {
		return true, hostOnly, hostOnly
	}
	return false, "", ""
}

func (s *Server) shouldUseTsnetPlainFallback(hostOnly string) bool {
	key := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(hostOnly), "."))
	if key == "" {
		return false
	}
	s.remotePlainMu.RLock()
	until, ok := s.remotePlainUntil[key]
	s.remotePlainMu.RUnlock()
	return ok && time.Now().Before(until)
}

func (s *Server) markTsnetPlainFallback(hostOnly string, ttl time.Duration) {
	key := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(hostOnly), "."))
	if key == "" {
		return
	}
	s.remotePlainMu.Lock()
	if s.remotePlainUntil == nil {
		s.remotePlainUntil = make(map[string]time.Time)
	}
	s.remotePlainUntil[key] = time.Now().Add(ttl)
	s.remotePlainMu.Unlock()
}

type countingReadCloser struct {
	rc    io.ReadCloser
	reads atomic.Int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	if n > 0 {
		c.reads.Add(int64(n))
	}
	return n, err
}

func (c *countingReadCloser) Close() error {
	return c.rc.Close()
}

// tsnetFallbackRoundTripper wraps an *http.Transport for WireGuard-encrypted
// embedded tsnet peers. If HTTPS (:443) fails during dial/TLS handshake (for
// example, while a newly started peer is still provisioning its first Let's
// Encrypt certificate or when tailnet HTTPS certs are disabled), it falls back
// transparently to plain HTTP (:80) over the SAME WireGuard-encrypted tsnet
// tunnel. Public non-tsnet HTTPS URLs never use this wrapper.
type tsnetFallbackRoundTripper struct {
	server   *Server
	hostOnly string
	base     *http.Transport
}

func rewriteRequestToPlainWireGuard(req *http.Request) *http.Request {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = "http"
	if h, port, err := net.SplitHostPort(clone.URL.Host); err == nil && port == "443" {
		clone.URL.Host = h
	}
	if h, port, err := net.SplitHostPort(clone.Host); err == nil && port == "443" {
		clone.Host = h
	}
	if origin := clone.Header.Get("Origin"); strings.HasPrefix(origin, "https://") {
		clone.Header.Set("Origin", "http://"+strings.TrimPrefix(origin, "https://"))
	}
	return clone
}

func canFallbackPortToPlain(host string) bool {
	_, port, err := net.SplitHostPort(host)
	return err != nil || port == "" || port == "443"
}

func (rt *tsnetFallbackRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || !canFallbackPortToPlain(req.URL.Host) {
		return rt.base.RoundTrip(req)
	}
	if rt.server.shouldUseTsnetPlainFallback(rt.hostOnly) {
		return rt.base.RoundTrip(rewriteRequestToPlainWireGuard(req))
	}

	var counter *countingReadCloser
	attemptReq := req
	if req.Body != nil && req.Body != http.NoBody {
		counter = &countingReadCloser{rc: req.Body}
		attemptReq = req.Clone(req.Context())
		attemptReq.Body = counter
	}

	resp, err := rt.base.RoundTrip(attemptReq)
	if err == nil {
		return resp, nil
	}
	if req.Context().Err() != nil {
		return nil, err
	}
	// Only retry over WireGuard :80 when the failure occurred before any request
	// body bytes were sent (i.e. dial or TLS handshake failure such as ACME EOF).
	if counter != nil && counter.reads.Load() > 0 {
		return nil, err
	}

	fallbackReq := rewriteRequestToPlainWireGuard(req)
	fallbackResp, fallbackErr := rt.base.RoundTrip(fallbackReq)
	if fallbackErr == nil {
		rt.server.markTsnetPlainFallback(rt.hostOnly, 30*time.Second)
		return fallbackResp, nil
	}
	return nil, err
}

func (s *Server) remoteProxyTransport(ctx context.Context, targetHost, hostOnly string) (*http.Transport, bool) {
	useTsnet, dialIP, tlsServerName := s.shouldDialViaTsnet(ctx, targetHost, hostOnly)
	baseDialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}

	tr := &http.Transport{
		ForceAttemptHTTP2:     false, // Keep HTTP/1.1 cleanly compatible with WebSocket Upgrade.
		MaxIdleConns:          16,
		IdleConnTimeout:       45 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}

	if useTsnet {
		tr.DialContext = func(dCtx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				port = "80"
			}
			target := dialIP
			if target == "" {
				target = hostOnly
			}
			return s.node.DialContext(dCtx, network, net.JoinHostPort(target, port))
		}
		tr.DialTLSContext = func(dCtx context.Context, _, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				port = "443"
			}
			target := dialIP
			if target == "" {
				target = hostOnly
			}
			serverName := tlsServerName
			if serverName == "" && net.ParseIP(hostOnly) == nil {
				serverName = hostOnly
			}
			return tailnet.DialPeerTLS(dCtx, s.node, target, serverName, port, &tls.Config{
				MinVersion: tls.VersionTLS12,
			})
		}
	} else {
		tr.DialContext = baseDialer.DialContext
	}
	return tr, useTsnet
}

// handleRemoteProxy implements the loopback-only same-origin App-to-App bridge:
//
//	/api/remote/{scheme}/{target}/api/{rest...}
//
// It proxies both HTTP REST calls and WebSocket upgrades (Go stdlib
// ReverseProxy natively handles 101 Switching Protocols) to a remote TailAssist
// host, dialing directly via embedded tsnet when targeting a tailnet peer so
// Desktop App <-> Desktop App works even without system Tailscale or DNS.
func (s *Server) handleRemoteProxy(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) {
		writeError(w, http.StatusForbidden, "loopback_only", "remote peer proxy is restricted to the local Desktop App")
		return
	}

	scheme, targetHost, hostOnly, err := validateRemoteTarget(r.PathValue("scheme"), r.PathValue("target"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_remote_target", err.Error())
		return
	}
	rest := strings.TrimPrefix(r.PathValue("rest"), "/")
	if !strings.HasPrefix(rest, "api/") && rest != "api" {
		writeError(w, http.StatusForbidden, "remote_path_restricted", "remote proxy only forwards TailAssist /api/ endpoints")
		return
	}

	targetURL := &url.URL{
		Scheme: scheme,
		Host:   targetHost,
	}
	baseTransport, useTsnet := s.remoteProxyTransport(r.Context(), targetHost, hostOnly)
	defer baseTransport.CloseIdleConnections()

	var rt http.RoundTripper = baseTransport
	if useTsnet && scheme == "https" {
		rt = &tsnetFallbackRoundTripper{
			server:   s,
			hostOnly: hostOnly,
			base:     baseTransport,
		}
	}

	proxy := httputil.NewSingleHostReverseProxy(targetURL)
	proxy.Transport = rt
	proxy.FlushInterval = -1 // Immediate flush for SSE/streaming chunks & WebSocket frames.
	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		origDirector(req)
		req.URL.Path = "/" + rest
		req.URL.RawPath = ""
		req.Host = targetHost
		// Clear local Origin so remote host/WebSocket Origin checks see the remote origin.
		if req.Header.Get("Origin") != "" {
			req.Header.Set("Origin", fmt.Sprintf("%s://%s", scheme, targetHost))
		}
	}
	proxy.ErrorHandler = func(rw http.ResponseWriter, _ *http.Request, proxyErr error) {
		writeError(rw, http.StatusBadGateway, "remote_unreachable", fmt.Sprintf("unable to reach %s://%s: %v", scheme, targetHost, proxyErr))
	}

	proxy.ServeHTTP(w, r)
}

type remoteProbeResponse struct {
	Reachable   bool           `json:"reachable"`
	Scheme      string         `json:"scheme"`
	Target      string         `json:"target"`
	ProxyPrefix string         `json:"proxy_prefix"`
	Health      map[string]any `json:"health,omitempty"`
	Error       string         `json:"error,omitempty"`
}

// handleRemoteProbe checks reachability of a remote TailAssist host from the
// local Desktop App (trying HTTPS first, then falling back to HTTP :80 for
// Tailscale direct-IP peers) and returns the ready-to-use /api/remote/... prefix.
func (s *Server) handleRemoteProbe(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) {
		writeError(w, http.StatusForbidden, "loopback_only", "remote probe is restricted to the local Desktop App")
		return
	}

	raw := strings.TrimSpace(r.URL.Query().Get("target"))
	if raw == "" {
		writeError(w, http.StatusBadRequest, "missing_target", "target query parameter is required")
		return
	}

	type candidate struct {
		scheme string
		host   string
	}
	var candidates []candidate

	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			writeError(w, http.StatusBadRequest, "invalid_target", "invalid remote target URL")
			return
		}
		candidates = append(candidates, candidate{scheme: u.Scheme, host: u.Host})
		// For private WireGuard tailnet peers, allow HTTP :80 fallback if HTTPS :443
		// is still provisioning its first Let's Encrypt certificate or disabled.
		if strings.EqualFold(u.Scheme, "https") && canFallbackPortToPlain(u.Host) {
			_, _, hostOnly, vErr := validateRemoteTarget(u.Scheme, u.Host)
			if vErr == nil {
				if useTsnet, _, _ := s.shouldDialViaTsnet(r.Context(), u.Host, hostOnly); useTsnet {
					plainHost := u.Host
					if h, port, sErr := net.SplitHostPort(u.Host); sErr == nil && port == "443" {
						plainHost = h
					}
					candidates = append(candidates, candidate{scheme: "http", host: plainHost})
				} else if strings.HasSuffix(strings.ToLower(hostOnly), ".ts.net") {
					// Cross-account Funnel hosts default to :8443 if :443 isn't bound.
					candidates = append(candidates, candidate{scheme: "https", host: net.JoinHostPort(hostOnly, "8443")})
				}
			}
		}
	} else {
		// Bare hostname or IP[:port]: prefer HTTPS for TLS/Funnel ports or bare hostnames.
		if _, port, err := net.SplitHostPort(raw); err == nil && port != "" {
			if port == "443" || port == "8443" || port == "10000" {
				candidates = append(candidates, candidate{"https", raw})
				if port == "443" {
					candidates = append(candidates, candidate{"http", raw})
				}
			} else {
				candidates = append(candidates, candidate{"http", raw}, candidate{"https", raw})
			}
		} else if ip := net.ParseIP(strings.Trim(raw, "[]")); ip != nil {
			candidates = append(candidates, candidate{"http", raw}, candidate{"https", raw})
		} else {
			candidates = append(candidates, candidate{"https", raw})
			_, _, hostOnly, vErr := validateRemoteTarget("https", raw)
			useTsnet := false
			if vErr == nil {
				useTsnet, _, _ = s.shouldDialViaTsnet(r.Context(), raw, hostOnly)
			}
			if useTsnet {
				candidates = append(candidates, candidate{"http", raw})
			} else if strings.HasSuffix(strings.ToLower(raw), ".ts.net") {
				// Foreign tailnet Funnel host pasted without :8443.
				candidates = append(candidates, candidate{"https", net.JoinHostPort(strings.TrimSuffix(raw, "."), "8443")})
			} else {
				candidates = append(candidates, candidate{"http", raw})
			}
		}
	}

	var lastErr string
	for _, c := range candidates {
		scheme, targetHost, hostOnly, err := validateRemoteTarget(c.scheme, c.host)
		if err != nil {
			lastErr = err.Error()
			continue
		}
		probeCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		tr, _ := s.remoteProxyTransport(probeCtx, targetHost, hostOnly)
		client := &http.Client{Transport: tr, Timeout: 5 * time.Second}
		req, reqErr := http.NewRequestWithContext(probeCtx, http.MethodGet, fmt.Sprintf("%s://%s/api/health", scheme, targetHost), nil)
		if reqErr != nil {
			cancel()
			tr.CloseIdleConnections()
			lastErr = reqErr.Error()
			continue
		}
		resp, doErr := client.Do(req)
		if doErr != nil {
			cancel()
			tr.CloseIdleConnections()
			lastErr = doErr.Error()
			continue
		}
		var health map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&health)
		_ = resp.Body.Close()
		cancel()
		tr.CloseIdleConnections()

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			writeJSON(w, http.StatusOK, remoteProbeResponse{
				Reachable:   true,
				Scheme:      scheme,
				Target:      targetHost,
				ProxyPrefix: fmt.Sprintf("/api/remote/%s/%s", scheme, targetHost),
				Health:      health,
			})
			return
		}
		lastErr = fmt.Sprintf("HTTP %d from %s://%s", resp.StatusCode, scheme, targetHost)
	}

	writeJSON(w, http.StatusOK, remoteProbeResponse{
		Reachable: false,
		Target:    raw,
		Error:     lastErr,
	})
}
