package rtc

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func TestNativeFanoutPacesOnlyActiveMatchingTracks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(ManagerConfig{})
		var live, other, gone videoSink
		idle := gone.peer(t, "h264", 4, 104)
		idle.videoOut.Load().close()
		stale := []*PionPeerSession{idle, other.peer(t, "vp8", 3, 102), {}}
		m.nativeTargets.Store(&stale)
		frame := buildSynthetic4KH264Frame(1, true, 256<<10)
		m.BroadcastVideoFrame("h264", frame, time.Second/60, true)
		if len(m.nativeVideo) != 0 {
			t.Fatal("packetized a frame for a closed track")
		}
		peers := append(stale, live.peer(t, "h264", 1, 100))
		m.nativeTargets.Store(&peers)
		start := time.Now()
		m.BroadcastVideoFrame("h264", frame, time.Second/60, true)
		waitNativeWriters(m)
		want := time.Duration((len(live.packets)-1)/videoBurst) * videoPace
		if elapsed := time.Since(start); elapsed != want || want == 0 || len(gone.packets)+len(other.packets) != 0 {
			t.Fatalf("single live viewer took %v, want %v", elapsed, want)
		}
	})
}

func TestNativeVideoRetiresOnlyAfterLastViewer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(ManagerConfig{})
		sink := videoSink{firstWriteDelay: time.Second}
		peers := []*PionPeerSession{sink.peer(t, "h264", 1, 100)}
		m.nativeTargets.Store(&peers)
		m.BroadcastVideoFrame("h264", buildSynthetic4KH264Frame(1, true, 8192), time.Second/30, true)
		synctest.Wait()
		w := &m.nativeVideo["h264"].workspace
		m.releaseUnusedVideo()
		if m.nativeVideo == nil || !w.busy.Load() {
			t.Fatal("retired an active source")
		}
		empty := []*PionPeerSession{}
		m.nativeTargets.Store(&empty)
		m.releaseUnusedVideo()
		if m.nativeVideo != nil || !w.busy.Load() {
			t.Fatal("source was retained or batch released prematurely")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if w.busy.Load() || len(sink.packets) < 3 || !bytes.Contains(sink.packets[len(sink.packets)-1].Payload, []byte{0x42, 0x42}) {
			t.Fatal("stalled writer lost its media or kept the workspace")
		}
	})
}

func TestPacingAfterShortWriteStall(t *testing.T) {
	for _, stall := range []time.Duration{videoPace, videoPace * 3 / 2, videoPace * 2} {
		synctest.Test(t, func(t *testing.T) {
			sink := videoSink{firstWriteDelay: stall}
			peer := sink.peer(t, "h264", 1, 100)
			packets := make([]*rtp.Packet, 4*videoBurst)
			for i := range packets {
				packets[i] = &rtp.Packet{Header: rtp.Header{Version: 2}}
			}
			start := time.Now()
			if err := writePacedVideo(peer.videoTrack, packets, videoPace, nil); err != nil {
				t.Fatal(err)
			}
			if elapsed := time.Since(start); elapsed != stall+2*videoPace {
				t.Fatalf("banked pacing credit during %v write, elapsed %v", stall, elapsed)
			}
		})
	}
}

func TestSelectedPairIgnoresUnusedRelay(t *testing.T) {
	report := webrtc.StatsReport{
		"direct":    webrtc.ICECandidateStats{ID: "direct", CandidateType: webrtc.ICECandidateTypeHost},
		"remote":    webrtc.ICECandidateStats{ID: "remote", CandidateType: webrtc.ICECandidateTypeSrflx},
		"relay":     webrtc.ICECandidateStats{ID: "relay", CandidateType: webrtc.ICECandidateTypeRelay},
		"alternate": webrtc.ICECandidatePairStats{LocalCandidateID: "direct", RemoteCandidateID: "relay", State: webrtc.StatsICECandidatePairStateSucceeded, CurrentRoundTripTime: 0.28, AvailableOutgoingBitrate: 1500000},
	}
	var st QualityStats
	applySelectedPair(&st, report, report["alternate"].(webrtc.ICECandidatePairStats))
	if !st.RelayedViaDERP || st.RTTMillis != 280 || st.BitrateKbps != 1500 {
		t.Fatalf("missing remote relay: %+v", st)
	}
	applySelectedPair(&st, report, webrtc.ICECandidatePairStats{LocalCandidateID: "direct", RemoteCandidateID: "remote", Nominated: true})
	if st.RelayedViaDERP || st.CandidateType != "host" || st.BitrateKbps != 0 || st.RTTMillis != 0 || SelectVideoProfile(st) != Profile4K60 {
		t.Fatalf("unused relay affected quality: %+v", st)
	}
}

func TestAudioRTPReaderResetsBetweenPackets(t *testing.T) {
	var reader syncAudioRTPReader
	packet := rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: 100, CSRC: []uint32{12}, Padding: true, PaddingSize: 3}, Payload: []byte{1, 2, 3}}
	if err := packet.SetExtension(1, []byte{0x42}); err != nil {
		t.Fatal(err)
	}
	read := func(b []byte) (int, interceptor.Attributes, error) { n, err := packet.MarshalTo(b); return n, nil, err }
	if err := reader.read(read, func(p *rtp.Packet) error {
		if !p.Extension || len(p.CSRC) != 1 || !p.Padding || !bytes.Equal(p.Payload, packet.Payload) {
			t.Fatalf("padded packet: %v", p)
		}
		stripForeignRTPExtensions(p)
		return nil
	}); err != nil {
		t.Fatalf("padded packet read: %v", err)
	}
	packet = rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: 101}, Payload: []byte{4}}
	if err := reader.read(read, func(p *rtp.Packet) error {
		if p.Extension || p.ExtensionProfile != 0 || p.Padding || p.PaddingSize != 0 || len(p.CSRC) != 0 || p.SequenceNumber != 101 || !bytes.Equal(p.Payload, packet.Payload) {
			t.Fatalf("stale fields: %v", p)
		}
		return nil
	}); err != nil {
		t.Fatalf("second packet read: %v", err)
	}
	called := false
	if err := reader.read(func([]byte) (int, interceptor.Attributes, error) { return 3, nil, nil }, func(*rtp.Packet) error {
		called = true
		return nil
	}); err == nil || called {
		t.Fatal("accepted truncated packet")
	}
	if err := reader.read(func([]byte) (int, interceptor.Attributes, error) { return 0, nil, io.EOF }, func(*rtp.Packet) error {
		called = true
		return nil
	}); !errors.Is(err, io.EOF) || called {
		t.Fatal("ignored read error")
	}
}

func TestH264WorkspaceGrowthIsBounded(t *testing.T) {
	s := newVideoSource("h264")
	frame := buildSynthetic4KH264Frame(1, false, maxReusableH264)[:maxReusableH264]
	replacements := 0
	lastCap := 0
	for size := 8192; size <= maxReusableH264; size += 1024 {
		_, w := s.packetize(frame[:size], time.Second/60)
		if w == nil {
			t.Fatalf("expected reuse at %d bytes", size)
		}
		if cap(w.data) != lastCap {
			lastCap = cap(w.data)
			replacements++
		}
		w.release()
	}
	if replacements > 8 || lastCap > maxReusableH264+1024 {
		t.Fatalf("got %d allocations, last buffer %d bytes", replacements, lastCap)
	}
}
