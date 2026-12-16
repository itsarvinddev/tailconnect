package rtc

import "testing"

func TestRTPSeqWindow(t *testing.T) {
	var w rtpSeqWindow
	steps := []struct {
		seq   uint16
		first bool
	}{
		{65530, true},
		{65531, true},
		{65531, false}, // a probe resends a packet
		{65530, false},
		{2, true},     // wraps; 65532..1 are now missing
		{65533, true}, // a requested retransmission arrives late
		{65533, false},
		{2, false},
		{3, true},
		{3 + rtpSeqWindowSize, true}, // a gap wider than the window
		{3, true},                    // far behind: taken as a restart
		{4, true},
	}
	for i, s := range steps {
		if got := w.first(s.seq); got != s.first {
			t.Fatalf("step %d: first(%d) = %v, want %v", i, s.seq, got, s.first)
		}
	}
}

// Sequence numbers a window advance skipped do not keep stale marks from a
// full lap earlier.
func TestRTPSeqWindowClearsSkippedSlots(t *testing.T) {
	var w rtpSeqWindow
	w.first(10)
	w.first(10 + rtpSeqWindowSize/2)
	w.first(10 + rtpSeqWindowSize + 5) // passes slot 10 again
	if !w.first(10 + rtpSeqWindowSize) {
		t.Fatal("a skipped sequence number reads as already forwarded")
	}
}
