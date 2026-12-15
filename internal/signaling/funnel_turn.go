package signaling

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/turn/v5"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const funnelTURNRealm = "tailassist"

// FunnelICEProvider is optionally implemented by a FunnelController that runs
// an embedded TURN-over-TLS relay alongside the HTTPS Funnel listener.
type FunnelICEProvider interface {
	FunnelICEServer() (protocol.ICEServer, bool)
}

// funnelTURNRelay embeds a self-hosted TURN-over-TLS relay (`pion/turn/v5`) on
// Tailscale Funnel port :10000 (`turns:<magicDNS>:10000?transport=tcp`).
//
// Why this exists:
//   - Cross-account Public Funnel guests lack a shared WireGuard tunnel to the
//     host. When either side is behind Symmetric NAT / CGNAT, STUN-only WebRTC
//     cannot punch a direct UDP hole, blocking voice, camera, and screen-share.
//   - Running TURN-over-TLS on Tailscale Funnel :10000 tunnels WebRTC media
//     through Tailscale's global TLS ingress straight into this host process,
//     then hands packets over local host UDP to Pion's HostMiniSFU.
//   - Zero third-party TURN servers required; media remains 100% end-to-end
//     DTLS-SRTP encrypted.
//   - Security invariant: PermissionHandler strictly permits relaying ONLY to
//     this host's own local interface IPs (never an open relay to LAN/internet),
//     and ephemeral random credentials are exposed only via room-token-protected
//     GET /api/ice.
type funnelTURNRelay struct {
	server     *turn.Server
	listener   net.Listener
	iceServer  protocol.ICEServer
	relayIP    net.IP
	closeOnce  sync.Once
	localIPsMu sync.RWMutex
	localIPs   map[netip.Addr]struct{}
}

func randomHexString(byteLen int) (string, error) {
	buf := make([]byte, byteLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// detectHostRelayIPv4 returns this host's primary non-loopback IPv4 address
// (used as TURN XOR-RELAYED-ADDRESS so the host's own Pion PeerConnection can
// send/receive local UDP packets directly to/from the embedded TURN sockets
// without hitting NAT, while remaining acceptable to all browsers).
func detectHostRelayIPv4() net.IP {
	// Dialing UDP does not transmit any packets; the kernel simply selects the
	// default outbound interface IPv4.
	if conn, err := net.Dial("udp4", "1.1.1.1:53"); err == nil {
		localAddr, ok := conn.LocalAddr().(*net.UDPAddr)
		_ = conn.Close()
		if ok && localAddr != nil && localAddr.IP != nil {
			if v4 := localAddr.IP.To4(); v4 != nil && !v4.IsLoopback() && !v4.IsUnspecified() {
				return v4
			}
		}
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil {
				if v4 := ipNet.IP.To4(); v4 != nil && !v4.IsLoopback() && !v4.IsLinkLocalUnicast() && !v4.IsUnspecified() {
					return v4
				}
			}
		}
	}
	return net.ParseIP("127.0.0.1")
}

// detectHostRelayIPv6 returns a local IPv6 address (preferring non-loopback
// unicast, falling back to ::1) for dual-stack TURN clients requesting IPv6
// relay allocations.
func detectHostRelayIPv6() net.IP {
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil {
				ip := ipNet.IP
				if ip.To4() == nil && ip.To16() != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() {
					return ip
				}
			}
		}
	}
	return net.ParseIP("::1")
}

// dualStackLocalRelayGenerator allocates local UDP/TCP relay sockets matching
// whichever address family (IPv4 or IPv6) the TURN client or tsnet Funnel
// listener requests, preventing 508 errors when tsnet accepts on IPv6 ULA or a
// browser requests IPv6 relay allocations.
type dualStackLocalRelayGenerator struct {
	relayIPv4 net.IP
	relayIPv6 net.IP
}

func (g *dualStackLocalRelayGenerator) Validate() error {
	if g.relayIPv4 == nil && g.relayIPv6 == nil {
		return errors.New("at least one local relay IP is required")
	}
	return nil
}

func (g *dualStackLocalRelayGenerator) AllocatePacketConn(conf turn.AllocateListenerConfig) (net.PacketConn, net.Addr, error) {
	portStr := strconv.Itoa(conf.RequestedPort)
	if conf.Network == "udp6" && g.relayIPv6 != nil {
		conn, err := net.ListenPacket("udp6", net.JoinHostPort("::", portStr))
		if err != nil {
			return nil, nil, err
		}
		udpAddr, ok := conn.LocalAddr().(*net.UDPAddr)
		if !ok {
			_ = conn.Close()
			return nil, nil, errors.New("unexpected non-UDP local address")
		}
		return conn, &net.UDPAddr{IP: g.relayIPv6, Port: udpAddr.Port}, nil
	}
	conn, err := net.ListenPacket("udp4", net.JoinHostPort("0.0.0.0", portStr))
	if err != nil {
		return nil, nil, err
	}
	udpAddr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		_ = conn.Close()
		return nil, nil, errors.New("unexpected non-UDP local address")
	}
	return conn, &net.UDPAddr{IP: g.relayIPv4, Port: udpAddr.Port}, nil
}

func (g *dualStackLocalRelayGenerator) AllocateListener(conf turn.AllocateListenerConfig) (net.Listener, net.Addr, error) {
	portStr := strconv.Itoa(conf.RequestedPort)
	if conf.Network == "tcp6" && g.relayIPv6 != nil {
		ln, err := net.Listen("tcp6", net.JoinHostPort("::", portStr))
		if err != nil {
			return nil, nil, err
		}
		tcpAddr, ok := ln.Addr().(*net.TCPAddr)
		if !ok {
			_ = ln.Close()
			return nil, nil, errors.New("unexpected non-TCP local address")
		}
		return ln, &net.TCPAddr{IP: g.relayIPv6, Port: tcpAddr.Port}, nil
	}
	ln, err := net.Listen("tcp4", net.JoinHostPort("0.0.0.0", portStr))
	if err != nil {
		return nil, nil, err
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return nil, nil, errors.New("unexpected non-TCP local address")
	}
	return ln, &net.TCPAddr{IP: g.relayIPv4, Port: tcpAddr.Port}, nil
}

func (g *dualStackLocalRelayGenerator) AllocateConn(conf turn.AllocateConnConfig) (net.Conn, error) {
	d := &net.Dialer{LocalAddr: conf.LocalAddr}
	return d.Dial(conf.Network, conf.RemoteAddr.String())
}

func snapshotLocalHostIPs(extra ...net.IP) map[netip.Addr]struct{} {
	set := make(map[netip.Addr]struct{}, 8)
	add := func(ip net.IP) {
		if ip == nil {
			return
		}
		if addr, ok := netip.AddrFromSlice(ip); ok {
			set[addr.Unmap()] = struct{}{}
		}
	}
	add(net.ParseIP("127.0.0.1"))
	add(net.ParseIP("::1"))
	for _, ip := range extra {
		add(ip)
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok {
				add(ipNet.IP)
			}
		}
	}
	return set
}

func (r *funnelTURNRelay) allowPeerIP(peerIP net.IP) bool {
	if peerIP == nil {
		return false
	}
	addr, ok := netip.AddrFromSlice(peerIP)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	r.localIPsMu.RLock()
	_, allowed := r.localIPs[addr]
	r.localIPsMu.RUnlock()
	if allowed {
		return true
	}
	// Refresh once in case a host NIC / VPN IP changed after startup.
	refreshed := snapshotLocalHostIPs(r.relayIP)
	r.localIPsMu.Lock()
	r.localIPs = refreshed
	_, allowed = refreshed[addr]
	r.localIPsMu.Unlock()
	return allowed
}

// funnelTURNHandshakeTimeout bounds the TLS handshake of a Funnel TURN client.
// pion/turn applies the same limit itself, but only to a bare *tls.Conn.
const funnelTURNHandshakeTimeout = 10 * time.Second

// stableAddrListener records each accepted connection's addresses at accept
// time. A tsnet (gVisor) connection reports a nil RemoteAddr once its endpoint
// has closed, while buffered data can still be read. pion/turn reads the
// address for every packet: a nil one panics in handleDataPacket and takes the
// whole app down mid-session, and at disconnect it leaves the allocation and
// its relay socket behind until they expire.
type stableAddrListener struct {
	net.Listener
}

func (l stableAddrListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		remote, local := conn.RemoteAddr(), conn.LocalAddr()
		if remote == nil || local == nil {
			// Already gone before the relay saw it.
			_ = conn.Close()
			continue
		}
		return &stableAddrConn{Conn: conn, remote: remote, local: local}, nil
	}
}

type stableAddrConn struct {
	net.Conn
	remote, local net.Addr

	handshakeOnce sync.Once
	handshakeErr  error
}

func (c *stableAddrConn) RemoteAddr() net.Addr { return c.remote }
func (c *stableAddrConn) LocalAddr() net.Addr  { return c.local }

// handshake keeps the bounded TLS handshake that pion/turn gives a bare
// *tls.Conn, which this wrapper hides from it.
func (c *stableAddrConn) handshake() error {
	c.handshakeOnce.Do(func() {
		tlsConn, ok := c.Conn.(*tls.Conn)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), funnelTURNHandshakeTimeout)
		defer cancel()
		c.handshakeErr = tlsConn.HandshakeContext(ctx)
	})
	return c.handshakeErr
}

func (c *stableAddrConn) Read(b []byte) (int, error) {
	if err := c.handshake(); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}

func (c *stableAddrConn) Write(b []byte) (int, error) {
	if err := c.handshake(); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

func startFunnelTURN(ln net.Listener, publicHost string, port int, scheme string, logger *slog.Logger) (*funnelTURNRelay, error) {
	if ln == nil {
		return nil, errors.New("funnel TURN listener is required")
	}
	ln = stableAddrListener{Listener: ln}
	cleanHost := strings.TrimSuffix(strings.TrimSpace(publicHost), ".")
	if cleanHost == "" {
		return nil, errors.New("public host is required for funnel TURN")
	}
	if port <= 0 {
		return nil, errors.New("valid funnel TURN port is required")
	}
	if scheme == "" {
		scheme = "turns"
	}

	userHex, err := randomHexString(8)
	if err != nil {
		return nil, fmt.Errorf("generate TURN username: %w", err)
	}
	passHex, err := randomHexString(16)
	if err != nil {
		return nil, fmt.Errorf("generate TURN credential: %w", err)
	}
	username := "ta_" + userHex
	authKey := turn.GenerateAuthKey(username, funnelTURNRealm, passHex)

	relayIP := detectHostRelayIPv4()
	relayIPv6 := detectHostRelayIPv6()
	relay := &funnelTURNRelay{
		listener: ln,
		relayIP:  relayIP,
		localIPs: snapshotLocalHostIPs(relayIP, relayIPv6),
		iceServer: protocol.ICEServer{
			URLs:       []string{fmt.Sprintf("%s:%s:%d?transport=tcp", scheme, cleanHost, port)},
			Username:   username,
			Credential: passHex,
		},
	}

	turnSrv, err := turn.NewServer(turn.ServerConfig{
		Realm:               funnelTURNRealm,
		StrictAddressFamily: true, // Always default to IPv4 relay even when tsnet Funnel accepts on an IPv6 ULA/dual-stack listener.
		AuthHandler: func(ra *turn.RequestAttributes) (string, []byte, bool) {
			if ra == nil {
				return "", nil, false
			}
			if subtle.ConstantTimeCompare([]byte(ra.Username), []byte(username)) == 1 {
				return username, authKey, true
			}
			return "", nil, false
		},
		ListenerConfigs: []turn.ListenerConfig{
			{
				Listener: ln,
				RelayAddressGenerator: &dualStackLocalRelayGenerator{
					relayIPv4: relayIP,
					relayIPv6: relayIPv6,
				},
				PermissionHandler: func(_ net.Addr, peerIP net.IP) bool {
					return relay.allowPeerIP(peerIP)
				},
			},
		},
	})
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("start embedded funnel TURN server: %w", err)
	}
	relay.server = turnSrv

	if logger != nil {
		logger.Info("embedded funnel TURN-over-TLS relay active",
			"turn_url", relay.iceServer.URLs[0],
			"relay_ip", relayIP.String(),
		)
	}
	return relay, nil
}

func (r *funnelTURNRelay) ICEServer() protocol.ICEServer {
	if r == nil {
		return protocol.ICEServer{}
	}
	return protocol.ICEServer{
		URLs:       append([]string(nil), r.iceServer.URLs...),
		Username:   r.iceServer.Username,
		Credential: r.iceServer.Credential,
	}
}

func (r *funnelTURNRelay) Close() error {
	if r == nil {
		return nil
	}
	var err error
	r.closeOnce.Do(func() {
		var errs []error
		if r.server != nil {
			if closeErr := r.server.Close(); closeErr != nil {
				errs = append(errs, closeErr)
			}
		}
		if r.listener != nil {
			if closeErr := r.listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
				errs = append(errs, closeErr)
			}
		}
		err = errors.Join(errs...)
	})
	return err
}
