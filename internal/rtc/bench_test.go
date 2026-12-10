package rtc

import (
	"testing"

	"github.com/pion/rtp"
)

func BenchmarkManager_BroadcastVideoRTPForRoom_ZeroAlloc(b *testing.B) {
	mgr := NewManager(ManagerConfig{})
	rs := &roomRTCState{
		peers: make(map[string]*PionPeerSession),
	}
	rs.rebuildPeerSnapLocked()
	mgr.rooms["rm_bench"] = rs
	mgr.rebuildNativeTargetsLocked()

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
	}
}
