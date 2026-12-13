package signaling

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"sync"
)

type loopbackOwnerKey struct{}

// Install on the dashboard listener only. Resolve lazily so ordinary
// dashboard requests don't scan the socket table or stall the accept loop.
// A new connection always gets a new decision, even on port reuse.
func withLoopbackOwner(previous func(context.Context, net.Conn) context.Context) func(context.Context, net.Conn) context.Context {
	return func(ctx context.Context, c net.Conn) context.Context {
		if previous != nil {
			ctx = previous(ctx, c)
		}
		remote, rok := c.RemoteAddr().(*net.TCPAddr)
		local, lok := c.LocalAddr().(*net.TCPAddr)
		if !rok || !lok || !remote.IP.IsLoopback() {
			return ctx
		}
		// Match the client socket, never our own (reversed) accepted socket.
		client, server := tcpEndpoint(remote), tcpEndpoint(local)
		return context.WithValue(ctx, loopbackOwnerKey{}, sync.OnceValue(func() bool {
			return sameLoopbackUser(client, server)
		}))
	}
}

func tcpEndpoint(a *net.TCPAddr) netip.AddrPort {
	ap := a.AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

func loopbackOwner(r *http.Request) bool {
	check, _ := r.Context().Value(loopbackOwnerKey{}).(func() bool)
	return check != nil && check()
}

func requireLoopbackOwner(w http.ResponseWriter, r *http.Request) bool {
	if loopbackOwner(r) {
		return true
	}
	writeError(w, http.StatusForbidden, "local_owner_required", "TailAssist could not verify that this connection came from the same user account. Open the dashboard from the account running TailAssist.")
	return false
}
