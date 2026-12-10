package signaling

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strings"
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

// shouldDialViaTsnet reports whether hostOnly should be dialed through the
// embedded tsnet node (enabling App-to-App over WireGuard even without system
// Tailscale or working OS MagicDNS).
func (s *Server) shouldDialViaTsnet(ctx context.Context, hostOnly string) (useTsnet bool, dialIP string, tlsServerName string) {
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
	if strings.HasSuffix(lower, ".ts.net") {
		return true, hostOnly, hostOnly
	}
	return false, "", ""
}

func (s *Server) remoteProxyTransport(ctx context.Context, hostOnly string) *http.Transport {
	useTsnet, dialIP, tlsServerName := s.shouldDialViaTsnet(ctx, hostOnly)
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
	return tr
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
	transport := s.remoteProxyTransport(r.Context(), hostOnly)
	defer transport.CloseIdleConnections()

	proxy := httputil.NewSingleHostReverseProxy(targetURL)
	proxy.Transport = transport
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
	} else {
		// Bare hostname or IP[:port]: prefer HTTPS if no explicit port, then HTTP fallback.
		if _, port, err := net.SplitHostPort(raw); err == nil && port != "" {
			if port == "443" {
				candidates = append(candidates, candidate{"https", raw}, candidate{"http", raw})
			} else {
				candidates = append(candidates, candidate{"http", raw}, candidate{"https", raw})
			}
		} else if ip := net.ParseIP(strings.Trim(raw, "[]")); ip != nil {
			candidates = append(candidates, candidate{"http", raw}, candidate{"https", raw})
		} else {
			candidates = append(candidates, candidate{"https", raw}, candidate{"http", raw})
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
		tr := s.remoteProxyTransport(probeCtx, hostOnly)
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
