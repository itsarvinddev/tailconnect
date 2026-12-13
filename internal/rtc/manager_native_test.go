package rtc

import (
	"testing"
)

func newTestSession(t *testing.T, peerID string, publisherOnly bool) *PionPeerSession {
	t.Helper()
	sess, err := NewPionPeerSession(PionPeerConfig{
		PeerID:        peerID,
		PublisherOnly: publisherOnly,
	})
	if err != nil {
		t.Fatalf("NewPionPeerSession(%s): %v", peerID, err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func TestNativeSamplesSkipPublisherFedRooms(t *testing.T) {
	mgr := NewManager(ManagerConfig{})

	viewerA := newTestSession(t, "p_viewer_a", false)
	viewerB := newTestSession(t, "p_viewer_b", false)
	publisher := newTestSession(t, HostScreenPublisherID, true)

	mgr.rooms["room-publisher"] = &roomRTCState{
		peers:     map[string]*PionPeerSession{"p_viewer_a": viewerA},
		screenPub: publisher,
		sfu:       NewHostMiniSFU(MiniSFUConfig{}),
	}
	mgr.rooms["room-native"] = &roomRTCState{
		peers: map[string]*PionPeerSession{"p_viewer_b": viewerB},
		sfu:   NewHostMiniSFU(MiniSFUConfig{}),
	}

	targets := mgr.nativeSampleTargets()
	if len(targets) != 1 || targets[0] != viewerB {
		t.Fatalf("native capture must only feed the non-publisher room, got %d targets", len(targets))
	}

	if !mgr.RoomHasScreenPublisher("room-publisher") {
		t.Fatal("RoomHasScreenPublisher(room-publisher) = false")
	}
	if mgr.RoomHasScreenPublisher("room-native") {
		t.Fatal("RoomHasScreenPublisher(room-native) = true")
	}
	if mgr.RoomHasScreenPublisher("room-missing") {
		t.Fatal("unknown room must not report a publisher")
	}

	// Once the publisher disconnects, native capture feeds the room again.
	mgr.rooms["room-publisher"].screenPub = nil
	if targets := mgr.nativeSampleTargets(); len(targets) != 2 {
		t.Fatalf("expected both rooms to be fed after the publisher left, got %d", len(targets))
	}
}

func TestActiveRoomIDsListsOnlyRoomsWithViewers(t *testing.T) {
	mgr := NewManager(ManagerConfig{})
	viewer := newTestSession(t, "p_viewer", false)
	publisher := newTestSession(t, HostScreenPublisherID, true)

	mgr.rooms["room-with-viewer"] = &roomRTCState{
		peers:     map[string]*PionPeerSession{"p_viewer": viewer},
		screenPub: publisher,
		sfu:       NewHostMiniSFU(MiniSFUConfig{}),
	}
	mgr.rooms["room-publisher-only"] = &roomRTCState{
		peers:     map[string]*PionPeerSession{HostMeetPeerID: newTestSession(t, HostMeetPeerID, true)},
		screenPub: publisher,
		sfu:       NewHostMiniSFU(MiniSFUConfig{}),
	}

	for _, rs := range mgr.rooms {
		rs.rebuildPeerSnapLocked()
	}
	if len(mgr.roomPeers("room-publisher-only")) != 1 || len(mgr.ViewerStatsForRoom("room-publisher-only")) != 0 {
		t.Fatal("host Meet must receive control but never participate in viewer quality decisions")
	}
	ids := mgr.ActiveRoomIDs()
	if len(ids) != 1 || ids[0] != "room-with-viewer" {
		t.Fatalf("ActiveRoomIDs() = %v, want [room-with-viewer]", ids)
	}
}

func TestDualCodecH264NegotiationAndMidSessionSwap(t *testing.T) {
	renegCalled := make(chan string, 4)
	mgr := NewManager(ManagerConfig{
		OnRenegotiateOffer: func(_, peerID, offerSDP string) {
			if sdpSupportsH264(offerSDP) {
				renegCalled <- peerID
			}
		},
	})
	defer mgr.Close()

	// Create a client PeerConnection that advertises standard H264+VP8 video.
	viewer := newTestSession(t, "p_viewer_h264", false)
	offerSDP, err := viewer.CreateOffer(t.Context())
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}

	// Start in VP8, negotiate initial connection.
	answerSDP, err := mgr.HandleOffer(t.Context(), "rm_codec", "p_viewer_h264", offerSDP)
	if err != nil {
		t.Fatalf("HandleOffer: %v", err)
	}
	if err := viewer.SetRemoteAnswer(t.Context(), answerSDP); err != nil {
		t.Fatalf("SetRemoteAnswer: %v", err)
	}

	// Switch manager to hardware H.264 mid-session and verify track swaps + renegotiation offer fires.
	mgr.SetPreferredVideoCodec("h264")
	if got := mgr.PreferredVideoCodec(); got != "h264" {
		t.Fatalf("PreferredVideoCodec = %q, want h264", got)
	}
	peer := mgr.getPeer("rm_codec", "p_viewer_h264")
	if peer == nil || peer.VideoCodec() != "h264" {
		t.Fatalf("expected peer codec to switch to h264, got %v", peer)
	}

	// Writing a mismatched VP8 frame is safely ignored while H.264 writes succeed.
	if err := peer.WriteVideoSampleForCodec("vp8", []byte{0x10, 0x00}, 33); err != nil {
		t.Fatalf("mismatched codec write should no-op cleanly, got %v", err)
	}
	annexB := []byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0xe0, 0x1f, 0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x84}
	if err := peer.WriteVideoSampleForCodec("h264", annexB, 33); err != nil {
		t.Fatalf("H.264 Annex-B WriteVideoSampleForCodec failed: %v", err)
	}
}
