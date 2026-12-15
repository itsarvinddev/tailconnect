package signaling

import (
	"context"
	"net"
	"net/http"

	"github.com/itsarvinddev/tailconnect/internal/localowner"
)

// Install on the dashboard listener only. See package localowner.
func withLoopbackOwner(previous func(context.Context, net.Conn) context.Context) func(context.Context, net.Conn) context.Context {
	return localowner.ConnContext(previous)
}

func loopbackOwner(r *http.Request) bool { return localowner.Verified(r) }

func requireLoopbackOwner(w http.ResponseWriter, r *http.Request) bool {
	if loopbackOwner(r) {
		return true
	}
	writeError(w, http.StatusForbidden, "local_owner_required", "TailConnect could not verify that this connection came from the same user account. Open the dashboard from the account running TailConnect.")
	return false
}
