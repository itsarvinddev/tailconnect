package rtc

import (
	"fmt"
	"testing"
	"time"

	"github.com/pion/rtp"
)

// Unbound real Pion tracks isolate packetization, fan-out and pacing from
// network I/O. The loopback benchmarks cover actual SRTP delivery.
func benchmarkNativeViewers(b *testing.B, n int, codec string) *Manager {
	b.Helper()
	mgr := NewManager(ManagerConfig{})
	rs := &roomRTCState{peers: make(map[string]*PionPeerSession)}
	for i := range n {
		id := fmt.Sprintf("p_%d", i)
		track, packetizer, err := newScreenVideoTrack(codec)
		if err != nil {
			b.Fatal(err)
		}
		rs.peers[id] = &PionPeerSession{peerID: id, videoTrack: track, videoPacketizer: packetizer, videoCodec: codec}
		rs.peers[id].installVideoQueue(track, codec, nil)
		b.Cleanup(rs.peers[id].videoOut.Load().close)
	}
	rs.rebuildPeerSnapLocked()
	mgr.rooms["rm_bench"] = rs
	mgr.rebuildNativeTargetsLocked()
	return mgr
}

func BenchmarkNativeVideoFanout(b *testing.B) {
	for _, viewers := range []int{1, 4} {
		for _, size := range []int{12, 256} {
			b.Run(fmt.Sprintf("%d_viewers_%dKiB", viewers, size), func(b *testing.B) {
				mgr := benchmarkNativeViewers(b, viewers, "h264")
				frame := buildSynthetic4KH264Frame(1, size > 12, size*1024)
				b.SetBytes(int64(len(frame) * viewers))
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					mgr.BroadcastVideoFrame("h264", frame, time.Second/60, size > 12)
					waitNativeWriters(mgr)
				}
			})
		}
	}
}

func BenchmarkManager_BroadcastVideoRTPForRoom_ZeroAlloc(b *testing.B) {
	mgr := benchmarkNativeViewers(b, 4, "vp8")

	pkt := &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    96,
			SequenceNumber: 1,
			Timestamp:      3000,
			SSRC:           0x12345678,
		},
		Payload: make([]byte, 1100),
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		mgr.BroadcastVideoRTPForRoom("rm_bench", pkt)
		// Drain each group well before the packet limit. A saturated queue
		// discarding every packet of this timestamp would invalidate the run.
		if (i+1)%128 == 0 || i+1 == b.N {
			waitNativeWriters(mgr)
		}
	}
}
