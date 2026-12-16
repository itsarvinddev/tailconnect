package signaling

import (
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

// latencyProbeReply answers a viewer's latency_request. It always echoes the
// viewer's clock, so the viewer can estimate the offset between the two
// clocks even when the host has no frame timings to give.
//
// Frame times leave the host as ages relative to now rather than as absolute
// timestamps. The viewer only needs now in the host's clock to place them.
func latencyProbeReply(req protocol.LatencyProbe, report rtc.FrameLatencyReport, ok bool, now time.Time) *protocol.LatencyProbe {
	reply := &protocol.LatencyProbe{
		ClientSentMs: req.ClientSentMs,
		HostMs:       float64(now.UnixMicro()) / 1000,
	}
	if !ok {
		return reply
	}
	reply.Native = report.Native
	reply.Next = report.Next
	n := len(report.Frames)
	if n == 0 {
		return reply
	}
	reply.RTP = make([]uint32, n)
	reply.AgeUs = make([]int64, n)
	reply.SendUs = make([]int64, n)
	reply.EncodeUs = make([]int64, n)
	reply.Bytes = make([]int, n)
	reply.Key = make([]bool, n)
	for i, f := range report.Frames {
		reply.RTP[i] = f.RTPTimestamp
		reply.AgeUs[i] = max(0, now.Sub(f.ReadAt).Microseconds())
		reply.SendUs[i] = max(0, f.SentAt.Sub(f.ReadAt).Microseconds())
		reply.EncodeUs[i] = max(0, f.EncodeLatency.Microseconds())
		reply.Bytes[i] = f.Bytes
		reply.Key[i] = f.Key
	}
	return reply
}
