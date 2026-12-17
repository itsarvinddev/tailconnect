package signaling

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/directnet"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
)

const (
	hostParticipantID = "p_host"
	whoisTimeout      = 2 * time.Second
	guestDenyPattern  = "/api/"
)

func isHostAuthorityPeerID(id string) bool {
	return id == hostParticipantID || id == rtc.HostScreenPublisherID || id == rtc.HostMeetPeerID
}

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

	// Tailscale WhoIs may not resolve requests arriving from the node's own tailnet IP back to a peer identity, so accept the node's own tailnet addresses directly.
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

func (s *Server) isSelfTailnetIP(ip net.IP) bool {
	for _, self := range s.node.Status().TailnetIPs {
		if parsed := net.ParseIP(strings.TrimSpace(self)); parsed != nil && parsed.Equal(ip) {
			return true
		}
	}
	return false
}

func (s *Server) isSelfLogin(login string) bool {
	candidate := strings.ToLower(strings.TrimSpace(login))
	if candidate == "" || s.node == nil {
		return false
	}
	self := strings.ToLower(strings.TrimSpace(s.node.Status().SelfLogin))
	return self != "" && candidate == self
}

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

func (s *Server) applyExplicitControlUnderLock(grant, owner bool, demoted *bool) func(string) {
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

func (s *Server) approveParticipantWithControl(ctx context.Context, roomID string, req protocol.ApproveParticipantRequest, owner bool) (protocol.Participant, error) {
	var demoted bool
	participant, err := s.manager.approveParticipant(roomID, req, s.applyExplicitControlUnderLock(req.GrantInput, owner, &demoted))
	if err != nil {
		return protocol.Participant{}, err
	}
	if demoted {
		s.releaseInjectorIfIdle(context.WithoutCancel(ctx))
	}
	return participant, nil
}

func (s *Server) setHostInputGrantWithControl(ctx context.Context, roomID, participantID string, grant, owner bool) (protocol.Participant, error) {
	var demoted bool
	participant, err := s.manager.setParticipantInputGrant(roomID, participantID, grant, s.applyExplicitControlUnderLock(grant, owner, &demoted))
	if err != nil {
		return protocol.Participant{}, err
	}
	if demoted {
		s.releaseInjectorIfIdle(context.WithoutCancel(ctx))
	}
	return participant, nil
}

func (s *Server) revokeParticipantWithControl(ctx context.Context, roomID string, req protocol.RevokeParticipantRequest) (protocol.Participant, bool, error) {
	var hadControl bool
	participant, wasApproved, err := s.manager.revokeParticipant(roomID, req, func(id string) {
		hadControl = s.inputGuard.CanInject(id)
		s.inputGuard.Revoke(id)
	})
	if err != nil {
		return protocol.Participant{}, false, err
	}
	if hadControl {
		s.releaseInjectorIfIdle(context.WithoutCancel(ctx))
	}
	return participant, wasApproved, nil
}

func (s *Server) automaticControlChange(grant bool) func(string) {
	if !grant {
		return s.inputGuard.Revoke
	}
	return s.inputGuard.GrantDesktopOnly
}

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

func (s *Server) isGuestSafeRoute(r *http.Request) bool {
	_, pattern := s.guestMux.Handler(r)
	return pattern != "" && pattern != guestDenyPattern
}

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

		if s.isGuestSafeRoute(r) {
			s.guestMux.ServeHTTP(w, r)
			return
		}

		s.recordAudit(r.Context(), "", actor, "host_access_denied", map[string]any{
			"method": r.Method,
			"path":   r.URL.Path,
			"remote": remoteHost(r.RemoteAddr),
		})
		writeError(w, http.StatusForbidden, "host_only",
			"this endpoint is restricted to the TailConnect host")
	})
}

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
