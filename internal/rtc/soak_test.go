package rtc

import (
	"os"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtp"
)

// The finite latency windows are important here. Retaining every packet or
// marker until the end of the session would measure growth of the test itself.
func TestVideoSoakWallClock(t *testing.T) {
	raw := os.Getenv("TAILASSIST_VIDEO_SOAK")
	if raw == "" {
		t.Skip("set TAILASSIST_VIDEO_SOAK to a Go duration")
	}
	duration, err := time.ParseDuration(raw)
	if err != nil || duration < time.Second || duration > 24*time.Hour {
		t.Fatal("TAILASSIST_VIDEO_SOAK must be between 1s and 24h")
	}
	const interval = time.Second / 30
	const viewers = 4
	epoch := time.Now()
	m, peers, cleanup := setupLoopbackH264Rig(t, viewers, 0, epoch)
	defer cleanup()
	var received [viewers]int
	var peakP99 time.Duration
	minWindow := 150
	sample := func(full bool) {
		targets := m.nativeSampleTargets()
		if len(targets) != viewers {
			t.Fatalf("lost viewers after %s: %d/%d", time.Since(epoch), len(targets), viewers)
		}
		for i, p := range peers {
			p.mu.Lock()
			n := len(p.latencies)
			received[i] += n
			peakP99 = max(peakP99, rtcPercentile(p.latencies, .99))
			p.latencies = p.latencies[:0]
			p.mu.Unlock()
			if full {
				minWindow = min(minWindow, n)
				if n == 0 {
					t.Fatalf("viewer %d stalled for a full 150-frame window after %s", i, time.Since(epoch))
				}
			}
		}
		for _, target := range targets {
			q := target.videoOut.Load()
			if q == nil || q.closed.Load() {
				t.Fatal("lost viewer")
			}
			st := target.Stats()
			if st.VideoQueueOverflows != 0 {
				t.Fatalf("queue overflow after %s: %d", time.Since(epoch), st.VideoQueueOverflows)
			}
		}
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	start := time.Now()
	sent := 0
	for time.Since(start) < duration {
		<-ticker.C
		key := sent%60 == 0
		size := 8 << 10
		if key {
			size = 64 << 10
		}
		m.BroadcastVideoFrame("h264", buildSynthetic4KH264Frame(time.Since(epoch).Nanoseconds(), key, size), interval, key)
		sent++
		if sent%150 == 0 {
			sample(true)
		}
		if sent%1800 == 0 {
			var mem runtime.MemStats
			runtime.ReadMemStats(&mem)
			t.Logf("elapsed=%s frames=%d markers=%v heap=%d goroutines=%d gc=%d min_window=%d worst_p99_us=%d",
				time.Since(start).Round(time.Second), sent, received, mem.HeapAlloc, runtime.NumGoroutine(), mem.NumGC, minWindow, peakP99.Microseconds())
		}
	}
	drained := make(chan struct{})
	go func() {
		waitNativeWriters(m)
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
		t.Fatal("video writers failed to drain")
	}
	source := m.nativeVideo["h264"]
	if source == nil || source.workspace.busy.Load() || source.workspace.users.Load() != 0 {
		t.Fatal("H.264 workspace still in use after drain")
	}
	time.Sleep(200 * time.Millisecond)
	sample(false)
	if sent < int(duration.Seconds()*27) {
		t.Errorf("only sent %d frames in %s", sent, duration)
	}
	for i, n := range received {
		if n*100 < sent*99 {
			t.Errorf("viewer %d delivered only %d/%d markers", i, n, sent)
		}
	}
	t.Logf("frames=%d markers=%v worst window p99=%v min_window=%d overflows=0", sent, received, peakP99, minWindow)
}

// Run every capture tick, including repeated sequence number wraps, with
// virtual time and bounded counting sinks. No media or timing history is kept.
func TestVideoSoakVirtualFourHours(t *testing.T) {
	if os.Getenv("TAILASSIST_RTC_VIRTUAL_SOAK") != "1" {
		t.Skip("set TAILASSIST_RTC_VIRTUAL_SOAK=1 to run four virtual hours")
	}
	synctest.Test(t, func(t *testing.T) {
		const frames = 4 * 60 * 60 * 30
		var received [4]int
		m := NewManager(ManagerConfig{})
		peers := make([]*PionPeerSession, len(received))
		for i := range peers {
			var seq uint16
			var stamp uint32
			sink := videoSink{onPacket: func(h *rtp.Header) {
				if !h.Marker || received[i] > 0 && (h.SequenceNumber != seq+1 || h.Timestamp-stamp != 3000) {
					t.Errorf("discontinuity on viewer %d after %d frames", i, received[i])
				}
				seq, stamp = h.SequenceNumber, h.Timestamp
				received[i]++
			}}
			peers[i] = sink.peer(t, "vp8", 11, 100)
		}
		m.nativeTargets.Store(&peers)
		key, delta := []byte{0, 1}, []byte{1, 2}
		start := time.Now()
		for n := range frames {
			frame := delta
			if n%60 == 0 {
				frame = key
			}
			m.BroadcastVideoSample(frame, time.Second/30)
			time.Sleep(time.Until(start.Add(time.Duration(n+1) * time.Second / 30)))
		}
		waitNativeWriters(m)
		for i, n := range received {
			if n != frames {
				t.Errorf("viewer %d received %d of %d", i, n, frames)
			}
		}
		t.Logf("virtual duration=%v markers=%v", time.Since(start), received)
	})
}
