package rtc

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestReconnectIgnoresLateOfferAndCleanup(t *testing.T) {
	const room, id = "room", "viewer"
	var callbacks atomic.Int32
	m := NewManager(ManagerConfig{
		OnICECandidate: func(_, _, candidate string) {
			if candidate == "probe" {
				callbacks.Add(1)
			}
		},
		OnChannelOpen: func(_, _ string, label DataChannelLabel) {
			if label == "probe" {
				callbacks.Add(1)
			}
		},
		OnStateChange: func(_, _ string, _ webrtc.PeerConnectionState, stats QualityStats) {
			if stats.PeerID == "probe" {
				callbacks.Add(1)
			}
		},
	})
	defer m.Close()
	join := func() *PionPeerSession {
		t.Helper()
		offer, err := newTestSession(t, id, false).CreateOffer(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.HandleOffer(t.Context(), room, id, offer); err != nil {
			t.Fatal(err)
		}
		return m.getPeer(room, id)
	}
	old, live := join(), join()
	if old == live || old.videoOut.Load() != nil {
		t.Fatal("expected a new ICE session to replace the old writer")
	}
	writer := live.videoOut.Load()
	m.mu.Lock()
	rs := m.rooms[room]
	timer := time.AfterFunc(time.Hour, func() {})
	defer timer.Stop()
	rs.renegTimers[id] = timer
	m.mu.Unlock()

	m.removePeerIfCurrent(room, id, old)
	rs.sfu.removePeerIfCurrent(id, old)
	if err := rs.sfu.addPeerIfCurrent(old, func() bool { return m.getPeer(room, id) == old }); !errors.Is(err, ErrPeerNotFound) {
		t.Fatalf("stale SFU registration returned %v", err)
	}
	if m.getPeer(room, id) != live || writer == nil || live.videoOut.Load() != writer || writer.closed.Load() {
		t.Fatal("stale cleanup detached the replacement viewer")
	}
	m.mu.RLock()
	activeTimer := rs.renegTimers[id] == timer
	m.mu.RUnlock()
	rs.sfu.mu.RLock()
	entry := rs.sfu.peers[id]
	rs.sfu.mu.RUnlock()
	if !activeTimer || entry == nil || entry.session != live {
		t.Fatal("replacement lost its timer or SFU membership")
	}

	probe := func(p *PionPeerSession) {
		p.cfg.OnICECandidate(id, "probe")
		p.cfg.OnDataChannelOpen(id, "probe")
		p.cfg.OnStateChange(id, webrtc.PeerConnectionStateConnecting, QualityStats{PeerID: "probe"})
	}
	probe(old)
	if callbacks.Load() != 0 {
		t.Fatal("superseded session forwarded signaling callbacks")
	}
	probe(live)
	if callbacks.Load() != 3 {
		t.Fatal("replacement callbacks were suppressed")
	}
	m.RemovePeer(room, id)
	if m.getPeer(room, id) != nil || !writer.closed.Load() || rs.sfu.PeerCount() != 0 {
		t.Fatal("explicit removal did not release the current session")
	}
}

func TestReconnectIgnoresStaleScreenPublisherCleanup(t *testing.T) {
	m := NewManager(ManagerConfig{})
	defer m.Close()
	old := newTestSession(t, HostScreenPublisherID, true)
	live := newTestSession(t, HostScreenPublisherID, true)
	m.rooms["room"] = &roomRTCState{screenPub: live}
	m.removePeerIfCurrent("room", HostScreenPublisherID, old)
	if m.getPeer("room", HostScreenPublisherID) != live {
		t.Fatal("failed old publisher removed the current screen source")
	}
	m.removePeerIfCurrent("room", HostScreenPublisherID, live)
	if m.RoomHasScreenPublisher("room") {
		t.Fatal("failed active publisher remained registered")
	}
}

func TestOfferCollisionKeepsOutstandingHostOffer(t *testing.T) {
	host := newTestSession(t, "host", false)
	client := newTestSession(t, "client", false)
	offer, err := host.CreateOffer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.SetRemoteOffer(t.Context(), offer); !errors.Is(err, ErrOfferCollision) {
		t.Fatalf("collision returned %v", err)
	}
	if err := client.AddICECandidate(t.Context(), "candidate:malformed"); err != nil {
		t.Fatal(err)
	}
	answer, err := client.SetRemoteOffer(t.Context(), offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.SetRemoteAnswer(t.Context(), answer); err != nil {
		t.Fatal(err)
	}
	if host.pc.SignalingState() != webrtc.SignalingStateStable {
		t.Fatal("host did not return to stable")
	}
}
