package rtc

import "testing"

func TestNativeCaptureAudience(t *testing.T) {
	p := &PionPeerSession{cfg: PionPeerConfig{RoomID: "a"}}
	if !p.receivesNativeShare("a") || p.receivesNativeShare("b") || !p.receivesNativeShare("") {
		t.Fatal("unexpected native screen/audio audience")
	}
}

func TestCodecCapsFollowNativeShareAudience(t *testing.T) {
	m := NewManager(ManagerConfig{})
	defer m.Close()
	hevc := newTestSession(t, "hevc", false)
	hevc.recordRemoteSDPCodecs("m=video 9 UDP/TLS/RTP/SAVPF 96 116\r\na=rtpmap:96 VP8/90000\r\na=rtpmap:116 H265/90000\r\na=fmtp:116 profile-id=1\r\n")
	vp8 := newTestSession(t, "vp8", false)
	vp8.recordRemoteSDPCodecs("m=video 9 UDP/TLS/RTP/SAVPF 96\r\na=rtpmap:96 VP8/90000\r\n")
	m.rooms["owner"] = &roomRTCState{peers: map[string]*PionPeerSession{"hevc": hevc}}
	m.rooms["other"] = &roomRTCState{peers: map[string]*PionPeerSession{"vp8": vp8}}
	if global, _ := m.CommonViewerCodecCaps(); global.H265 {
		t.Fatal("unscoped capture ignored a VP8 viewer")
	}
	caps, ok := m.CommonViewerCodecCapsForRoom("owner")
	if !ok || !caps.H265 {
		t.Fatal("a viewer in another room disabled HEVC")
	}
}
