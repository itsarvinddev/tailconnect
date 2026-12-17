package faststream

import (
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxUDPDatagramSize = 64 * 1024
	muxInboxCapacity   = 256
)

type AuthResult struct {
	RoomID            string
	PeerID            string
	AEADKey           []byte
	MinParity         int
	OnInputFrame      func(data []byte)
	OnKeyframeRequest func()
	OnClosed          func()
}

type AuthFunc func(token uint64, remote net.Addr) (AuthResult, bool)

type PacketListener struct {
	pc       net.PacketConn
	hub      *Hub
	auth     AuthFunc
	mu       sync.Mutex
	sessions map[string]*muxPeerConn
	closed   atomic.Bool
	done     chan struct{}
}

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

func (l *PacketListener) Addr() net.Addr {
	return l.pc.LocalAddr()
}

func (l *PacketListener) Port() int {
	if ua, ok := l.pc.LocalAddr().(*net.UDPAddr); ok {
		return ua.Port
	}
	return 0
}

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
	buf := make([]byte, maxUDPDatagramSize)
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
			mc.enqueueDropOldest(buf[:n])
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
			existing.enqueueDropOldest(buf[:n])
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
		mc.enqueueDropOldest(buf[:n])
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
		inbox:  make(chan []byte, muxInboxCapacity),
		done:   make(chan struct{}),
	}
}

func (c *muxPeerConn) enqueueDropOldest(raw []byte) {
	if c.closed.Load() {
		return
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)
	select {
	case c.inbox <- cp:
	default:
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
