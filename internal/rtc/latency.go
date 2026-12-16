package rtc

import "time"

// Per-stage latency measurement. A viewer with Stream stats open asks its own
// outbound queue for the frames it was sent. Each record carries the RTP
// timestamp the browser reports for the frame it presents, so the viewer can
// join the host's timings to its own without either side guessing.
//
// Nothing is recorded until a viewer asks, and recording stops once it stops
// asking, so a call without the panel open pays one atomic load per frame.

const (
	latencyRingFrames  = 256 // about two seconds at 120 fps
	latencyMaxReply    = 180
	latencyMinInterval = 100 * time.Millisecond
	latencyIdle        = 10 * time.Second
)

// FrameTiming is what the capture side knows about one encoded frame.
type FrameTiming struct {
	// ReadAt is when the encoded frame reached the host process.
	ReadAt time.Time
	// EncodeLatency is capture to encoder output, measured inside a native
	// capture helper on its own clock. Zero when the backend cannot tell.
	EncodeLatency time.Duration
}

// frameStamp travels with a packetized native frame to every viewer queue.
type frameStamp struct {
	FrameTiming
	rtp uint32
}

// FrameLatency is one native frame as a single viewer's queue sent it.
type FrameLatency struct {
	Seq           uint64
	RTPTimestamp  uint32
	ReadAt        time.Time
	SentAt        time.Time // after the last packet was handed to the transport
	EncodeLatency time.Duration
	Bytes         int
	Key           bool
}

// FrameLatencyReport answers one viewer request.
type FrameLatencyReport struct {
	// Native is false when the viewer's screen comes from another
	// participant's browser. The host only forwards those packets and has no
	// capture or encode timing for them.
	Native bool
	// Next is the sequence to pass as after on the following request.
	Next   uint64
	Frames []FrameLatency
}

// recordLatencyLocked stores one sent native frame. The caller holds q.mu.
func (q *videoQueue) recordLatencyLocked(b videoBatch, sentAt time.Time) {
	if q.lat == nil || b.stamp.ReadAt.IsZero() || sentAt.IsZero() {
		return
	}
	if sentAt.Sub(q.latAsked) > latencyIdle {
		q.lat = nil
		q.latOn.Store(false)
		return
	}
	q.latSeq++
	q.lat[q.latSeq%latencyRingFrames] = FrameLatency{
		Seq:           q.latSeq,
		RTPTimestamp:  b.stamp.rtp,
		ReadAt:        b.stamp.ReadAt,
		SentAt:        sentAt,
		EncodeLatency: b.stamp.EncodeLatency,
		Bytes:         b.bytes,
		Key:           b.key,
	}
}

// latencySince returns the frames recorded after the given sequence, oldest
// first, and starts recording on the first call. A viewer that asks more often
// than latencyMinInterval gets an empty answer rather than repeated copies.
func (q *videoQueue) latencySince(after uint64, now time.Time) FrameLatencyReport {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed.Load() || q.relay || q.publisher != nil {
		return FrameLatencyReport{}
	}
	report := FrameLatencyReport{Native: true, Next: q.latSeq}
	if q.lat == nil {
		q.lat = make([]FrameLatency, latencyRingFrames)
		q.latAsked = now
		q.latOn.Store(true)
		return report
	}
	if now.Sub(q.latAsked) < latencyMinInterval {
		report.Next = min(after, q.latSeq)
		return report
	}
	q.latAsked = now
	// A replaced queue restarts its sequence. Never strand a viewer that
	// still holds the old queue's position.
	if after > q.latSeq {
		after = 0
	}
	first := after + 1
	if q.latSeq >= latencyRingFrames && first <= q.latSeq-latencyRingFrames {
		first = q.latSeq - latencyRingFrames + 1
	}
	if q.latSeq >= latencyMaxReply && first <= q.latSeq-latencyMaxReply {
		first = q.latSeq - latencyMaxReply + 1
	}
	for seq := first; seq <= q.latSeq; seq++ {
		if f := q.lat[seq%latencyRingFrames]; f.Seq == seq {
			report.Frames = append(report.Frames, f)
		}
	}
	return report
}

// FrameLatencyForPeer reports the native frames sent to one viewer since the
// given sequence. ok is false when the peer has no outbound screen track.
func (m *Manager) FrameLatencyForPeer(roomID, peerID string, after uint64, now time.Time) (report FrameLatencyReport, ok bool) {
	sess := m.getPeer(roomID, peerID)
	if sess == nil {
		return FrameLatencyReport{}, false
	}
	q := sess.videoOut.Load()
	if q == nil {
		return FrameLatencyReport{}, false
	}
	return q.latencySince(after, now), true
}
