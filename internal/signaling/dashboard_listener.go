package signaling

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"sync"
	"time"
)

const (
	stunMagicCookie           = 0x2112a442
	stunHeaderPrefixBytes     = 8
	dashboardMaxPending       = 64
	dashboardMaxRelayConns    = 64
	dashboardProbeTimeout     = 5 * time.Second
	dashboardRelayIdleTimeout = 90 * time.Second
)

func isSTUNHeader(head [stunHeaderPrefixBytes]byte) bool {
	return head[0] < 4 && binary.BigEndian.Uint32(head[4:]) == stunMagicCookie
}

func splitDashboard(ln net.Listener) (net.Listener, net.Listener) {
	ctx, cancel := context.WithCancel(context.Background())
	newListener := func() *dashboardListener {
		return &dashboardListener{Listener: ln, ctx: ctx, cancel: cancel, ready: make(chan net.Conn)}
	}
	web, relay := newListener(), newListener()
	pending, active := make(chan struct{}, dashboardMaxPending), make(chan struct{}, dashboardMaxRelayConns)
	go func() {
		defer web.Close()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			select {
			case pending <- struct{}{}:
				go dispatchDashboardConn(ctx, conn, web, relay, pending, active)
			default:
				_ = conn.Close()
			}
		}
	}()
	return web, relay
}

func dispatchDashboardConn(ctx context.Context, conn net.Conn, web, relay *dashboardListener, pending, active chan struct{}) {
	defer func() { <-pending }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	var head [stunHeaderPrefixBytes]byte
	_ = conn.SetReadDeadline(time.Now().Add(dashboardProbeTimeout))
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		_ = conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	c := &dashboardConn{Conn: conn, prefix: head[:]}
	dst := web
	if isSTUNHeader(head) {
		select {
		case active <- struct{}{}:
			dst = relay
			// Closing a TURN listener leaves already-accepted connections open, so close them on shutdown cancellation.
			cancelRead := context.AfterFunc(ctx, func() { _ = conn.Close() })
			c.release = sync.OnceFunc(func() { cancelRead(); <-active })
		default:
			_ = conn.Close()
			return
		}
	}
	select {
	case dst.ready <- c:
	case <-ctx.Done():
		_ = c.Close()
	}
}

type dashboardListener struct {
	net.Listener
	ctx    context.Context
	cancel context.CancelFunc
	ready  chan net.Conn
}

func (l *dashboardListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ready:
		return c, nil
	case <-l.ctx.Done():
		return nil, net.ErrClosed
	}
}

func (l *dashboardListener) Close() error {
	l.cancel()
	return l.Listener.Close()
}

type dashboardConn struct {
	net.Conn
	prefix  []byte
	release func()
}

func (c *dashboardConn) Read(b []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(b, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	if c.release != nil {
		_ = c.SetReadDeadline(time.Now().Add(dashboardRelayIdleTimeout))
	}
	return c.Conn.Read(b)
}

// In Go net/http, wrapping net.Conn hides io.ReaderFrom and disables TCP sendfile unless ReadFrom forwards to the underlying connection.
func (c *dashboardConn) ReadFrom(r io.Reader) (int64, error) {
	return io.Copy(c.Conn, r)
}

func (c *dashboardConn) Close() error {
	if c.release != nil {
		c.release()
	}
	return c.Conn.Close()
}
