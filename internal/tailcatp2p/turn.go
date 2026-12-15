package tailcatp2p

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync"

	"github.com/pion/turn/v5"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const tailcatTURNRealm = "tailassist-tailcat"

// tailcatTURNRelay embeds a self-hosted TURN-over-TCP relay (`pion/turn/v5`) on
// the host's Tailcat WireGuard listener (:3478).
//
// Security invariants:
//   - Only reachable inside the WireGuard + PSK encrypted Tailcat tunnel.
//   - PermissionHandler restricts relaying strictly to this host's own local
//     interface IPs (never an open relay to LAN or internet hosts).
//   - Ephemeral random credentials are minted per HostManager start/rotation
//     and returned only on room-token-gated GET /api/ice for Tailcat requests.
type tailcatTURNRelay struct {
	server     *turn.Server
	listener   net.Listener
	username   string
	password   string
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

func detectHostRelayIPv4() net.IP {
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

type localRelayGenerator struct {
	relayIPv4 net.IP
	relayIPv6 net.IP
}

func (g *localRelayGenerator) Validate() error {
	if g.relayIPv4 == nil && g.relayIPv6 == nil {
		return errors.New("at least one local relay IP is required")
	}
	return nil
}

func (g *localRelayGenerator) AllocatePacketConn(conf turn.AllocateListenerConfig) (net.PacketConn, net.Addr, error) {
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

func (g *localRelayGenerator) AllocateListener(conf turn.AllocateListenerConfig) (net.Listener, net.Addr, error) {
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

func (g *localRelayGenerator) AllocateConn(conf turn.AllocateConnConfig) (net.Conn, error) {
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

func (r *tailcatTURNRelay) allowPeerIP(peerIP net.IP) bool {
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
	refreshed := snapshotLocalHostIPs(r.relayIP)
	r.localIPsMu.Lock()
	r.localIPs = refreshed
	_, allowed = refreshed[addr]
	r.localIPsMu.Unlock()
	return allowed
}

func startTailcatTURN(ln net.Listener) (*tailcatTURNRelay, error) {
	if ln == nil {
		return nil, errors.New("tailcat TURN listener is required")
	}
	userHex, err := randomHexString(8)
	if err != nil {
		return nil, fmt.Errorf("generate tailcat TURN username: %w", err)
	}
	passHex, err := randomHexString(16)
	if err != nil {
		return nil, fmt.Errorf("generate tailcat TURN credential: %w", err)
	}
	username := "ta-tc-" + userHex
	authKey := turn.GenerateAuthKey(username, tailcatTURNRealm, passHex)

	relayIPv4 := detectHostRelayIPv4()
	relayIPv6 := detectHostRelayIPv6()
	relay := &tailcatTURNRelay{
		listener: ln,
		username: username,
		password: passHex,
		relayIP:  relayIPv4,
		localIPs: snapshotLocalHostIPs(relayIPv4, relayIPv6),
	}

	srv, err := turn.NewServer(turn.ServerConfig{
		Realm:               tailcatTURNRealm,
		StrictAddressFamily: true, // Always default to IPv4 relay even when Tailcat accepts on IPv6 ULA.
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
				RelayAddressGenerator: &localRelayGenerator{
					relayIPv4: relayIPv4,
					relayIPv6: relayIPv6,
				},
				PermissionHandler: func(_ net.Addr, peerIP net.IP) bool {
					return relay.allowPeerIP(peerIP)
				},
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("start embedded tailcat TURN server: %w", err)
	}
	relay.server = srv
	return relay, nil
}

func (r *tailcatTURNRelay) ICEServerForLocalPort(port int) protocol.ICEServer {
	return protocol.ICEServer{
		URLs:       []string{fmt.Sprintf("turn:127.0.0.1:%d?transport=tcp", port)},
		Username:   r.username,
		Credential: r.password,
	}
}

func (r *tailcatTURNRelay) Close() error {
	var err error
	r.closeOnce.Do(func() {
		if r.server != nil {
			err = r.server.Close()
		}
		if r.listener != nil {
			_ = r.listener.Close()
		}
	})
	return err
}
