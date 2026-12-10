package wol

import (
	"net"
	"testing"
)

func ipv4NetAddr(ip string, prefix int) net.Addr {
	return &net.IPNet{IP: net.ParseIP(ip), Mask: net.CIDRMask(prefix, 32)}
}

func upLink(name string, mac string) net.Interface {
	return net.Interface{
		Name:         name,
		HardwareAddr: mustMAC(mac),
		Flags:        net.FlagUp | net.FlagRunning | net.FlagBroadcast,
	}
}

func mustMAC(s string) net.HardwareAddr {
	mac, err := ParseMAC(s)
	if err != nil {
		panic(err)
	}
	return mac
}

func TestFilterInterfacesKeepsUsableLAN(t *testing.T) {
	got := filterInterfaces([]ifaceAddrs{{
		iface: upLink("en0", "aa:bb:cc:dd:ee:01"),
		addrs: []net.Addr{
			ipv4NetAddr("192.168.1.10", 24),
			// A dual-stack NIC also carries IPv6, which must be ignored.
			&net.IPNet{IP: net.ParseIP("fe80::1"), Mask: net.CIDRMask(64, 128)},
		},
	}})

	if len(got) != 1 {
		t.Fatalf("filterInterfaces returned %d entries (%v), want 1", len(got), got)
	}
	want := Interface{
		Name:      "en0",
		IP:        "192.168.1.10",
		Broadcast: "192.168.1.255",
		Subnet:    "192.168.1.0/24",
		MAC:       "aa:bb:cc:dd:ee:01",
	}
	if got[0] != want {
		t.Fatalf("filterInterfaces = %+v, want %+v", got[0], want)
	}
}

func TestFilterInterfacesSkipsUnusableLinks(t *testing.T) {
	cases := []struct {
		name  string
		iface net.Interface
		addrs []net.Addr
	}{
		{
			name:  "down",
			iface: net.Interface{Name: "en0", Flags: net.FlagRunning},
			addrs: []net.Addr{ipv4NetAddr("192.168.1.10", 24)},
		},
		{
			name:  "not running",
			iface: net.Interface{Name: "en0", Flags: net.FlagUp},
			addrs: []net.Addr{ipv4NetAddr("192.168.1.10", 24)},
		},
		{
			name:  "loopback flag",
			iface: net.Interface{Name: "en0", Flags: net.FlagUp | net.FlagRunning | net.FlagLoopback},
			addrs: []net.Addr{ipv4NetAddr("192.168.1.10", 24)},
		},
		{
			name:  "point to point",
			iface: net.Interface{Name: "en0", Flags: net.FlagUp | net.FlagRunning | net.FlagPointToPoint},
			addrs: []net.Addr{ipv4NetAddr("192.168.1.10", 24)},
		},
		{
			name:  "virtual name",
			iface: upLink("docker0", "aa:bb:cc:dd:ee:02"),
			addrs: []net.Addr{ipv4NetAddr("172.17.0.1", 16)},
		},
		{
			name:  "tunnel name",
			iface: upLink("utun3", "aa:bb:cc:dd:ee:03"),
			addrs: []net.Addr{ipv4NetAddr("10.8.0.2", 24)},
		},
		{
			name:  "link local",
			iface: upLink("en0", "aa:bb:cc:dd:ee:04"),
			addrs: []net.Addr{ipv4NetAddr("169.254.10.5", 16)},
		},
		{
			name:  "tailscale cgnat",
			iface: upLink("en0", "aa:bb:cc:dd:ee:05"),
			addrs: []net.Addr{ipv4NetAddr("100.101.102.103", 32)},
		},
		{
			name:  "benchmark range",
			iface: upLink("en0", "aa:bb:cc:dd:ee:06"),
			addrs: []net.Addr{ipv4NetAddr("198.18.0.1", 16)},
		},
		{
			name:  "loopback range",
			iface: upLink("en0", "aa:bb:cc:dd:ee:07"),
			addrs: []net.Addr{ipv4NetAddr("127.0.0.5", 8)},
		},
		{
			name:  "unspecified range",
			iface: upLink("en0", "aa:bb:cc:dd:ee:08"),
			addrs: []net.Addr{ipv4NetAddr("0.0.0.1", 8)},
		},
		{
			name:  "host route has no broadcast domain",
			iface: upLink("en0", "aa:bb:cc:dd:ee:09"),
			addrs: []net.Addr{ipv4NetAddr("192.168.1.10", 32)},
		},
		{
			name:  "ipv6 only",
			iface: upLink("en0", "aa:bb:cc:dd:ee:0a"),
			addrs: []net.Addr{&net.IPNet{IP: net.ParseIP("fd7a:115c:a1e0::1"), Mask: net.CIDRMask(64, 128)}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := filterInterfaces([]ifaceAddrs{{iface: tc.iface, addrs: tc.addrs}}); len(got) != 0 {
				t.Fatalf("filterInterfaces = %+v, want no entries", got)
			}
		})
	}
}

func TestFilterInterfacesSortsAndDeduplicates(t *testing.T) {
	got := filterInterfaces([]ifaceAddrs{
		{iface: upLink("eth1", "aa:bb:cc:dd:ee:11"), addrs: []net.Addr{ipv4NetAddr("192.168.1.20", 24)}},
		// Same broadcast domain as eth1: a bonded pair must collapse to one
		// target so the packet is not sent twice.
		{iface: upLink("eth0", "aa:bb:cc:dd:ee:10"), addrs: []net.Addr{ipv4NetAddr("192.168.1.10", 24)}},
		{iface: upLink("eth2", "aa:bb:cc:dd:ee:12"), addrs: []net.Addr{ipv4NetAddr("10.0.0.5", 24)}},
	})

	if len(got) != 2 {
		t.Fatalf("filterInterfaces returned %d entries (%+v), want 2", len(got), got)
	}
	if got[0].Name != "eth0" || got[1].Name != "eth2" {
		t.Fatalf("names = %q,%q; want eth0,eth2", got[0].Name, got[1].Name)
	}
	if got[0].Broadcast != "192.168.1.255" {
		t.Fatalf("dedup kept %q, want the lowest-named interface on 192.168.1.255", got[0].Broadcast)
	}
}

func TestIsValidBroadcast(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"255.255.255.255", true},
		{"192.168.1.255", true},
		{"10.255.255.255", true},
		{"192.168.1.50", false},
		{"0.0.0.0", false},
		{"127.0.0.1", false},
		{"169.254.1.1", false},
		{"224.0.0.1", false},
		{"203.0.113.255", true},
	}

	for _, tc := range cases {
		t.Run(tc.ip, func(t *testing.T) {
			if got := IsValidBroadcast(net.ParseIP(tc.ip)); got != tc.want {
				t.Fatalf("IsValidBroadcast(%s) = %v, want %v", tc.ip, got, tc.want)
			}
		})
	}

	if IsValidBroadcast(nil) {
		t.Fatal("IsValidBroadcast(nil) = true, want false")
	}
	if IsValidBroadcast(net.ParseIP("fd7a:115c:a1e0::1")) {
		t.Fatal("IsValidBroadcast(ipv6) = true, want false")
	}
}

func TestIsAllowedLocalBroadcast(t *testing.T) {
	ifaces := []Interface{{
		Name:      "en0",
		IP:        "192.168.1.10",
		Broadcast: "192.168.1.255",
		Subnet:    "192.168.1.0/24",
	}}

	allowed := []string{"255.255.255.255", "192.168.1.255"}
	for _, ip := range allowed {
		if !IsAllowedLocalBroadcast(net.ParseIP(ip), ifaces) {
			t.Fatalf("IsAllowedLocalBroadcast(%s) = false, want true", ip)
		}
	}

	// The amplification guard: none of these may ever become a destination.
	denied := []string{
		"192.168.1.50",  // unicast on our own subnet
		"0.0.0.0",       // unspecified
		"127.0.0.1",     // loopback
		"203.0.113.255", // well-formed but foreign broadcast
		"10.0.0.255",    // a LAN we are not on
		"169.254.1.255", // link-local
	}
	for _, ip := range denied {
		if IsAllowedLocalBroadcast(net.ParseIP(ip), ifaces) {
			t.Fatalf("IsAllowedLocalBroadcast(%s) = true, want false", ip)
		}
	}

	if IsAllowedLocalBroadcast(nil, ifaces) {
		t.Fatal("IsAllowedLocalBroadcast(nil) = true, want false")
	}
	// The limited broadcast stays reachable on a host with no LAN segment at
	// all, which is what makes a tailnet-only machine still able to try.
	if !IsAllowedLocalBroadcast(net.ParseIP("255.255.255.255"), nil) {
		t.Fatal("IsAllowedLocalBroadcast(255.255.255.255, nil) = false, want true")
	}
}

func TestSubnetsMatch(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"192.168.1.0/24", "192.168.1.0/24", true},
		{"192.168.0.0/16", "192.168.1.0/24", true},
		{"192.168.1.0/24", "192.168.0.0/16", true},
		{"192.168.1.0/24", "10.0.0.0/8", false},
		{"192.168.1.0/24", "", false},
		{"not-a-cidr", "192.168.1.0/24", false},
	}

	for _, tc := range cases {
		if got := SubnetsMatch(tc.a, tc.b); got != tc.want {
			t.Fatalf("SubnetsMatch(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestIPInSubnet(t *testing.T) {
	if !IPInSubnet(net.ParseIP("192.168.1.42"), "192.168.1.0/24") {
		t.Fatal("192.168.1.42 should be inside 192.168.1.0/24")
	}
	if IPInSubnet(net.ParseIP("192.168.2.42"), "192.168.1.0/24") {
		t.Fatal("192.168.2.42 should be outside 192.168.1.0/24")
	}
	if IPInSubnet(net.ParseIP("192.168.1.42"), "") {
		t.Fatal("an empty CIDR must never match")
	}
	if IPInSubnet(nil, "192.168.1.0/24") {
		t.Fatal("a nil IP must never match")
	}
}

func TestListInterfacesNeverReportsUnusableSegments(t *testing.T) {
	ifaces, err := ListInterfaces()
	if err != nil {
		t.Fatalf("ListInterfaces: %v", err)
	}
	for _, iface := range ifaces {
		if !IsValidBroadcast(net.ParseIP(iface.Broadcast)) {
			t.Fatalf("ListInterfaces reported unusable broadcast %q on %s", iface.Broadcast, iface.Name)
		}
		if isExcludedIP(net.ParseIP(iface.IP)) {
			t.Fatalf("ListInterfaces reported excluded address %q on %s", iface.IP, iface.Name)
		}
	}
}

func TestBroadcastForSubnet(t *testing.T) {
	if got := broadcastForSubnet("192.168.1.0/24"); got == nil || got.String() != "192.168.1.255" {
		t.Fatalf("broadcastForSubnet = %v, want 192.168.1.255", got)
	}
	if got := broadcastForSubnet("garbage"); got != nil {
		t.Fatalf("broadcastForSubnet(garbage) = %v, want nil", got)
	}
}
