package rtc

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

const (
	maxPendingFrames        = 3
	maxRelayPackets         = 512
	initialRelayPackets     = 32
	writerIdleInterval      = 5 * time.Second
	keyRequestInterval      = 400 * time.Millisecond
	keyRequestRetryDelay    = keyRequestInterval + 25*time.Millisecond
	maxVideoQueueBytes      = 9 << 20
	videoBurst              = 16
	videoPaceThreshold      = 36
	videoPace               = 80 * time.Microsecond
	relayVideoPace          = 320 * time.Microsecond
	highLossPace            = 640 * time.Microsecond
	medLossPace             = 320 * time.Microsecond
	highLossPaceRTTMillis   = 200
	highLossPaceRatio       = 0.04
	highLossPaceBitrateKbps = 2500
	medLossPaceRTTMillis    = 100
	medLossPaceRatio        = 0.02
	medLossPaceBitrateKbps  = 6000
	feedbackStaleWindow     = 5 * time.Second
	backpressureWindow      = 4 * time.Second
)

type videoBatch struct {
	workspace *h264Workspace
	publisher *PionPeerSession
	minPace   time.Duration
	frame     []*rtp.Packet
	packet    *rtp.Packet
	bytes     int
	key       bool
	stamp     frameStamp
}

type videoQueue struct {
	track      *webrtc.TrackLocalStaticRTP
	codec      string
	ssrc       webrtc.SSRC
	requestKey func()

	mu                  sync.Mutex
	publisher           *PionPeerSession
	changed             *sync.Cond
	pending             []videoBatch
	packets             []*rtp.Packet
	idle, retry         *time.Timer
	active, used, relay bool
	head, size, bytes   int
	busy                bool
	closed              atomic.Bool
	needKey             bool
	skipTimestamp       uint32
	requesting          bool
	lastRequest         time.Time
	lossAt, bitrateAt   time.Time
	loss                float64
	bitrateKbps         int
	lastOverflow        time.Time
	overflows           uint64
	pace                time.Duration

	latOn   atomic.Bool
	latency latencyRecorder
}

func newVideoQueue(track *webrtc.TrackLocalStaticRTP, codec string, requestKey func()) *videoQueue {
	q := &videoQueue{track: track, codec: codec, requestKey: requestKey, pace: videoPace}
	q.changed = sync.NewCond(&q.mu)
	return q
}

func (q *videoQueue) setPublisher(pub *PionPeerSession) {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.publisher = pub
	q.mu.Unlock()
}

func (q *videoQueue) clearLocked() {
	for i := range q.pending {
		q.pending[i].workspace.release()
	}
	clear(q.pending)
	clear(q.packets)
	q.head, q.size, q.bytes = 0, 0, 0
}

func (q *videoQueue) switchPublisher(pub *PionPeerSession) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.codec == "vp8" && !q.used && !q.closed.Load() {
		q.publisher = pub
		return
	}
	q.closeLocked()
}

func (q *videoQueue) matchesPublisher(pub *PionPeerSession) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.closed.Load() && q.publisher == pub
}

func (q *videoQueue) close() {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closeLocked()
}

func (q *videoQueue) closeLocked() {
	q.closed.Store(true)
	q.recoveredLocked()
	if q.idle != nil {
		q.idle.Stop()
	}
	q.releaseLocked()
}

func (q *videoQueue) releaseLocked() {
	q.idle = nil
	q.clearLocked()
	q.pending, q.packets = nil, nil
	q.changed.Broadcast()
}

func (q *videoQueue) checkIdle() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.idle == nil {
		return
	}
	if q.active || q.busy || q.size != 0 {
		q.active = false
		q.idle.Reset(writerIdleInterval)
		return
	}
	q.releaseLocked()
}

func (q *videoQueue) push(b videoBatch) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed.Load() || q.publisher != b.publisher {
		return
	}
	relay := b.packet != nil
	if relay != q.relay {
		q.clearLocked()
		q.pending, q.packets = nil, nil
		q.recoveredLocked()
		q.relay = relay
	}
	limit := maxPendingFrames
	if relay {
		limit = maxRelayPackets
		b.bytes = len(b.packet.Payload)
	}
	if q.needKey {
		if relay && b.packet.Timestamp == q.skipTimestamp {
			return
		}
		if !relay && !b.key {
			q.requestLocked()
			return
		}
		q.clearLocked()
		q.recoveredLocked()
	}
	if q.size == limit || b.bytes > maxVideoQueueBytes-q.bytes {
		q.overflows++
		q.lastOverflow = time.Now()
		switch {
		case relay:
			q.clearLocked()
			q.waitForKeyLocked(b.packet)
			return
		case b.key:
			q.clearLocked()
		default:
			q.keepNewestKeyLocked()
			if q.size == 0 {
				q.waitForKeyLocked(nil)
				return
			}
		}
		if q.size == limit || b.bytes > maxVideoQueueBytes-q.bytes {
			q.waitForKeyLocked(nil)
			return
		}
	}
	if relay {
		q.enqueuePacketLocked(b.packet)
	} else {
		if q.pending == nil {
			q.pending = make([]videoBatch, maxPendingFrames)
		}
		if b.workspace != nil {
			b.workspace.users.Add(1)
		}
		q.pending[(q.head+q.size)%maxPendingFrames] = b
	}
	q.size++
	q.bytes += b.bytes
	if q.idle == nil {
		q.used = true
		q.idle = time.AfterFunc(writerIdleInterval, q.checkIdle)
		go q.run(q.idle)
	} else {
		q.active = true
		if q.size == 1 && !q.busy {
			q.changed.Signal()
		}
	}
}

func (q *videoQueue) enqueuePacketLocked(pkt *rtp.Packet) {
	if q.size == len(q.packets) {
		next := make([]*rtp.Packet, max(initialRelayPackets, 2*q.size))
		n := copy(next, q.packets[q.head:])
		copy(next[n:], q.packets[:q.head])
		q.packets = next
		q.head = 0
	}
	q.packets[(q.head+q.size)%len(q.packets)] = pkt
}

func (q *videoQueue) keepNewestKeyLocked() {
	drop := q.size
	for i := q.size - 1; i >= 0; i-- {
		if q.pending[(q.head+i)%maxPendingFrames].key {
			drop = i
			break
		}
	}
	for range drop {
		q.bytes -= q.pending[q.head].bytes
		q.pending[q.head].workspace.release()
		q.pending[q.head] = videoBatch{}
		q.head = (q.head + 1) % maxPendingFrames
		q.size--
	}
}

func (q *videoQueue) recoveredLocked() {
	q.needKey = false
	if q.retry != nil {
		q.retry.Stop()
		q.retry = nil
	}
}

func (q *videoQueue) waitForKeyLocked(packet *rtp.Packet) {
	if packet != nil {
		q.skipTimestamp = packet.Timestamp
	}
	q.requestLocked()
	if q.needKey {
		return
	}
	q.needKey = true
	if q.requestKey == nil {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(keyRequestRetryDelay, func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.retry == timer {
			q.retry = nil
			q.requestLocked()
		}
	})
	q.retry = timer
}

func (q *videoQueue) requestLocked() {
	if q.closed.Load() || q.requesting || q.requestKey == nil || time.Since(q.lastRequest) < keyRequestInterval {
		return
	}
	q.lastRequest, q.requesting = time.Now(), true
	go func() {
		if !q.closed.Load() {
			q.requestKey()
		}
		q.mu.Lock()
		q.requesting = false
		q.mu.Unlock()
	}()
}

func (q *videoQueue) run(worker *time.Timer) {
	q.mu.Lock()
	defer q.mu.Unlock()
	relayBurst := 0
	for {
		for q.size == 0 && q.idle == worker {
			relayBurst = 0
			q.changed.Wait()
		}
		if q.idle != worker {
			return
		}
		var b videoBatch
		if q.relay {
			b.packet = q.packets[q.head]
			b.bytes = len(b.packet.Payload)
			q.packets[q.head] = nil
			q.head = (q.head + 1) % len(q.packets)
		} else {
			b = q.pending[q.head]
			q.pending[q.head] = videoBatch{}
			q.head = (q.head + 1) % maxPendingFrames
		}
		q.size--
		q.bytes -= b.bytes
		q.busy = true
		queuedAfter := q.size
		interval := max(q.pace, b.minPace)
		q.mu.Unlock()
		var err error
		var sentAt time.Time
		if b.packet != nil {
			err = q.track.WriteRTP(b.packet)
			if err == nil && queuedAfter > videoPaceThreshold {
				relayBurst++
				if relayBurst >= videoBurst {
					relayBurst = 0
					if !q.closed.Load() {
						time.Sleep(interval)
					}
				}
			} else {
				relayBurst = 0
			}
		} else {
			relayBurst = 0
			err = writePacedVideo(q.track, b.frame, interval, &q.closed)
			b.workspace.release()
			if err == nil && q.latOn.Load() {
				sentAt = time.Now()
			}
		}
		q.mu.Lock()
		if !q.latency.record(b, sentAt) {
			q.latOn.Store(false)
		}
		if err != nil && !q.closed.Load() && (b.packet != nil) == q.relay {
			if b.packet != nil {
				q.clearLocked()
				q.waitForKeyLocked(b.packet)
			} else {
				q.keepNewestKeyLocked()
				if q.size == 0 {
					q.waitForKeyLocked(nil)
				}
			}
		}
		q.busy = false
		if q.size == 0 {
			q.changed.Broadcast()
		}
	}
}

func (q *videoQueue) observe(st *QualityStats) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if time.Since(q.lossAt) < feedbackStaleWindow {
		st.PacketLossRatio = q.loss
	}
	if time.Since(q.bitrateAt) < feedbackStaleWindow && (st.BitrateKbps <= 0 || q.bitrateKbps < st.BitrateKbps) {
		st.BitrateKbps = q.bitrateKbps
	}
	st.VideoQueueOverflows = q.overflows
	st.VideoBackpressured = !q.lastOverflow.IsZero() && time.Since(q.lastOverflow) < backpressureWindow
	switch {
	case st.RTTMillis >= highLossPaceRTTMillis || st.PacketLossRatio >= highLossPaceRatio || (st.BitrateKbps > 0 && st.BitrateKbps < highLossPaceBitrateKbps):
		q.pace = highLossPace
	case st.RTTMillis >= medLossPaceRTTMillis || st.PacketLossRatio >= medLossPaceRatio || (st.BitrateKbps > 0 && st.BitrateKbps < medLossPaceBitrateKbps):
		q.pace = medLossPace
	default:
		q.pace = videoPace
	}
}

func videoIntervalAfterMiss(now, wake time.Time, interval time.Duration) time.Duration {
	if !wake.IsZero() && now.Sub(wake) < interval {
		return interval / 2
	}
	return interval
}

func writePacedVideo(track *webrtc.TrackLocalStaticRTP, packets []*rtp.Packet, interval time.Duration, closed *atomic.Bool) error {
	var next, burstStart time.Time
	if len(packets) > videoPaceThreshold {
		next = time.Now()
	}
	for len(packets) > 0 {
		if !next.IsZero() {
			now := time.Now()
			wait := next.Sub(now)
			switch {
			case wait > 0:
				time.Sleep(wait)
				now = time.Now()
				next = next.Add(interval)
			case !burstStart.IsZero() && now.Sub(burstStart) >= interval:
				next = now.Add(interval)
			case wait < -interval:
				next = now.Add(videoIntervalAfterMiss(now, burstStart, interval))
			default:
				next = next.Add(interval)
			}
			burstStart = now
		}
		n := min(videoBurst, len(packets))
		for _, pkt := range packets[:n] {
			if closed != nil && closed.Load() {
				return nil
			}
			if err := track.WriteRTP(pkt); err != nil {
				return err
			}
		}
		packets = packets[n:]
	}
	return nil
}

func WritePacedVideoRTP(track *webrtc.TrackLocalStaticRTP, packets []*rtp.Packet, relayed bool) error {
	interval := videoPace
	if relayed {
		interval = relayVideoPace
	}
	return writePacedVideo(track, packets, interval, nil)
}
