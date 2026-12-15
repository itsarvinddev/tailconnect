package signaling

import (
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// vanishingAddrConn behaves like a tsnet connection whose endpoint has closed:
// buffered data can still be read, but RemoteAddr reports nil.
type vanishingAddrConn struct {
	net.Conn
	gone atomic.Bool
}

func (c *vanishingAddrConn) RemoteAddr() net.Addr {
	if c.gone.Load() {
		return nil
	}
	return &net.TCPAddr{IP: net.IPv4(203, 0, 113, 7), Port: 40000}
}

func (c *vanishingAddrConn) LocalAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 10000}
}

// oneConnListener hands out its connections, then blocks until closed.
type oneConnListener struct {
	conns    chan net.Conn
	accepted chan struct{}
	closed   chan struct{}
	once     atomic.Bool
}

func newOneConnListener(conns ...net.Conn) *oneConnListener {
	l := &oneConnListener{
		conns:    make(chan net.Conn, len(conns)),
		accepted: make(chan struct{}, len(conns)),
		closed:   make(chan struct{}),
	}
	for _, c := range conns {
		l.conns <- c
	}
	return l
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		l.accepted <- struct{}{}
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *oneConnListener) Close() error {
	if l.once.CompareAndSwap(false, true) {
		close(l.closed)
	}
	return nil
}

func (l *oneConnListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 10000}
}

// A relayed media packet that arrives after the Funnel connection lost its
// remote address used to panic inside pion/turn and crash the host app.
func TestFunnelTURNSurvivesConnectionLosingRemoteAddr(t *testing.T) {
	serverSide, clientSide := net.Pipe()
	defer func() { _ = clientSide.Close() }()
	conn := &vanishingAddrConn{Conn: serverSide}
	ln := newOneConnListener(conn)

	relay, err := startFunnelTURN(ln, "127.0.0.1", 10000, "turn", nil)
	if err != nil {
		t.Fatalf("startFunnelTURN: %v", err)
	}
	defer func() { _ = relay.Close() }()

	select {
	case <-ln.accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("relay never accepted the connection")
	}
	conn.gone.Store(true)
	// TURN ChannelData: channel 0x4000, 4 bytes of payload.
	packet := []byte{0x40, 0x00, 0x00, 0x04, 0xde, 0xad, 0xbe, 0xef}
	for i := 0; i < 2; i++ {
		// net.Pipe writes return only once the relay has read the bytes, so
		// the second write proves the first packet was handled.
		_ = clientSide.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := clientSide.Write(packet); err != nil {
			t.Fatalf("write ChannelData %d: %v", i, err)
		}
	}
}

func TestStableAddrListenerDropsConnectionsWithoutAddresses(t *testing.T) {
	gone, goneClient := net.Pipe()
	defer func() { _ = goneClient.Close() }()
	vanished := &vanishingAddrConn{Conn: gone}
	vanished.gone.Store(true)
	live, liveClient := net.Pipe()
	defer func() { _ = liveClient.Close() }()
	alive := &vanishingAddrConn{Conn: live}

	ln := stableAddrListener{Listener: newOneConnListener(vanished, alive)}
	defer func() { _ = ln.Close() }()

	got, err := ln.Accept()
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	want := alive.RemoteAddr().String()
	alive.gone.Store(true)
	if got.RemoteAddr() == nil || got.RemoteAddr().String() != want {
		t.Fatalf("RemoteAddr = %v, want the address recorded at accept (%s)", got.RemoteAddr(), want)
	}
	if got.LocalAddr() == nil {
		t.Fatal("LocalAddr = nil")
	}
}
