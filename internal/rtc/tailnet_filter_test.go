package rtc

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIsTailnetIP(t *testing.T) {
	t.Parallel()

	cases := []struct {
		ip   string
		want bool
	}{
		{"100.64.0.1", true},
		{"100.101.102.103", true},
		{"100.127.255.255", true},
		{"100.128.0.1", false},
		{"100.63.255.255", false},
		{"fd7a:115c:a1e0::1", true},
		{"fd7a:115c:a1e0:abcd::42", true},
		{"fd7a:115c:a1e1::1", false},
		{"192.168.1.10", false},
		{"8.8.8.8", false},
		{"127.0.0.1", false},
		{"::1", false},
		{"::ffff:100.101.102.103", true},
		{"::ffff:8.8.8.8", false},
		{"2001:db8::1", false},
	}
	for _, tc := range cases {
		ip := net.ParseIP(tc.ip)
		if ip == nil {
			t.Fatalf("test fixture %q is not a valid IP", tc.ip)
		}
		if got := IsTailnetIP(ip); got != tc.want {
			t.Fatalf("IsTailnetIP(%s) = %v, want %v", tc.ip, got, tc.want)
		}
	}
	if IsTailnetIP(nil) {
		t.Fatal("IsTailnetIP(nil) must be false")
	}
}

func TestTailnetIPFilter(t *testing.T) {
	t.Parallel()

	strict := TailnetIPFilter(false)
	lenient := TailnetIPFilter(true)

	tailnet := net.ParseIP("100.101.102.103")
	if !strict(tailnet) || !lenient(tailnet) {
		t.Fatal("tailnet addresses must survive both filters")
	}

	loopback := net.ParseIP("127.0.0.1")
	if strict(loopback) {
		t.Fatal("the remote filter must drop loopback candidates")
	}
	if !lenient(loopback) {
		t.Fatal("the local filter must keep loopback for the host dashboard")
	}

	for _, ip := range []string{"192.168.1.10", "8.8.8.8", "203.0.113.7", "2001:db8::1"} {
		parsed := net.ParseIP(ip)
		if strict(parsed) || lenient(parsed) {
			t.Fatalf("%s must be filtered out of a tailnet-only session", ip)
		}
	}

	if strict(nil) || lenient(nil) {
		t.Fatal("nil addresses must be filtered out")
	}
}

func TestManagerRoomTailnetOnlyPolicy(t *testing.T) {
	t.Parallel()

	m := NewManager(ManagerConfig{})
	if m.RoomTailnetOnly("rm_a") {
		t.Fatal("rooms must default to unrestricted ICE")
	}

	m.SetRoomTailnetOnly("rm_a", true)
	if !m.RoomTailnetOnly("rm_a") {
		t.Fatal("SetRoomTailnetOnly(true) did not take effect")
	}
	if m.RoomTailnetOnly("rm_b") {
		t.Fatal("policy must be scoped to a single room")
	}

	m.SetRoomTailnetOnly("rm_a", false)
	if m.RoomTailnetOnly("rm_a") {
		t.Fatal("SetRoomTailnetOnly(false) did not clear the policy")
	}

	m.SetRoomTailnetOnly("", true)
	if m.RoomTailnetOnly("") {
		t.Fatal("an empty room ID must never carry a policy")
	}

	m.SetRoomTailnetOnly("rm_c", true)
	m.CloseRoom("rm_c")
	if m.RoomTailnetOnly("rm_c") {
		t.Fatal("CloseRoom must drop the room policy so a reused ID starts clean")
	}
}

func TestTailnetOnlySessionAdvertisesNoPublicCandidates(t *testing.T) {
	t.Parallel()

	collect := func(tailnetOnly bool) []string {
		t.Helper()

		var mu sync.Mutex
		var candidates []string
		sess, err := NewPionPeerSession(PionPeerConfig{
			PeerID:      "p_probe",
			ICE:         ICEConfig{},
			TailnetOnly: tailnetOnly,
			OnICECandidate: func(_ string, candidateJSON string) {
				mu.Lock()
				candidates = append(candidates, candidateJSON)
				mu.Unlock()
			},
		})
		if err != nil {
			t.Fatalf("NewPionPeerSession(tailnetOnly=%v): %v", tailnetOnly, err)
		}
		defer func() { _ = sess.Close() }()

		if _, err := sess.CreateOffer(context.Background()); err != nil {
			t.Fatalf("CreateOffer: %v", err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(candidates)
			mu.Unlock()
			if n > 0 {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}

		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), candidates...)
	}

	restricted := collect(true)
	if len(restricted) == 0 {
		t.Skip("no ICE candidates were gathered on this host; skipping")
	}
	for _, raw := range restricted {
		ip := candidateIP(t, raw)
		if ip == nil {
			continue
		}
		if !IsTailnetIP(ip) && !ip.IsLoopback() {
			t.Fatalf("tailnet-only session advertised a non-tailnet candidate %s (%s)", ip, raw)
		}
	}

	unrestricted := collect(false)
	for _, raw := range unrestricted {
		ip := candidateIP(t, raw)
		if ip == nil {
			continue
		}
		if !IsTailnetIP(ip) && !ip.IsLoopback() {
			return
		}
	}
}

func candidateIP(t *testing.T, candidateJSON string) net.IP {
	t.Helper()

	const marker = `"candidate":"`
	idx := strings.Index(candidateJSON, marker)
	if idx < 0 {
		return nil
	}
	rest := candidateJSON[idx+len(marker):]
	end := strings.Index(rest, `"`)
	if end < 0 {
		return nil
	}
	fields := strings.Fields(rest[:end])
	if len(fields) < 6 {
		return nil
	}
	return net.ParseIP(fields[4])
}

func TestTailnetOnlyIgnoresGlobalRelayPolicy(t *testing.T) {
	sess, err := NewPionPeerSession(PionPeerConfig{
		PeerID: "private", TailnetOnly: true,
		ICE: ICEConfig{STUNURLs: []string{"stun:stun.example:3478"}, ForceRelay: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	cfg := sess.pc.GetConfiguration()
	if len(cfg.ICEServers) != 0 || cfg.ICETransportPolicy.String() == "relay" {
		t.Fatalf("private room inherited global ICE policy: %+v", cfg)
	}
}
