package rtc

import (
	"os"
	"runtime"
	"testing"
	"time"
)

func TestVideoActiveHeap(t *testing.T) {
	if os.Getenv("TAILCONNECT_RTC_HEAP") != "1" {
		t.Skip("set TAILCONNECT_RTC_HEAP=1 for a four-viewer retained heap sample")
	}
	const viewers, frames = 4, 460
	epoch := time.Now()
	m, peers, cleanup := setupLoopbackH264Rig(t, viewers, frames, epoch)
	defer cleanup()

	for i := range frames {
		key := i%60 == 0
		size := 8 << 10
		if key {
			size = 64 << 10
		}
		m.BroadcastVideoFrame("h264", buildSynthetic4KH264Frame(time.Since(epoch).Nanoseconds(), key, size), time.Second/30, key)
		time.Sleep(3 * time.Millisecond)
	}
	waitNativeWriters(m)
	deadline := time.After(3 * time.Second)
	var packets int64
	for _, peer := range peers {
		select {
		case <-peer.framesReady:
			packets += peer.rtpPackets.Load()
		case <-deadline:
			t.Fatalf("viewer %s did not receive all %d markers", peer.peerID, frames)
		}
	}

	runtime.GC()
	runtime.GC()
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	t.Logf("viewers=%d markers_per_viewer=%d packets=%d heap_bytes=%d heap_objects=%d goroutines=%d",
		viewers, frames, packets, memory.HeapAlloc, memory.HeapObjects, runtime.NumGoroutine())
	runtime.KeepAlive(peers)
	runtime.KeepAlive(m)
}
