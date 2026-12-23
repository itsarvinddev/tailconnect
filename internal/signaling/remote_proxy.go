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
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

const (
	maxPooledRemoteTransports = 32
	remoteProxyIOBufferBytes  = 256 * 1024
	funnelTURNPort            = "10000"
	funnelHTTPSPort           = "8443"
	httpsDefaultPort          = "443"
)

var (
	proxyTailscaleCGNAT = netip.MustParsePrefix("100.64.0.0/10")
	proxyTailscaleULA   = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	proxyLinkLocalV4    = netip.MustParsePrefix("169.254.0.0/16")
	proxyLinkLocalV6    = netip.MustParsePrefix("fe80::/10")
)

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
		if addr.Zone() != "" {
			return "", "", "", errors.New("IPv6 zone identifiers are not allowed")
		}
		addr = addr.Unmap()
		if proxyLinkLocalV4.Contains(addr) || proxyLinkLocalV6.Contains(addr) || addr.IsUnspecified() || addr.IsMulticast() {
			return "", "", "", errors.New("link-local, multicast, and unspecified addresses are blocked")
		}
	}
	return cleanScheme, cleanHost, hostOnly, nil
}

func formatHostWithoutPort(host string) string {
	trimmed := strings.Trim(strings.TrimSpace(host), "[]")
	if strings.Contains(trimmed, ":") {
		return "[" + trimmed + "]"
	}
	return trimmed
}

func isLoopbackHostname(host string) bool {
	clean := strings.ToLower(strings.TrimSuffix(strings.Trim(strings.TrimSpace(host), "[]"), "."))
	if clean == "localhost" || strings.HasSuffix(clean, ".localhost") {
		return true
	}
	if addr, err := netip.ParseAddr(clean); err == nil {
		return addr.Unmap().IsLoopback()
	}
	return false
}

func isSelfProxyTarget(targetHost, targetHostOnly, requestHost string) bool {
	if !isLoopbackHostname(targetHostOnly) {
		return false
	}
	_, targetPort, err := net.SplitHostPort(targetHost)
	if err != nil {
		targetPort = ""
	}
	_, reqPort, err := net.SplitHostPort(strings.TrimSpace(requestHost))
	if err != nil {
		reqPort = ""
	}
	return targetPort == reqPort
}

func isBlockedRemoteProxyPath(cleanPath string) bool {
	switch cleanPath {
	case "/api/system/secure-desktop",
		"/api/system/update/apply",
		"/api/system/open-url",
		"/api/system/viewer-window",
		"/api/system/viewer-ticket",
		"/api/displays/driver/install",
		"/api/network/direct",
		"/api/network/tailcat",
		"/api/network/tailcat/connect":
		return true
	}
	return strings.HasPrefix(cleanPath, "/api/local/") ||
		cleanPath == "/api/local" ||
		strings.HasPrefix(cleanPath, "/api/remote/") ||
		cleanPath == "/api/remote" ||
		strings.HasPrefix(cleanPath, "/api/tailcat/proxy/") ||
		cleanPath == "/api/tailcat/proxy"
}

func isFunnelPort(targetHost string) bool {
	_, port, err := net.SplitHostPort(targetHost)
	return err == nil && (port == funnelHTTPSPort || port == funnelTURNPort)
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
	return clean[dot:]
}

func (s *Server) resolveTailnetPeer(ctx context.Context, hostOnly string) (isTailnet bool, dialIP string, tlsServerName string) {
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
	if suffix := ownTailnetDomainSuffix(st.MagicDNSName); suffix != "" && strings.HasSuffix(lower, suffix) {
		return true, hostOnly, hostOnly
	}
	return false, "", ""
}

func (s *Server) shouldDialViaTsnet(ctx context.Context, targetHost, hostOnly string) (useTsnet bool, dialIP string, tlsServerName string) {
	if _, port, err := net.SplitHostPort(targetHost); err == nil && port == funnelTURNPort {
		return false, "", ""
	}
	return s.resolveTailnetPeer(ctx, hostOnly)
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
	rc         io.ReadCloser
	readCalled atomic.Bool
	closeOnce  sync.Once
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	c.readCalled.Store(true)
	return c.rc.Read(p)
}

func (c *countingReadCloser) Close() error {
	if c.readCalled.Load() {
		return c.closeNow()
	}
	return nil
}

func (c *countingReadCloser) closeNow() error {
	var err error
	c.closeOnce.Do(func() {
		err = c.rc.Close()
	})
	return err
}

type tsnetFallbackRoundTripper struct {
	server   *Server
	hostOnly string
	base     *http.Transport
}

func rewriteRequestToPlainWireGuard(req *http.Request) *http.Request {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = "http"
	if h, port, err := net.SplitHostPort(clone.URL.Host); err == nil && port == httpsDefaultPort {
		clone.URL.Host = formatHostWithoutPort(h)
	}
	if h, port, err := net.SplitHostPort(clone.Host); err == nil && port == httpsDefaultPort {
		clone.Host = formatHostWithoutPort(h)
	}
	if strings.EqualFold(clone.Header.Get("Origin"), "https://"+req.Host) {
		clone.Header.Set("Origin", "http://"+clone.Host)
	}
	return clone
}

func canFallbackPortToPlain(host string) bool {
	_, port, err := net.SplitHostPort(host)
	return err != nil || port == "" || port == httpsDefaultPort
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
		if counter != nil {
			_ = counter.closeNow()
		}
		return resp, nil
	}
	if req.Context().Err() != nil {
		if counter != nil {
			_ = counter.closeNow()
		}
		return nil, err
	}
	if counter != nil && counter.readCalled.Load() {
		_ = counter.closeNow()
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

func isPublicRoutableIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	if proxyTailscaleCGNAT.Contains(addr) || proxyTailscaleULA.Contains(addr) || proxyLinkLocalV4.Contains(addr) || proxyLinkLocalV6.Contains(addr) {
		return false
	}
	return true
}

func isDNSNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "no such host") || strings.Contains(lower, "nxdomain")
}

type cachedFunnelIP struct {
	ip      string
	expires time.Time
}

var (
	tsnetAuthNSMu      sync.RWMutex
	tsnetAuthNSAddrs   []string
	tsnetAuthNSExpires time.Time
)

func (s *Server) getCachedFunnelIP(hostOnly string) string {
	key := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(hostOnly), "."))
	if key == "" {
		return ""
	}
	s.funnelIPMu.RLock()
	entry, ok := s.funnelIPCache[key]
	s.funnelIPMu.RUnlock()
	if !ok || time.Now().After(entry.expires) {
		return ""
	}
	return entry.ip
}

func (s *Server) setCachedFunnelIP(hostOnly, ip string, ttl time.Duration) {
	key := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(hostOnly), "."))
	if key == "" || ip == "" {
		return
	}
	s.funnelIPMu.Lock()
	if s.funnelIPCache == nil {
		s.funnelIPCache = make(map[string]cachedFunnelIP)
	}
	s.funnelIPCache[key] = cachedFunnelIP{ip: ip, expires: time.Now().Add(ttl)}
	s.funnelIPMu.Unlock()
}

func (s *Server) evictCachedFunnelIP(hostOnly string) {
	key := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(hostOnly), "."))
	if key == "" {
		return
	}
	s.funnelIPMu.Lock()
	delete(s.funnelIPCache, key)
	s.funnelIPMu.Unlock()
}

func selectPublicRoutableIP(ips []net.IPAddr) string {
	var fallbackV6 string
	for _, ipAddr := range ips {
		if !isPublicRoutableIP(ipAddr.IP) {
			continue
		}
		if v4 := ipAddr.IP.To4(); v4 != nil {
			return v4.String()
		}
		if fallbackV6 == "" {
			fallbackV6 = ipAddr.IP.String()
		}
	}
	return fallbackV6
}

func discoverTSNetAuthoritativeServers(ctx context.Context) []string {
	tsnetAuthNSMu.RLock()
	if len(tsnetAuthNSAddrs) > 0 && time.Now().Before(tsnetAuthNSExpires) {
		cached := append([]string(nil), tsnetAuthNSAddrs...)
		tsnetAuthNSMu.RUnlock()
		return cached
	}
	tsnetAuthNSMu.RUnlock()

	nsHosts := []string{
		"ns1.dnsimple.com",
		"ns2.dnsimple-edge.net",
		"ns3.dnsimple.com",
		"ns4.dnsimple-edge.org",
	}
	nsCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	if recs, err := net.DefaultResolver.LookupNS(nsCtx, "ts.net"); err == nil && len(recs) > 0 {
		discovered := make([]string, 0, len(recs))
		for _, rec := range recs {
			h := strings.TrimSuffix(strings.TrimSpace(rec.Host), ".")
			if h != "" {
				discovered = append(discovered, h)
			}
		}
		if len(discovered) > 0 {
			nsHosts = discovered
		}
	}
	cancel()

	seen := make(map[string]struct{}, 4)
	addrs := make([]string, 0, 4)
	for _, h := range nsHosts {
		ipCtx, ipCancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		ips, err := net.DefaultResolver.LookupIPAddr(ipCtx, h)
		ipCancel()
		if err != nil {
			continue
		}
		if ip := selectPublicRoutableIP(ips); ip != "" {
			ep := net.JoinHostPort(ip, "53")
			if _, dup := seen[ep]; !dup {
				seen[ep] = struct{}{}
				addrs = append(addrs, ep)
			}
		}
		if len(addrs) >= 2 {
			break
		}
	}

	if len(addrs) > 0 {
		tsnetAuthNSMu.Lock()
		tsnetAuthNSAddrs = append([]string(nil), addrs...)
		tsnetAuthNSExpires = time.Now().Add(10 * time.Minute)
		tsnetAuthNSMu.Unlock()
	}
	return addrs
}

// ts.net carries a 300s SOA negative-cache TTL, so query authoritative ts.net nameservers first to bypass stale recursive NXDOMAIN entries for newly enabled Funnel hosts.
func resolvePublicFunnelIP(ctx context.Context, hostOnly string) (string, error) {
	servers := make([]string, 0, 6)
	servers = append(servers, discoverTSNetAuthoritativeServers(ctx)...)
	servers = append(servers, "8.8.8.8:53", "1.1.1.1:53", "9.9.9.9:53")

	var lastErr error
	for _, dnsServer := range servers {
		r := &net.Resolver{
			PreferGo: true,
			Dial: func(dCtx context.Context, network, _ string) (net.Conn, error) {
				d := &net.Dialer{Timeout: 1500 * time.Millisecond}
				return d.DialContext(dCtx, network, dnsServer)
			},
		}
		lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		ips, err := r.LookupIPAddr(lookupCtx, hostOnly)
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		if ip := selectPublicRoutableIP(ips); ip != "" {
			return ip, nil
		}
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", fmt.Errorf("no public Funnel IP found for %s", hostOnly)
}

func formatRemoteDialError(scheme, targetHost, hostOnly string, useTsnet bool, dialErr error) string {
	if dialErr == nil {
		return ""
	}
	lowerHost := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(hostOnly), "."))
	isForeignTSNet := !useTsnet && strings.HasSuffix(lowerHost, ".ts.net")

	if isForeignTSNet && isDNSNotFoundError(dialErr) {
		return fmt.Sprintf(
			"Cannot reach %s — it belongs to a different Tailscale account and does not have Public Guest Funnel active yet (or shared with your account). Ask the host to enable Public Invite (Funnel) in TailConnect and wait a few seconds before retrying.",
			hostOnly,
		)
	}
	if isForeignTSNet {
		return fmt.Sprintf(
			"Could not connect to %s (%v). Make sure TailConnect is open on the host and Public Invite (Funnel) is enabled.",
			targetHost,
			dialErr,
		)
	}
	return fmt.Sprintf("unable to reach %s://%s: %v", scheme, targetHost, dialErr)
}

func (s *Server) closeRemoteProxyTransports() {
	s.remoteTransportsMu.Lock()
	transports := s.remoteTransports
	s.remoteTransports = nil
	s.remoteTransportsMu.Unlock()
	for _, tr := range transports {
		if tr != nil {
			tr.CloseIdleConnections()
		}
	}
}

func (s *Server) pooledRemoteProxyTransport(ctx context.Context, targetHost, hostOnly string) (*http.Transport, bool) {
	useTsnet, dialIP, tlsServerName := s.shouldDialViaTsnet(ctx, targetHost, hostOnly)
	key := fmt.Sprintf("%v|%s|%s|%s", useTsnet, strings.ToLower(targetHost), dialIP, tlsServerName)

	s.remoteTransportsMu.Lock()
	if s.remoteTransports != nil {
		if existing, ok := s.remoteTransports[key]; ok {
			s.remoteTransportsMu.Unlock()
			return existing, useTsnet
		}
	}
	s.remoteTransportsMu.Unlock()

	tr := s.newRemoteProxyTransport(useTsnet, dialIP, tlsServerName, hostOnly)

	s.remoteTransportsMu.Lock()
	if s.remoteTransports == nil {
		s.remoteTransports = make(map[string]*http.Transport)
	}
	if existing, ok := s.remoteTransports[key]; ok {
		s.remoteTransportsMu.Unlock()
		tr.CloseIdleConnections()
		return existing, useTsnet
	}
	if len(s.remoteTransports) >= maxPooledRemoteTransports {
		for k, old := range s.remoteTransports {
			old.CloseIdleConnections()
			delete(s.remoteTransports, k)
			break
		}
	}
	s.remoteTransports[key] = tr
	s.remoteTransportsMu.Unlock()
	return tr, useTsnet
}

func (s *Server) remoteProxyTransport(ctx context.Context, targetHost, hostOnly string) (*http.Transport, bool) {
	useTsnet, dialIP, tlsServerName := s.shouldDialViaTsnet(ctx, targetHost, hostOnly)
	return s.newRemoteProxyTransport(useTsnet, dialIP, tlsServerName, hostOnly), useTsnet
}

func (s *Server) newRemoteProxyTransport(useTsnet bool, dialIP, tlsServerName, hostOnly string) *http.Transport {
	baseDialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			h, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			addr, err := netip.ParseAddr(h)
			if err != nil {
				return err
			}
			addr = addr.Unmap()
			if proxyLinkLocalV4.Contains(addr) || proxyLinkLocalV6.Contains(addr) || addr.IsUnspecified() || addr.IsMulticast() {
				return errors.New("link-local, multicast, and unspecified addresses are blocked")
			}
			return nil
		},
	}

	tr := &http.Transport{
		// HTTP/2 transports cannot perform HTTP/1.1 101 WebSocket upgrades through ReverseProxy, so keep HTTP/1.1.
		ForceAttemptHTTP2:     false,
		DisableCompression:    true,
		WriteBufferSize:       remoteProxyIOBufferBytes,
		ReadBufferSize:        remoteProxyIOBufferBytes,
		MaxIdleConns:          maxPooledRemoteTransports,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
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
		isForeignTSNet := strings.HasSuffix(strings.ToLower(hostOnly), ".ts.net")
		tr.DialContext = func(dCtx context.Context, network, addr string) (net.Conn, error) {
			if isForeignTSNet {
				if h, port, splitErr := net.SplitHostPort(addr); splitErr == nil && net.ParseIP(h) == nil {
					if cachedIP := s.getCachedFunnelIP(h); cachedIP != "" {
						conn, cErr := baseDialer.DialContext(dCtx, network, net.JoinHostPort(cachedIP, port))
						if cErr == nil {
							return conn, nil
						}
						s.evictCachedFunnelIP(h)
					}
				}
			}
			conn, err := baseDialer.DialContext(dCtx, network, addr)
			if err == nil || !isForeignTSNet || !isDNSNotFoundError(err) {
				return conn, err
			}
			h, port, splitErr := net.SplitHostPort(addr)
			if splitErr != nil || net.ParseIP(h) != nil {
				return nil, err
			}
			pubIP, dnsErr := resolvePublicFunnelIP(dCtx, h)
			if dnsErr != nil || pubIP == "" {
				return nil, err
			}
			conn, dialErr := baseDialer.DialContext(dCtx, network, net.JoinHostPort(pubIP, port))
			if dialErr == nil {
				s.setCachedFunnelIP(h, pubIP, 60*time.Second)
			}
			return conn, dialErr
		}
	}
	return tr
}

func (s *Server) handleRemoteProxy(w http.ResponseWriter, r *http.Request) {
	if !requireLoopbackLocal(w, r) {
		return
	}
	if s.disableRemoteProxy {
		writeError(w, http.StatusServiceUnavailable, "remote_proxy_disabled", "remote peer proxy is disabled")
		return
	}

	scheme, targetHost, hostOnly, err := validateRemoteTarget(r.PathValue("scheme"), r.PathValue("target"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_remote_target", err.Error())
		return
	}
	if isSelfProxyTarget(targetHost, hostOnly, r.Host) {
		writeError(w, http.StatusForbidden, "self_proxy_blocked", "remote proxy cannot target the local TailConnect instance")
		return
	}
	rest := strings.TrimPrefix(r.PathValue("rest"), "/")
	if strings.Contains(rest, "..") {
		writeError(w, http.StatusForbidden, "remote_path_restricted", "invalid path traversal in remote proxy request")
		return
	}
	cleanPath := path.Clean("/" + rest)
	if !strings.HasPrefix(cleanPath, "/api/") && cleanPath != "/api" {
		writeError(w, http.StatusForbidden, "remote_path_restricted", "remote proxy only forwards TailConnect /api/ endpoints")
		return
	}
	if isBlockedRemoteProxyPath(cleanPath) {
		writeError(w, http.StatusForbidden, "remote_path_restricted", "local administrative endpoints cannot be accessed through the remote proxy")
		return
	}

	targetURL := &url.URL{
		Scheme: scheme,
		Host:   targetHost,
	}
	baseTransport, useTsnet := s.pooledRemoteProxyTransport(r.Context(), targetHost, hostOnly)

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
	proxy.FlushInterval = -1
	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		origDirector(req)
		req.URL.Path = cleanPath
		req.URL.RawPath = ""
		req.Host = targetHost
		req.Header.Del("Cookie")
		req.Header.Del("Authorization")
		req.Header.Del("Proxy-Authorization")
		// In Go net/http/httputil.ReverseProxy, assigning nil rather than Header.Del is the documented sentinel to suppress automatic X-Forwarded-For injection.
		req.Header["X-Forwarded-For"] = nil
		req.Header.Del("X-Forwarded-Host")
		req.Header.Del("X-Forwarded-Proto")
		req.Header.Del("Forwarded")
		if req.Header.Get("Origin") != "" {
			req.Header.Set("Origin", fmt.Sprintf("%s://%s", scheme, targetHost))
		}
	}
	relayICE := useTsnet && r.Method == http.MethodGet && cleanPath == "/api/ice"
	proxy.ModifyResponse = func(resp *http.Response) error {
		resp.Header.Del("Set-Cookie")
		if relayICE {
			return s.addTailnetRelay(resp)
		}
		return nil
	}
	proxy.ErrorHandler = func(rw http.ResponseWriter, _ *http.Request, proxyErr error) {
		writeError(rw, http.StatusBadGateway, "remote_unreachable", formatRemoteDialError(scheme, targetHost, hostOnly, useTsnet, proxyErr))
	}
	if relayICE {
		r.Header.Del("Accept-Encoding")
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

func (s *Server) handleRemoteProbe(w http.ResponseWriter, r *http.Request) {
	if !requireLoopbackLocal(w, r) {
		return
	}
	if s.disableRemoteProxy {
		writeError(w, http.StatusServiceUnavailable, "remote_proxy_disabled", "remote peer proxy is disabled")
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
		addedStructuredCandidates := false
		if strings.EqualFold(u.Scheme, "https") {
			_, _, hostOnly, vErr := validateRemoteTarget(u.Scheme, u.Host)
			if vErr == nil {
				if isFunnelPort(u.Host) {
					if isTailnet, _, _ := s.resolveTailnetPeer(r.Context(), hostOnly); isTailnet {
						bareHost := formatHostWithoutPort(hostOnly)
						candidates = append(candidates,
							candidate{scheme: "https", host: bareHost},
							candidate{scheme: "https", host: u.Host},
							candidate{scheme: "http", host: bareHost},
						)
						addedStructuredCandidates = true
					}
				} else if canFallbackPortToPlain(u.Host) {
					if useTsnet, _, _ := s.shouldDialViaTsnet(r.Context(), u.Host, hostOnly); useTsnet {
						candidates = append(candidates, candidate{scheme: u.Scheme, host: u.Host})
						plainHost := u.Host
						if h, port, sErr := net.SplitHostPort(u.Host); sErr == nil && port == httpsDefaultPort {
							plainHost = formatHostWithoutPort(h)
						}
						candidates = append(candidates, candidate{scheme: "http", host: plainHost})
						addedStructuredCandidates = true
					} else if strings.HasSuffix(strings.ToLower(hostOnly), ".ts.net") {
						candidates = append(candidates,
							candidate{scheme: "https", host: net.JoinHostPort(hostOnly, funnelHTTPSPort)},
							candidate{scheme: u.Scheme, host: u.Host},
						)
						addedStructuredCandidates = true
					}
				}
			}
		}
		if !addedStructuredCandidates {
			candidates = append(candidates, candidate{scheme: u.Scheme, host: u.Host})
		}
	} else {
		if _, port, err := net.SplitHostPort(raw); err == nil && port != "" {
			if port == httpsDefaultPort || port == funnelHTTPSPort || port == funnelTURNPort {
				candidates = append(candidates, candidate{"https", raw})
				if port == httpsDefaultPort {
					candidates = append(candidates, candidate{"http", raw})
				}
			} else {
				candidates = append(candidates, candidate{"http", raw}, candidate{"https", raw})
			}
		} else if ip := net.ParseIP(strings.Trim(raw, "[]")); ip != nil {
			candidates = append(candidates, candidate{"http", raw}, candidate{"https", raw})
		} else {
			_, _, hostOnly, vErr := validateRemoteTarget("https", raw)
			useTsnet := false
			if vErr == nil {
				useTsnet, _, _ = s.shouldDialViaTsnet(r.Context(), raw, hostOnly)
			}
			if useTsnet {
				candidates = append(candidates, candidate{"https", raw}, candidate{"http", raw})
			} else if strings.HasSuffix(strings.ToLower(strings.TrimSuffix(raw, ".")), ".ts.net") {
				candidates = append(candidates,
					candidate{"https", net.JoinHostPort(strings.TrimSuffix(raw, "."), funnelHTTPSPort)},
					candidate{"https", raw},
				)
			} else {
				candidates = append(candidates, candidate{"https", raw}, candidate{"http", raw})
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
		tr, useTsnet := s.remoteProxyTransport(probeCtx, targetHost, hostOnly)
		client := &http.Client{
			Transport: tr,
			Timeout:   5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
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
			lastErr = formatRemoteDialError(scheme, targetHost, hostOnly, useTsnet, doErr)
			if !useTsnet && strings.HasSuffix(strings.ToLower(hostOnly), ".ts.net") && isDNSNotFoundError(doErr) {
				break
			}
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
