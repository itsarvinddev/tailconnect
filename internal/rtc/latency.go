package rtc

import "time"

const (
	latencyRingFrames  = 256
	latencyMaxReply    = 180
	latencyMinInterval = 100 * time.Millisecond
	latencyIdle        = 10 * time.Second
)

type FrameTiming struct {
	ReadAt        time.Time
	EncodeLatency time.Duration
}

type frameStamp struct {
	FrameTiming
	rtp uint32
}

type FrameLatency struct {
	Seq           uint64
	RTPTimestamp  uint32
	ReadAt        time.Time
	SentAt        time.Time
	EncodeLatency time.Duration
	Bytes         int
	Key           bool
}

type FrameLatencyReport struct {
	Native bool
	Next   uint64
	Frames []FrameLatency
}

type latencyRecorder struct {
	ring  []FrameLatency
	seq   uint64
	asked time.Time
}

func (r *latencyRecorder) active() bool {
	return r.ring != nil
}

func (r *latencyRecorder) record(b videoBatch, sentAt time.Time) bool {
	if r.ring == nil || b.stamp.ReadAt.IsZero() || sentAt.IsZero() {
		return r.ring != nil
	}
	if sentAt.Sub(r.asked) > latencyIdle {
		r.ring = nil
		return false
	}
	r.seq++
	r.ring[r.seq%latencyRingFrames] = FrameLatency{
		Seq:           r.seq,
		RTPTimestamp:  b.stamp.rtp,
		ReadAt:        b.stamp.ReadAt,
		SentAt:        sentAt,
		EncodeLatency: b.stamp.EncodeLatency,
		Bytes:         b.bytes,
		Key:           b.key,
	}
	return true
}

func (r *latencyRecorder) since(after uint64, now time.Time) (report FrameLatencyReport, started bool) {
	report = FrameLatencyReport{Native: true, Next: r.seq}
	if r.ring == nil {
		r.ring = make([]FrameLatency, latencyRingFrames)
		r.asked = now
		return report, true
	}
	if now.Sub(r.asked) < latencyMinInterval {
		report.Next = min(after, r.seq)
		return report, false
	}
	r.asked = now
	if after > r.seq {
		after = 0
	}
	first := after + 1
	if r.seq >= latencyRingFrames && first <= r.seq-latencyRingFrames {
		first = r.seq - latencyRingFrames + 1
	}
	if r.seq >= latencyMaxReply && first <= r.seq-latencyMaxReply {
		first = r.seq - latencyMaxReply + 1
	}
	for seq := first; seq <= r.seq; seq++ {
		if f := r.ring[seq%latencyRingFrames]; f.Seq == seq {
			report.Frames = append(report.Frames, f)
		}
	}
	return report, false
}

func (q *videoQueue) latencySince(after uint64, now time.Time) FrameLatencyReport {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed.Load() || q.relay || q.publisher != nil {
		return FrameLatencyReport{}
	}
	report, started := q.latency.since(after, now)
	if started {
		q.latOn.Store(true)
	}
	return report
}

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
