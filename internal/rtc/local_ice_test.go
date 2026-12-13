package rtc

import (
	"encoding/json"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestOwnsLocalICEAddressScopeAndLifetime(t *testing.T) {
	const room, id = "room", "viewer"
	const publisher = PeerScreenPublisherPrefix + id
	m := NewManager(ManagerConfig{})
	defer m.Close()
	viewer := newTestSession(t, id, false)
	share := newTestSession(t, publisher, true)
	m.rooms[room] = &roomRTCState{peers: map[string]*PionPeerSession{id: viewer, publisher: share}}
	guest := netip.MustParseAddrPort("192.0.2.1:45000")
	other := netip.MustParseAddrPort("192.0.2.2:45000")
	c := webrtc.ICECandidate{
		Typ: webrtc.ICECandidateTypeHost, Protocol: webrtc.ICEProtocolUDP,
		Address: guest.Addr().String(), Port: guest.Port(),
	}
	if err := m.HandleICECandidate(t.Context(), room, id, "candidate:1 1 udp 1234 192.0.2.1 45000 typ host"); err != nil {
		t.Fatal(err)
	}
	if m.OwnsLocalICEAddress(room, id, guest) {
		t.Fatal("remote trickle granted address ownership")
	}
	for _, typ := range []webrtc.ICECandidateType{webrtc.ICECandidateTypeSrflx, webrtc.ICECandidateTypePrflx, webrtc.ICECandidateTypeRelay} {
		invalid := c
		invalid.Typ = typ
		viewer.rememberLocalICEAddress(&invalid)
	}
	tcp := c
	tcp.Protocol = webrtc.ICEProtocolTCP
	viewer.rememberLocalICEAddress(&tcp)
	if m.OwnsLocalICEAddress(room, id, guest) {
		t.Fatal("non-host or TCP candidate granted ownership")
	}
	viewer.rememberLocalICEAddress(&c)
	shareCandidate := c
	shareCandidate.Address = other.Addr().String()
	share.rememberLocalICEAddress(&shareCandidate)
	if !m.OwnsLocalICEAddress(room, id, netip.MustParseAddrPort("[::ffff:192.0.2.1]:45000")) ||
		!m.OwnsLocalICEAddress(room, publisher, other) ||
		m.OwnsLocalICEAddress(room, publisher, guest) ||
		m.OwnsLocalICEAddress(room, id, other) ||
		m.OwnsLocalICEAddress(room, id, netip.AddrPortFrom(guest.Addr(), 45001)) ||
		m.OwnsLocalICEAddress("other", id, guest) ||
		m.OwnsLocalICEAddress(room, "other", guest) {
		t.Fatal("lookup did not match exact room, peer, address and port")
	}
	if n := testing.AllocsPerRun(1000, func() {
		if !m.OwnsLocalICEAddress(room, id, guest) {
			t.Fatal("lost active viewer address")
		}
	}); n != 0 {
		t.Fatalf("per-packet address lookup allocated %v objects", n)
	}

	// Simulate the interval after replacement and before previous.Close().
	next := newTestSession(t, id, false)
	m.mu.Lock()
	m.rooms[room].peers[id] = next
	m.mu.Unlock()
	viewer.rememberLocalICEAddress(&c)
	if m.OwnsLocalICEAddress(room, id, guest) {
		t.Fatal("replacement inherited a stale address")
	}
	next.rememberLocalICEAddress(&c)
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	next.rememberLocalICEAddress(&c)
	if m.OwnsLocalICEAddress(room, id, guest) {
		t.Fatal("late callback reauthorized a closed session")
	}
	m.CloseRoom(room)
	if m.OwnsLocalICEAddress(room, publisher, other) {
		t.Fatal("room closure did not revoke publisher address")
	}
}

func TestOwnsLocalICEAddressGatheredByPion(t *testing.T) {
	const room, id = "room", "viewer"
	var m *Manager
	var checked atomic.Int32
	var denied atomic.Bool
	m = NewManager(ManagerConfig{
		OnICECandidate: func(r, peer, raw string) {
			// Only advertised candidates qualify. Pion also gathers some
			// unadvertised addresses for which it suppresses trickle.
			var init webrtc.ICECandidateInit
			if json.Unmarshal([]byte(raw), &init) != nil {
				denied.Store(true)
				return
			}
			fields := strings.Fields(init.Candidate)
			if len(fields) < 8 || !strings.EqualFold(fields[2], "udp") || fields[7] != "host" {
				return
			}
			ip, ipErr := netip.ParseAddr(fields[4])
			port, portErr := strconv.ParseUint(fields[5], 10, 16)
			if ipErr != nil || portErr != nil || !m.OwnsLocalICEAddress(r, peer, netip.AddrPortFrom(ip, uint16(port))) {
				denied.Store(true)
			}
			checked.Add(1)
		},
	})
	defer m.Close()
	offer, err := newTestSession(t, id, false).CreateOffer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.HandleOffer(t.Context(), room, id, offer); err != nil {
		t.Fatal(err)
	}
	pc := m.getPeer(room, id).pc
	select {
	case <-webrtc.GatheringCompletePromise(pc):
	case <-time.After(5 * time.Second):
		t.Fatal("ICE gathering timed out")
	}
	if denied.Load() {
		t.Fatal("local UDP host candidate unavailable during signaling callback")
	}
	if checked.Load() == 0 {
		t.Skip("no UDP host candidate on this machine")
	}
}
