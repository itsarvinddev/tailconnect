package rtc

import (
	"slices"
	"testing"
	"time"

	"github.com/pion/rtcp"
)

// bottleneck models a link with a drop-free queue: each packet leaves the
// queue once the ones before it have, at the link's rate.
type bottleneck struct {
	capBps float64
	freeAt int64 // µs when the link next idles
	prop   int64 // µs propagation delay
}

func (b *bottleneck) arrival(sent int64, size int) int64 {
	start := max(sent, b.freeAt)
	b.freeAt = start + int64(float64(size*8)/b.capBps*1e6)
	return b.freeAt + b.prop
}

// steerHeadroomForTest matches the share of the estimate signaling steers to.
const steerHeadroomForTest = 0.85

// The viewer's clock reads this much later than the host's.
const viewerClockOffset = 7_000_000

// simulate sends for d at the rate rate() picks, through link, and reports
// what has arrived every 50 ms like Chrome's transport-cc feedback.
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
			sent := now.Sub(e.start).Microseconds()
			e.meter.total.Add(size)
			inFlight = append(inFlight, twccSample{sent: sent, arrival: link.arrival(sent, size) + viewerClockOffset, size: size})
		}
		if now.Before(nextFeedback) {
			continue
		}
		cutoff := now.Sub(e.start).Microseconds() + viewerClockOffset
		var ready, later []twccSample
		for _, s := range inFlight {
			if s.arrival <= cutoff {
				ready = append(ready, s)
			} else {
				later = append(later, s)
			}
		}
		inFlight = later
		e.mu.Lock()
		e.feedbackAt = *now
		e.observe(ready, *now)
		e.mu.Unlock()
		nextFeedback = now.Add(50 * time.Millisecond)
	}
}

func simulatedEstimator(now *time.Time) *sendEstimator {
	e := newSendEstimator()
	e.start = *now
	e.now = func() time.Time { return *now }
	return e
}

func TestSendEstimatorFollowsBottleneck(t *testing.T) {
	now := time.Unix(1000, 0)
	e := simulatedEstimator(&now)
	link := &bottleneck{capBps: 100_000_000, prop: 20_000}
	// The encoder wants 6 Mbit/s and follows the estimate as steering does.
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

	// The path shrinks to 3 Mbit/s: the queue grows and the estimate drops
	// to what is delivered.
	link.capBps = 3_000_000
	simulate(e, &now, link, 2*time.Second, follow)
	if got := e.estimateKbps(); got == 0 || got > 3000 {
		t.Fatalf("estimate %d kbps after 2 s at a 3000 kbps bottleneck", got)
	}
	simulate(e, &now, link, 10*time.Second, follow)
	if got := e.estimateKbps(); got < 1800 || got > 3600 {
		t.Fatalf("estimate settled at %d kbps on a 3000 kbps bottleneck", got)
	}
	if q := time.Duration(e.queue) * time.Microsecond; q > 150*time.Millisecond {
		t.Fatalf("queue stayed at %v while following the estimate", q)
	}

	// The path recovers: the estimate grows, then lifts.
	link.capBps = 100_000_000
	simulate(e, &now, link, bweRelease+5*time.Second, follow)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("estimate %d kbps still set after the path recovered", got)
	}
}

func TestSendEstimatorIgnoresJitterAndCountsCrossTraffic(t *testing.T) {
	now := time.Unix(1000, 0)
	e := simulatedEstimator(&now)
	link := &bottleneck{capBps: 100_000_000, prop: 20_000}
	quiet := func() float64 { return 1_000_000 }
	simulate(e, &now, link, 2*time.Second, quiet)

	// A 60 ms Wi-Fi stall holds a few packets, then clears.
	link.freeAt = now.Sub(e.start).Microseconds() + 60_000
	simulate(e, &now, link, 2*time.Second, quiet)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("a passing delay spike capped a quiet stream at %d kbps", got)
	}

	// A viewer that stops reading for a second catches up afterwards,
	// faster than the host sends: late, but the path carried it.
	link.capBps = 5_000_000
	link.freeAt = now.Sub(e.start).Microseconds() + 1_000_000
	simulate(e, &now, link, 3*time.Second, quiet)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("a one-second stall capped a quiet stream at %d kbps", got)
	}

	// Cross traffic leaves 0.8 Mbit/s: the queue keeps growing, so even a
	// quiet stream is cut to what gets through.
	link.capBps = 800_000
	simulate(e, &now, link, 3*time.Second, quiet)
	if got := e.estimateKbps(); got == 0 || got > 1000 {
		t.Fatalf("estimate %d kbps with 800 kbps left", got)
	}
}

// A viewer too busy to read its socket makes arrivals late, but everything
// sent still arrives: the delivered rate keeps up with the send rate, so the
// delay is not the path's and the estimate stays where it was.
func TestSendEstimatorIgnoresDelayWithoutBacklog(t *testing.T) {
	now := time.Unix(1000, 0)
	e := simulatedEstimator(&now)
	feed := func(target float64) {
		e.target = target
		e.feedbackAt, e.overuseAt = now, now
		e.delivered = deliveryRate{}
		e.delivered.add(0, 0)
		e.delivered.add(500_000, 125_000) // 2 Mbit/s arrived
		e.meter = sendMeter{}
		e.meter.rate(now)
		e.meter.total.Add(250_000) // and 2 Mbit/s was sent
		now = now.Add(time.Second)
		e.feedbackAt = now
		e.queue = 40_000
		e.history = []queuePoint{{now.Add(-300 * time.Millisecond), 10_000}}
		e.control(now)
	}
	feed(0)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("delay without a backlog set a limit of %d kbps", got)
	}
	feed(10_000_000)
	if got := e.estimateKbps(); got != 10_000 {
		t.Fatalf("delay without a backlog moved the estimate to %d kbps", got)
	}
	// Without feedback the estimate expires.
	now = now.Add(bweStale)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("estimate without feedback = %d kbps, want 0", got)
	}
}

func TestSendEstimatorMatchesFeedback(t *testing.T) {
	now := time.Unix(1000, 0)
	e := simulatedEstimator(&now)
	for i := range 4 {
		e.recordSent(uint16(65534+i), 1000+i) //nolint:gosec // wraps on purpose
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
		Length: uint16(fb.MarshalSize()/4 - 1), //nolint:gosec // a few words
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
		{sent: 0, arrival: 129_000, size: 1000},
		{sent: 1000, arrival: 129_250, size: 1001},
		{sent: 3000, arrival: 131_750, size: 1003},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("matched %+v, want %+v", got, want)
	}
	// A packet is counted once even if a later report repeats it, and one
	// reported missing is not yet lost.
	now = now.Add(bweLossGrace - time.Millisecond)
	if again := e.match(&parsed, 128_000, now); len(again) != 0 {
		t.Fatalf("a repeated report matched %+v", again)
	}
	// Still missing after the grace period: lost, once.
	now = now.Add(time.Millisecond)
	lost := []twccSample{{sent: 2000, size: 1002, lost: true}}
	if got := e.match(&parsed, 128_000, now); !slices.Equal(got, lost) {
		t.Fatalf("after the grace period matched %+v, want %+v", got, lost)
	}
	if again := e.match(&parsed, 128_000, now.Add(bweLossGrace)); len(again) != 0 {
		t.Fatalf("a lost packet was counted again: %+v", again)
	}
}

// A packet reported missing and then received was only reordered.
func TestSendEstimatorForgivesLateArrivals(t *testing.T) {
	now := time.Unix(1000, 0)
	e := simulatedEstimator(&now)
	e.recordSent(7, 1200)
	e.recordSent(8, 1200)
	report := func(symbols ...uint16) *rtcp.TransportLayerCC {
		fb := &rtcp.TransportLayerCC{
			BaseSequenceNumber: 7,
			PacketStatusCount:  uint16(len(symbols)), //nolint:gosec // two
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

// A real viewer's transport-wide feedback reaches the estimator, and a link
// that carries everything is left uncapped.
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
	link := &bottleneck{capBps: 100_000_000, prop: 20_000}

	// An idle/static desktop sending 120 kbps with a delay spike must NOT collapse BWE.
	idle := func() float64 { return 120_000 }
	simulate(e, &now, link, 2*time.Second, idle)
	link.capBps = 80_000 // brief stall while idle
	simulate(e, &now, link, 600*time.Millisecond, idle)
	link.capBps = 100_000_000
	simulate(e, &now, link, 2*time.Second, idle)
	if got := e.estimateKbps(); got != 0 {
		t.Fatalf("idle desktop at 120 kbps was capped at %d kbps", got)
	}

	// After a genuine congestion dip, a static desktop sending only 80 kbps
	// must recover once the path stays calm rather than staying stuck at bweMinBps.
	e.mu.Lock()
	e.target = bweMinBps
	e.overuseAt = now
	e.decreaseAt = now
	e.feedbackAt = now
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

	// Simulate an SR sent 42 ms ago and a viewer that held it for 12 ms (DLSR) -> true RTT = 30 ms.
	srTime := now.Add(-42 * time.Millisecond)
	lsr := ntpCompact32(srTime)
	dlsr := uint32(12 * 65536 / 1000)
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

	// Stale report expires after bweStale.
	now = now.Add(bweStale + time.Millisecond)
	if _, ok := e.rtcpRTTMillis(); ok {
		t.Fatal("expected stale RTCP RR RTT to expire")
	}
}
