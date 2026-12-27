package rtc

import "testing"

func TestCandidateKindNamesTheRouteWithoutTheAddress(t *testing.T) {
	for candidate, want := range map[string]string{
		"candidate:1 1 udp 2130706431 192.168.1.20 50000 typ host":                               "host-lan",
		"candidate:1 1 udp 2130706431 100.101.102.103 50000 typ host":                            "host-tailnet",
		"candidate:1 1 udp 2130706431 127.0.0.1 50000 typ host":                                  "host-loopback",
		"candidate:1 1 udp 2130706431 203.0.113.9 50000 typ host":                                "host-public",
		"candidate:1 1 udp 2130706431 0d5f1c7e-aaaa-bbbb-cccc-1234567890ab.local 50000 typ host": "host-mdns",
		"a=candidate:2 1 udp 1694498815 203.0.113.9 50001 typ srflx raddr 0.0.0.0 rport 0":       "srflx",
		"candidate:3 1 tcp 8331007 192.168.1.20 50002 typ relay raddr 0.0.0.0 rport 0":           "relay",
		"not a candidate": "",
	} {
		if got := remoteCandidateKind(candidate); got != want {
			t.Errorf("remoteCandidateKind(%q) = %q, want %q", candidate, got, want)
		}
	}
}

func TestICETallySummary(t *testing.T) {
	var tally iceTally
	if got := tally.String(); got != "local none; remote none" {
		t.Fatalf("empty tally = %q", got)
	}
	tally.add(true, "host-lan")
	tally.add(true, "host-lan")
	tally.add(true, "srflx")
	tally.add(false, "relay")
	tally.add(false, "")
	if got, want := tally.String(), "local host-lan=2 srflx=1; remote relay=1"; got != want {
		t.Fatalf("tally = %q, want %q", got, want)
	}
}
