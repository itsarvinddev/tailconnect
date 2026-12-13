package rtc

import (
	"bytes"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// Bind real TrackLocalStaticRTP tracks with distinct negotiated headers.
type videoSink struct {
	webrtc.TrackLocalContext
	ssrc            webrtc.SSRC
	codec           webrtc.RTPCodecParameters
	packets         []rtp.Packet
	fail            bool
	firstWriteDelay time.Duration
	onPacket        func(*rtp.Header)
}

func (s *videoSink) CodecParameters() []webrtc.RTPCodecParameters {
	return []webrtc.RTPCodecParameters{s.codec}
}
func (s *videoSink) ID() string                              { return "sink" }
func (s *videoSink) SSRC() webrtc.SSRC                       { return s.ssrc }
func (s *videoSink) SSRCRetransmission() webrtc.SSRC         { return 0 }
func (s *videoSink) SSRCForwardErrorCorrection() webrtc.SSRC { return 0 }
func (s *videoSink) WriteStream() webrtc.TrackLocalWriter    { return s }
func (s *videoSink) Write([]byte) (int, error)               { return 0, errors.New("unexpected raw write") }
func (s *videoSink) WriteRTP(h *rtp.Header, payload []byte) (int, error) {
	if s.onPacket != nil {
		s.onPacket(h)
		return len(payload), nil
	}
	if len(s.packets) == 0 && s.firstWriteDelay > 0 {
		time.Sleep(s.firstWriteDelay)
	}
	s.packets = append(s.packets, rtp.Packet{Header: *h, Payload: bytes.Clone(payload)})
	if s.fail {
		return 0, errors.New("disconnected")
	}
	return len(payload), nil
}

func (s *videoSink) peer(t *testing.T, codec string, ssrc webrtc.SSRC, pt webrtc.PayloadType) *PionPeerSession {
	t.Helper()
	track, packetizer, err := newScreenVideoTrack(codec)
	if err != nil {
		t.Fatal(err)
	}
	s.ssrc = ssrc
	s.codec = webrtc.RTPCodecParameters{RTPCodecCapability: track.Codec(), PayloadType: pt}
	if _, err := track.Bind(s); err != nil {
		t.Fatal(err)
	}
	peer := &PionPeerSession{videoCodec: codec, videoTrack: track, videoPacketizer: packetizer}
	peer.installVideoQueue(track, codec, nil)
	t.Cleanup(peer.videoOut.Load().close)
	return peer
}

func TestNativeFanoutDoesNotBankBurstsDuringStall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := videoSink{firstWriteDelay: 600 * time.Microsecond}
		viewer := sink.peer(t, "h264", 11, 101)
		packets := make([]*rtp.Packet, 64)
		for i := range packets {
			packets[i] = &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: uint16(i)}}
		}
		start := time.Now()
		if err := writePacedVideo(viewer.videoTrack, packets, videoPace, nil); err != nil {
			t.Fatal(err)
		}
		// The second burst may follow the stalled first write immediately,
		// but the remaining two must still observe their pacing intervals.
		if elapsed := time.Since(start); elapsed < sink.firstWriteDelay+160*time.Microsecond || len(sink.packets) != len(packets) {
			t.Fatalf("sent %d packets in %s", len(sink.packets), elapsed)
		}
	})
}

func TestNativeFanoutBindingAndContinuity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(ManagerConfig{})
		var a, b, mismatch videoSink
		fail := videoSink{fail: true}
		viewer := a.peer(t, "h264", 11, 101)
		first := []*PionPeerSession{viewer}
		m.nativeTargets.Store(&first)
		frame := buildSynthetic4KH264Frame(1, true, 12<<10)
		start := time.Now()
		m.BroadcastVideoFrame("h264", frame, time.Second/60, true)
		waitNativeWriters(m)
		if time.Since(start) != 0 || len(a.packets) < 2 || !a.packets[len(a.packets)-1].Marker {
			t.Fatal("small frame stalled or missing final packet")
		}
		n := len(a.packets)
		next := []*PionPeerSession{
			fail.peer(t, "h264", 33, 103), b.peer(t, "h264", 22, 102),
			mismatch.peer(t, "vp8", 44, 104), viewer,
		}
		m.nativeTargets.Store(&next)
		m.BroadcastVideoFrame("avc", buildSynthetic4KH264Frame(2, true, 256<<10), time.Second/60, true)
		waitNativeWriters(m)
		if len(mismatch.packets) != 0 || len(fail.packets) != 1 || len(b.packets) < 200 || len(a.packets) != n+len(b.packets) {
			t.Fatalf("packet counts = %d, %d, %d, %d", len(a.packets), len(b.packets), len(mismatch.packets), len(fail.packets))
		}
		if elapsed := time.Since(start); elapsed <= 0 || elapsed > 6*time.Millisecond {
			t.Fatalf("unexpected aggregate pacing in virtual time: %v", elapsed)
		}
		if a.packets[n].Timestamp == a.packets[n-1].Timestamp {
			t.Fatal("frame timestamp did not advance")
		}
		for i, bp := range b.packets {
			ap := a.packets[n+i]
			if ap.SSRC != 11 || bp.SSRC != 22 || ap.PayloadType != 101 || bp.PayloadType != 102 {
				t.Fatal("negotiated headers leaked across tracks")
			}
			if ap.SequenceNumber != a.packets[n+i-1].SequenceNumber+1 || ap.SequenceNumber != bp.SequenceNumber ||
				ap.Timestamp != bp.Timestamp || ap.Marker != (i == len(b.packets)-1) || ap.Marker != bp.Marker ||
				!bytes.Equal(ap.Payload, bp.Payload) {
				t.Fatalf("discontinuous or different packet %d", i)
			}
		}
	})
}

func TestNativeRTPClockUsesCurrentArrivalInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(ManagerConfig{})
		var h264, vp8 videoSink
		viewers := []*PionPeerSession{h264.peer(t, "h264", 11, 101), vp8.peer(t, "vp8", 22, 102)}
		m.nativeTargets.Store(&viewers)
		frame := []byte{0, 0, 0, 1, 0x41, 0x80}
		m.BroadcastVideoFrame("h264", frame, time.Second/60, false)
		time.Sleep(20 * time.Millisecond)
		m.BroadcastVideoSample([]byte{0x10, 0x0}, time.Second/60)
		time.Sleep(30 * time.Millisecond)
		m.BroadcastVideoFrame("avc", frame, time.Second/60, false)
		time.Sleep(time.Second / 60)
		m.BroadcastVideoFrame("h264", frame, time.Second/60, false)
		time.Sleep(time.Second)
		m.BroadcastVideoFrame("h264", frame, time.Second/60, false)
		m.BroadcastVideoFrame("h264", frame, time.Second/60, false)
		waitNativeWriters(m)
		if len(h264.packets) != 5 || len(vp8.packets) != 1 {
			t.Fatalf("incompatible codecs mixed: h264=%d vp8=%d", len(h264.packets), len(vp8.packets))
		}
		for i, want := range []uint32{4500, 1500, 45000, 90} {
			before, after := h264.packets[i], h264.packets[i+1]
			if got := after.Timestamp - before.Timestamp; got != want || after.SequenceNumber != before.SequenceNumber+1 {
				t.Fatalf("packet %d: got clock step %d, want %d, seq %d -> %d", i+1, got, want, before.SequenceNumber, after.SequenceNumber)
			}
		}
	})
}

// Include actual writes in benchmark times. Measuring only the queue insertion
// would report higher throughput by discarding frames when writers fall behind.
func waitNativeWriters(m *Manager) {
	for _, peer := range m.nativeSampleTargets() {
		if q := peer.videoOut.Load(); q != nil {
			q.mu.Lock()
			for q.busy || q.size > 0 {
				q.changed.Wait()
			}
			q.mu.Unlock()
		}
	}
}
