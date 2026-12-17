package rtc

import (
	"encoding/binary"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

// Send-side bandwidth estimation.
//
// The host stamps each media packet with a transport-wide sequence number and
// the viewer reports when each one arrived (transport-cc feedback). From
// those reports the host learns how long its packets queue on the way, how
// fast they are delivered and how many are lost, and steers its encoder below
// what the path carries. Browsers stop sending their own estimate (REMB) once
// transport sequence numbers are present, so this replaces it.
//
// Pion ships a GCC estimator, but its arrival grouping never closes a group
// while a bottleneck spaces packets less than 5 ms apart, which is any full
// link faster than about 2 Mbit/s. Its delay and loss control then stop
// updating. This estimator follows the same signals with fewer parts.
const (
	transportCCURI = "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01"

	bweMinBps          = 450_000
	bweMaxBps          = 50_000_000
	// Delay-based congestion backoff only fires above this send rate so idle
	// desktops or audio-only bursts never collapse the bandwidth estimate.
	bweMinDelayLoadBps = 350_000

	// Queueing delay above bweOveruseDelay that grew by bweTrendRise over
	// the last bweTrendWindow, or loss above bweOveruseLoss, means the path
	// is full. A Wi-Fi delay spike clears within the window; a queue that
	// the host overfills keeps growing through it.
	bweOveruseDelay = 25 * time.Millisecond
	bweTrendWindow  = 200 * time.Millisecond
	bweTrendRise    = 5 * time.Millisecond
	bweOveruseLoss  = 0.10
	// Below bweCalmDelay and bweCalmLoss the estimate may grow.
	bweCalmDelay = 10 * time.Millisecond
	bweCalmLoss  = 0.02
	// A decrease sets the estimate to this share of the delivered rate.
	bweBackoff = 0.85
	// bweDecreaseGap keeps one congestion event from cutting twice before
	// the encoder has followed the first cut.
	bweDecreaseGap = 500 * time.Millisecond
	// Growth a second: slow near the last decrease, faster away from it.
	bweGrowNear   = 1.09
	bweGrowFar    = 1.30
	bweNearWindow = 8 * time.Second
	// bweCalmProbeAfter lets a quiet/static desktop gently recover out of a
	// congestion dip once the path has stayed calm for a few seconds.
	bweCalmProbeAfter = 3 * time.Second
	// bweRelease lifts the estimate after this long without congestion.
	bweRelease = 15 * time.Second
	// bweBaseWindow is how long the lowest one-way delay is remembered. The
	// delay above it is time spent in queues.
	bweBaseWindow = 30 * time.Second
	bweBaseBucket = 5 * time.Second
	// bweRateWindow is the span of arrivals the delivered rate covers.
	bweRateWindow = time.Second
	// While the host sends less than this share of the estimate it is not
	// testing the path, so the estimate does not grow.
	bweAppLimitedShare = 0.5
	// A growing queue counts while the host sends at least this much faster
	// than the path delivers, or once it passes bweStandingDelay: a slight
	// overload hides in the rate measurement but still fills the queue.
	bweBacklogRatio  = 1.03
	bweStandingDelay = 100 * time.Millisecond
	// sendMeterWindow is the span the send rate is averaged over.
	sendMeterWindow = time.Second
	// bweStale drops an estimate that feedback has not confirmed recently.
	bweStale = 5 * time.Second
	// bweHistory is how many sent packets are remembered for matching
	// feedback: about 6 s at 25 Mbit/s.
	bweHistory = 1 << 14
	// bweLossGrace is how long a packet a report calls missing may still
	// turn up. A receiver reports every packet below the newest it has as
	// missing, then reports it again once it arrives: packets of several
	// tracks leave slightly out of order, and none of them was lost.
	// Chrome sends feedback at least every 250 ms.
	bweLossGrace = 300 * time.Millisecond
)

// sendEstimator is an interceptor that records when each media packet left
// and turns the viewer's transport-cc feedback into an estimate. An estimate
// of 0 means no limit: the path has shown no congestion recently.
type sendEstimator struct {
	interceptor.NoOp
	meter sendMeter
	now   func() time.Time
	start time.Time

	sentMu  sync.Mutex
	sent    []sentPacket
	missing []missingPacket // reported missing, oldest first

	mu         sync.Mutex
	feedbackAt time.Time
	lastRef    int64 // unwrapped feedback reference time, 64 ms units
	base       minWindow
	delivered  deliveryRate
	queue      float64 // smoothed queueing delay, µs
	history    []queuePoint
	loss       float64 // smoothed lost share
	target     float64 // bits per second, 0 for no limit
	overuseAt  time.Time
	decreaseAt time.Time
	updatedAt  time.Time
	rrRTTMs    float64
	rrRTTAt    time.Time
}

type sentPacket struct {
	at      int64 // µs since the estimator started
	size    uint16
	seq     uint16
	valid   bool
	missing bool // a report called it missing; a later one may still list it
}

type missingPacket struct {
	seq uint16
	at  time.Time
}

type queuePoint struct {
	at    time.Time
	queue float64
}

// twccSample is one packet as the feedback reports it.
type twccSample struct {
	sent, arrival int64 // µs; the two clocks differ by a fixed offset
	size          int
	lost          bool
}

func newSendEstimator() *sendEstimator {
	return &sendEstimator{now: time.Now, start: time.Now()}
}

type sendEstimatorFactory struct{ e *sendEstimator }

func (f sendEstimatorFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	return f.e, nil
}

// Close does nothing: the estimator outlives the interceptor chain it is in.
func (e *sendEstimator) Close() error { return nil }

// BindLocalStream records each stamped packet. It sits inside the interceptor
// that stamps transport sequence numbers, so headers already carry them.
func (e *sendEstimator) BindLocalStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	var id uint8
	for _, ext := range info.RTPHeaderExtensions {
		if ext.URI == transportCCURI {
			id = uint8(ext.ID) //nolint:gosec // extension IDs are 1-255
			break
		}
	}
	if id == 0 {
		return writer
	}
	return interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, attr interceptor.Attributes) (int, error) {
		if ext := header.GetExtension(id); len(ext) >= 2 {
			e.recordSent(binary.BigEndian.Uint16(ext), header.MarshalSize()+len(payload))
		}
		return writer.Write(header, payload, attr)
	})
}

func (e *sendEstimator) recordSent(seq uint16, size int) {
	at := e.now().Sub(e.start).Microseconds()
	e.sentMu.Lock()
	if e.sent == nil {
		e.sent = make([]sentPacket, bweHistory)
	}
	e.sent[int(seq)%bweHistory] = sentPacket{at: at, size: uint16(min(size, math.MaxUint16)), seq: seq, valid: true} //nolint:gosec // clamped
	e.sentMu.Unlock()
}

// BindRTCPReader reads transport-cc feedback on its way to the senders.
func (e *sendEstimator) BindRTCPReader(reader interceptor.RTCPReader) interceptor.RTCPReader {
	return interceptor.RTCPReaderFunc(func(b []byte, attr interceptor.Attributes) (int, interceptor.Attributes, error) {
		n, attr, err := reader.Read(b, attr)
		if err != nil {
			return n, attr, err
		}
		if attr == nil {
			attr = make(interceptor.Attributes)
		}
		// A malformed report must not fail the read that also carries
		// keyframe requests and receiver reports.
		if pkts, perr := attr.GetRTCPPackets(b[:n]); perr == nil {
			now := e.now()
			for _, pkt := range pkts {
				switch p := pkt.(type) {
				case *rtcp.TransportLayerCC:
					e.onFeedback(p)
				case *rtcp.ReceiverReport:
					e.onReceptionReports(p.Reports, now)
				case *rtcp.SenderReport:
					e.onReceptionReports(p.Reports, now)
				}
			}
		}
		return n, attr, nil
	})
}

func (e *sendEstimator) onFeedback(fb *rtcp.TransportLayerCC) {
	now := e.now()
	e.mu.Lock()
	// The reference time counts 64 ms steps in 24 bits; keep it growing.
	ref := int64(fb.ReferenceTime) + e.lastRef>>24<<24
	if e.lastRef != 0 && ref < e.lastRef-1<<23 {
		ref += 1 << 24
	}
	e.lastRef = ref
	e.mu.Unlock()

	samples := e.match(fb, ref*64_000, now)

	e.mu.Lock()
	defer e.mu.Unlock()
	e.feedbackAt = now
	e.observe(samples, now)
}

// match pairs each packet the feedback reports with its send time. arrival
// is the report's reference time in µs. A packet reported missing is held
// for bweLossGrace and counted lost only if no report lists it as received
// by then.
func (e *sendEstimator) match(fb *rtcp.TransportLayerCC, arrival int64, now time.Time) []twccSample {
	samples := make([]twccSample, 0, fb.PacketStatusCount)
	e.sentMu.Lock()
	defer e.sentMu.Unlock()
	samples = e.matchReport(fb, arrival, now, samples)
	return e.expireMissing(now, samples)
}

func (e *sendEstimator) matchReport(fb *rtcp.TransportLayerCC, arrival int64, now time.Time, samples []twccSample) []twccSample {
	seq, left, delta := fb.BaseSequenceNumber, int(fb.PacketStatusCount), 0
	visit := func(symbol uint16) bool {
		if left == 0 {
			return false
		}
		left--
		received := symbol == rtcp.TypeTCCPacketReceivedSmallDelta || symbol == rtcp.TypeTCCPacketReceivedLargeDelta
		if received {
			if delta >= len(fb.RecvDeltas) {
				return false
			}
			arrival += fb.RecvDeltas[delta].Delta
			delta++
		}
		if e.sent != nil && symbol != rtcp.TypeTCCPacketReceivedWithoutDelta {
			p := &e.sent[int(seq)%bweHistory]
			switch {
			case !p.valid || p.seq != seq:
			case received:
				samples = append(samples, twccSample{sent: p.at, arrival: arrival, size: int(p.size)})
				p.valid = false
			case !p.missing:
				p.missing = true
				if len(e.missing) < bweHistory {
					e.missing = append(e.missing, missingPacket{seq, now})
				}
			}
		}
		seq++
		return true
	}
	for _, chunk := range fb.PacketChunks {
		switch c := chunk.(type) {
		case *rtcp.RunLengthChunk:
			for range c.RunLength {
				if !visit(c.PacketStatusSymbol) {
					return samples
				}
			}
		case *rtcp.StatusVectorChunk:
			for _, symbol := range c.SymbolList {
				if !visit(symbol) {
					return samples
				}
			}
		}
	}
	return samples
}

// expireMissing counts as lost the packets reported missing more than
// bweLossGrace ago that no report has listed as received since. Their
// arrival is unknown; observe reads only that they were lost. e.sentMu is
// held.
func (e *sendEstimator) expireMissing(now time.Time, samples []twccSample) []twccSample {
	done := 0
	for _, m := range e.missing {
		if now.Sub(m.at) < bweLossGrace {
			break
		}
		done++
		if p := &e.sent[int(m.seq)%bweHistory]; p.valid && p.seq == m.seq && p.missing {
			samples = append(samples, twccSample{sent: p.at, size: int(p.size), lost: true})
			p.valid = false
		}
	}
	e.missing = e.missing[done:]
	return samples
}

// observe updates the path state from one feedback report and adjusts the
// estimate. e.mu is held.
func (e *sendEstimator) observe(samples []twccSample, now time.Time) {
	if len(samples) == 0 {
		return
	}
	lost := 0
	for _, s := range samples {
		if s.lost {
			lost++
			continue
		}
		e.base.add(now, s.arrival-s.sent)
		e.delivered.add(s.arrival, s.size)
	}
	if received := len(samples) - lost; received > 0 {
		base, sum := e.base.min(), int64(0)
		for _, s := range samples {
			if !s.lost {
				sum += s.arrival - s.sent - base
			}
		}
		e.queue = 0.7*e.queue + 0.3*float64(sum)/float64(received)
		e.history = append(e.history, queuePoint{now, e.queue})
		drop := 0
		for drop < len(e.history)-1 && now.Sub(e.history[drop+1].at) >= bweTrendWindow {
			drop++
		}
		e.history = e.history[drop:]
	}
	e.loss = 0.8*e.loss + 0.2*float64(lost)/float64(len(samples))
	e.control(now)
}

func (e *sendEstimator) control(now time.Time) {
	dt := 0.0
	if !e.updatedAt.IsZero() {
		dt = min(now.Sub(e.updatedAt).Seconds(), 1)
	}
	e.updatedAt = now
	sent := float64(e.meter.rate(now))

	// A queue grows only while the host sends faster than the path
	// delivers. Delay without that gap comes from somewhere else (a viewer
	// too busy to read its socket, a radio retrying), and the delivered rate
	// then says nothing about what the path could carry.
	rate := e.delivered.rate()
	lossy := e.loss > bweOveruseLoss
	backlog := sent >= bweMinDelayLoadBps && (sent >= bweBacklogRatio*rate ||
		(sent >= rate && e.queue > float64(bweStandingDelay.Microseconds())))
	if rate > 0 && (lossy || (backlog && e.queueGrowing(now))) {
		e.overuseAt = now
		if now.Sub(e.decreaseAt) < bweDecreaseGap {
			return
		}
		next := bweBackoff * rate
		if e.target > 0 {
			next = min(next, bweBackoff*e.target)
		}
		e.target = max(bweMinBps, next)
		e.decreaseAt = now
		return
	}
	calm := e.queue < float64(bweCalmDelay.Microseconds()) && e.loss < bweCalmLoss
	if e.target == 0 {
		return
	}
	if now.Sub(e.overuseAt) >= bweRelease {
		e.target = 0
		return
	}
	if calm {
		if sent >= bweAppLimitedShare*e.target {
			grow := bweGrowFar
			if now.Sub(e.decreaseAt) < bweNearWindow {
				grow = bweGrowNear
			}
			e.target *= math.Pow(grow, dt)
		} else if !e.overuseAt.IsZero() && now.Sub(e.overuseAt) >= bweCalmProbeAfter {
			// A static desktop sends little once clamped; gently lift the
			// estimate on a calm link so recovery does not stall until release.
			e.target *= math.Pow(bweGrowNear, dt)
		}
		if e.target >= bweMaxBps {
			e.target = 0
		}
	}
}

// queueGrowing reports a queue past bweOveruseDelay that grew through the
// last bweTrendWindow. e.mu is held.
func (e *sendEstimator) queueGrowing(now time.Time) bool {
	if e.queue <= float64(bweOveruseDelay.Microseconds()) || len(e.history) == 0 {
		return false
	}
	then := e.history[0]
	return now.Sub(then.at) >= bweTrendWindow && e.queue-then.queue >= float64(bweTrendRise.Microseconds())
}

// estimateKbps returns the rate this connection can carry, or 0 for no
// limit: no congestion seen recently, or no feedback to judge by.
func (e *sendEstimator) estimateKbps() int {
	if e == nil {
		return 0
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.target <= 0 || e.now().Sub(e.feedbackAt) >= bweStale {
		return 0
	}
	return max(1, int(e.target/1000))
}

// feedbackSeen reports whether transport-cc feedback arrived recently.
func (e *sendEstimator) feedbackSeen() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return !e.feedbackAt.IsZero() && e.now().Sub(e.feedbackAt) < bweStale
}

const ntpUnixEpochOffset = 2208988800

// ntpCompact32 converts t to the middle 32 bits of an NTP 64-bit timestamp
// (16-bit seconds + 16-bit fractional seconds), matching RTCP SR/RR LSR fields.
func ntpCompact32(t time.Time) uint32 {
	sec := uint64(t.Unix()) + ntpUnixEpochOffset //nolint:gosec // post-1970 wall clock
	frac := (uint64(t.Nanosecond()) << 32) / 1_000_000_000
	return uint32(((sec & 0xFFFF) << 16) | ((frac >> 16) & 0xFFFF)) //nolint:gosec // 32-bit compact NTP
}

// onReceptionReports computes live media-path RTT from RTCP Receiver Reports
// per RFC 3550 §6.4.1 (A - LSR - DLSR). This updates every ~1 s from Pion's SR
// interceptor even if ICE STUN consent responses experience a role conflict.
func (e *sendEstimator) onReceptionReports(reports []rtcp.ReceptionReport, now time.Time) {
	if len(reports) == 0 {
		return
	}
	compactNow := ntpCompact32(now)
	var (
		bestRTT float64
		haveRTT bool
	)
	for _, r := range reports {
		if r.LastSenderReport == 0 {
			continue
		}
		diff := compactNow - r.LastSenderReport - r.Delay
		// Reject negative wraparound or implausible (>10 s) values.
		if diff >= 0x80000000 || diff > 10*65536 {
			continue
		}
		ms := float64(diff) * 1000.0 / 65536.0
		if !haveRTT || ms < bestRTT {
			bestRTT = ms
			haveRTT = true
		}
	}
	if !haveRTT {
		return
	}
	e.mu.Lock()
	if !e.rrRTTAt.IsZero() && now.Sub(e.rrRTTAt) < bweStale {
		e.rrRTTMs = 0.5*e.rrRTTMs + 0.5*bestRTT
	} else {
		e.rrRTTMs = bestRTT
	}
	e.rrRTTAt = now
	e.mu.Unlock()
}

// rtcpRTTMillis returns the live RTCP Receiver Report RTT in milliseconds when
// a report arrived within bweStale.
func (e *sendEstimator) rtcpRTTMillis() (float64, bool) {
	if e == nil {
		return 0, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.rrRTTAt.IsZero() || e.now().Sub(e.rrRTTAt) >= bweStale {
		return 0, false
	}
	return e.rrRTTMs, true
}

// sendBitrateKbps returns the actual outbound RTP media rate in kbps measured
// by the sendMeter interceptor.
func (e *sendEstimator) sendBitrateKbps() int {
	if e == nil {
		return 0
	}
	return e.meter.rate(e.now()) / 1000
}

// minWindow keeps the lowest value seen over bweBaseWindow, in buckets.
type minWindow struct {
	buckets []minBucket
}

type minBucket struct {
	start time.Time
	min   int64
}

func (w *minWindow) add(now time.Time, v int64) {
	n := len(w.buckets)
	if n == 0 || now.Sub(w.buckets[n-1].start) >= bweBaseBucket {
		w.buckets = append(w.buckets, minBucket{now, v})
	} else if v < w.buckets[n-1].min {
		w.buckets[n-1].min = v
	}
	drop := 0
	for drop < len(w.buckets)-1 && now.Sub(w.buckets[drop].start) >= bweBaseWindow {
		drop++
	}
	w.buckets = w.buckets[drop:]
}

func (w *minWindow) min() int64 {
	low := int64(math.MaxInt64)
	for _, b := range w.buckets {
		low = min(low, b.min)
	}
	return low
}

// deliveryRate measures the rate packets arrived at over bweRateWindow of
// arrival time.
type deliveryRate struct {
	at    []int64 // µs, arrival clock
	sizes []int
	bytes int
}

func (d *deliveryRate) add(at int64, size int) {
	d.at = append(d.at, at)
	d.sizes = append(d.sizes, size)
	d.bytes += size
	drop := 0
	for drop < len(d.at)-1 && at-d.at[drop] > bweRateWindow.Microseconds() {
		d.bytes -= d.sizes[drop]
		drop++
	}
	if drop > 0 {
		d.at = append(d.at[:0], d.at[drop:]...)
		d.sizes = append(d.sizes[:0], d.sizes[drop:]...)
	}
}

// rate returns bits per second, or 0 until arrivals span 100 ms.
func (d *deliveryRate) rate() float64 {
	n := len(d.at)
	if n < 2 {
		return 0
	}
	span := d.at[n-1] - d.at[0]
	if span < 100_000 {
		return 0
	}
	// The first packet's bytes arrived before the span began.
	return float64(d.bytes-d.sizes[0]) * 8 / (float64(span) / 1e6)
}

// sendMeter is an interceptor that counts the media bytes a peer connection
// sends, to tell an idle sender from a congested link.
type sendMeter struct {
	interceptor.NoOp
	total atomic.Int64

	mu        sync.Mutex
	prevTotal int64
	prevAt    time.Time
	bps       int
}

type sendMeterFactory struct{ meter *sendMeter }

func (f sendMeterFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	return f.meter, nil
}

func (m *sendMeter) BindLocalStream(_ *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	return interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, attr interceptor.Attributes) (int, error) {
		n, err := writer.Write(header, payload, attr)
		if err == nil {
			m.total.Add(int64(len(payload) + header.MarshalSize()))
		}
		return n, err
	})
}

// Close does nothing: the meter outlives the interceptor chain it is in.
func (m *sendMeter) Close() error { return nil }

// rate returns the bits per second sent over roughly the last window. A
// shorter interval since the previous sample keeps the previous figure.
func (m *sendMeter) rate(now time.Time) int {
	total := m.total.Load()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.prevAt.IsZero() {
		m.prevAt, m.prevTotal = now, total
		return 0
	}
	elapsed := now.Sub(m.prevAt)
	if elapsed < sendMeterWindow/4 {
		return m.bps
	}
	current := int(float64(total-m.prevTotal) * 8 / elapsed.Seconds())
	if elapsed >= sendMeterWindow {
		m.bps = current
	} else {
		// Blend a short interval with the previous figure by its length.
		w := elapsed.Seconds() / sendMeterWindow.Seconds()
		m.bps = int(w*float64(current) + (1-w)*float64(m.bps))
	}
	m.prevAt, m.prevTotal = now, total
	return m.bps
}
