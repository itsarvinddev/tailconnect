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

const retryAfter = 300 * time.Millisecond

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

func Verified(r *http.Request) bool {
	c, _ := r.Context().Value(contextKey{}).(*check)
	return c != nil && c.verified()
}

func Assume(ctx context.Context, ok bool) context.Context {
	return context.WithValue(ctx, contextKey{}, &check{lookup: func(_, _ netip.AddrPort) bool { return ok }})
}
