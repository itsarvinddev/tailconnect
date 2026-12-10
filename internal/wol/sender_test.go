package wol

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

// loopbackListener opens an ephemeral UDP socket on 127.0.0.1 so a wake can be
// asserted end to end without touching a real NIC or a real LAN.
func loopbackListener(t *testing.T) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func readDatagram(t *testing.T, conn *net.UDPConn) []byte {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	buf := make([]byte, 2048)
	n, _, err := conn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("ReadFromUDP: %v", err)
	}
	return buf[:n]
}

func TestSenderWakeDeliversMagicPacket(t *testing.T) {
	conn := loopbackListener(t)
	port := conn.LocalAddr().(*net.UDPAddr).Port

	mac, err := ParseMAC("aa:bb:cc:dd:ee:ff")
	if err != nil {
		t.Fatalf("ParseMAC: %v", err)
	}

	sender := &Sender{
		Port:      port,
		Enumerate: func() ([]Interface, error) { return nil, nil },
		// 127.0.0.1 is deliberately not an allowed wake destination in
		// production; granting it here is what keeps the round trip hermetic.
		Allow: func(ip net.IP, _ []Interface) bool { return ip.IsLoopback() },
	}

	via, err := sender.Wake(context.Background(), mac, net.IPv4(127, 0, 0, 1))
	if err != nil {
		t.Fatalf("Wake: %v", err)
	}
	if via != "127.0.0.1" {
		t.Fatalf("via = %q, want 127.0.0.1", via)
	}

	got := readDatagram(t, conn)
	want := MagicPacket(mac)
	if !bytes.Equal(got, want) {
		t.Fatalf("received %d bytes %x, want the %d-byte magic packet", len(got), got, len(want))
	}
	if len(got) != 102 {
		t.Fatalf("datagram length = %d, want 102", len(got))
	}
}

func TestSenderWakeWithoutExplicitBroadcastUsesEnumeratedSegments(t *testing.T) {
	conn := loopbackListener(t)
	port := conn.LocalAddr().(*net.UDPAddr).Port

	mac, err := ParseMAC("aa:bb:cc:dd:ee:ff")
	if err != nil {
		t.Fatalf("ParseMAC: %v", err)
	}

	sender := &Sender{
		Port: port,
		Enumerate: func() ([]Interface, error) {
			return []Interface{{
				Name:      "lo-test",
				IP:        "127.0.0.1",
				Broadcast: "127.0.0.1",
				Subnet:    "127.0.0.0/8",
			}}, nil
		},
		// Rejecting the limited broadcast keeps the fan-out off the real LAN.
		Allow: func(ip net.IP, _ []Interface) bool { return ip.IsLoopback() },
	}

	via, err := sender.Wake(context.Background(), mac, nil)
	if err != nil {
		t.Fatalf("Wake: %v", err)
	}
	if via != "lo-test 127.0.0.1" {
		t.Fatalf("via = %q, want \"lo-test 127.0.0.1\"", via)
	}

	got := readDatagram(t, conn)
	if !bytes.Equal(got, MagicPacket(mac)) {
		t.Fatalf("received %d bytes, want the 102-byte magic packet", len(got))
	}
}

func TestSenderRejectsUnauthorizedDestinations(t *testing.T) {
	mac, err := ParseMAC("aa:bb:cc:dd:ee:ff")
	if err != nil {
		t.Fatalf("ParseMAC: %v", err)
	}

	// Production defaults: the guard must stop every one of these before a
	// single byte reaches a socket.
	sender := &Sender{Enumerate: func() ([]Interface, error) {
		return []Interface{{
			Name:      "en0",
			IP:        "192.168.1.10",
			Broadcast: "192.168.1.255",
			Subnet:    "192.168.1.0/24",
		}}, nil
	}}

	for _, dest := range []string{"127.0.0.1", "203.0.113.255", "192.168.1.50", "0.0.0.0", "8.8.8.8"} {
		t.Run(dest, func(t *testing.T) {
			_, err := sender.Wake(context.Background(), mac, net.ParseIP(dest))
			if !errors.Is(err, ErrBroadcastNotAllowed) {
				t.Fatalf("Wake(%s) error = %v, want ErrBroadcastNotAllowed", dest, err)
			}
		})
	}
}

func TestSenderRejectsMalformedMAC(t *testing.T) {
	sender := &Sender{Enumerate: func() ([]Interface, error) { return nil, nil }}
	_, err := sender.Wake(context.Background(), net.HardwareAddr{0xaa, 0xbb}, nil)
	if !errors.Is(err, ErrInvalidMAC) {
		t.Fatalf("Wake(short mac) error = %v, want ErrInvalidMAC", err)
	}
}

func TestSenderHonoursCancelledContext(t *testing.T) {
	mac, err := ParseMAC("aa:bb:cc:dd:ee:ff")
	if err != nil {
		t.Fatalf("ParseMAC: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	sender := &Sender{
		Enumerate: func() ([]Interface, error) { return nil, nil },
		Allow:     func(net.IP, []Interface) bool { return true },
	}
	if _, err := sender.Wake(ctx, mac, net.IPv4(127, 0, 0, 1)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wake with a cancelled context = %v, want context.Canceled", err)
	}
}

func TestResolveTargetsDeduplicatesAndGuards(t *testing.T) {
	ifaces := []Interface{
		{Name: "en0", IP: "192.168.1.10", Broadcast: "192.168.1.255", Subnet: "192.168.1.0/24"},
		{Name: "eth0", IP: "192.168.1.11", Broadcast: "192.168.1.255", Subnet: "192.168.1.0/24"},
		{Name: "en1", IP: "10.0.0.5", Broadcast: "10.0.0.255", Subnet: "10.0.0.0/24"},
	}

	sender := &Sender{}
	targets, err := sender.resolveTargets(nil, ifaces)
	if err != nil {
		t.Fatalf("resolveTargets: %v", err)
	}

	var got []string
	for _, target := range targets {
		got = append(got, target.ip.String())
	}
	want := []string{"192.168.1.255", "10.0.0.255", "255.255.255.255"}
	if len(got) != len(want) {
		t.Fatalf("targets = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("targets = %v, want %v", got, want)
		}
	}
	// The first entry on a shared broadcast domain wins, so the source address
	// and the reported via stay deterministic.
	if targets[0].name != "en0" || targets[0].local.String() != "192.168.1.10" {
		t.Fatalf("first target = %+v, want en0 bound to 192.168.1.10", targets[0])
	}

	// A guard that permits nothing must leave no target at all rather than
	// silently falling back to the limited broadcast.
	denyAll := &Sender{Allow: func(net.IP, []Interface) bool { return false }}
	if _, err := denyAll.resolveTargets(nil, ifaces); !errors.Is(err, ErrBroadcastNotAllowed) {
		t.Fatalf("resolveTargets with a deny-all guard = %v, want ErrBroadcastNotAllowed", err)
	}
}
