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
	"github.com/pion/webrtc/v4"
)

const (
	transportCCURI = "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01"

	bweMinBps          = 450_000
	bweMaxBps          = 50_000_000
	bweMinDelayLoadBps = 350_000

	bweOveruseDelay    = 25 * time.Millisecond
	bweTrendWindow     = 200 * time.Millisecond
	bweTrendRise       = 5 * time.Millisecond
	bweOveruseLoss     = 0.10
	bweCalmDelay       = 10 * time.Millisecond
	bweCalmLoss        = 0.02
	bweBackoff         = 0.85
	bweDecreaseGap     = 500 * time.Millisecond
	bweGrowNear        = 1.09
	bweGrowFar         = 1.30
	bweNearWindow      = 8 * time.Second
	bweCalmProbeAfter  = 3 * time.Second
	bweRelease         = 15 * time.Second
	bweBaseWindow      = 30 * time.Second
	bweBaseBucket      = 5 * time.Second
	bweRateWindow      = time.Second
	bweAppLimitedShare = 0.5
	bweBacklogRatio    = 1.03
	bweStandingDelay   = 100 * time.Millisecond
	sendMeterWindow    = time.Second
	bweStale           = 5 * time.Second
	bweHistory         = 1 << 14

	// Receivers report out-of-order packets missing until a later feedback report lists them, and Chrome emits transport-cc feedback at least every 250 ms.
	bweLossGrace = 300 * time.Millisecond

	bweQueueEMAWeight          = 0.3
	bweLossEMAWeight           = 0.2
	bweDeliveryMinSpanUs       = 100_000
	twccRefTimeBits            = 24
	twccRefStepUs              = 64_000
	twccRefHalfSpan            = 1 << (twccRefTimeBits - 1)
	twccRefModulus             = 1 << twccRefTimeBits
	ntpUnixEpochOffset         = 2208988800
	ntpCompactFracUnits        = 65536
	ntpCompactHalfSpan         = 0x80000000
	maxPlausibleRTCPRTTSeconds = 10
)

// Pion's built-in GCC arrival grouping never closes a group when a bottleneck spaces packets under 5 ms (>~2 Mbps), stalling delay and loss control; this estimator replaces it.
type sendEstimator struct {
	interceptor.NoOp
	meter sendMeter
	now   func() time.Time
	start time.Time

	sent  sentHistory
	mu    sync.Mutex
	state bweControlState
}

type sentHistory struct {
	mu      sync.Mutex
	sent    []sentPacket
	missing []missingPacket
}

type bweControlState struct {
	feedbackAt  time.Time
	lastRef64ms int64
	base        minWindow
	delivered   deliveryRate
	queueUs     float64
	history     []queuePoint
	loss        float64
	targetBps   float64
	overuseAt   time.Time
	decreaseAt  time.Time
	updatedAt   time.Time
	rrRTTMs     float64
	rrRTTAt     time.Time
}

type sentPacket struct {
	sentUs  int64
	size    uint16
	seq     uint16
	valid   bool
	missing bool
}

type missingPacket struct {
	seq uint16
	at  time.Time
}

type queuePoint struct {
	at      time.Time
	queueUs float64
}

type twccSample struct {
	sentUs, arrivalUs int64
	size              int
	lost              bool
}

func newSendEstimator() *sendEstimator {
	return &sendEstimator{now: time.Now, start: time.Now()}
}

// BindLocalStream wraps writers in registration order, so the TWCC header extension sender must be added last to run before sendEstimator reads sequence numbers.
func (e *sendEstimator) register(m *webrtc.MediaEngine, ir *interceptor.Registry) error {
	ir.Add(sendEstimatorFactory{e})
	ir.Add(sendMeterFactory{&e.meter})
	return webrtc.ConfigureTWCCHeaderExtensionSender(m, ir)
}

type sendEstimatorFactory struct{ e *sendEstimator }

func (f sendEstimatorFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	return f.e, nil
}

func (e *sendEstimator) BindLocalStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	var id uint8
	for _, ext := range info.RTPHeaderExtensions {
		if ext.URI == transportCCURI && ext.ID > 0 && ext.ID <= math.MaxUint8 {
			id = uint8(ext.ID)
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
	e.sent.record(seq, e.now().Sub(e.start).Microseconds(), size)
}

func (h *sentHistory) record(seq uint16, sentUs int64, size int) {
	h.mu.Lock()
	if h.sent == nil {
		h.sent = make([]sentPacket, bweHistory)
	}
	clampedSize := uint16(min(max(size, 0), math.MaxUint16))
	h.sent[int(seq)%bweHistory] = sentPacket{sentUs: sentUs, size: clampedSize, seq: seq, valid: true}
	h.mu.Unlock()
}

func (e *sendEstimator) BindRTCPReader(reader interceptor.RTCPReader) interceptor.RTCPReader {
	return interceptor.RTCPReaderFunc(func(b []byte, attr interceptor.Attributes) (int, interceptor.Attributes, error) {
		n, attr, err := reader.Read(b, attr)
		if err != nil {
			return n, attr, err
		}
		if attr == nil {
			attr = make(interceptor.Attributes)
		}
		// Compound RTCP packets bundle feedback with PLI and receiver reports, so a malformed feedback block must not fail the read.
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
	ref := e.state.unwrapReferenceTime(fb.ReferenceTime)
	e.mu.Unlock()

	samples := e.match(fb, ref*twccRefStepUs, now)
	e.observeSamples(samples, now)
}

func (e *sendEstimator) observeSamples(samples []twccSample, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.state.feedbackAt = now
	if len(samples) == 0 {
		return
	}
	e.state.observe(samples, float64(e.meter.rate(now)), now)
}

func (e *sendEstimator) match(fb *rtcp.TransportLayerCC, arrivalUs int64, now time.Time) []twccSample {
	return e.sent.match(fb, arrivalUs, now)
}

func (h *sentHistory) match(fb *rtcp.TransportLayerCC, arrivalUs int64, now time.Time) []twccSample {
	samples := make([]twccSample, 0, fb.PacketStatusCount)
	h.mu.Lock()
	defer h.mu.Unlock()
	samples = h.matchReport(fb, arrivalUs, now, samples)
	return h.expireMissing(now, samples)
}

func (h *sentHistory) matchReport(fb *rtcp.TransportLayerCC, arrivalUs int64, now time.Time, samples []twccSample) []twccSample {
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
			arrivalUs += fb.RecvDeltas[delta].Delta
			delta++
		}
		if h.sent != nil && symbol != rtcp.TypeTCCPacketReceivedWithoutDelta {
			p := &h.sent[int(seq)%bweHistory]
			switch {
			case !p.valid || p.seq != seq:
			case received:
				samples = append(samples, twccSample{sentUs: p.sentUs, arrivalUs: arrivalUs, size: int(p.size)})
				p.valid = false
			case !p.missing:
				p.missing = true
				if len(h.missing) < bweHistory {
					h.missing = append(h.missing, missingPacket{seq, now})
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

func (h *sentHistory) expireMissing(now time.Time, samples []twccSample) []twccSample {
	done := 0
	for _, m := range h.missing {
		if now.Sub(m.at) < bweLossGrace {
			break
		}
		done++
		if p := &h.sent[int(m.seq)%bweHistory]; p.valid && p.seq == m.seq && p.missing {
			samples = append(samples, twccSample{sentUs: p.sentUs, size: int(p.size), lost: true})
			p.valid = false
		}
	}
	h.missing = h.missing[done:]
	return samples
}

func (s *bweControlState) unwrapReferenceTime(raw uint32) int64 {
	ref := int64(raw) + (s.lastRef64ms >> twccRefTimeBits << twccRefTimeBits)
	if s.lastRef64ms != 0 && ref < s.lastRef64ms-twccRefHalfSpan {
		ref += twccRefModulus
	}
	s.lastRef64ms = ref
	return ref
}

func (s *bweControlState) observe(samples []twccSample, sentBps float64, now time.Time) {
	if len(samples) == 0 {
		return
	}
	lost := 0
	for _, sample := range samples {
		if sample.lost {
			lost++
			continue
		}
		s.base.add(now, sample.arrivalUs-sample.sentUs)
		s.delivered.add(sample.arrivalUs, sample.size)
	}
	if received := len(samples) - lost; received > 0 {
		base, sum := s.base.min(), int64(0)
		for _, sample := range samples {
			if !sample.lost {
				sum += sample.arrivalUs - sample.sentUs - base
			}
		}
		s.queueUs = (1-bweQueueEMAWeight)*s.queueUs + bweQueueEMAWeight*float64(sum)/float64(received)
		s.history = append(s.history, queuePoint{at: now, queueUs: s.queueUs})
		drop := 0
		for drop < len(s.history)-1 && now.Sub(s.history[drop+1].at) >= bweTrendWindow {
			drop++
		}
		s.history = s.history[drop:]
	}
	s.loss = (1-bweLossEMAWeight)*s.loss + bweLossEMAWeight*float64(lost)/float64(len(samples))
	s.control(sentBps, now)
}

func (s *bweControlState) control(sentBps float64, now time.Time) {
	dt := 0.0
	if !s.updatedAt.IsZero() {
		dt = min(now.Sub(s.updatedAt).Seconds(), 1)
	}
	s.updatedAt = now

	rate := s.delivered.rate()
	lossy := s.loss > bweOveruseLoss
	backlog := sentBps >= bweMinDelayLoadBps && (sentBps >= bweBacklogRatio*rate ||
		(sentBps >= rate && s.queueUs > float64(bweStandingDelay.Microseconds())))
	if rate > 0 && (lossy || (backlog && s.queueGrowing(now))) {
		s.overuseAt = now
		if now.Sub(s.decreaseAt) < bweDecreaseGap {
			return
		}
		next := bweBackoff * rate
		if s.targetBps > 0 {
			next = min(next, bweBackoff*s.targetBps)
		}
		s.targetBps = max(bweMinBps, next)
		s.decreaseAt = now
		return
	}
	calm := s.queueUs < float64(bweCalmDelay.Microseconds()) && s.loss < bweCalmLoss
	if s.targetBps == 0 {
		return
	}
	if now.Sub(s.overuseAt) >= bweRelease {
		s.targetBps = 0
		return
	}
	if calm {
		if sentBps >= bweAppLimitedShare*s.targetBps {
			grow := bweGrowFar
			if now.Sub(s.decreaseAt) < bweNearWindow {
				grow = bweGrowNear
			}
			s.targetBps *= math.Pow(grow, dt)
		} else if !s.overuseAt.IsZero() && now.Sub(s.overuseAt) >= bweCalmProbeAfter {
			s.targetBps *= math.Pow(bweGrowNear, dt)
		}
		if s.targetBps >= bweMaxBps {
			s.targetBps = 0
		}
	}
}

func (s *bweControlState) queueGrowing(now time.Time) bool {
	if s.queueUs <= float64(bweOveruseDelay.Microseconds()) || len(s.history) == 0 {
		return false
	}
	then := s.history[0]
	return now.Sub(then.at) >= bweTrendWindow && s.queueUs-then.queueUs >= float64(bweTrendRise.Microseconds())
}

func (e *sendEstimator) estimateKbps() int {
	if e == nil {
		return 0
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state.targetBps <= 0 || e.now().Sub(e.state.feedbackAt) >= bweStale {
		return 0
	}
	return max(1, int(e.state.targetBps/1000))
}

func (e *sendEstimator) feedbackSeen() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return !e.state.feedbackAt.IsZero() && e.now().Sub(e.state.feedbackAt) < bweStale
}

func ntpCompact32(t time.Time) uint32 {
	sec := uint64(max(t.Unix(), 0)) + ntpUnixEpochOffset
	frac := (uint64(max(t.Nanosecond(), 0)) << 32) / 1_000_000_000
	return uint32(((sec & 0xFFFF) << 16) | ((frac >> 16) & 0xFFFF))
}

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
		if diff >= ntpCompactHalfSpan || diff > maxPlausibleRTCPRTTSeconds*ntpCompactFracUnits {
			continue
		}
		ms := float64(diff) * 1000.0 / ntpCompactFracUnits
		if !haveRTT || ms < bestRTT {
			bestRTT = ms
			haveRTT = true
		}
	}
	if !haveRTT {
		return
	}
	e.mu.Lock()
	if !e.state.rrRTTAt.IsZero() && now.Sub(e.state.rrRTTAt) < bweStale {
		e.state.rrRTTMs = 0.5*e.state.rrRTTMs + 0.5*bestRTT
	} else {
		e.state.rrRTTMs = bestRTT
	}
	e.state.rrRTTAt = now
	e.mu.Unlock()
}

func (e *sendEstimator) rtcpRTTMillis() (float64, bool) {
	if e == nil {
		return 0, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state.rrRTTAt.IsZero() || e.now().Sub(e.state.rrRTTAt) >= bweStale {
		return 0, false
	}
	return e.state.rrRTTMs, true
}

func (e *sendEstimator) sendBitrateKbps() int {
	if e == nil {
		return 0
	}
	return e.meter.rate(e.now()) / 1000
}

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

type deliveryRate struct {
	arrivalUs []int64
	sizes     []int
	bytes     int
}

func (d *deliveryRate) add(arrivalUs int64, size int) {
	d.arrivalUs = append(d.arrivalUs, arrivalUs)
	d.sizes = append(d.sizes, size)
	d.bytes += size
	drop := 0
	for drop < len(d.arrivalUs)-1 && arrivalUs-d.arrivalUs[drop] > bweRateWindow.Microseconds() {
		d.bytes -= d.sizes[drop]
		drop++
	}
	if drop > 0 {
		d.arrivalUs = append(d.arrivalUs[:0], d.arrivalUs[drop:]...)
		d.sizes = append(d.sizes[:0], d.sizes[drop:]...)
	}
}

func (d *deliveryRate) rate() float64 {
	n := len(d.arrivalUs)
	if n < 2 {
		return 0
	}
	span := d.arrivalUs[n-1] - d.arrivalUs[0]
	if span < bweDeliveryMinSpanUs {
		return 0
	}
	return float64(d.bytes-d.sizes[0]) * 8 / (float64(span) / 1e6)
}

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
		w := elapsed.Seconds() / sendMeterWindow.Seconds()
		m.bps = int(w*float64(current) + (1-w)*float64(m.bps))
	}
	m.prevAt, m.prevTotal = now, total
	return m.bps
}
