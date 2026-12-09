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
		peers:     map[string]*PionPeerSession{},
		screenPub: publisher,
		sfu:       NewHostMiniSFU(MiniSFUConfig{}),
	}

	ids := mgr.ActiveRoomIDs()
	if len(ids) != 1 || ids[0] != "room-with-viewer" {
		t.Fatalf("ActiveRoomIDs() = %v, want [room-with-viewer]", ids)
	}
}
