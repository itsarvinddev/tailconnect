package rtc

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func TestStalledViewerIsolatedAndRecoversOnKeyframe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(ManagerConfig{})
		slow, fast := videoSink{firstWriteDelay: time.Second}, videoSink{}
		peers := []*PionPeerSession{slow.peer(t, "vp8", 1, 100), fast.peer(t, "vp8", 2, 101)}
		m.nativeTargets.Store(&peers)
		q := peers[0].videoOut.Load()
		requests := 0
		release := make(chan struct{})
		q.requestKey = func() { requests++; <-release }
		send := func(key bool) {
			data := []byte{1, 0}
			if key {
				data[0] = 0
			}
			m.BroadcastVideoSample(data, time.Second/60)
			synctest.Wait()
		}
		start := time.Now()
		send(true)
		for range 30 {
			send(false)
		}
		if !q.busy || len(fast.packets) != 31 || requests != 1 || time.Since(start) != 0 {
			t.Fatalf("blocked fanout: %d, requests=%d", len(fast.packets), requests)
		}
		var st QualityStats
		q.observe(&st)
		if st.VideoQueueOverflows != 1 || !st.VideoBackpressured || SelectVideoProfile(worstStats([]QualityStats{{}, st})) != Profile1080p30 {
			t.Fatalf("pressure not reported: %+v", st)
		}
		time.Sleep(time.Second)
		send(false)
		if len(slow.packets) != 1 || requests != 1 {
			t.Fatal("delta leaked or duplicate PLI while keyframe request blocked")
		}
		close(release)
		send(true)
		send(false)
		if len(slow.packets) != 3 || len(fast.packets) != 34 {
			t.Fatalf("recovery failed: %d %d", len(slow.packets), len(fast.packets))
		}
		time.Sleep(4 * time.Second)
		q.observe(&st)
		if st.VideoBackpressured {
			t.Fatal("healthy viewer is still throttled")
		}
	})
}

func TestRelayQueueBoundsAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := videoSink{firstWriteDelay: time.Second}
		q := sink.peer(t, "vp8", 1, 100).videoOut.Load()
		push := func(ts uint32) {
			q.push(videoBatch{packet: &rtp.Packet{Header: rtp.Header{Timestamp: ts}, Payload: []byte{1}}, bytes: 1})
		}
		push(1)
		synctest.Wait()
		for range maxRelayPackets + 2 {
			push(2)
		}
		synctest.Wait()
		if q.size != 0 || q.overflows != 1 {
			t.Fatal("damaged RTP timestamp was queued")
		}
		push(3)
		time.Sleep(time.Second)
		synctest.Wait()
		if len(sink.packets) != 2 || sink.packets[1].Timestamp != 3 {
			t.Fatal("relay did not resume")
		}
		q.push(videoBatch{bytes: maxVideoQueueBytes + 1, key: true})
		synctest.Wait()
		if !q.needKey || q.overflows != 2 || q.bytes != 0 {
			t.Fatal("oversized frame did not trigger recovery")
		}
		q.close()
		push(4)
		synctest.Wait()
		if len(sink.packets) != 2 || q.pending != nil || q.packets != nil {
			t.Fatal("closed writer retained media")
		}
	})
}

func TestQueueUsesFreshReceiverFeedback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newVideoQueue(nil, "h264", nil)
		q.ssrc = 42
		q.feedback(&rtcp.ReceiverReport{Reports: []rtcp.ReceptionReport{{SSRC: 7}, {SSRC: 42, FractionLost: 16}}})
		q.feedback(&rtcp.ReceiverReport{Reports: []rtcp.ReceptionReport{{SSRC: 7}}})
		var st QualityStats
		q.observe(&st)
		if st.PacketLossRatio != .0625 || q.pace != 640*time.Microsecond {
			t.Fatal("missing interval loss")
		}
		q.feedback(&rtcp.ReceiverReport{Reports: []rtcp.ReceptionReport{{SSRC: 42}, {SSRC: 7, FractionLost: 16}}})
		q.observe(&st)
		if st.PacketLossRatio != 0 || q.pace != videoPace {
			t.Fatal("recovery ignored")
		}
		q.feedback(&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: 4000000})
		q.observe(&st)
		if st.BitrateKbps != 4000 || q.pace != 320*time.Microsecond {
			t.Fatal("receiver bandwidth ignored")
		}
		time.Sleep(6 * time.Second)
		st = QualityStats{BitrateKbps: 15000}
		q.observe(&st)
		if st.BitrateKbps != 15000 || q.pace != videoPace {
			t.Fatal("stale feedback")
		}
	})
}

func TestMeetVideoUsesSeparateWriters(t *testing.T) {
	s := NewHostMiniSFU(MiniSFUConfig{})
	defer s.Close()
	local, _, err := newScreenVideoTrack("vp8")
	if err != nil {
		t.Fatal(err)
	}
	tr := &publishedTrack{kind: "video", publisherID: "p_source", trackID: "camera", local: local, subscribers: make(map[*sfuPeerEntry]sfuSubscription), stopCh: make(chan struct{})}
	s.tracks["p_source:camera"] = tr
	for _, id := range []string{"p_one", "p_two"} {
		p, err := NewPionPeerSession(PionPeerConfig{PeerID: id})
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		if err := s.AddPeer(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	writers := *tr.writers.Load()
	if len(writers) != 2 || writers[0].track == writers[1].track {
		t.Fatal("shared video binding")
	}
	departing := s.peers["p_one"]
	first := tr.subscribers[departing].queue
	oldSender := tr.subscribers[departing].sender
	second := tr.subscribers[s.peers["p_two"]].queue
	_ = s.RemovePeer("p_one")
	if oldSender.Track() != nil {
		t.Fatal("sender still attached to removed viewer")
	}
	if !first.closed.Load() || second.closed.Load() || len(*tr.writers.Load()) != 1 {
		t.Fatal("wrong subscribers after disconnect")
	}
	s.UnpublishKind("p_source", webrtc.RTPCodecTypeVideo.String())
	s.removePublishedTrack(tr)
	if !second.closed.Load() || tr.writers.Load() != nil {
		t.Fatal("writer leaked")
	}
}

func TestScreenSourceChangeDiscardsStaleMedia(t *testing.T) {
	m := NewManager(ManagerConfig{})
	viewer, err := NewPionPeerSession(PionPeerConfig{PeerID: "viewer", VideoCodec: "h264"})
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	viewer.remoteCodecCaps = PeerCodecCaps{VP8: true, H264: true}
	rs := &roomRTCState{peers: map[string]*PionPeerSession{"viewer": viewer}}
	rs.rebuildPeerSnapLocked()
	m.rooms["room"] = rs
	m.SetPreferredVideoCodec("h264")
	native := viewer.videoOut.Load()
	replace := func(pub *PionPeerSession) *videoQueue {
		m.mu.Lock()
		rs.setScreenPublisher(pub)
		m.rebuildNativeTargetsLocked()
		m.mu.Unlock()
		m.syncRoomSource("room")
		return viewer.videoOut.Load()
	}
	first, second := &PionPeerSession{}, &PionPeerSession{}
	browser := replace(first)
	if !native.closed.Load() || browser.codec != "vp8" || !browser.matchesPublisher(first) {
		t.Fatal("browser publisher did not replace H264")
	}
	pkt := &rtp.Packet{Header: rtp.Header{SequenceNumber: 10, Timestamp: 123}, Payload: []byte{1}}
	relayPacket(rs.peerSnap, pkt, true, first)
	next := replace(second)
	if !browser.closed.Load() || next.ssrc == browser.ssrc || !next.matchesPublisher(second) {
		t.Fatal("active publisher did not get a fresh sender")
	}
	relayPacket(rs.peerSnap, pkt, true, first)
	m.BroadcastVideoSample([]byte{0, 0}, time.Second/60)
	next.mu.Lock()
	stale := next.used
	next.mu.Unlock()
	if stale {
		t.Fatal("old media leaked into new screen queue")
	}
	restored := replace(nil)
	if restored.codec != "h264" || !restored.matchesPublisher(nil) {
		t.Fatal("did not restore native H264")
	}
}

func TestRelayQueueGrowsInOrderAndRetiresWhenIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := videoSink{firstWriteDelay: 3 * writerIdleInterval}
		q := sink.peer(t, "vp8", 1, 100).videoOut.Load()
		push := func(n int) {
			pkt := &rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(n)}, Payload: []byte{1, 2}}
			q.push(videoBatch{packet: pkt})
		}
		push(0)
		synctest.Wait()
		// The writer owns the first slot. Growing this ring must preserve
		// the order of a wrapped queue and the in-flight packet.
		worker := q.idle
		if worker == nil || len(q.packets) != initialRelayPackets || q.pending != nil {
			t.Fatal("relay did not start with the small packet ring")
		}
		for i := 1; i <= maxRelayPackets; i++ {
			push(i)
		}
		time.Sleep(2 * writerIdleInterval)
		synctest.Wait()
		q.mu.Lock()
		full := q.busy && q.idle == worker && len(q.packets) == maxRelayPackets &&
			q.size == maxRelayPackets && q.bytes == maxRelayPackets*2
		q.mu.Unlock()
		if !full {
			t.Fatal("a blocked writer lost its packet backlog or timer")
		}
		time.Sleep(4 * writerIdleInterval)
		synctest.Wait()
		if q.idle != nil || q.packets != nil || q.busy || q.size != 0 || q.bytes != 0 {
			t.Fatal("idle relay retained its writer or storage")
		}
		push(maxRelayPackets + 1)
		synctest.Wait()
		q.mu.Lock()
		resumed := q.idle != nil && q.idle != worker
		q.mu.Unlock()
		if !resumed || len(sink.packets) != maxRelayPackets+2 {
			t.Fatal("writer did not resume after the idle period")
		}
		for i, pkt := range sink.packets {
			if int(pkt.SequenceNumber) != i {
				t.Fatalf("packet %d has sequence %d", i, pkt.SequenceNumber)
			}
		}
		time.Sleep(2 * writerIdleInterval)
		synctest.Wait()
		q.switchPublisher(&PionPeerSession{})
		if !q.closed.Load() {
			t.Fatal("reused the retired writer's SSRC for another publisher")
		}
	})
}

func nativeTestFrame(seq uint16, key bool, bytes int) videoBatch {
	return videoBatch{frame: []*rtp.Packet{{Header: rtp.Header{SequenceNumber: seq, Marker: true}}}, bytes: bytes, key: key}
}

func TestNativeQueueKeepsNewestDecodableSuffix(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := videoSink{firstWriteDelay: time.Second}
		q := sink.peer(t, "h264", 1, 100).videoOut.Load()
		q.requestKey = func() { t.Error("unnecessary keyframe request") }
		q.push(nativeTestFrame(1, true, 1))
		synctest.Wait()
		q.push(nativeTestFrame(2, false, 1))
		q.push(nativeTestFrame(3, true, 2))
		q.push(nativeTestFrame(4, false, 1))
		q.push(nativeTestFrame(5, false, 1))
		q.mu.Lock()
		retained := q.overflows == 1 && q.size == 3 && q.bytes == 4 && !q.needKey
		q.mu.Unlock()
		if !retained {
			t.Fatal("keyframe chain was discarded on overflow")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if len(sink.packets) != 4 {
			t.Fatalf("got %d packets", len(sink.packets))
		}
		for i, seq := range []uint16{1, 3, 4, 5} {
			if got := sink.packets[i].SequenceNumber; got != seq {
				t.Fatalf("packet %d = %d, want %d", i, got, seq)
			}
		}
	})
}

func TestNativeQueueSkipsGapsAndCancelsKeyRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := videoSink{firstWriteDelay: time.Second}
		q := sink.peer(t, "h264", 1, 100).videoOut.Load()
		var requests atomic.Int32
		q.requestKey = func() { requests.Add(1) }
		q.push(nativeTestFrame(1, true, 1))
		synctest.Wait()
		q.push(nativeTestFrame(2, true, maxVideoQueueBytes-1))
		q.push(nativeTestFrame(3, false, 2)) // Does not fit with the key.
		q.push(nativeTestFrame(4, false, 1)) // Fits, but depends on frame 3.
		synctest.Wait()
		if !q.needKey || q.size != 1 || q.overflows != 1 || requests.Load() != 1 {
			t.Fatal("failed to retain the key or suppress dependent frames")
		}
		q.push(nativeTestFrame(5, true, 1))
		q.push(nativeTestFrame(6, false, 1))
		time.Sleep(time.Second)
		synctest.Wait()
		if requests.Load() != 1 || q.retry != nil || q.needKey {
			t.Fatal("retry survived recovery")
		}
		if len(sink.packets) != 3 || sink.packets[1].SequenceNumber != 5 || sink.packets[2].SequenceNumber != 6 {
			t.Fatalf("unexpected packet sequence: %+v", sink.packets)
		}
	})
}

func TestIdleNativeQueueRetriesLostKeyRequestOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var requests atomic.Int32
		q := newVideoQueue(nil, "h264", func() { requests.Add(1) })
		defer q.close()
		q.push(nativeTestFrame(1, true, maxVideoQueueBytes+1))
		time.Sleep(keyRequestInterval)
		synctest.Wait()
		if requests.Load() != 1 {
			t.Fatal("missing or unthrottled first request")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if requests.Load() != 2 || q.retry != nil {
			t.Fatal("expected exactly one delayed retry without further frames")
		}
		q2 := newVideoQueue(nil, "h264", func() { requests.Add(1) })
		q2.push(nativeTestFrame(1, true, maxVideoQueueBytes+1))
		synctest.Wait()
		q2.close()
		time.Sleep(time.Minute)
		synctest.Wait()
		if requests.Load() != 3 || q2.retry != nil {
			t.Fatal("retry survived queue teardown")
		}
	})
}

func TestNativeKeyRequestsCoalesceAcrossRooms(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var requests atomic.Int32
		unblock := make(chan struct{})
		m := NewManager(ManagerConfig{OnNativeKeyframeRequest: func() { requests.Add(1); <-unblock }})
		m.rooms["a"] = &roomRTCState{}
		m.rooms["b"] = &roomRTCState{}
		m.RequestRoomKeyframe("a")
		time.Sleep(2 * keyRequestInterval)
		m.RequestRoomKeyframe("b")
		synctest.Wait()
		blocked := requests.Load()
		close(unblock)
		synctest.Wait()
		m.RequestRoomKeyframe("b")
		synctest.Wait()
		m.RequestRoomKeyframe("a")
		synctest.Wait()
		if blocked != 1 || requests.Load() != 2 {
			t.Fatalf("blocked=%d total=%d", blocked, requests.Load())
		}
	})
}

func TestClosingWriterStopsInFlightBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := videoSink{firstWriteDelay: time.Second}
		q := sink.peer(t, "h264", 1, 100).videoOut.Load()
		packets := make([]*rtp.Packet, 2*videoBurst)
		for i := range packets {
			packets[i] = &rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(i)}}
		}
		q.push(videoBatch{frame: packets, bytes: 128, key: true})
		synctest.Wait()
		q.close()
		time.Sleep(time.Second)
		synctest.Wait()
		if len(sink.packets) != 1 || q.busy {
			t.Fatalf("writer sent %d packets after a close during its first write", len(sink.packets))
		}
	})
}

func TestVideoPacingBoundsRecoveryAfterTimerOvershoot(t *testing.T) {
	const interval = 4 * videoPace
	now := time.Now()
	for _, tc := range []struct {
		label string
		wake  time.Time
		want  time.Duration
	}{
		{"no previous timer", time.Time{}, interval},
		{"quick burst after late timer", now.Add(-interval / 4), interval / 2},
		{"at limit", now.Add(-interval), interval},
		{"blocked burst after late timer", now.Add(-interval * 10), interval},
	} {
		if got := videoIntervalAfterMiss(now, tc.wake, interval); got != tc.want {
			t.Errorf("%s got %v, want %v", tc.label, got, tc.want)
		}
	}
}
