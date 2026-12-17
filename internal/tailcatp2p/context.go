package tailcatp2p

import (
	"context"
	"net/http"
	"strconv"
	"strings"
)

const (
	TailcatHTTPPort     uint16 = 7444
	TailcatTURNPort     uint16 = 3478
	TailcatMediaUDPPort uint16 = 7446
	TURNPortHeader             = "X-TailAssist-Tailcat-Turn-Port"

	pathDirect     = "direct"
	pathRelay      = "relay"
	pathConnecting = "connecting"
)

type authKey struct{}

type requestAuth struct {
	manager *HostManager
	epoch   uint64
	peerKey string
}

func IsTailcatRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	_, ok := r.Context().Value(authKey{}).(requestAuth)
	return ok
}

func Authenticated(r *http.Request) bool {
	if r == nil {
		return false
	}
	auth, ok := r.Context().Value(authKey{}).(requestAuth)
	return ok && auth.manager != nil && auth.manager.epoch.Load() == auth.epoch
}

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
