package signaling

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"

	"github.com/pion/turn/v5"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

const (
	tailnetRelayRealm   = "tailconnect-tailnet"
	tailnetRelayUser    = "viewer"
	maxICEResponseBytes = 64 << 10
)

// Browsers only see operating system interfaces, and the built-in Tailscale node is not one of them, so their media is relayed through it.
type tailnetRelay struct {
	mu       sync.Mutex
	server   *turn.Server
	addr     string
	password string
}

func (s *Server) tailnetListen() rtc.TailnetListenFunc {
	listener, ok := s.node.(tailnet.PacketListener)
	if !ok {
		return nil
	}
	return listener.ListenPacket
}

func (s *Server) tailnetRelayICEServer() (protocol.ICEServer, bool) {
	listen := s.tailnetListen()
	if listen == nil || !s.node.Status().Ready {
		return protocol.ICEServer{}, false
	}
	relay := &s.tailnetRelay
	relay.mu.Lock()
	defer relay.mu.Unlock()
	if relay.server == nil {
		if err := relay.start(listen); err != nil {
			return protocol.ICEServer{}, false
		}
	}
	return protocol.ICEServer{
		URLs:       []string{"turn:" + relay.addr + "?transport=tcp"},
		Username:   tailnetRelayUser,
		Credential: relay.password,
	}, true
}

func (t *tailnetRelay) start(listen rtc.TailnetListenFunc) error {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	password := base64.RawURLEncoding.EncodeToString(secret)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	key := turn.GenerateAuthKey(tailnetRelayUser, tailnetRelayRealm, password)
	server, err := turn.NewServer(turn.ServerConfig{
		Realm:               tailnetRelayRealm,
		StrictAddressFamily: true,
		AuthHandler: func(ra *turn.RequestAttributes) (string, []byte, bool) {
			if ra == nil || ra.Username != tailnetRelayUser {
				return "", nil, false
			}
			return tailnetRelayUser, key, true
		},
		ListenerConfigs: []turn.ListenerConfig{{
			Listener:              ln,
			RelayAddressGenerator: tailnetRelayGenerator{listen: listen},
			PermissionHandler:     func(_ net.Addr, peer net.IP) bool { return rtc.IsTailnetIP(peer) },
		}},
	})
	if err != nil {
		_ = ln.Close()
		return err
	}
	t.server, t.addr, t.password = server, ln.Addr().String(), password
	return nil
}

func (t *tailnetRelay) close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.server == nil {
		return nil
	}
	err := t.server.Close()
	t.server, t.addr, t.password = nil, "", ""
	return err
}

type tailnetRelayGenerator struct {
	listen rtc.TailnetListenFunc
}

func (tailnetRelayGenerator) Validate() error { return nil }

func (g tailnetRelayGenerator) AllocatePacketConn(cfg turn.AllocateListenerConfig) (net.PacketConn, net.Addr, error) {
	if cfg.Network != "udp4" || cfg.RequestedPort != 0 {
		return nil, nil, net.ErrClosed
	}
	conn, err := g.listen()
	if err != nil {
		return nil, nil, err
	}
	addr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || !rtc.IsTailnetIP(addr.IP) {
		_ = conn.Close()
		return nil, nil, net.ErrClosed
	}
	return tailnetOnlyPacketConn{conn}, addr, nil
}

var errTailnetRelayUDPOnly = errors.New("tailnet relay only carries UDP")

func (tailnetRelayGenerator) AllocateListener(turn.AllocateListenerConfig) (net.Listener, net.Addr, error) {
	return nil, nil, errTailnetRelayUDPOnly
}

func (tailnetRelayGenerator) AllocateConn(turn.AllocateConnConfig) (net.Conn, error) {
	return nil, errTailnetRelayUDPOnly
}

type tailnetOnlyPacketConn struct {
	net.PacketConn
}

func tailnetPeerAddr(addr net.Addr) bool {
	udp, ok := addr.(*net.UDPAddr)
	return ok && rtc.IsTailnetIP(udp.IP)
}

func (c tailnetOnlyPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if !tailnetPeerAddr(addr) {
		return 0, net.ErrClosed
	}
	return c.PacketConn.WriteTo(p, addr)
}

func (c tailnetOnlyPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, addr, err := c.PacketConn.ReadFrom(p)
		if err != nil || tailnetPeerAddr(addr) {
			return n, addr, err
		}
	}
}

// A private room's host answers with no ICE servers, because it expects both sides to reach tailnet addresses unaided.
func (s *Server) addTailnetRelay(resp *http.Response) error {
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "" {
		return nil
	}
	upstream := resp.Body
	raw, err := io.ReadAll(io.LimitReader(upstream, maxICEResponseBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxICEResponseBytes {
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(raw), upstream), upstream}
		return nil
	}
	_ = upstream.Close()
	body := raw
	var parsed protocol.ICEServersResponse
	if json.Unmarshal(raw, &parsed) == nil && len(parsed.ICEServers) == 0 {
		if relay, ok := s.tailnetRelayICEServer(); ok {
			parsed.ICEServers = []protocol.ICEServer{relay}
			if encoded, err := json.Marshal(parsed); err == nil {
				body = encoded
			}
		}
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	resp.Header.Set("Cache-Control", "no-store")
	return nil
}
