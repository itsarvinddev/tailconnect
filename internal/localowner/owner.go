// Package localowner answers one question for loopback listeners: does this
// TCP connection come from the same OS account that runs TailConnect?
//
// A loopback address proves only that the caller is on this computer. On a
// shared computer another signed-in account can reach the same port, so
// anything that acts with the owner's authority (approving control, using the
// owner's tailnet identity through a local proxy) asks here first.
package localowner

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

type contextKey struct{}

// retryAfter spaces out repeated lookups on one connection after a failure,
// so a refused caller cannot make the socket table be scanned per request.
const retryAfter = 300 * time.Millisecond

// check remembers a positive answer for the life of the connection. A
// negative answer is not remembered: the lookup can fail for passing reasons
// (the system socket inspector timing out on a busy computer), and the
// owner's next request on the same connection must be able to succeed.
type check struct {
	client, server netip.AddrPort
	lookup         func(client, server netip.AddrPort) bool

	mu      sync.Mutex
	ok      bool
	lastTry time.Time
}

func (c *check) verified() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ok {
		return true
	}
	if !c.lastTry.IsZero() && time.Since(c.lastTry) < retryAfter {
		return false
	}
	c.ok = c.lookup(c.client, c.server)
	c.lastTry = time.Now()
	return c.ok
}

// ConnContext is an http.Server.ConnContext hook. Install it on every
// loopback listener whose handlers call Verified. The lookup runs lazily, on
// the first request that asks, so ordinary requests never scan the socket
// table and the accept loop never waits on it.
func ConnContext(previous func(context.Context, net.Conn) context.Context) func(context.Context, net.Conn) context.Context {
	return func(ctx context.Context, c net.Conn) context.Context {
		if previous != nil {
			ctx = previous(ctx, c)
		}
		remote, rok := c.RemoteAddr().(*net.TCPAddr)
		local, lok := c.LocalAddr().(*net.TCPAddr)
		if !rok || !lok || !remote.IP.IsLoopback() {
			return ctx
		}
		// Match the client's socket, never our own accepted (reversed) one.
		return context.WithValue(ctx, contextKey{}, &check{
			client: endpoint(remote),
			server: endpoint(local),
			lookup: sameUser,
		})
	}
}

func endpoint(a *net.TCPAddr) netip.AddrPort {
	ap := a.AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

// Verified reports whether the request's connection was opened by the account
// running this process. It is false for any connection that did not pass
// through ConnContext, so a listener that forgets the hook fails closed.
func Verified(r *http.Request) bool {
	c, _ := r.Context().Value(contextKey{}).(*check)
	return c != nil && c.verified()
}

// Assume returns a context that answers Verified with ok and never looks at
// the socket table. It exists for tests of handlers that sit behind the check.
func Assume(ctx context.Context, ok bool) context.Context {
	return context.WithValue(ctx, contextKey{}, &check{lookup: func(_, _ netip.AddrPort) bool { return ok }})
}
