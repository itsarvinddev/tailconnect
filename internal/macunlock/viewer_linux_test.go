package macunlock

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/views"
)

type testNode struct {
	st      *ipnstate.Status
	p       *ipnstate.PeerStatus
	who     *apitype.WhoIsResponse
	checked string
}

func (n *testNode) Status(context.Context) (*ipnstate.Status, error) { return n.st, nil }
func (n *testNode) WhoIs(_ context.Context, addr string) (*apitype.WhoIsResponse, error) {
	n.checked = addr
	return n.who, nil
}

func newNode() *testNode {
	ip := netip.MustParseAddr("100.64.6.9")
	p := &ipnstate.PeerStatus{ID: "device", Online: true, InNetworkMap: true, OS: "macOS", UserID: 42, DNSName: "laptop.example.ts.net.", TailscaleIPs: []netip.Addr{ip}}
	self := &ipnstate.PeerStatus{ID: "controller", Online: true, UserID: 42, TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.6.8")}}
	st := &ipnstate.Status{TUN: true, BackendState: "Running", Self: self, Peer: map[key.NodePublic]*ipnstate.PeerStatus{{}: p}}
	who := &apitype.WhoIsResponse{Node: &tailcfg.Node{StableID: p.ID, User: p.UserID, Addresses: []netip.Prefix{netip.PrefixFrom(ip, 32)}}, UserProfile: &tailcfg.UserProfile{ID: p.UserID}}
	return &testNode{st: st, p: p, who: who}
}

func TestScreenSharingOwnerIdentity(t *testing.T) {
	n := newNode()
	v := linuxViewer{node: n}
	s, err := v.Status(t.Context())
	if err != nil || !reflect.DeepEqual(s.Devices, []Device{{ID: "device", Name: "laptop", IP: "100.64.6.9"}}) || n.checked != "" {
		t.Fatalf("unexpected discovery %#v %v", s, err)
	}
	if route, err := v.resolve(t.Context(), "device"); err != nil ||
		route.target.Addr() != n.p.TailscaleIPs[0] || route.source != n.st.Self.TailscaleIPs[0] ||
		n.checked != "100.64.6.9:5900" {
		t.Fatalf("resolution %+v %s %v", route, n.checked, err)
	}
	if _, err := v.resolve(t.Context(), "100.64.6.9"); !errors.Is(err, ErrIdentity) {
		t.Fatal("accepted a raw address")
	}
	expired := time.Now().Add(-time.Hour)
	for name, alter := range map[string]func(*testNode){
		"duplicate stable ID":  func(n *testNode) { n.st.Peer[key.NewNode().Public()] = n.p },
		"offline":              func(n *testNode) { n.p.Online = false },
		"self":                 func(n *testNode) { n.p.ID = n.st.Self.ID },
		"self address":         func(n *testNode) { n.p.TailscaleIPs = n.st.Self.TailscaleIPs },
		"no local IP":          func(n *testNode) { n.st.Self.TailscaleIPs = nil },
		"non-tailnet local IP": func(n *testNode) { n.st.Self.TailscaleIPs[0] = netip.MustParseAddr("192.168.0.2") },
		"not running":          func(n *testNode) { n.st.BackendState = "Stopped" },
		"userspace":            func(n *testNode) { n.st.TUN = false },
		"other owner":          func(n *testNode) { n.p.UserID++ },
		"unmapped":             func(n *testNode) { n.p.InNetworkMap = false },
		"tagged":               func(n *testNode) { tags := views.SliceOf([]string{"tag:service"}); n.p.Tags = &tags },
		"share":                func(n *testNode) { n.p.ShareeNode = true },
		"other platform":       func(n *testNode) { n.p.OS = "windows" },
		"expired":              func(n *testNode) { n.p.KeyExpiry = &expired },
		"outside tailnet":      func(n *testNode) { n.p.TailscaleIPs[0] = netip.MustParseAddr("127.0.0.1") },
		"stale device":         func(n *testNode) { n.who.Node.StableID = "other" },
		"subnet":               func(n *testNode) { n.who.Node.Addresses = []netip.Prefix{netip.MustParsePrefix("100.64.6.0/24")} },
		"shared":               func(n *testNode) { n.who.Node.Sharer = 9 },
		"changed owner":        func(n *testNode) { n.who.UserProfile.ID++ },
		"no whois":             func(n *testNode) { n.who = nil },
		"expired whois":        func(n *testNode) { n.who.Node.KeyExpiry = expired },
	} {
		t.Run(name, func(t *testing.T) {
			n := newNode()
			alter(n)
			if _, err := (&linuxViewer{node: n}).resolve(t.Context(), "device"); err == nil {
				t.Fatal("identity check accepted unsafe selection")
			}
		})
	}
}

type authOffer struct {
	*bytes.Reader
	written bytes.Buffer
}

func (a *authOffer) Write(data []byte) (int, error) { return a.written.Write(data) }

func TestScreenSharingPreflightStopsBeforeAuth(t *testing.T) {
	for _, tc := range []struct {
		offer string
		ok    bool
	}{
		{"RFB 003.889\n\x02\x1e\x23", true},
		{"RFB 003.008\n\x01\x1e", true},
		{"RFB 003.008\n\x02\x01\x1e", false},
		{"RFB 003.889\n\x02\x1e\x02", false},
		{"RFB 003.889\n\x01\x02", false},
		{"RFB 003.889\n\x00", false},
		{"RFB 003.889\n\xff\x1e", false},
		{"RFB 003.003\n\x01\x1e", false},
		{"bad", false},
	} {
		a := &authOffer{Reader: bytes.NewReader([]byte(tc.offer))}
		err := checkAccountAuth(a)
		if (err == nil) != tc.ok {
			t.Fatalf("%q: %v", tc.offer, err)
		}
		if sent := a.written.String(); sent != "" && sent != "RFB 003.008\n" {
			t.Fatal("preflight tried authentication")
		}
	}
}

// Wrap a net.Pipe so preflight can test the exact route without a real peer.
type viewerPipe struct {
	net.Conn
	local, remote *net.TCPAddr
	deadline      time.Time
}

func (c *viewerPipe) LocalAddr() net.Addr  { return c.local }
func (c *viewerPipe) RemoteAddr() net.Addr { return c.remote }
func (c *viewerPipe) SetDeadline(d time.Time) error {
	c.deadline = d
	return c.Conn.SetDeadline(d)
}

func testViewerPipe(t *testing.T) (*linuxViewer, *testNode, *viewerPipe, net.Conn) {
	t.Helper()
	n := newNode()
	client, server := net.Pipe()
	t.Cleanup(func() { client.Close(); server.Close() })
	server.SetDeadline(time.Now().Add(3 * time.Second))
	c := &viewerPipe{
		Conn:   client,
		local:  net.TCPAddrFromAddrPort(netip.MustParseAddrPort("100.64.6.8:12345")),
		remote: net.TCPAddrFromAddrPort(netip.MustParseAddrPort("100.64.6.9:5900")),
	}
	dialed := false
	v := &linuxViewer{node: n, dial: func(_ context.Context, network, addr string) (net.Conn, error) {
		if dialed || network != "tcp4" || addr != "100.64.6.9:5900" {
			t.Fatalf("unexpected dial: %s %s", network, addr)
		}
		dialed = true
		return c, nil
	}}
	return v, n, c, server
}

func sendOffer(server net.Conn, offer string) error {
	if _, err := io.WriteString(server, "RFB 003.889\n"); err != nil {
		return err
	}
	var reply [12]byte
	if _, err := io.ReadFull(server, reply[:]); err != nil {
		return err
	}
	if string(reply[:]) != "RFB 003.008\n" {
		return errors.New("bad version reply")
	}
	_, err := io.WriteString(server, offer)
	return err
}

func TestScreenSharingHandoff(t *testing.T) {
	v, _, client, server := testViewerPipe(t)
	done := make(chan error, 1)
	go func() { done <- sendOffer(server, "\x02\x1e\x23!") }()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	conn, err := v.connect(ctx, "device")
	cancel()
	if err != nil || conn != client || !client.deadline.IsZero() {
		t.Fatalf("expected the preflight socket with its deadline cleared: %v", err)
	}
	// Bytes following the offer must be readable after the request ends.
	var b [1]byte
	if _, err := io.ReadFull(conn, b[:]); err != nil || b[0] != '!' {
		t.Fatalf("handoff lost bytes: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestScreenSharingClosesRejectedOffer(t *testing.T) {
	v, _, _, server := testViewerPipe(t)
	done := make(chan error, 1)
	go func() { done <- sendOffer(server, "\x02\x1e\x02") }()
	if conn, err := v.connect(t.Context(), "device"); conn != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("accepted a legacy VNC password option: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := server.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("rejected socket still open or sent data: %v", err)
	}
}

func TestScreenSharingEmbeddedLaunch(t *testing.T) {
	v, _, _, server := testViewerPipe(t)
	const dashboard = "http://127.0.0.1:7443"
	if !embeddedAvailable() {
		v.dial = func(context.Context, string, string) (net.Conn, error) {
			t.Fatal("contacted a Mac without an embedded client")
			return nil, ErrViewer
		}
		if session, err := v.Launch(t.Context(), "device", dashboard); session != nil || !errors.Is(err, ErrViewer) {
			t.Fatalf("missing viewer: %v", err)
		}
		return
	}
	done := make(chan error, 1)
	go func() { done <- sendOffer(server, "\x01\x1e") }()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	session, err := v.Launch(ctx, "device", dashboard)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if origin, ticket := session.Address(); origin == "" || origin == dashboard || ticket == "" {
		t.Fatal("expected a separate local origin and private ticket")
	}
	session.Stop()
	if err := session.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := server.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("stopped session remained open or selected authentication before attachment: %v", err)
	}
}

func TestScreenSharingRejectsChangedRoute(t *testing.T) {
	for name, alter := range map[string]func(*testNode){
		"offline":            func(n *testNode) { n.p.Online = false },
		"peer reassigned":    func(n *testNode) { n.who.Node.StableID = "new-mac" },
		"controller changed": func(n *testNode) { n.st.Self.ID = "other-controller" },
		"account changed": func(n *testNode) {
			n.st.Self.UserID++
			n.p.UserID++
			n.who.Node.User++
			n.who.UserProfile.ID++
		},
		"peer address changed": func(n *testNode) {
			ip := netip.MustParseAddr("100.64.6.11")
			n.p.TailscaleIPs[0] = ip
			n.who.Node.Addresses[0] = netip.PrefixFrom(ip, 32)
		},
	} {
		t.Run(name, func(t *testing.T) {
			v, n, _, server := testViewerPipe(t)
			done := make(chan error, 1)
			go func() {
				done <- sendOffer(server, "\x01\x1e")
			}()
			dial := v.dial
			v.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				alter(n)
				return dial(ctx, network, addr)
			}
			if conn, err := v.connect(t.Context(), "device"); conn != nil || !errors.Is(err, ErrIdentity) {
				t.Fatalf("accepted changed identity: %v", err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if _, err := server.Read(make([]byte, 1)); err != io.EOF {
				t.Fatalf("connection still open or used for authentication: %v", err)
			}
		})
	}
}

func TestScreenSharingRejectsUnexpectedSocketEndpoints(t *testing.T) {
	for _, change := range []func(*viewerPipe){
		func(c *viewerPipe) { c.local.IP = net.IPv4(192, 168, 1, 10) },
		func(c *viewerPipe) { c.remote.IP = net.IPv4(100, 75, 64, 50) },
		func(c *viewerPipe) { c.remote.Port = 5901 },
	} {
		v, _, client, server := testViewerPipe(t)
		change(client)
		if conn, err := v.connect(t.Context(), "device"); conn != nil || !errors.Is(err, ErrIdentity) {
			t.Fatalf("accepted wrong socket: %v", err)
		}
		if _, err := server.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("connection still open or sent data: %v", err)
		}
	}
}

func TestScreenSharingCancelDuringHandshake(t *testing.T) {
	v, _, _, server := testViewerPipe(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		// Send a partial banner and leave the read blocked without a deadline.
		_, err := io.WriteString(server, "RFB")
		cancel()
		done <- err
	}()
	if conn, err := v.connect(ctx, "device"); conn != nil || !errors.Is(err, ErrUnreachable) {
		t.Fatalf("cancelled launch returned %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := server.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("canceled socket was not closed: %v", err)
	}
}

// Bench the in-memory selection work separately from Tailscale daemon calls.
func BenchmarkScreenSharingResolve(b *testing.B) {
	for _, size := range []int{10, 100, 1000} {
		b.Run(fmt.Sprintf("%d-Macs", size), func(b *testing.B) {
			n := newNode()
			for i := 1; i < size; i++ {
				p := *n.p
				p.ID = tailcfg.StableNodeID(fmt.Sprintf("device-%d", i))
				p.DNSName = fmt.Sprintf("laptop-%d.example.ts.net.", i)
				p.TailscaleIPs = []netip.Addr{netip.AddrFrom4([4]byte{100, 80, byte(i >> 8), byte(i)})}
				n.st.Peer[key.NewNode().Public()] = &p
			}
			v := linuxViewer{node: n}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := v.resolve(b.Context(), "device"); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
