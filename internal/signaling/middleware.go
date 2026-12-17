package signaling

import (
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/itsarvinddev/tailconnect/internal/directnet"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
)

func isStateChangingMethod(method string) bool {
	return method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions
}

func isLoopbackCaller(r *http.Request) bool {
	ip := net.ParseIP(remoteHost(r.RemoteAddr))
	return ip != nil && ip.IsLoopback()
}

func isCrossSiteFetch(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site")
}

func isSameOriginHeader(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return err == nil &&
		u.Scheme == scheme &&
		strings.EqualFold(u.Host, r.Host) &&
		u.User == nil &&
		u.Path == "" &&
		u.RawQuery == "" &&
		u.Fragment == ""
}

func requireJSONContentType(w http.ResponseWriter, r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "json_required", "this endpoint requires application/json")
		return false
	}
	return true
}

func rejectCrossOriginLoopbackRequest(w http.ResponseWriter, r *http.Request) bool {
	if isCrossSiteFetch(r) {
		writeError(w, http.StatusForbidden, "origin_rejected", "cross-site requests are not allowed on local bridge endpoints")
		return false
	}
	if !isSameOriginHeader(r) {
		writeError(w, http.StatusForbidden, "origin_rejected", "local bridge endpoints require a same-origin request")
		return false
	}
	return true
}

func requireLoopbackLocal(w http.ResponseWriter, r *http.Request) bool {
	if directnet.IsDirectRequest(r) || tailcatp2p.IsTailcatRequest(r) || !isLoopbackCaller(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "loopback_only", "this endpoint is restricted to the local Desktop App")
		return false
	}
	return rejectCrossOriginLoopbackRequest(w, r)
}

func (s *Server) withLoopbackLocal(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireLoopbackLocal(w, r) {
			return
		}
		next(w, r)
	}
}

func (s *Server) withLocalOwner(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireLoopbackLocal(w, r) || !requireLoopbackOwner(w, r) {
			return
		}
		next(w, r)
	}
}

func requireLocalSystemAction(w http.ResponseWriter, r *http.Request) bool {
	if !isLoopbackCaller(r) || directnet.IsDirectRequest(r) || tailcatp2p.IsTailcatRequest(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "local_only", "native setup must be performed from the local host dashboard")
		return false
	}
	if isCrossSiteFetch(r) {
		writeError(w, http.StatusForbidden, "origin_rejected", "cross-site requests are not allowed")
		return false
	}
	if !isSameOriginHeader(r) {
		writeError(w, http.StatusForbidden, "origin_rejected", "native setup requires a same-origin request")
		return false
	}
	return true
}

func (s *Server) requireLocalAdmin(w http.ResponseWriter, r *http.Request, requireJSONOnWrite bool) bool {
	if directnet.IsDirectRequest(r) || tailcatp2p.IsTailcatRequest(r) {
		writeError(w, http.StatusForbidden, "local_only", "local administrative actions are restricted to the local host dashboard")
		return false
	}
	if !requireLocalSystemAction(w, r) {
		return false
	}
	if requireJSONOnWrite && isStateChangingMethod(r.Method) && !requireJSONContentType(w, r) {
		return false
	}
	return true
}

func (s *Server) withLocalAdmin(requireJSONOnWrite bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.requireLocalAdmin(w, r, requireJSONOnWrite) {
			return
		}
		next(w, r)
	}
}

func (s *Server) requireHostAccess(w http.ResponseWriter, r *http.Request) bool {
	if allowed, _ := s.isHostRequest(r); !allowed {
		writeError(w, http.StatusForbidden, "host_only", "this endpoint is restricted to the TailConnect host")
		return false
	}
	return rejectCrossOriginStateChange(w, r)
}

func (s *Server) withHost(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.requireHostAccess(w, r) {
			return
		}
		next(w, r)
	}
}

func (s *Server) withHostJSON(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.requireHostAccess(w, r) {
			return
		}
		if isStateChangingMethod(r.Method) && !requireJSONContentType(w, r) {
			return
		}
		next(w, r)
	}
}

func (s *Server) withB2BEnabled(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.disableB2BRelay {
			writeError(w, http.StatusServiceUnavailable, "b2b_disabled", "browser-to-browser relay is disabled")
			return
		}
		next(w, r)
	}
}

func (s *Server) withRemoteProxyEnabled(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.disableRemoteProxy {
			writeError(w, http.StatusServiceUnavailable, "remote_proxy_disabled", "remote peer proxy is disabled")
			return
		}
		next(w, r)
	}
}
