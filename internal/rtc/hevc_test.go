package rtc

import (
	"context"
	"strings"
	"testing"

	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

func TestHEVCTrackNegotiatesOnlyWhenOffered(t *testing.T) {
	api, err := newPionAPI(false, nil)
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	if _, err = viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	offer, err := viewer.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !SDPAdvertisesVideoCodec(offer.SDP, "hevc") {
		t.Fatal("HEVC missing from offer")
	}
	m := NewManager(ManagerConfig{})
	defer m.Close()
	m.SetPreferredVideoCodec("hevc")
	answer, err := m.HandleOffer(context.Background(), "hevc-room", "viewer", offer.SDP)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(answer, "H265/90000") {
		t.Fatal("HEVC missing from answer")
	}
	if peer := m.getPeer("hevc-room", "viewer"); peer == nil || peer.VideoCodec() != "h265" {
		t.Fatal("HEVC track not selected")
	}
	if !m.AllViewersSupportVideoCodec("h265") {
		t.Fatal("advertised HEVC support not retained")
	}
}

func TestHEVCRTPFragmentationRoundTrip(t *testing.T) {
	_, packetizer, err := NewScreenTrackForCodec("h265", "screen", "host")
	if err != nil {
		t.Fatal(err)
	}
	// A large IDR NAL spans multiple RTP packets. The first slice flag is set.
	frame := append([]byte{0, 0, 0, 1, 19 << 1, 1, 0x80}, []byte(strings.Repeat("x", 6000))...)
	packets := packetizer.Packetize(frame, 750)
	if len(packets) < 2 {
		t.Fatal("large IDR was not fragmented")
	}
	depacketizer := &codecs.H265Depacketizer{}
	var output []byte
	for i, packet := range packets {
		if len(packet.Payload) > 1140 {
			t.Fatal("packet exceeds MTU")
		}
		if packet.Marker != (i == len(packets)-1) {
			t.Fatal("wrong frame marker")
		}
		data, err := depacketizer.Unmarshal(packet.Payload)
		if err != nil {
			t.Fatal(err)
		}
		output = append(output, data...)
	}
	if string(output) != string(frame) {
		t.Fatal("HEVC RTP round trip altered frame")
	}
}

func TestSDPVideoCodecChecksMediaAndPayload(t *testing.T) {
	for _, sdp := range []string{
		"a=rtpmap:116 H265/90000\r\n",
		"m=audio 9 UDP/TLS/RTP/SAVPF 116\r\na=rtpmap:116 H265/90000\r\n",
		"m=video 0 UDP/TLS/RTP/SAVPF 116\r\na=rtpmap:116 H265/90000\r\n",
		"m=video 9 UDP/TLS/RTP/SAVPF 96\r\na=rtpmap:116 H265/90000\r\n",
	} {
		if SDPAdvertisesVideoCodec(sdp, "h265") {
			t.Fatalf("accepted unoffered codec in %q", sdp)
		}
	}
	if SDPAdvertisesVideoCodec("m=video 9 UDP/TLS/RTP/SAVPF 116\r\na=rtpmap:116 H265/90000\r\n", "h265") != true {
		t.Fatal("valid HEVC offer rejected")
	}
}
