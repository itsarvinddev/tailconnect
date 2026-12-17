package faststream

import (
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// AuthResult describes a verified desktop FastStream peer admitted by a
// PacketListener after validating a datagram's SessionToken.
type AuthResult struct {
	RoomID            string
	PeerID            string
	AEADKey           []byte
	MinParity         int
	OnInputFrame      func(data []byte)
	OnKeyframeRequest func()
	OnClosed          func()
}

// AuthFunc authenticates an inbound UDP datagram carrying token from remote.
// Returning ok=false silently drops the datagram (zero amplification).
type AuthFunc func(token uint64, remote net.Addr) (AuthResult, bool)

// PacketListener multiplexes multiple desktop FastStream peers over a single
// host net.PacketConn (e.g. *net.UDPConn on LAN/Direct or tsnet.ListenPacket).
type PacketListener struct {
	pc       net.PacketConn
	hub      *Hub
	auth     AuthFunc
	mu       sync.Mutex
	sessions map[string]*muxPeerConn
	closed   atomic.Bool
	done     chan struct{}
}

// NewPacketListener starts serving authenticated FastStream peers on pc and
// registers each admitted peer into hub for single-encode dual-plane fan-out.
func NewPacketListener(pc net.PacketConn, hub *Hub, auth AuthFunc) (*PacketListener, error) {
	if pc == nil {
		return nil, errors.New("faststream: nil PacketConn")
	}
	if hub == nil {
		return nil, errors.New("faststream: nil Hub")
	}
	if auth == nil {
		return nil, errors.New("faststream: nil AuthFunc")
	}
	l := &PacketListener{
		pc:       pc,
		hub:      hub,
		auth:     auth,
		sessions: make(map[string]*muxPeerConn),
		done:     make(chan struct{}),
	}
	go l.readLoop()
	return l, nil
}

// Addr returns the listener's local network address.
func (l *PacketListener) Addr() net.Addr {
	return l.pc.LocalAddr()
}

// Port returns the bound UDP port, or 0 if unavailable.
func (l *PacketListener) Port() int {
	if ua, ok := l.pc.LocalAddr().(*net.UDPAddr); ok {
		return ua.Port
	}
	return 0
}

// Close stops accepting datagrams and closes all active demuxed peer flows.
func (l *PacketListener) Close() error {
	if !l.closed.CompareAndSwap(false, true) {
		return nil
	}
	err := l.pc.Close()
	<-l.done
	l.mu.Lock()
	conns := make([]*muxPeerConn, 0, len(l.sessions))
	for _, c := range l.sessions {
		conns = append(conns, c)
	}
	clear(l.sessions)
	l.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	return err
}

func (l *PacketListener) readLoop() {
	defer close(l.done)
	buf := make([]byte, 64*1024)
	for {
		n, remote, err := l.pc.ReadFrom(buf)
		if err != nil {
			return
		}
		if n < AEADPrefixSize || remote == nil {
			continue
		}
		key := remote.String()

		l.mu.Lock()
		mc := l.sessions[key]
		l.mu.Unlock()

		if mc != nil {
			mc.enqueue(buf[:n])
			continue
		}

		token, encrypted, ok := PeekSessionToken(buf[:n])
		if !ok || token == 0 {
			continue
		}
		res, ok := l.auth(token, remote)
		if !ok || res.RoomID == "" || res.PeerID == "" {
			continue
		}
		// Reject plaintext packets when the grant mandates AEAD encryption.
		if len(res.AEADKey) > 0 && !encrypted {
			continue
		}

		mc = newMuxPeerConn(l, key, remote)
		l.mu.Lock()
		if l.closed.Load() {
			l.mu.Unlock()
			_ = mc.Close()
			return
		}
		if existing := l.sessions[key]; existing != nil {
			l.mu.Unlock()
			_ = mc.Close()
			existing.enqueue(buf[:n])
			continue
		}
		l.sessions[key] = mc
		l.mu.Unlock()

		minParity := res.MinParity
		if minParity <= 0 {
			minParity = 1
		}
		peer, err := NewPeer(mc, Config{
			SessionToken:      token,
			AEADKey:           res.AEADKey,
			MinParity:         minParity,
			OnInputFrame:      res.OnInputFrame,
			OnKeyframeRequest: res.OnKeyframeRequest,
		})
		if err != nil {
			_ = mc.Close()
			continue
		}
		l.hub.Attach(res.RoomID, res.PeerID, peer)
		mc.enqueue(buf[:n])
		go func(roomID, peerID string, p *Peer, onClosed func()) {
			<-p.Done()
			l.hub.Detach(roomID, peerID)
			if onClosed != nil {
				onClosed()
			}
		}(res.RoomID, res.PeerID, peer, res.OnClosed)
	}
}

func (l *PacketListener) removeSession(key string, target *muxPeerConn) {
	l.mu.Lock()
	if l.sessions[key] == target {
		delete(l.sessions, key)
	}
	l.mu.Unlock()
}

// muxPeerConn presents one remote UDP peer behind a shared net.PacketConn as a
// standard connected datagram net.Conn for faststream.NewPeer.
type muxPeerConn struct {
	parent *PacketListener
	key    string
	remote net.Addr
	inbox  chan []byte
	closed atomic.Bool
	once   sync.Once
	done   chan struct{}
}

func newMuxPeerConn(parent *PacketListener, key string, remote net.Addr) *muxPeerConn {
	return &muxPeerConn{
		parent: parent,
		key:    key,
		remote: remote,
		inbox:  make(chan []byte, 256),
		done:   make(chan struct{}),
	}
}

func (c *muxPeerConn) enqueue(raw []byte) {
	if c.closed.Load() {
		return
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)
	select {
	case c.inbox <- cp:
	default:
		// Drop oldest when a peer stalls so the shared UDP readLoop never blocks.
		select {
		case <-c.inbox:
		default:
		}
		select {
		case c.inbox <- cp:
		default:
		}
	}
}

func (c *muxPeerConn) Read(b []byte) (int, error) {
	select {
	case pkt := <-c.inbox:
		return copy(b, pkt), nil
	case <-c.done:
		return 0, net.ErrClosed
	}
}

func (c *muxPeerConn) Write(b []byte) (int, error) {
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	return c.parent.pc.WriteTo(b, c.remote)
}

func (c *muxPeerConn) Close() error {
	c.once.Do(func() {
		c.closed.Store(true)
		close(c.done)
		c.parent.removeSession(c.key, c)
	})
	return nil
}

func (c *muxPeerConn) LocalAddr() net.Addr              { return c.parent.pc.LocalAddr() }
func (c *muxPeerConn) RemoteAddr() net.Addr             { return c.remote }
func (c *muxPeerConn) SetDeadline(time.Time) error      { return nil }
func (c *muxPeerConn) SetReadDeadline(time.Time) error  { return nil }
func (c *muxPeerConn) SetWriteDeadline(time.Time) error { return nil }
