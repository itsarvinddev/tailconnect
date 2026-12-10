package wol

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
)

// loopbackSender returns a Sender whose only permitted destination is the
// loopback listener opened by the caller, so a test can assert a real datagram
// without ever putting a packet on the host's LAN.
func loopbackSender(t *testing.T, port int) *Sender {
	t.Helper()
	return &Sender{
		Port: port,
		Enumerate: func() ([]Interface, error) {
			return []Interface{{
				Name:      "lo-test",
				IP:        "127.0.0.1",
				Broadcast: "127.0.0.1",
				Subnet:    "127.0.0.0/8",
			}}, nil
		},
		Allow: func(ip net.IP, _ []Interface) bool { return ip.IsLoopback() },
	}
}

func TestManagerWakesLocallyWhenSubnetIsCovered(t *testing.T) {
	conn := loopbackListener(t)
	port := conn.LocalAddr().(*net.UDPAddr).Port

	mgr := &Manager{Sender: loopbackSender(t, port), Cache: NewPeerCache()}
	mgr.Cache.Upsert(PeerInfo{
		ID:        "nas",
		Name:      "NAS",
		DNS:       "nas.tailnet.ts.net",
		MAC:       "aa:bb:cc:dd:ee:ff",
		Broadcast: "127.0.0.1",
		Subnet:    "127.0.0.0/8",
	})

	result, err := mgr.Wake(context.Background(), WakeRequest{Peer: "nas"})
	if err != nil {
		t.Fatalf("Wake: %v", err)
	}
	if result.Relayed {
		t.Fatal("Relayed = true, want a local send")
	}
	if result.MAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("MAC = %q, want aa:bb:cc:dd:ee:ff", result.MAC)
	}
	if result.Via != "lo-test 127.0.0.1" {
		t.Fatalf("Via = %q, want \"lo-test 127.0.0.1\"", result.Via)
	}

	if got := readDatagram(t, conn); len(got) != 102 {
		t.Fatalf("datagram length = %d, want 102", len(got))
	}
}

func TestManagerRelaysWhenSubnetIsNotLocal(t *testing.T) {
	capture := &relayCapture{}
	srv := relayServer(t, capture, http.StatusOK)

	mgr := &Manager{
		Sender: loopbackSender(t, 9),
		Cache:  NewPeerCache(),
		Relay: &Relay{Peers: func(context.Context) ([]RelayPeer, error) {
			return []RelayPeer{{
				ID:      "p-office",
				Name:    "office",
				URL:     srv.URL,
				Online:  true,
				Subnets: []string{"192.168.1.0/24"},
			}}, nil
		}},
	}
	mgr.Cache.Upsert(PeerInfo{
		ID:        "desk",
		Name:      "Desk PC",
		MAC:       "aa:bb:cc:dd:ee:01",
		Broadcast: "192.168.1.255",
		Subnet:    "192.168.1.0/24",
	})

	result, err := mgr.Wake(context.Background(), WakeRequest{Peer: "desk"})
	if err != nil {
		t.Fatalf("Wake: %v", err)
	}
	if !result.Relayed {
		t.Fatal("Relayed = false, want a relay hop")
	}
	if !strings.Contains(result.Via, "relay") || !strings.Contains(result.Via, "office") {
		t.Fatalf("Via = %q, want it to describe the relay peer", result.Via)
	}
	if got := capture.snapshot(); got.body.Broadcast != "192.168.1.255" {
		t.Fatalf("relay body broadcast = %q, want 192.168.1.255", got.body.Broadcast)
	}
}

func TestManagerReportsUnreachableWhenNoRelayExists(t *testing.T) {
	mgr := &Manager{Sender: loopbackSender(t, 9), Cache: NewPeerCache()}
	mgr.Cache.Upsert(PeerInfo{
		ID:     "desk",
		MAC:    "aa:bb:cc:dd:ee:01",
		Subnet: "192.168.1.0/24",
	})

	_, err := mgr.Wake(context.Background(), WakeRequest{Peer: "desk"})
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("Wake error = %v, want ErrUnreachable", err)
	}
	// The operator needs to know which segments were considered before they
	// start hunting for a relay peer.
	for _, want := range []string{"192.168.1.0/24", "127.0.0.0/8"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q must mention subnet %s", err, want)
		}
	}
}

func TestManagerPrefersExplicitMAC(t *testing.T) {
	conn := loopbackListener(t)
	port := conn.LocalAddr().(*net.UDPAddr).Port

	mgr := &Manager{Sender: loopbackSender(t, port), Cache: NewPeerCache()}
	mgr.Cache.Upsert(PeerInfo{ID: "nas", MAC: "aa:bb:cc:dd:ee:ff", Subnet: "127.0.0.0/8"})

	result, err := mgr.Wake(context.Background(), WakeRequest{
		MAC:  "11:22:33:44:55:66",
		Peer: "nas",
	})
	if err != nil {
		t.Fatalf("Wake: %v", err)
	}
	if result.MAC != "11:22:33:44:55:66" {
		t.Fatalf("MAC = %q, want the explicit value to win", result.MAC)
	}
}

func TestManagerRejectsUnresolvableTarget(t *testing.T) {
	mgr := &Manager{Sender: loopbackSender(t, 9), Cache: NewPeerCache()}

	_, err := mgr.Wake(context.Background(), WakeRequest{})
	if !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("empty request error = %v, want ErrTargetNotFound", err)
	}

	_, err = mgr.Wake(context.Background(), WakeRequest{Peer: "ghost"})
	if !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("unknown peer error = %v, want ErrTargetNotFound", err)
	}

	// A cached peer with no MAC is not a wake target either.
	mgr.Cache.Upsert(PeerInfo{ID: "nameless", Name: "nameless"})
	if _, err := mgr.Wake(context.Background(), WakeRequest{Peer: "nameless"}); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("peer without a MAC error = %v, want ErrTargetNotFound", err)
	}
}

func TestManagerRejectsInvalidMAC(t *testing.T) {
	mgr := &Manager{Sender: loopbackSender(t, 9), Cache: NewPeerCache()}

	for _, mac := range []string{"not-a-mac", "aa:bb:cc:dd:ee", "00:00:00:00:00:00", "ff:ff:ff:ff:ff:ff"} {
		_, err := mgr.Wake(context.Background(), WakeRequest{MAC: mac})
		if !errors.Is(err, ErrInvalidMAC) {
			t.Fatalf("Wake(%q) error = %v, want ErrInvalidMAC", mac, err)
		}
	}
}

func TestManagerRejectsDisallowedBroadcast(t *testing.T) {
	mgr := &Manager{Sender: loopbackSender(t, 9), Cache: NewPeerCache()}

	for _, dest := range []string{"203.0.113.255", "8.8.8.8", "not-an-ip", "0.0.0.0"} {
		_, err := mgr.Wake(context.Background(), WakeRequest{
			MAC:       "aa:bb:cc:dd:ee:ff",
			Broadcast: dest,
		})
		if !errors.Is(err, ErrBroadcastNotAllowed) {
			t.Fatalf("Wake(broadcast=%q) error = %v, want ErrBroadcastNotAllowed", dest, err)
		}
	}
}

func TestManagerWakesWithExplicitAllowedBroadcast(t *testing.T) {
	conn := loopbackListener(t)
	port := conn.LocalAddr().(*net.UDPAddr).Port

	mgr := &Manager{Sender: loopbackSender(t, port), Cache: NewPeerCache()}
	result, err := mgr.Wake(context.Background(), WakeRequest{
		MAC:       "aa:bb:cc:dd:ee:ff",
		Broadcast: "127.0.0.1",
	})
	if err != nil {
		t.Fatalf("Wake: %v", err)
	}
	if result.Relayed {
		t.Fatal("an explicit local broadcast must never relay")
	}
	if got := readDatagram(t, conn); len(got) != 102 {
		t.Fatalf("datagram length = %d, want 102", len(got))
	}
}

func TestManagerWithoutSenderIsUnavailable(t *testing.T) {
	var mgr *Manager
	if _, err := mgr.Wake(context.Background(), WakeRequest{MAC: "aa:bb:cc:dd:ee:ff"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil manager error = %v, want ErrUnavailable", err)
	}
	if _, err := mgr.LAN(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil manager LAN error = %v, want ErrUnavailable", err)
	}
}

func TestManagerLAN(t *testing.T) {
	mgr := &Manager{Sender: loopbackSender(t, 9)}
	ifaces, err := mgr.LAN()
	if err != nil {
		t.Fatalf("LAN: %v", err)
	}
	if len(ifaces) != 1 || ifaces[0].Name != "lo-test" {
		t.Fatalf("LAN = %+v, want the injected segment", ifaces)
	}
}
