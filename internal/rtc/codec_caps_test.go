package rtc

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestCodecCapabilitiesRespectProfileAndMediaDirection(t *testing.T) {
	for _, tc := range []struct {
		name, attributes string
		want             PeerCodecCaps
	}{
		{"fmtp_before_mapping", "a=fmtp:116 profile-id=2;tx-mode=SRST\r\na=rtpmap:116 H265/90000", PeerCodecCaps{H265Main10: true}},
		{"main_only", "a=rtpmap:116 H265/90000\r\na=fmtp:116 profile-id=1", PeerCodecCaps{H265: true}},
		{"h265_tier_zero", "a=rtpmap:116 H265/90000\r\na=fmtp:116 profile-id=1;tier-flag=0;tx-mode=SRST", PeerCodecCaps{H265: true}},
		{"h265_tier_one_rejected", "a=rtpmap:116 H265/90000\r\na=fmtp:116 profile-id=1;tier-flag=1;tx-mode=SRST", PeerCodecCaps{}},
		{"h265_main10_tier_one_rejected", "a=rtpmap:116 H265/90000\r\na=fmtp:116 profile-id=2;tier-flag=1;tx-mode=SRST", PeerCodecCaps{}},
		{"unsupported_profile", "a=rtpmap:116 H265/90000\r\na=fmtp:116 profile-id=20", PeerCodecCaps{}},
		{"sender_is_not_receiver", "a=sendonly\r\na=rtpmap:116 H265/90000", PeerCodecCaps{}},
		{"inactive", "a=inactive\r\na=rtpmap:116 VP8/90000", PeerCodecCaps{}},
		{"vp8_receiver", "a=recvonly\r\na=rtpmap:116 VP8/90000", PeerCodecCaps{VP8: true}},
		{"h264_mode_zero", "a=rtpmap:116 H264/90000\r\na=fmtp:116 packetization-mode=0;profile-level-id=42e01f", PeerCodecCaps{}},
		{"h264_empty_profile_rejected", "a=rtpmap:116 H264/90000\r\na=fmtp:116 packetization-mode=1", PeerCodecCaps{}},
		{"h264_invalid_hex_profile_rejected", "a=rtpmap:116 H264/90000\r\na=fmtp:116 packetization-mode=1;profile-level-id=42e0zz", PeerCodecCaps{}},
		{"h264_unsupported_profile_rejected", "a=rtpmap:116 H264/90000\r\na=fmtp:116 packetization-mode=1;profile-level-id=f4001f", PeerCodecCaps{}},
		{"h264_baseline", "a=fmtp:116 packetization-mode=1;profile-level-id=42e01f\r\na=rtpmap:116 H264/90000", PeerCodecCaps{H264: true}},
		{"h264_high_6400", "a=fmtp:116 packetization-mode=1;profile-level-id=640034\r\na=rtpmap:116 H264/90000", PeerCodecCaps{H264: true, H264High: true}},
		{"h264_constrained_high_640c", "a=fmtp:116 packetization-mode=1;profile-level-id=640c34\r\na=rtpmap:116 H264/90000", PeerCodecCaps{H264: true, H264High: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sdp := "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 116\r\n" + tc.attributes + "\r\n"
			if got := ParseSDPCodecCaps(sdp); got != tc.want {
				t.Fatalf("capabilities = %+v, want %+v", got, tc.want)
			}
		})
	}

	for _, dir := range []string{"a=sendonly", "a=inactive"} {
		sdp := "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\n" + dir + "\r\na=rtpmap:96 VP8/90000\r\n"
		if SDPAdvertisesVideoCodec(sdp, "vp8") {
			t.Fatalf("expected VP8 with %s to return false", dir)
		}
	}
	for _, dir := range []string{"a=recvonly", "a=sendrecv"} {
		sdp := "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\n" + dir + "\r\na=rtpmap:96 VP8/90000\r\n"
		if !SDPAdvertisesVideoCodec(sdp, "vp8") {
			t.Fatalf("expected VP8 with %s to return true", dir)
		}
	}
}

func TestNewPionAPINeverNegotiatesH264PacketizationModeZero(t *testing.T) {
	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=0;profile-level-id=42e01f",
		},
		PayloadType: 108,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:  webrtc.MimeTypeVP8,
			ClockRate: 90000,
		},
		PayloadType: 96,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	viewerPC, err := webrtc.NewAPI(webrtc.WithMediaEngine(m)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer viewerPC.Close()
	if _, err := viewerPC.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatal(err)
	}
	offer, err := viewerPC.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := viewerPC.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}

	hostMgr := NewManager(ManagerConfig{})
	defer hostMgr.Close()
	hostMgr.SetPreferredVideoCodec("h264")

	answer, err := hostMgr.HandleOffer(context.Background(), "rm_mode0", "p_mode0", offer.SDP)
	if err != nil {
		t.Fatalf("HandleOffer failed: %v", err)
	}
	if strings.Contains(strings.ToLower(answer), "packetization-mode=0") {
		t.Fatalf("host answer must never negotiate packetization-mode=0:\n%s", answer)
	}
	if peer := hostMgr.getPeer("rm_mode0", "p_mode0"); peer == nil || peer.VideoCodec() != "vp8" {
		t.Fatalf("expected fallback to vp8 for mode=0-only peer, got %v", peer)
	}

	hostAPI, err := newPionAPI(false, nil)
	if err != nil {
		t.Fatal(err)
	}
	probePC, err := hostAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer probePC.Close()
	if _, err := probePC.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionSendonly,
	}); err != nil {
		t.Fatal(err)
	}
	probeOffer, err := probePC.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(probeOffer.SDP), "packetization-mode=0") {
		t.Fatalf("newPionAPI must never register packetization-mode=0:\n%s", probeOffer.SDP)
	}
}

func TestInPlaceRenegotiationUpgradesPeerCodecWhenPreferredAlreadySet(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	t.Run("datachannel_to_h264_video", func(t *testing.T) {
		renegCh := make(chan string, 4)
		mgr := NewManager(ManagerConfig{
			OnRenegotiateOffer: func(_, peerID, offerSDP string) {
				if sdpSupportsH264(offerSDP) {
					renegCh <- peerID
				}
			},
		})
		defer mgr.Close()
		mgr.SetPreferredVideoCodec("h264")

		viewerAPI, err := newPionAPI(false, nil)
		if err != nil {
			t.Fatal(err)
		}
		viewerPC, err := viewerAPI.NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		defer viewerPC.Close()
		if _, err := viewerPC.CreateDataChannel(string(ChannelControl), nil); err != nil {
			t.Fatal(err)
		}
		offer1, err := viewerPC.CreateOffer(nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := viewerPC.SetLocalDescription(offer1); err != nil {
			t.Fatal(err)
		}
		ans1, err := mgr.HandleOffer(ctx, "rm_reneg", "p_up", offer1.SDP)
		if err != nil {
			t.Fatalf("HandleOffer #1: %v", err)
		}
		if err := viewerPC.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: ans1}); err != nil {
			t.Fatalf("SetRemoteDescription #1: %v", err)
		}
		peer := mgr.getPeer("rm_reneg", "p_up")
		if peer == nil || peer.VideoCodec() != "vp8" {
			t.Fatalf("expected initial VP8 track, got %v", peer)
		}

		if _, err := viewerPC.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
			Direction: webrtc.RTPTransceiverDirectionRecvonly,
		}); err != nil {
			t.Fatal(err)
		}
		offer2, err := viewerPC.CreateOffer(nil)
		if err != nil {
			t.Fatal(err)
		}
		if !peer.MatchesRemoteICEUfrag(offer2.SDP) {
			t.Fatal("expected in-place renegotiation to keep the same ICE ufrag")
		}
		if err := viewerPC.SetLocalDescription(offer2); err != nil {
			t.Fatal(err)
		}
		ans2, err := mgr.HandleOffer(ctx, "rm_reneg", "p_up", offer2.SDP)
		if err != nil {
			t.Fatalf("HandleOffer #2 (in-place): %v", err)
		}
		if err := viewerPC.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: ans2}); err != nil {
			t.Fatalf("SetRemoteDescription #2: %v", err)
		}

		if peer.VideoCodec() != "h264" {
			t.Fatalf("expected peer codec to upgrade to h264 on in-place renegotiation, got %q", peer.VideoCodec())
		}
		select {
		case gotPeer := <-renegCh:
			if gotPeer != "p_up" {
				t.Fatalf("unexpected renegotiation peer %q", gotPeer)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for host-initiated H.264 renegotiation offer")
		}
	})

	t.Run("vp8_only_video_to_h264_in_place", func(t *testing.T) {
		renegCh := make(chan string, 4)
		mgr := NewManager(ManagerConfig{
			OnRenegotiateOffer: func(_, peerID, offerSDP string) {
				if sdpSupportsH264(offerSDP) {
					renegCh <- peerID
				}
			},
		})
		defer mgr.Close()
		mgr.SetPreferredVideoCodec("h264")

		vm := &webrtc.MediaEngine{}
		if err := vm.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
			PayloadType:        96,
		}, webrtc.RTPCodecTypeVideo); err != nil {
			t.Fatal(err)
		}
		viewerPC, err := webrtc.NewAPI(webrtc.WithMediaEngine(vm)).NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		defer viewerPC.Close()
		if _, err := viewerPC.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
			Direction: webrtc.RTPTransceiverDirectionRecvonly,
		}); err != nil {
			t.Fatal(err)
		}
		offer1, err := viewerPC.CreateOffer(nil)
		if err != nil {
			t.Fatal(err)
		}
		ans1, err := mgr.HandleOffer(ctx, "rm_vp8_up", "p_vp8", offer1.SDP)
		if err != nil {
			t.Fatalf("HandleOffer #1: %v", err)
		}
		if err := viewerPC.SetLocalDescription(offer1); err != nil {
			t.Fatal(err)
		}
		if err := viewerPC.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: ans1}); err != nil {
			t.Fatal(err)
		}
		peer := mgr.getPeer("rm_vp8_up", "p_vp8")
		if peer == nil || peer.VideoCodec() != "vp8" {
			t.Fatalf("expected initial VP8 track, got %v", peer)
		}

		upgradedOffer := strings.Replace(
			offer1.SDP,
			"m=video 9 UDP/TLS/RTP/SAVPF 96",
			"m=video 9 UDP/TLS/RTP/SAVPF 106 96",
			1,
		)
		upgradedOffer = strings.Replace(
			upgradedOffer,
			"a=rtpmap:96 VP8/90000",
			"a=rtpmap:106 H264/90000\r\na=fmtp:106 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e034\r\na=rtpmap:96 VP8/90000",
			1,
		)
		if !peer.MatchesRemoteICEUfrag(upgradedOffer) {
			t.Fatal("expected upgraded offer to carry the same ICE ufrag")
		}
		if _, err := mgr.HandleOffer(ctx, "rm_vp8_up", "p_vp8", upgradedOffer); err != nil {
			t.Fatalf("HandleOffer #2 (VP8 -> H264 in-place): %v", err)
		}
		if peer.VideoCodec() != "h264" {
			t.Fatalf("expected peer codec to upgrade from vp8 to h264, got %q", peer.VideoCodec())
		}
		select {
		case gotPeer := <-renegCh:
			if gotPeer != "p_vp8" {
				t.Fatalf("unexpected renegotiation peer %q", gotPeer)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for host-initiated H.264 renegotiation offer after VP8->H264 upgrade")
		}
	})
}

func TestSetPreferredVideoCodecReconcilesMismatchedPeerWhenTargetUnchanged(t *testing.T) {
	mgr := NewManager(ManagerConfig{})
	defer mgr.Close()
	mgr.SetPreferredVideoCodec("h264")

	sess := newTestSession(t, "p_lag", false)
	sess.recordRemoteSDPCodecs("m=video 9 UDP/TLS/RTP/SAVPF 106\r\na=rtpmap:106 H264/90000\r\na=fmtp:106 packetization-mode=1;profile-level-id=42e034\r\n")
	mgr.rooms["room"] = &roomRTCState{peers: map[string]*PionPeerSession{"p_lag": sess}}

	mgr.SetPreferredVideoCodec("h264")
	if got := sess.VideoCodec(); got != "h264" {
		t.Fatalf("expected lagging peer codec to reconcile to h264, got %q", got)
	}
}

func TestViewerCodecIntersectionIncludesVP8AndSeparatesMain10(t *testing.T) {
	manager := NewManager(ManagerConfig{})
	defer manager.Close()
	main10 := newTestSession(t, "main10", false)
	main10.recordRemoteSDPCodecs("m=video 9 UDP/TLS/RTP/SAVPF 96 118\r\na=rtpmap:96 VP8/90000\r\na=rtpmap:118 H265/90000\r\na=fmtp:118 profile-id=2\r\n")
	main := newTestSession(t, "main", false)
	main.recordRemoteSDPCodecs("m=video 9 UDP/TLS/RTP/SAVPF 96 116\r\na=rtpmap:96 VP8/90000\r\na=rtpmap:116 H265/90000\r\na=fmtp:116 profile-id=1\r\n")
	manager.rooms["room"] = &roomRTCState{peers: map[string]*PionPeerSession{"main10": main10, "main": main}}
	got, viewers := manager.CommonViewerCodecCaps()
	if !viewers || got != (PeerCodecCaps{VP8: true}) {
		t.Fatalf("intersection = %+v, viewers=%v; want VP8 only", got, viewers)
	}
}

func TestScreenCapsExcludeMeetingSubscriptions(t *testing.T) {
	sdp := "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=recvonly\r\na=rtpmap:96 VP8/90000\r\n" +
		"m=video 9 UDP/TLS/RTP/SAVPF 116\r\na=recvonly\r\na=rtpmap:116 H265/90000\r\n"
	if got := ParseSDPCodecCaps(sdp); got != (PeerCodecCaps{VP8: true}) {
		t.Fatalf("screen acquired codecs from camera: %+v", got)
	}
	if SDPAdvertisesVideoCodec("m=video 9 UDP/TLS/RTP/SAVPF 45\r\na=rtpmap:45 AV1/90000\r\na=fmtp:45 profile=1\r\n", "av1") {
		t.Fatal("non-main AV1 profile accepted")
	}
}

func TestBrowserScreenPublisherOnlyNegotiatesForwardableMedia(t *testing.T) {
	pub := newTestSession(t, "browser", false)
	offer, err := pub.CreateOffer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	relay := newTestSession(t, HostScreenPublisherID, true)
	answer, err := relay.SetRemoteOffer(t.Context(), offer)
	if err != nil {
		t.Fatal(err)
	}
	for _, mime := range []string{"H264/", "H265/", "VP9/", "AV1/", "PCMU/", "PCMA/", "G722/"} {
		if strings.Contains(answer, mime) {
			t.Fatalf("relay accepted %s", mime)
		}
	}
	if !strings.Contains(answer, "VP8/90000") || !strings.Contains(answer, "opus/48000/2") {
		t.Fatal(answer)
	}
}
