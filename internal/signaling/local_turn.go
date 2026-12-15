package signaling

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pion/turn/v5"

	"github.com/itsarvinddev/tailconnect/internal/config"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type localTURNKey struct{}

// ServeDashboard supports a browser reaching a dev-local VM through a single
// forwarded TCP port. Only this loopback listener can advertise the relay.
// Other listeners can share the same handler without inheriting that ability.
func (s *Server) ServeDashboard(srv *http.Server, ln net.Listener, mode config.Mode) error {
	srv.ConnContext = withLoopbackOwner(srv.ConnContext)
	addr, tcp := ln.Addr().(*net.TCPAddr)
	if mode != config.ModeDevLocal || s.rtc == nil || !tcp || !addr.IP.IsLoopback() || len(s.ice.TURNURLs) > 0 {
		return srv.Serve(ln)
	}
	ip := detectHostRelayIPv4()
	if ip.IsLoopback() {
		return srv.Serve(ln)
	}
	httpLn, turnLn := splitDashboard(ln)
	relay, err := turn.NewServer(turn.ServerConfig{
		Realm:               funnelTURNRealm,
		StrictAddressFamily: true,
		AuthHandler:         s.localTURNAuth,
		ListenerConfigs: []turn.ListenerConfig{{
			Listener:              turnLn,
			RelayAddressGenerator: &localRelayGenerator{server: s, ip: ip},
			PermissionHandler:     func(_ net.Addr, peer net.IP) bool { return peer.Equal(ip) },
		}},
	})
	if err != nil {
		_ = httpLn.Close()
		return err
	}
	defer relay.Close()
	base := srv.BaseContext
	srv.BaseContext = func(l net.Listener) context.Context {
		ctx := context.Background()
		if base != nil {
			ctx = base(l)
		}
		return context.WithValue(ctx, localTURNKey{}, true)
	}
	return srv.Serve(httpLn)
}

// Recheck approval and expiry on TURN authentication as well as HTTP issuance.
// A room token alone never authorizes a relay allocation.
func (s *Server) localTURNSecret(user string) (participantSession, string, bool) {
	roomID, peerID, ok := strings.Cut(user, ".")
	if !ok || peerID == "" || len(user) > 256 {
		return participantSession{}, "", false
	}
	s.participantSessionMu.RLock()
	entry, issued := s.participantSessions[participantSessionKey(roomID, peerID)]
	s.participantSessionMu.RUnlock()
	if !issued || !time.Now().Before(entry.expiresAt) {
		return participantSession{}, "", false
	}
	room, member, err := s.manager.lookupRoomMember(roomID, canonicalActorID(peerID))
	if err != nil || room.Mode != protocol.RoomModeGuestFunnel || member.ApprovalState != protocol.ApprovalApproved {
		return participantSession{}, "", false
	}
	mac := hmac.New(sha256.New, entry.digest[:])
	mac.Write([]byte("loopback-turn:" + user))
	return entry, base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), true
}

func (s *Server) localTURNAuth(ra *turn.RequestAttributes) (string, []byte, bool) {
	if ra == nil {
		return "", nil, false
	}
	_, password, ok := s.localTURNSecret(ra.Username)
	if !ok {
		return "", nil, false
	}
	return ra.Username, turn.GenerateAuthKey(ra.Username, funnelTURNRealm, password), true
}

func (s *Server) localICEServer(r *http.Request, roomID string) (protocol.ICEServer, bool) {
	if r.Context().Value(localTURNKey{}) != true || r.TLS != nil || !isLoopbackCaller(r) ||
		!isLoopbackHostHeader(r.Host) || isCrossSiteFetch(r) || !isSameOriginHeader(r) {
		return protocol.ICEServer{}, false
	}
	// Use the browser's end of the forward, which may be a different port.
	host, port, err := net.SplitHostPort(r.Host)
	n, parseErr := strconv.ParseUint(port, 10, 16)
	if err != nil || parseErr != nil || n == 0 {
		return protocol.ICEServer{}, false
	}
	user := roomID + "." + r.Header.Get("X-Participant-ID")
	token := r.Header.Get("X-Participant-Session")
	if len(token) != 43 {
		return protocol.ICEServer{}, false
	}
	digest := sha256.Sum256([]byte(token))
	entry, password, ok := s.localTURNSecret(user)
	if !ok || subtle.ConstantTimeCompare(digest[:], entry.digest[:]) != 1 {
		return protocol.ICEServer{}, false
	}
	return protocol.ICEServer{URLs: []string{"turn:" + net.JoinHostPort(host, port) + "?transport=tcp"}, Username: user, Credential: password}, true
}

// The TCP tunnel carries TURN, but its local destination must always be a
// currently active UDP ICE socket belonging to the authenticated peer.
type localRelayGenerator struct {
	server *Server
	ip     net.IP
}

func (g *localRelayGenerator) Validate() error { return nil }

func (g *localRelayGenerator) AllocatePacketConn(cfg turn.AllocateListenerConfig) (net.PacketConn, net.Addr, error) {
	roomID, peerID, ok := strings.Cut(cfg.UserID, ".")
	if !ok || cfg.Network != "udp4" || cfg.RequestedPort != 0 || g.server.rtc == nil {
		return nil, nil, net.ErrClosed
	}
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: g.ip})
	if err != nil {
		return nil, nil, err
	}
	return &localRelayUDP{PacketConn: udp, generator: g, room: roomID, peer: peerID}, udp.LocalAddr(), nil
}

var errLocalTCPRelay = errors.New("local relay only allows UDP ICE sockets")

func (*localRelayGenerator) AllocateListener(turn.AllocateListenerConfig) (net.Listener, net.Addr, error) {
	return nil, nil, errLocalTCPRelay
}

func (*localRelayGenerator) AllocateConn(turn.AllocateConnConfig) (net.Conn, error) {
	return nil, errLocalTCPRelay
}

type localRelayUDP struct {
	net.PacketConn
	generator  *localRelayGenerator
	room, peer string
}

func (c *localRelayUDP) allowed(addr net.Addr) bool {
	udp, ok := addr.(*net.UDPAddr)
	return ok && udp.IP.Equal(c.generator.ip) && c.generator.server.rtc.OwnsLocalICEAddress(c.room, c.peer, udp.AddrPort())
}

func (c *localRelayUDP) WriteTo(p []byte, addr net.Addr) (int, error) {
	if !c.allowed(addr) {
		return 0, net.ErrClosed
	}
	return c.PacketConn.WriteTo(p, addr)
}

func (c *localRelayUDP) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, addr, err := c.PacketConn.ReadFrom(p)
		if err != nil || c.allowed(addr) {
			return n, addr, err
		}
	}
}
