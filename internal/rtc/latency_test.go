package rtc

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtp"
)

func TestFrameLatencyJoinsOnTheRTPTimestampTheViewerSees(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(ManagerConfig{})
		// The first write stalls, as a congested transport would.
		sink := videoSink{firstWriteDelay: 7 * time.Millisecond}
		peers := []*PionPeerSession{sink.peer(t, "vp8", 1, 100)}
		m.nativeTargets.Store(&peers)
		q := peers[0].videoOut.Load()
		send := func(key bool, encode time.Duration) {
			data := []byte{1, 0}
			if key {
				data[0] = 0
			}
			m.BroadcastCapturedFrameForRoom("", "vp8", data, time.Second/60, key,
				FrameTiming{ReadAt: time.Now(), EncodeLatency: encode})
			synctest.Wait()
		}

		// Nothing is kept until a viewer asks.
		send(true, 9*time.Millisecond)
		time.Sleep(time.Second)
		if q.lat != nil || q.latOn.Load() {
			t.Fatal("recorded a frame nobody asked about")
		}
		first := q.latencySince(0, time.Now())
		if !first.Native || first.Next != 0 || len(first.Frames) != 0 || !q.latOn.Load() {
			t.Fatalf("first request: %+v", first)
		}

		send(false, 9*time.Millisecond)
		time.Sleep(16 * time.Millisecond)
		send(false, 0)
		time.Sleep(time.Second)
		got := q.latencySince(first.Next, time.Now())
		if got.Next != 2 || len(got.Frames) != 2 {
			t.Fatalf("frames since first request: %+v", got)
		}
		// The join key is the timestamp on the packets the viewer received.
		// The stalled keyframe is packet 0; these are packets 1 and 2.
		for i, f := range got.Frames {
			if want := sink.packets[i+1].Timestamp; f.RTPTimestamp != want || f.Seq != uint64(i+1) {
				t.Fatalf("frame %d: rtp %d seq %d, viewer saw rtp %d", i, f.RTPTimestamp, f.Seq, want)
			}
			if f.SentAt.Before(f.ReadAt) || f.Bytes != 2 || f.Key {
				t.Fatalf("frame %d: %+v", i, f)
			}
		}
		if got.Frames[0].EncodeLatency != 9*time.Millisecond || got.Frames[1].EncodeLatency != 0 {
			t.Fatalf("encode latency not carried: %+v", got.Frames)
		}

		// Asking again returns only what is new.
		if again := q.latencySince(got.Next, time.Now()); len(again.Frames) != 0 || again.Next != 2 {
			t.Fatalf("repeat request: %+v", again)
		}
	})
}

func TestFrameLatencyMeasuresTimeHeldBehindASlowTransport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(ManagerConfig{})
		sink := videoSink{}
		stall := 0 * time.Millisecond
		sink.onPacket = func(*rtp.Header) { time.Sleep(stall) }
		peers := []*PionPeerSession{sink.peer(t, "vp8", 1, 100)}
		m.nativeTargets.Store(&peers)
		q := peers[0].videoOut.Load()
		q.latencySince(0, time.Now())

		stall = 12 * time.Millisecond
		m.BroadcastCapturedFrameForRoom("", "vp8", []byte{0, 0}, time.Second/60, true, FrameTiming{ReadAt: time.Now()})
		synctest.Wait()
		time.Sleep(time.Second)
		got := q.latencySince(0, time.Now())
		if len(got.Frames) != 1 || got.Frames[0].SentAt.Sub(got.Frames[0].ReadAt) != stall {
			t.Fatalf("host send time: %+v", got.Frames)
		}
	})
}

func TestFrameLatencyRingRateLimitAndIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(ManagerConfig{})
		sink := videoSink{}
		peers := []*PionPeerSession{sink.peer(t, "vp8", 1, 100)}
		m.nativeTargets.Store(&peers)
		q := peers[0].videoOut.Load()
		send := func(n int) {
			for i := range n {
				m.BroadcastCapturedFrameForRoom("", "vp8", []byte{byte(min(i, 1)), 0}, time.Second/120, i == 0,
					FrameTiming{ReadAt: time.Now()})
				synctest.Wait()
				time.Sleep(time.Millisecond)
			}
		}
		q.latencySince(0, time.Now())

		// A viewer that fell far behind gets the newest frames, in order,
		// never a reply large enough to stall the control channel.
		send(latencyRingFrames + 40)
		got := q.latencySince(0, time.Now())
		if len(got.Frames) != latencyMaxReply || got.Next != latencyRingFrames+40 {
			t.Fatalf("bounded reply: %d frames, next %d", len(got.Frames), got.Next)
		}
		for i, f := range got.Frames {
			if want := got.Next - latencyMaxReply + 1 + uint64(i); f.Seq != want {
				t.Fatalf("frame %d has seq %d, want %d", i, f.Seq, want)
			}
		}

		// Requests faster than the limit keep the viewer's place and cost nothing.
		send(3)
		if fast := q.latencySince(got.Next, time.Now()); len(fast.Frames) != 0 || fast.Next != got.Next {
			t.Fatalf("rate limit: %+v", fast)
		}
		time.Sleep(latencyMinInterval)
		if next := q.latencySince(got.Next, time.Now()); len(next.Frames) != 3 {
			t.Fatalf("after the limit: %d frames", len(next.Frames))
		}

		// A queue that replaced an older one starts its sequence again.
		time.Sleep(latencyMinInterval)
		if stale := q.latencySince(1<<40, time.Now()); len(stale.Frames) == 0 {
			t.Fatal("a stale position stranded the viewer")
		}

		// Recording stops once the viewer stops asking.
		time.Sleep(latencyIdle + time.Second)
		send(1)
		if q.lat != nil || q.latOn.Load() {
			t.Fatal("still recording for a viewer that stopped asking")
		}
	})
}

func TestFrameLatencyIsUnavailableForRelayedScreens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(ManagerConfig{})
		sink := videoSink{}
		peer := sink.peer(t, "vp8", 1, 100)
		q := peer.videoOut.Load()
		q.push(videoBatch{packet: &rtp.Packet{Header: rtp.Header{Timestamp: 1}, Payload: []byte{1}}, bytes: 1})
		synctest.Wait()
		if got := q.latencySince(0, time.Now()); got.Native || q.lat != nil {
			t.Fatalf("relay reported native timings: %+v", got)
		}
		if _, ok := m.FrameLatencyForPeer("room", "nobody", 0, time.Now()); ok {
			t.Fatal("unknown peer reported timings")
		}
	})
}
