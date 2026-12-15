package signaling

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/directnet"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
)

// hostParticipantID is the participant id the room manager assigns to the host
// inside every room. Connecting to the signaling WebSocket with it grants the
// ability to emit approval/permission authority events, so it is treated as a
// host-only credential.
const hostParticipantID = "p_host"

// whoisTimeout bounds identity resolution so a stalled WhoIs can never hang an
// HTTP request or a WebSocket upgrade.
const whoisTimeout = 2 * time.Second

// guestDenyPattern is the catch-all the guest mux registers for every /api/
// path it does not expose. A request matching it is host-only.
const guestDenyPattern = "/api/"

// isHostRequest reports whether r may exercise host-only routes, and returns
// the actor id to record in the audit trail.
//
// A caller is the host when either:
//
//  1. it connects over loopback — the local Host Dashboard, the desktop shell,
//     and the host's own browser screen publisher all live on the host machine;
//  2. it connects from one of the embedded node's own tailnet addresses;
//  3. its Tailscale identity (resolved with WhoIs) matches the embedded node's
//     own login or one of the logins configured through HostLogins.
//
// Everything else — other tailnet peers, and any public Funnel caller, whose
// WhoIs lookup fails — is not the host and must stay on guest-safe routes.
func (s *Server) isHostRequest(r *http.Request) (bool, string) {
	if directnet.IsDirectRequest(r) {
		return directnet.Authenticated(r), "host@direct-network"
	}
	if tailcatp2p.IsTailcatRequest(r) {
		if !tailcatp2p.Authenticated(r) || tailcatp2p.RequireApproval(r) {
			return false, "guest@tailcat"
		}
		actor := "host@tailcat"
		if pk := tailcatp2p.PeerKey(r); pk != "" {
			actor = "host@tailcat:" + pk
		}
		return true, actor
	}
	host := remoteHost(r.RemoteAddr)
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() {
		return true, "host@loopback"
	}
	if s.node == nil {
		return false, host
	}

	// The host's own browser reaches the tailnet listener through its own
	// tailnet address (MagicDNS URL, loopback proxy), which WhoIs may not
	// resolve back to a peer — accept the node's own addresses directly.
	if ip != nil && s.isSelfTailnetIP(ip) {
		return true, "host@self"
	}

	ctx, cancel := context.WithTimeout(r.Context(), whoisTimeout)
	defer cancel()

	identity, err := s.node.WhoIs(ctx, r.RemoteAddr)
	if err != nil || identity.LoginName == "" {
		return false, host
	}
	if s.isAllowedHostLogin(identity.LoginName) {
		return true, identity.LoginName
	}
	return false, identity.LoginName
}

// isSelfTailnetIP reports whether ip is one of the embedded node's own tailnet
// addresses.
func (s *Server) isSelfTailnetIP(ip net.IP) bool {
	for _, self := range s.node.Status().TailnetIPs {
		if parsed := net.ParseIP(strings.TrimSpace(self)); parsed != nil && parsed.Equal(ip) {
			return true
		}
	}
	return false
}

// isSelfLogin reports whether login is the embedded node's own login. The
// operator-configured allowlist does not count: Remote unlock is for the
// owner's own account only.
func (s *Server) isSelfLogin(login string) bool {
	candidate := strings.ToLower(strings.TrimSpace(login))
	if candidate == "" || s.node == nil {
		return false
	}
	self := strings.ToLower(strings.TrimSpace(s.node.Status().SelfLogin))
	return self != "" && candidate == self
}

// isOwnerRequest reports whether a host request comes from the owner at the
// host itself or from a device signed in to the owner's own login. A Direct
// Network or Tailcat administrator and an extra configured login are hosts,
// but not the owner.
func (s *Server) isOwnerRequest(r *http.Request) bool {
	allowed, actor := s.isHostRequest(r)
	if !allowed || directnet.IsDirectRequest(r) || tailcatp2p.IsTailcatRequest(r) {
		return false
	}
	if isLoopbackCaller(r) {
		return loopbackOwner(r)
	}
	return actor == "host@self" || s.isSelfLogin(actor)
}

// Local host access alone does not authorize granting control. Remote
// administrators retain their existing non-unlock approval policy.
func (s *Server) inputApprover(w http.ResponseWriter, r *http.Request, grant bool) (owner, allowed bool) {
	if !grant {
		return false, true
	}
	if isLoopbackCaller(r) && !directnet.IsDirectRequest(r) && !tailcatp2p.IsTailcatRequest(r) {
		ok := requireLoopbackOwner(w, r)
		return ok, ok
	}
	return s.isOwnerRequest(r), true
}

// Observe any downgrade under the same roster lock as the change.
// Release held input afterwards, outside the lock.
func (s *Server) explicitControlChange(grant, owner bool, demoted *bool) func(string) {
	return func(id string) {
		switch {
		case !grant:
			*demoted = s.inputGuard.CanInject(id)
			s.inputGuard.Revoke(id)
		case owner:
			s.inputGuard.Grant(id)
		default:
			*demoted = s.inputGuard.HoldsUnlockGrant(id)
			s.inputGuard.GrantRemoteApproved(id)
		}
	}
}

func (s *Server) automaticControlChange(grant bool) func(string) {
	if !grant {
		return s.inputGuard.Revoke
	}
	return s.inputGuard.GrantDesktopOnly
}

// isAllowedHostLogin compares a WhoIs login against the node's own login and
// the operator-configured allowlist, case-insensitively.
func (s *Server) isAllowedHostLogin(login string) bool {
	candidate := strings.ToLower(strings.TrimSpace(login))
	if candidate == "" {
		return false
	}
	if self := strings.ToLower(strings.TrimSpace(s.node.Status().SelfLogin)); self != "" && candidate == self {
		return true
	}
	for _, allowed := range s.hostLogins {
		if strings.ToLower(strings.TrimSpace(allowed)) == candidate {
			return true
		}
	}
	return false
}

// PeerHandler wraps the full host mux for listeners that peers can reach
// (Private Tailnet ListenTLS, the direct-IP :80 fallback, and any non-loopback
// dashboard bind).
//
// Callers that cannot prove host identity get the guest-safe route set — the
// same surface public Funnel exposes — and a 403 for everything else, so
// network reachability never implies host control.
func (s *Server) PeerHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")

		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}

		allowed, actor := s.isHostRequest(r)
		if allowed {
			if !rejectCrossOriginStateChange(w, r) {
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		if _, pattern := s.guestMux.Handler(r); pattern != "" && pattern != guestDenyPattern {
			s.guestMux.ServeHTTP(w, r)
			return
		}

		s.recordAudit(r.Context(), "", actor, "host_access_denied", map[string]any{
			"method": r.Method,
			// Path only: the query string carries room tokens and PINs.
			"path":   r.URL.Path,
			"remote": remoteHost(r.RemoteAddr),
		})
		writeError(w, http.StatusForbidden, "host_only",
			"this endpoint is restricted to the TailConnect host")
	})
}

// requireHostIdentity rejects host-credential WebSocket connections that do not
// come from the host itself. It writes the 403 response and returns false when
// the caller is not authorized.
func (s *Server) requireHostIdentity(w http.ResponseWriter, r *http.Request, participantID string) bool {
	allowed, actor := s.isHostRequest(r)
	if allowed {
		return true
	}
	s.recordAudit(r.Context(), r.PathValue("id"), actor, "host_ws_denied", map[string]any{
		"participant_id": participantID,
		"remote":         remoteHost(r.RemoteAddr),
	})
	writeError(w, http.StatusForbidden, "host_identity_required",
		"host participant ids may only be used from the TailConnect host itself")
	return false
}

func remoteHost(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

// isLoopbackHostHeader reports whether an HTTP Host header names a loopback
// address or localhost (blocking DNS-rebinding domains pointed at 127.0.0.1).
func isLoopbackHostHeader(hostHeader string) bool {
	host := strings.TrimSpace(hostHeader)
	if host == "" {
		return false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	} else {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// rejectCrossOriginStateChange blocks cross-origin browser CSRF on state-changing
// API requests (e.g., no-cors text/plain POSTs from untrusted webpages).
// Requests without Origin/Sec-Fetch-Site headers (CLI, Go clients, curl) pass.
func rejectCrossOriginStateChange(w http.ResponseWriter, r *http.Request) bool {
	if !isStateChangingMethod(r.Method) {
		return true
	}
	if isCrossSiteFetch(r) {
		writeError(w, http.StatusForbidden, "origin_rejected", "cross-site requests are not allowed")
		return false
	}
	if !isSameOriginHeader(r) {
		writeError(w, http.StatusForbidden, "origin_rejected", "cross-origin requests are not allowed")
		return false
	}
	return true
}
