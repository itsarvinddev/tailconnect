package signaling

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/pion/turn/v5"
	"github.com/pion/webrtc/v4"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

type memoryTailnet struct {
	mu    sync.Mutex
	conns map[netip.AddrPort]*memoryConn
	port  uint16
}

type memoryPacket struct {
	data []byte
	from *net.UDPAddr
}

type memoryConn struct {
	network *memoryTailnet
	local   netip.AddrPort
	inbox   chan memoryPacket
	done    chan struct{}
	once    sync.Once
}

func newMemoryTailnet() *memoryTailnet {
	return &memoryTailnet{conns: make(map[netip.AddrPort]*memoryConn), port: 40000}
}

func (n *memoryTailnet) listener(ip string) rtc.TailnetListenFunc {
	addr := netip.MustParseAddr(ip)
	return func() (net.PacketConn, error) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.port++
		conn := &memoryConn{
			network: n,
			local:   netip.AddrPortFrom(addr, n.port),
			inbox:   make(chan memoryPacket, 1024),
			done:    make(chan struct{}),
		}
		n.conns[conn.local] = conn
		return conn, nil
	}
}

func (n *memoryTailnet) open() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.conns)
}

func (c *memoryConn) ReadFrom(p []byte) (int, net.Addr, error) {
	select {
	case pkt := <-c.inbox:
		return copy(p, pkt.data), pkt.from, nil
	case <-c.done:
		return 0, nil, net.ErrClosed
	}
}

func (c *memoryConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	udp, ok := addr.(*net.UDPAddr)
	if !ok {
		return 0, net.ErrClosed
	}
	select {
	case <-c.done:
		return 0, net.ErrClosed
	default:
	}
	c.network.mu.Lock()
	peer := c.network.conns[udp.AddrPort()]
	c.network.mu.Unlock()
	if peer != nil {
		select {
		case peer.inbox <- memoryPacket{data: append([]byte(nil), p...), from: net.UDPAddrFromAddrPort(c.local)}:
		default:
		}
	}
	return len(p), nil
}

func (c *memoryConn) Close() error {
	c.once.Do(func() {
		close(c.done)
		c.network.mu.Lock()
		delete(c.network.conns, c.local)
		c.network.mu.Unlock()
	})
	return nil
}

func (c *memoryConn) LocalAddr() net.Addr            { return net.UDPAddrFromAddrPort(c.local) }
func (*memoryConn) SetDeadline(time.Time) error      { return nil }
func (*memoryConn) SetReadDeadline(time.Time) error  { return nil }
func (*memoryConn) SetWriteDeadline(time.Time) error { return nil }

type packetNode struct {
	fakeTailnetProxyNode
	listen rtc.TailnetListenFunc
}

func (n *packetNode) ListenPacket() (net.PacketConn, error) { return n.listen() }

func TestBrowserReachesPrivateRoomHostThroughTailnetRelay(t *testing.T) {
	network := newMemoryTailnet()
	viewerHost := NewServer(ServerConfig{
		Version: "test",
		Manager: NewManager(ManagerConfig{HostName: "viewer"}),
		Node:    &packetNode{listen: network.listener("100.64.0.2")},
	})
	defer func() { _ = viewerHost.Close() }()
	relay, ok := viewerHost.tailnetRelayICEServer()
	if !ok {
		t.Fatal("no relay offered for a signed-in node")
	}

	api, release, err := rtc.NewTailnetPionAPI(network.listener("100.64.0.1"))
	if err != nil {
		t.Fatalf("host API: %v", err)
	}
	defer release()
	host, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("host connection: %v", err)
	}
	defer func() { _ = host.Close() }()

	// Relay-only stands in for a computer with no system Tailscale interface, where the relay is the only route.
	browser, err := webrtc.NewPeerConnection(webrtc.Configuration{
		ICETransportPolicy: webrtc.ICETransportPolicyRelay,
		ICEServers: []webrtc.ICEServer{{
			URLs:       relay.URLs,
			Username:   relay.Username,
			Credential: relay.Credential,
		}},
	})
	if err != nil {
		t.Fatalf("browser connection: %v", err)
	}
	defer func() { _ = browser.Close() }()

	received := make(chan string, 1)
	host.OnDataChannel(func(dc *webrtc.DataChannel) {
		dc.OnMessage(func(msg webrtc.DataChannelMessage) { received <- string(msg.Data) })
	})
	dc, err := browser.CreateDataChannel("control", nil)
	if err != nil {
		t.Fatalf("data channel: %v", err)
	}
	dc.OnOpen(func() { _ = dc.SendText("hello") })

	offer, err := browser.CreateOffer(nil)
	if err != nil {
		t.Fatalf("offer: %v", err)
	}
	browserReady := webrtc.GatheringCompletePromise(browser)
	if err := browser.SetLocalDescription(offer); err != nil {
		t.Fatalf("browser local description: %v", err)
	}
	<-browserReady
	if err := host.SetRemoteDescription(*browser.LocalDescription()); err != nil {
		t.Fatalf("host remote description: %v", err)
	}
	answer, err := host.CreateAnswer(nil)
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	hostReady := webrtc.GatheringCompletePromise(host)
	if err := host.SetLocalDescription(answer); err != nil {
		t.Fatalf("host local description: %v", err)
	}
	<-hostReady
	if err := browser.SetRemoteDescription(*host.LocalDescription()); err != nil {
		t.Fatalf("browser remote description: %v", err)
	}

	select {
	case got := <-received:
		if got != "hello" {
			t.Fatalf("host received %q", got)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("no data reached the host; host=%s browser=%s", host.ICEConnectionState(), browser.ICEConnectionState())
	}

	pair, err := host.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil {
		t.Fatalf("selected pair: %v", err)
	}
	if pair.Local.Address != "100.64.0.1" || pair.Remote.Address != "100.64.0.2" {
		t.Fatalf("media left the tailnet: local %s remote %s", pair.Local.Address, pair.Remote.Address)
	}

	_ = browser.Close()
	_ = host.Close()
	release()
	_ = viewerHost.Close()
	deadline := time.Now().Add(5 * time.Second)
	for network.open() != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if left := network.open(); left != 0 {
		t.Fatalf("%d tailnet sockets left open", left)
	}
}

func TestTailnetRelayRefusesOtherAddresses(t *testing.T) {
	network := newMemoryTailnet()
	conn, _, err := tailnetRelayGenerator{listen: network.listener("100.64.0.2")}.AllocatePacketConn(turn.AllocateListenerConfig{Network: "udp4"})
	if err != nil {
		t.Fatalf("allocate: %v", err)
	}
	defer func() { _ = conn.Close() }()
	for _, addr := range []string{"127.0.0.1:9", "192.168.1.10:9", "8.8.8.8:53"} {
		if _, err := conn.WriteTo([]byte("x"), net.UDPAddrFromAddrPort(netip.MustParseAddrPort(addr))); err == nil {
			t.Fatalf("relay sent to %s", addr)
		}
	}
	if _, err := conn.WriteTo([]byte("x"), net.UDPAddrFromAddrPort(netip.MustParseAddrPort("100.64.0.9:9"))); err != nil {
		t.Fatalf("relay refused a tailnet address: %v", err)
	}

	if _, _, err := (tailnetRelayGenerator{listen: network.listener("192.168.1.2")}).AllocatePacketConn(turn.AllocateListenerConfig{Network: "udp4"}); err == nil {
		t.Fatal("relay accepted a socket outside the tailnet")
	}
}

func proxiedICE(t *testing.T, node interface {
	setPlain(string)
}, srvNode func() *Server, upstreamBody string, status int) protocol.ICEServersResponse {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(upstreamBody))
	}))
	defer upstream.Close()
	node.setPlain(upstream.Listener.Addr().String())
	srv := srvNode()
	defer func() { _ = srv.Close() }()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7443/api/remote/http/100.64.1.53/api/ice?room=rm_1&token=t", nil)
	req.RemoteAddr = "127.0.0.1:51234"
	req = ownerFixture(req)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != status {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var out protocol.ICEServersResponse
	if status == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %q: %v", rec.Body.String(), err)
		}
	}
	return out
}

func (n *fakeTailnetProxyNode) setPlain(addr string) { n.plainAddr = addr }

func TestProxiedICEAddsRelayOnlyForPrivateRooms(t *testing.T) {
	network := newMemoryTailnet()
	withPackets := func() (*packetNode, func() *Server) {
		node := &packetNode{listen: network.listener("100.64.0.2")}
		return node, func() *Server {
			return NewServer(ServerConfig{Version: "test", Manager: NewManager(ManagerConfig{HostName: "viewer"}), Node: node})
		}
	}

	node, build := withPackets()
	got := proxiedICE(t, node, build, `{"ice_servers":[]}`, http.StatusOK)
	if len(got.ICEServers) != 1 || got.ICEServers[0].Credential == "" || len(got.ICEServers[0].URLs) != 1 {
		t.Fatalf("private room got %+v", got.ICEServers)
	}
	host, _, err := net.SplitHostPort(got.ICEServers[0].URLs[0][len("turn:") : len(got.ICEServers[0].URLs[0])-len("?transport=tcp")])
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("relay must listen on this computer only, got %q", got.ICEServers[0].URLs[0])
	}

	node, build = withPackets()
	got = proxiedICE(t, node, build, `{"ice_servers":[{"urls":["stun:stun.example:3478"]}]}`, http.StatusOK)
	if len(got.ICEServers) != 1 || got.ICEServers[0].URLs[0] != "stun:stun.example:3478" {
		t.Fatalf("public room servers changed: %+v", got.ICEServers)
	}

	node, build = withPackets()
	proxiedICE(t, node, build, `{"error":"nope","code":"invalid_token"}`, http.StatusUnauthorized)

	plain := &fakeTailnetProxyNode{}
	got = proxiedICE(t, plain, func() *Server {
		return NewServer(ServerConfig{Version: "test", Manager: NewManager(ManagerConfig{HostName: "viewer"}), Node: plain})
	}, `{"ice_servers":[]}`, http.StatusOK)
	if len(got.ICEServers) != 0 {
		t.Fatalf("node without tailnet sockets offered a relay: %+v", got.ICEServers)
	}
}
