// Package tailcatp2p implements opt-in, zero-account peer-to-peer remote access
// over github.com/tailscale/tailcat (Tailscale's WireGuard + Magicsock + DERP
// data plane with no Tailscale account or control plane required).
package tailcatp2p

import (
	"context"
	"net/http"
	"strconv"
	"strings"
)

const (
	// TailcatHTTPPort is the virtual TCP port inside the Tailcat WireGuard
	// tunnel serving TailConnect's HTTP/WebSocket signaling and embedded Web UI.
	TailcatHTTPPort uint16 = 7444
	// TailcatTURNPort is the virtual TCP port inside the Tailcat WireGuard
	// tunnel serving the host's loopback-restricted TURN relay for WebRTC NAT
	// traversal across double-NAT / symmetric CGNAT links.
	TailcatTURNPort uint16 = 3478
	// TailcatMediaUDPPort is the virtual UDP port inside the Tailcat WireGuard
	// tunnel carrying direct datagram video/audio/HID frames (internal/faststream)
	// with Reed-Solomon FEC for Desktop-to-Desktop sessions, avoiding TCP
	// head-of-line blocking and TURN-over-TCP framing overhead.
	TailcatMediaUDPPort uint16 = 7446
	// TURNPortHeader is set by the local ClientTunnel loopback proxy on every
	// proxied HTTP request so the host's GET /api/ice can return a browser-usable
	// turn:127.0.0.1:<port>?transport=tcp entry backed by the WireGuard tunnel.
	// Honored strictly when IsTailcatRequest(r) is true.
	TURNPortHeader = "X-TailAssist-Tailcat-Turn-Port"
)

type authKey struct{}

type requestAuth struct {
	manager *HostManager
	epoch   uint64
	peerKey string
}

// IsTailcatRequest reports whether r arrived over the host's Tailcat P2P
// WireGuard listener.
func IsTailcatRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	_, ok := r.Context().Value(authKey{}).(requestAuth)
	return ok
}

// Authenticated reports whether r arrived over an active, non-revoked Tailcat
// P2P host session. Rotating the Tailcat address or disabling Tailcat bumps
// the epoch and invalidates all prior requests immediately.
func Authenticated(r *http.Request) bool {
	if r == nil {
		return false
	}
	auth, ok := r.Context().Value(authKey{}).(requestAuth)
	return ok && auth.manager != nil && auth.manager.epoch.Load() == auth.epoch
}

// RequireApproval reports whether the host's Tailcat P2P listener requires
// explicit Host Approval Gate confirmation (safe default for strangers).
// Returns false only when the host explicitly enabled Unattended Self-Machine
// mode.
func RequireApproval(r *http.Request) bool {
	if r == nil {
		return true
	}
	auth, ok := r.Context().Value(authKey{}).(requestAuth)
	if !ok || auth.manager == nil {
		return true
	}
	return auth.manager.requireApproval.Load()
}

// PeerKey returns the authenticated WireGuard peer node key string associated
// with a Tailcat request, or empty string if unavailable.
func PeerKey(r *http.Request) string {
	if r == nil {
		return ""
	}
	auth, ok := r.Context().Value(authKey{}).(requestAuth)
	if !ok {
		return ""
	}
	return auth.peerKey
}

// RequestTURNPort extracts the validated local loopback TURN proxy port
// advertised by a Tailcat ClientTunnel. Returns (0, false) for non-Tailcat
// requests or missing/invalid headers.
func RequestTURNPort(r *http.Request) (int, bool) {
	if !IsTailcatRequest(r) {
		return 0, false
	}
	raw := strings.TrimSpace(r.Header.Get(TURNPortHeader))
	if raw == "" {
		return 0, false
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return 0, false
	}
	return port, true
}

func withRequestAuth(ctx context.Context, auth requestAuth) context.Context {
	return context.WithValue(ctx, authKey{}, auth)
}
