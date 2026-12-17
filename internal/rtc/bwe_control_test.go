package rtc

import (
	"slices"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

type bottleneck struct {
	capBps   float64
	freeAtUs int64
	propUs   int64
}

func (b *bottleneck) arrival(sentUs int64, size int) int64 {
	start := max(sentUs, b.freeAtUs)
	b.freeAtUs = start + int64(float64(size*8)/b.capBps*1e6)
	return b.freeAtUs + b.propUs
}

const (
	steerHeadroomForTest = 0.85
	viewerClockOffsetUs  = 7_000_000
)

func simulate(e *sendEstimator, now *time.Time, link *bottleneck, d time.Duration, rate func() float64) {
	const size = 1200
	end := now.Add(d)
	var inFlight []twccSample
	var credit float64
	nextFeedback := now.Add(50 * time.Millisecond)
	for now.Before(end) {
		*now = now.Add(time.Millisecond)
		credit += rate() / 8 / 1000
		for credit >= size {
			credit -= size
			sentUs := now.Sub(e.start).Microseconds()
			e.meter.total.Add(size)
			inFlight = append(inFlight, twccSample{sentUs: sentUs, arrivalUs: link.arrival(sentUs, size) + viewerClockOffsetUs, size: size})
		}
		if now.Before(nextFeedback) {
			continue
		}
		cutoff := now.Sub(e.start).Microseconds() + viewerClockOffsetUs
		var ready, later []twccSample
		for _, s := range inFlight {
			if s.arrivalUs <= cutoff {
				ready = append(ready, s)
			} else {
				later = append(later, s)
			}
		}
		inFlight = later
		e.observeSamples(ready, *now)
		nextFeedback = now.Add(50 * time.Millisecond)
	}
}

func simulatedEstimator(now *time.Time) *sendEstimator {
	e := newSendEstimator()
	e.start = *now
	e.now = func() time.Time { return *now }
	return e
}

func TestSendEstimatorRegisterOrdersTWCCBeforeEstimator(t *testing.T) {
	now := time.Unix(1000, 0)
	e := simulatedEstimator(&now)
	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	ir := &interceptor.Registry{}
	if err := e.register(m, ir); err != nil {
		t.Fatal(err)
	}
	chain, err := ir.Build("")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = chain.Close() }()

	const twccExtID = 5
	info := &interceptor.StreamInfo{
		SSRC: 42,
		RTPHeaderExtensions: []interceptor.RTPHeaderExtension{
			{URI: transportCCURI, ID: twccExtID},
		},
	}
	var sentSeq uint16
	baseWriter := interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, _ interceptor.Attributes) (int, error) {
		ext := header.GetExtension(twccExtID)
		if len(ext) < 2 {
			t.Fatal("TWCC header extension was not stamped before transport write")
		}
		sentSeq = uint16(ext[0])<<8 | uint16(ext[1])
		return header.MarshalSize() + len(payload), nil
	})
	writer := chain.BindLocalStream(info, baseWriter)
	if _, err := writer.Write(&rtp.Header{Version: 2, PayloadType: 96, SSRC: 42}, make([]byte, 100), nil); err != nil {
		t.Fatal(err)
	}
	fb := &rtcp.TransportLayerCC{
		BaseSequenceNumber: sentSeq,
		PacketStatusCount:  1,
		PacketChunks: []rtcp.PacketStatusChunk{
			&rtcp.RunLengthChunk{PacketStatusSymbol: rtcp.TypeTCCPacketReceivedSmallDelta, RunLength: 1},
		},
		RecvDeltas: []*rtcp.RecvDelta{
			{Type: rtcp.TypeTCCPacketReceivedSmallDelta, Delta: 250},
		},
	}
	matched := e.match(fb, 1000, now)
	if len(matched) != 1 || matched[0].lost {
		t.Fatalf("estimator did not record TWCC-stamped packet seq %d: matched=%+v", sentSeq, matched)
	}
}

func TestSendEstimatorFollowsBottleneck(t *testing.T) {
	now := time.Unix(1000, 0)
	e := simulatedEstimator(&now)
	link := &bottleneck{capBps: 100_000_000, propUs: 20_000}
	follow := func() float64 {
		if est := e.estimateKbps(); est > 0 {
			return min(6_000_000, steerHeadroomForTest*float64(est)*1000)
		}
		return 6_000_000
	}

	simulate(e, &now, link, 3*time.Second, follow)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("a fast link was capped at %d kbps", got)
	}

	link.capBps = 3_000_000
	simulate(e, &now, link, 2*time.Second, follow)
	if got := e.estimateKbps(); got == 0 || got > 3000 {
		t.Fatalf("estimate %d kbps after 2 s at a 3000 kbps bottleneck", got)
	}
	simulate(e, &now, link, 10*time.Second, follow)
	if got := e.estimateKbps(); got < 1800 || got > 3600 {
		t.Fatalf("estimate settled at %d kbps on a 3000 kbps bottleneck", got)
	}
	if q := time.Duration(e.state.queueUs) * time.Microsecond; q > 150*time.Millisecond {
		t.Fatalf("queue stayed at %v while following the estimate", q)
	}

	link.capBps = 100_000_000
	simulate(e, &now, link, bweRelease+5*time.Second, follow)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("estimate %d kbps still set after the path recovered", got)
	}
}

func TestSendEstimatorIgnoresJitterAndCountsCrossTraffic(t *testing.T) {
	now := time.Unix(1000, 0)
	e := simulatedEstimator(&now)
	link := &bottleneck{capBps: 100_000_000, propUs: 20_000}
	quiet := func() float64 { return 1_000_000 }
	simulate(e, &now, link, 2*time.Second, quiet)

	link.freeAtUs = now.Sub(e.start).Microseconds() + 60_000
	simulate(e, &now, link, 2*time.Second, quiet)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("a passing delay spike capped a quiet stream at %d kbps", got)
	}

	link.capBps = 5_000_000
	link.freeAtUs = now.Sub(e.start).Microseconds() + 1_000_000
	simulate(e, &now, link, 3*time.Second, quiet)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("a one-second stall capped a quiet stream at %d kbps", got)
	}

	link.capBps = 800_000
	simulate(e, &now, link, 3*time.Second, quiet)
	if got := e.estimateKbps(); got == 0 || got > 1000 {
		t.Fatalf("estimate %d kbps with 800 kbps left", got)
	}
}

func TestSendEstimatorIgnoresDelayWithoutBacklog(t *testing.T) {
	now := time.Unix(1000, 0)
	e := simulatedEstimator(&now)
	feed := func(target float64) {
		e.state.targetBps = target
		e.state.feedbackAt, e.state.overuseAt = now, now
		e.state.delivered = deliveryRate{}
		e.state.delivered.add(0, 0)
		e.state.delivered.add(500_000, 125_000)
		e.meter = sendMeter{}
		e.meter.rate(now)
		e.meter.total.Add(250_000)
		now = now.Add(time.Second)
		e.state.feedbackAt = now
		e.state.queueUs = 40_000
		e.state.history = []queuePoint{{at: now.Add(-300 * time.Millisecond), queueUs: 10_000}}
		e.state.control(float64(e.meter.rate(now)), now)
	}
	feed(0)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("delay without a backlog set a limit of %d kbps", got)
	}
	feed(10_000_000)
	if got := e.estimateKbps(); got != 10_000 {
		t.Fatalf("delay without a backlog moved the estimate to %d kbps", got)
	}
	now = now.Add(bweStale)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("estimate without feedback = %d kbps, want 0", got)
	}
}

func TestSendEstimatorMatchesFeedback(t *testing.T) {
	now := time.Unix(1000, 0)
	e := simulatedEstimator(&now)
	for i := range uint16(4) {
		e.recordSent(65534+i, 1000+int(i))
		now = now.Add(time.Millisecond)
	}
	fb := &rtcp.TransportLayerCC{
		BaseSequenceNumber: 65534,
		PacketStatusCount:  4,
		ReferenceTime:      2,
		PacketChunks: []rtcp.PacketStatusChunk{
			&rtcp.RunLengthChunk{PacketStatusSymbol: rtcp.TypeTCCPacketReceivedSmallDelta, RunLength: 2},
			&rtcp.StatusVectorChunk{SymbolSize: rtcp.TypeTCCSymbolSizeTwoBit, SymbolList: []uint16{
				rtcp.TypeTCCPacketNotReceived, rtcp.TypeTCCPacketReceivedLargeDelta, 0, 0, 0, 0, 0,
			}},
		},
		RecvDeltas: []*rtcp.RecvDelta{
			{Type: rtcp.TypeTCCPacketReceivedSmallDelta, Delta: 1000},
			{Type: rtcp.TypeTCCPacketReceivedSmallDelta, Delta: 250},
			{Type: rtcp.TypeTCCPacketReceivedLargeDelta, Delta: 2500},
		},
	}
	fb.Header = rtcp.Header{
		Count: rtcp.FormatTCC, Type: rtcp.TypeTransportSpecificFeedback,
		Length: uint16(fb.MarshalSize()/4 - 1),
	}
	raw, err := fb.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var parsed rtcp.TransportLayerCC
	if err := parsed.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	got := e.match(&parsed, 128_000, now)
	want := []twccSample{
		{sentUs: 0, arrivalUs: 129_000, size: 1000},
		{sentUs: 1000, arrivalUs: 129_250, size: 1001},
		{sentUs: 3000, arrivalUs: 131_750, size: 1003},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("matched %+v, want %+v", got, want)
	}
	now = now.Add(bweLossGrace - time.Millisecond)
	if again := e.match(&parsed, 128_000, now); len(again) != 0 {
		t.Fatalf("a repeated report matched %+v", again)
	}
	now = now.Add(time.Millisecond)
	lost := []twccSample{{sentUs: 2000, size: 1002, lost: true}}
	if got := e.match(&parsed, 128_000, now); !slices.Equal(got, lost) {
		t.Fatalf("after the grace period matched %+v, want %+v", got, lost)
	}
	if again := e.match(&parsed, 128_000, now.Add(bweLossGrace)); len(again) != 0 {
		t.Fatalf("a lost packet was counted again: %+v", again)
	}
}

func TestSendEstimatorForgivesLateArrivals(t *testing.T) {
	now := time.Unix(1000, 0)
	e := simulatedEstimator(&now)
	e.recordSent(7, 1200)
	e.recordSent(8, 1200)
	report := func(symbols ...uint16) *rtcp.TransportLayerCC {
		fb := &rtcp.TransportLayerCC{
			BaseSequenceNumber: 7,
			PacketStatusCount:  uint16(len(symbols)),
			PacketChunks: []rtcp.PacketStatusChunk{&rtcp.StatusVectorChunk{
				SymbolSize: rtcp.TypeTCCSymbolSizeTwoBit, SymbolList: symbols,
			}},
		}
		for _, sym := range symbols {
			if sym == rtcp.TypeTCCPacketReceivedSmallDelta {
				fb.RecvDeltas = append(fb.RecvDeltas, &rtcp.RecvDelta{Type: sym, Delta: 250})
			}
		}
		return fb
	}
	got := e.match(report(rtcp.TypeTCCPacketNotReceived, rtcp.TypeTCCPacketReceivedSmallDelta), 0, now)
	if len(got) != 1 || got[0].lost {
		t.Fatalf("first report matched %+v, want packet 8 received", got)
	}
	now = now.Add(100 * time.Millisecond)
	got = e.match(report(rtcp.TypeTCCPacketReceivedSmallDelta), 0, now)
	if len(got) != 1 || got[0].lost || got[0].size != 1200 {
		t.Fatalf("late report matched %+v, want packet 7 received", got)
	}
	if again := e.match(report(rtcp.TypeTCCPacketNotReceived), 0, now.Add(bweLossGrace)); len(again) != 0 {
		t.Fatalf("a packet that arrived was later counted: %+v", again)
	}
}

func TestSendSideEstimateLeavesFastLinkUncapped(t *testing.T) {
	epoch := time.Now()
	hostMgr, viewers, cleanup := setupLoopbackH264Rig(t, 1, 0, epoch)
	defer cleanup()
	host := hostMgr.getPeer("rm_loopback_bench", viewers[0].peerID)

	for frame := range 60 {
		au := buildSynthetic4KH264Frame(time.Since(epoch).Nanoseconds(), frame%60 == 0, 8*1024)
		hostMgr.BroadcastVideoFrame("h264", au, 33*time.Millisecond, frame%60 == 0)
		time.Sleep(33 * time.Millisecond)
	}
	if !host.bwe.feedbackSeen() {
		t.Fatal("no transport-cc feedback after 2 s of video")
	}
	if est := host.SendEstimateKbps(); est != 0 {
		t.Fatalf("loopback capped at %d kbps", est)
	}
}

func TestSendEstimatorIgnoresIdleBurstAndRecoversStaticDesktop(t *testing.T) {
	now := time.Unix(1000, 0)
	e := simulatedEstimator(&now)
	link := &bottleneck{capBps: 100_000_000, propUs: 20_000}

	idle := func() float64 { return 120_000 }
	simulate(e, &now, link, 2*time.Second, idle)
	link.capBps = 80_000
	simulate(e, &now, link, 600*time.Millisecond, idle)
	link.capBps = 100_000_000
	simulate(e, &now, link, 2*time.Second, idle)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("idle desktop at 120 kbps was capped at %d kbps", got)
	}

	e.mu.Lock()
	e.state.targetBps = bweMinBps
	e.state.overuseAt = now
	e.state.decreaseAt = now
	e.state.feedbackAt = now
	e.mu.Unlock()

	simulate(e, &now, link, bweCalmProbeAfter+4*time.Second, idle)
	mid := e.estimateKbps()
	if mid > 0 && mid <= bweMinBps/1000 {
		t.Fatalf("static desktop stayed stuck at %d kbps after calm period", mid)
	}
	simulate(e, &now, link, bweRelease, idle)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("static desktop never released cap after calm path: %d kbps", got)
	}
}

func TestSendEstimatorComputesLiveRTCPRRRTT(t *testing.T) {
	now := time.Unix(1700000000, 500_000_000)
	e := simulatedEstimator(&now)

	srTime := now.Add(-42 * time.Millisecond)
	lsr := ntpCompact32(srTime)
	dlsr := uint32(12 * ntpCompactFracUnits / 1000)
	e.onReceptionReports([]rtcp.ReceptionReport{{
		SSRC:             1234,
		LastSenderReport: lsr,
		Delay:            dlsr,
	}}, now)

	got, ok := e.rtcpRTTMillis()
	if !ok {
		t.Fatal("expected fresh RTCP RR RTT")
	}
	if got < 28 || got > 32 {
		t.Fatalf("rtcpRTTMillis = %.2f ms, want ~30 ms", got)
	}

	now = now.Add(bweStale + time.Millisecond)
	if _, ok := e.rtcpRTTMillis(); ok {
		t.Fatal("expected stale RTCP RR RTT to expire")
	}
}
