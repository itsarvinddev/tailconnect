package rtc

import (
	"context"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// A viewer that negotiated the playout-delay extension gets zero delay on the
// screen once it opts in, and not before.
func TestLowLatencyPlayoutMarksScreenVideo(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	host := NewManager(ManagerConfig{})
	host.SetPreferredVideoCodec("h264")
	defer func() { _ = host.Close() }()

	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: playoutDelayURI}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	viewer, err := webrtc.NewAPI(webrtc.WithMediaEngine(m)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = viewer.Close() }()
	if _, err := viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	if _, err := viewer.CreateDataChannel(string(ChannelControl), nil); err != nil {
		t.Fatal(err)
	}
	packets := make(chan *rtp.Packet, 256)
	viewer.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			pkt, _, err := remote.ReadRTP()
			if err != nil {
				return
			}
			select {
			case packets <- pkt:
			default:
			}
		}
	})
	offer, err := viewer.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(viewer)
	if err := viewer.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gathered
	const room, peer = "rm_playout", "p_viewer"
	if _, err := host.HandleOffer(ctx, room, peer, viewer.LocalDescription().SDP); err != nil {
		t.Fatal(err)
	}
	hostPeer := host.getPeer(room, peer)
	<-webrtc.GatheringCompletePromise(hostPeer.pc)
	if err := viewer.SetRemoteDescription(*hostPeer.pc.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	var id uint8
	for _, ext := range hostPeer.videoSender.GetParameters().HeaderExtensions {
		if ext.URI == playoutDelayURI {
			id = uint8(ext.ID)
		}
	}
	if id == 0 {
		t.Fatal("playout-delay extension was not negotiated")
	}

	// readMarked sends frames until a video packet arrives and reports
	// whether it carried zero playout delay.
	readMarked := func() bool {
		t.Helper()
		for {
			host.BroadcastVideoFrame("h264", buildSynthetic4KH264Frame(0, true, 512), 16*time.Millisecond, true)
			select {
			case pkt := <-packets:
				ext := pkt.GetExtension(id)
				if ext == nil {
					return false
				}
				var delay rtp.PlayoutDelayExtension
				if err := delay.Unmarshal(ext); err != nil || delay.MinDelay != 0 || delay.MaxDelay != 0 {
					t.Fatalf("playout delay %+v, %v", delay, err)
				}
				return true
			case <-time.After(20 * time.Millisecond):
			case <-ctx.Done():
				t.Fatal("no video reached the viewer")
			}
		}
	}
	if readMarked() {
		t.Fatal("marked before the viewer opted in")
	}
	if !host.SetLowLatencyPlayout(room, peer, true) {
		t.Fatal("viewer not found")
	}
	// Packets sent before the switch may still be queued.
	deadline := time.Now().Add(5 * time.Second)
	for !readMarked() {
		if time.Now().After(deadline) {
			t.Fatal("screen video not marked after opting in")
		}
	}
}
