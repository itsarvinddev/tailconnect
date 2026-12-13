package rtc

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

var benchSEIMagic = []byte("TAILASSIST-BENCH")

// buildSynthetic4KH264Frame constructs a standards-compliant Annex-B H.264
// Access Unit containing SPS, PPS, an unregistered-user-data SEI NAL unit
// carrying a 16-byte ASCII hex monotonic timestamp (no 0x00 bytes, so zero
// emulation-prevention collisions), and a payload slice of sliceSize bytes.
func buildSynthetic4KH264Frame(sendOffsetNs int64, keyframe bool, sliceSize int) []byte {
	var hexBuf [16]byte
	raw := fmt.Sprintf("%016x", uint64(sendOffsetNs))
	copy(hexBuf[:], raw)

	// SEI payload = 16-byte UUID magic + 16-byte ASCII hex timestamp = 32 bytes (0x20).
	seiNAL := make([]byte, 0, 4+3+len(benchSEIMagic)+16+1)
	seiNAL = append(seiNAL, 0x00, 0x00, 0x00, 0x01)
	seiNAL = append(seiNAL, 0x06, 0x05, byte(len(benchSEIMagic)+16))
	seiNAL = append(seiNAL, benchSEIMagic...)
	seiNAL = append(seiNAL, hexBuf[:]...)
	seiNAL = append(seiNAL, 0x80) // RBSP trailing bits

	sps := []byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0xe0, 0x1f, 0x8c, 0x8d, 0x40, 0x28}
	pps := []byte{0x00, 0x00, 0x00, 0x01, 0x68, 0xce, 0x3c, 0x80}

	totalLen := len(seiNAL) + 5 + sliceSize
	if keyframe {
		totalLen += len(sps) + len(pps)
	}
	au := make([]byte, 0, totalLen)
	if keyframe {
		au = append(au, sps...)
		au = append(au, pps...)
	}
	au = append(au, seiNAL...)
	au = append(au, 0x00, 0x00, 0x00, 0x01)
	if keyframe {
		au = append(au, 0x65) // IDR slice
	} else {
		au = append(au, 0x41) // Non-IDR slice
	}
	start := len(au)
	au = au[:start+sliceSize]
	for i := start; i < len(au); i++ {
		au[i] = 0x42
	}
	return au
}

func extractSEISendOffsetNs(payload []byte) (int64, bool) {
	idx := bytes.Index(payload, benchSEIMagic)
	if idx < 0 {
		return 0, false
	}
	tsStart := idx + len(benchSEIMagic)
	if tsStart+16 > len(payload) {
		return 0, false
	}
	// Verify valid hex bytes before parsing.
	hexSlice := payload[tsStart : tsStart+16]
	var dst [8]byte
	if _, err := hex.Decode(dst[:], hexSlice); err != nil {
		return 0, false
	}
	v, err := strconv.ParseUint(string(hexSlice), 16, 64)
	if err != nil {
		return 0, false
	}
	return int64(v), true
}

func rtcPercentile(samples []time.Duration, pct float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	cp := slices.Clone(samples)
	slices.Sort(cp)
	idx := int(float64(len(cp)-1) * pct)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

type loopbackViewer struct {
	peerID     string
	pc         *webrtc.PeerConnection
	connected  chan struct{}
	trackReady chan struct{}

	mu          sync.Mutex
	latencies   []time.Duration
	rtpPackets  atomic.Int64
	framesReady chan struct{}
	targetCount int
	readyOnce   sync.Once
}

func setupLoopbackH264Rig(tb testing.TB, viewerCount int, targetFramesPerViewer int, epoch time.Time) (*Manager, []*loopbackViewer, func()) {
	tb.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)

	hostMgr := NewManager(ManagerConfig{})
	hostMgr.SetPreferredVideoCodec("h264")
	list := make([]*loopbackViewer, 0, viewerCount)
	cleanup := func() {
		cancel()
		for _, v := range list {
			_ = v.pc.Close()
		}
		_ = hostMgr.Close()
	}
	ready := false
	defer func() {
		if !ready {
			cleanup()
		}
	}()

	// This measures streaming, not setup. Exchanging complete descriptions
	// avoids losing trickled candidates before the other end has a session
	// or a remote description. Both sides finish before the timer starts.
	gather := func(pc *webrtc.PeerConnection) webrtc.SessionDescription {
		tb.Helper()
		select {
		case <-webrtc.GatheringCompletePromise(pc):
			return *pc.LocalDescription()
		case <-ctx.Done():
			tb.Fatal("timed out gathering loopback ICE candidates")
			return webrtc.SessionDescription{}
		}
	}

	for i := 0; i < viewerCount; i++ {
		pid := fmt.Sprintf("p_viewer_%d", i)
		pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			tb.Fatalf("viewer NewPeerConnection: %v", err)
		}

		// Advertise H.264 receive transceiver so host selects H.264 screen track.
		if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
			Direction: webrtc.RTPTransceiverDirectionRecvonly,
		}); err != nil {
			_ = pc.Close()
			tb.Fatalf("viewer AddTransceiverFromKind(video): %v", err)
		}
		if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{
			Direction: webrtc.RTPTransceiverDirectionRecvonly,
		}); err != nil {
			_ = pc.Close()
			tb.Fatalf("viewer AddTransceiverFromKind(audio): %v", err)
		}
		if _, err := pc.CreateDataChannel(string(ChannelControl), nil); err != nil {
			_ = pc.Close()
			tb.Fatalf("viewer CreateDataChannel: %v", err)
		}

		v := &loopbackViewer{
			peerID:      pid,
			pc:          pc,
			connected:   make(chan struct{}),
			trackReady:  make(chan struct{}),
			framesReady: make(chan struct{}),
			targetCount: targetFramesPerViewer,
		}
		var connOnce, trackOnce sync.Once

		pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
			if state == webrtc.PeerConnectionStateConnected {
				connOnce.Do(func() { close(v.connected) })
			}
		})

		pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
			if remote.Kind() != webrtc.RTPCodecTypeVideo {
				return
			}
			trackOnce.Do(func() { close(v.trackReady) })
			var pendingSendNs int64 = -1
			var pendingTimestamp uint32
			for {
				pkt, _, err := remote.ReadRTP()
				if err != nil {
					return
				}
				v.rtpPackets.Add(1)
				if ts, ok := extractSEISendOffsetNs(pkt.Payload); ok {
					pendingSendNs = ts
					pendingTimestamp = pkt.Timestamp
				}
				if pkt.Marker && pendingSendNs >= 0 && pkt.Timestamp == pendingTimestamp {
					lat := time.Since(epoch) - time.Duration(pendingSendNs)
					if lat < 0 {
						lat = 0
					}
					v.mu.Lock()
					v.latencies = append(v.latencies, lat)
					got := len(v.latencies)
					v.mu.Unlock()
					pendingSendNs = -1
					if v.targetCount > 0 && got >= v.targetCount {
						v.readyOnce.Do(func() { close(v.framesReady) })
					}
				}
			}
		})

		list = append(list, v)

		offer, err := pc.CreateOffer(nil)
		if err != nil {
			tb.Fatalf("viewer CreateOffer: %v", err)
		}
		if err := pc.SetLocalDescription(offer); err != nil {
			tb.Fatalf("viewer SetLocalDescription: %v", err)
		}
		if _, err := hostMgr.HandleOffer(ctx, "rm_loopback_bench", pid, gather(pc).SDP); err != nil {
			tb.Fatalf("host HandleOffer(%s): %v", pid, err)
		}
		hostPeer := hostMgr.getPeer("rm_loopback_bench", pid)
		if hostPeer == nil {
			tb.Fatalf("missing host session for %s", pid)
		}
		if err := pc.SetRemoteDescription(gather(hostPeer.pc)); err != nil {
			tb.Fatalf("viewer SetRemoteDescription: %v", err)
		}
	}

	// Wait for all viewers to complete ICE + DTLS + SRTP handshake.
	for _, v := range list {
		select {
		case <-v.connected:
		case <-ctx.Done():
			tb.Fatalf("timed out waiting for viewer %s to connect", v.peerID)
		}
	}

	// Send warmup keyframes until every viewer's OnTrack handler fires (Pion
	// fires OnTrack on the first arriving RTP packet for each remote track).
	warmupStop := make(chan struct{})
	go func() {
		warmupFrame := buildSynthetic4KH264Frame(0, true, 1024)
		// Strip magic on warmup frame so it isn't counted in latency histogram.
		warmupFrame = bytes.ReplaceAll(warmupFrame, benchSEIMagic, []byte("TAILASSIST-WARM!"))
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-warmupStop:
				return
			case <-ticker.C:
				hostMgr.BroadcastVideoFrame("h264", warmupFrame, 16*time.Millisecond, true)
			}
		}
	}()

	for _, v := range list {
		select {
		case <-v.trackReady:
		case <-ctx.Done():
			close(warmupStop)
			tb.Fatalf("timed out waiting for OnTrack on viewer %s", v.peerID)
		}
	}
	close(warmupStop)

	ready = true
	return hostMgr, list, cleanup
}

// TestPionLoopback_4K60MultiViewerRTPLatencyHistogram spins up 4 real in-process
// Pion WebRTC PeerConnections over SRTP/UDP loopback, broadcasts 60 synthetic
// 4K H.264 Annex-B frames carrying monotonic SEI timestamps, and verifies
// sender-to-RTP-marker p50/p95/p99 frame latency, packet delivery, and GC overhead.
func TestPionLoopback_4K60MultiViewerRTPLatencyHistogram(t *testing.T) {
	const (
		viewerCount = 4
		frameCount  = 60
		keySize     = 32 * 1024 // 32 KiB 4K IDR slice
		pFrameSize  = 8 * 1024  // 8 KiB 4K P-frame slice
	)
	epoch := time.Now()
	hostMgr, viewers, cleanup := setupLoopbackH264Rig(t, viewerCount, frameCount-2, epoch)
	defer cleanup()

	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	for f := 0; f < frameCount; f++ {
		isKey := f%30 == 0
		sz := pFrameSize
		if isKey {
			sz = keySize
		}
		au := buildSynthetic4KH264Frame(time.Since(epoch).Nanoseconds(), isKey, sz)
		hostMgr.BroadcastVideoFrame("h264", au, 16667*time.Microsecond, isKey)
		// Pace at ~300 Hz so loopback UDP buffers never overflow while exercising rapid bursts.
		time.Sleep(3 * time.Millisecond)
	}

	drain, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, v := range viewers {
		select {
		case <-v.framesReady:
		case <-drain.Done():
		}
	}

	runtime.ReadMemStats(&memAfter)

	var (
		allLats    []time.Duration
		totalPkts  int64
		minDeliver = frameCount
	)
	for _, v := range viewers {
		v.mu.Lock()
		n := len(v.latencies)
		allLats = append(allLats, v.latencies...)
		v.mu.Unlock()
		totalPkts += v.rtpPackets.Load()
		if n < minDeliver {
			minDeliver = n
		}
		if n < (frameCount*90)/100 {
			t.Errorf("viewer %s delivered only %d/%d frames (<90%%)", v.peerID, n, frameCount)
		}
	}

	p50 := rtcPercentile(allLats, 0.50)
	p95 := rtcPercentile(allLats, 0.95)
	p99 := rtcPercentile(allLats, 0.99)
	gcPauseDelta := time.Duration(memAfter.PauseTotalNs - memBefore.PauseTotalNs)
	gcRuns := memAfter.NumGC - memBefore.NumGC

	t.Logf(
		"Pion 4-viewer 4K H.264 loopback (%d frames delivered, %d SRTP pkts, min/viewer=%d/%d): p50=%s p95=%s p99=%s | GC=%d runs (%s pause)",
		len(allLats), totalPkts, minDeliver, frameCount, p50, p95, p99, gcRuns, gcPauseDelta,
	)

	if p99 > 50*time.Millisecond {
		t.Fatalf("sender-to-RTP-marker 4-viewer RTP p99=%s exceeded 50ms budget", p99)
	}
}

// BenchmarkPionLoopback_H264_4Viewers benchmarks end-to-end H.264 Annex-B
// packetization + SRTP fan-out across 4 real connected Pion viewers and reports
// sender-to-RTP-marker p50_us, p95_us, p99_us, and gc_pause_us/op for benchstat.
func BenchmarkPionLoopback_H264_4Viewers(b *testing.B) {
	benchmarkH264Loopback(b, 12<<10, false)
}

// Include the paced path. The smaller P-frame workload never hits it.
func BenchmarkPionLoopback_H264_LargeIDR(b *testing.B) {
	benchmarkH264Loopback(b, 256<<10, true)
}

func benchmarkH264Loopback(b *testing.B, frameSize int, allKeyframes bool) {
	const viewerCount = 4
	epoch := time.Now()
	hostMgr, viewers, cleanup := setupLoopbackH264Rig(b, viewerCount, 0, epoch)
	defer cleanup()

	b.SetBytes(int64(viewerCount * frameSize))
	b.ReportAllocs()

	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		au := buildSynthetic4KH264Frame(time.Since(epoch).Nanoseconds(), allKeyframes || i%60 == 0, frameSize)
		hostMgr.BroadcastVideoFrame("h264", au, 16667*time.Microsecond, allKeyframes || i%60 == 0)
		waitNativeWriters(hostMgr)
	}

	b.StopTimer()
	// Allow final packets to clear busy receivers. Large frames can take more
	// than 15 ms to reach the last marker under CPU contention.
	time.Sleep(100 * time.Millisecond)
	runtime.ReadMemStats(&memAfter)

	var allLats []time.Duration
	for _, v := range viewers {
		v.mu.Lock()
		allLats = append(allLats, v.latencies...)
		v.mu.Unlock()
	}
	if len(allLats) == 0 {
		b.Fatal("no frame markers delivered")
	}
	b.ReportMetric(float64(len(allLats))*100/float64(b.N*viewerCount), "marker_pct")
	b.ReportMetric(float64(rtcPercentile(allLats, 0.50).Nanoseconds())/1000.0, "p50_us")
	b.ReportMetric(float64(rtcPercentile(allLats, 0.95).Nanoseconds())/1000.0, "p95_us")
	b.ReportMetric(float64(rtcPercentile(allLats, 0.99).Nanoseconds())/1000.0, "p99_us")
	if b.N > 0 {
		gcUs := float64(memAfter.PauseTotalNs-memBefore.PauseTotalNs) / 1000.0 / float64(b.N)
		b.ReportMetric(gcUs, "gc_pause_us/op")
	}
}
