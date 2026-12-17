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
		{65531, false},
		{65530, false},
		{2, true},
		{65533, true},
		{65533, false},
		{2, false},
		{3, true},
		{3 + rtpSeqWindowSize, true},
		{3, true},
		{4, true},
	}
	for i, s := range steps {
		if got := w.first(s.seq); got != s.first {
			t.Fatalf("step %d: first(%d) = %v, want %v", i, s.seq, got, s.first)
		}
	}
}

func TestRTPSeqWindowClearsSkippedSlots(t *testing.T) {
	var w rtpSeqWindow
	w.first(10)
	w.first(10 + rtpSeqWindowSize/2)
	w.first(10 + rtpSeqWindowSize + 5)
	if !w.first(10 + rtpSeqWindowSize) {
		t.Fatal("a skipped sequence number reads as already forwarded")
	}
}
