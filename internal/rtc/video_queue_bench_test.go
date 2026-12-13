package rtc

import (
	"testing"

	"github.com/pion/rtp"
)

// Measure the cost of a new relay subscription's initial burst, including
// dispatch and completed Pion writes. The track is unbound to isolate queues.
func BenchmarkVideoQueueRelayBurst(b *testing.B) {
	track, _, err := newScreenVideoTrack("vp8")
	if err != nil {
		b.Fatal(err)
	}
	pkt := &rtp.Packet{Header: rtp.Header{Version: 2, Timestamp: 3000}, Payload: make([]byte, 1100)}
	b.ReportAllocs()
	for b.Loop() {
		q := newVideoQueue(track, "vp8", nil)
		for range 32 {
			q.push(videoBatch{packet: pkt, bytes: len(pkt.Payload)})
		}
		q.mu.Lock()
		for q.busy || q.size != 0 {
			q.changed.Wait()
		}
		q.mu.Unlock()
		q.close()
	}
}
