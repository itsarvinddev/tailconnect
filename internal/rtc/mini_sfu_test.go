package rtc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

func TestHostMiniSFUCapacityEnforcement(t *testing.T) {
	sfu := NewHostMiniSFU(MiniSFUConfig{MaxPeers: 3})
	defer func() { _ = sfu.Close() }()

	ctx := context.Background()
	var peers []*PionPeerSession
	for i := 0; i < 3; i++ {
		p, err := NewPionPeerSession(PionPeerConfig{PeerID: fmt.Sprintf("p_%d", i)})
		if err != nil {
			t.Fatalf("NewPionPeerSession: %v", err)
		}
		peers = append(peers, p)
		defer func(peer *PionPeerSession) { _ = peer.Close() }(p)

		if err := sfu.AddPeer(ctx, p); err != nil {
			t.Fatalf("AddPeer(%d) failed: %v", i, err)
		}
	}
	if sfu.PeerCount() != 3 {
		t.Fatalf("PeerCount = %d, want 3", sfu.PeerCount())
	}

	extra, err := NewPionPeerSession(PionPeerConfig{PeerID: "p_overflow"})
	if err != nil {
		t.Fatalf("NewPionPeerSession extra: %v", err)
	}
	defer func() { _ = extra.Close() }()

	if err := sfu.AddPeer(ctx, extra); !errors.Is(err, ErrMeetRoomFull) {
		t.Fatalf("expected ErrMeetRoomFull, got %v", err)
	}

	if err := sfu.RemovePeer("p_1"); err != nil {
		t.Fatalf("RemovePeer failed: %v", err)
	}
	if sfu.PeerCount() != 2 {
		t.Fatalf("PeerCount after remove = %d, want 2", sfu.PeerCount())
	}
}

func TestHostMiniSFUThreePeerRTPForwarding(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Create Host Mini-SFU.
	renegotiateCh := make(chan string, 8)
	sfu := NewHostMiniSFU(MiniSFUConfig{
		MaxPeers: 6,
		OnPeerNeedsOffer: func(peerID string) {
			select {
			case renegotiateCh <- peerID:
			default:
			}
		},
	})
	defer func() { _ = sfu.Close() }()

	// Helper to wire a client PionPeerSession <-> host-side PionPeerSession.
	connectPair := func(peerID string, onClientTrack func(track *webrtc.TrackRemote)) (*PionPeerSession, *PionPeerSession) {
		var hostPeer, clientPeer *PionPeerSession
		var mu sync.Mutex
		var err error

		hostPeer, err = NewPionPeerSession(PionPeerConfig{
			PeerID: peerID,
			OnICECandidate: func(_, cand string) {
				mu.Lock()
				cp := clientPeer
				mu.Unlock()
				if cp != nil {
					_ = cp.AddICECandidate(ctx, cand)
				}
			},
		})
		if err != nil {
			t.Fatalf("host peer %s: %v", peerID, err)
		}

		clientPeer, err = NewPionPeerSession(PionPeerConfig{
			PeerID: peerID + "-client",
			OnICECandidate: func(_, cand string) {
				_ = hostPeer.AddICECandidate(ctx, cand)
			},
			OnTrack: func(_ string, track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
				if onClientTrack != nil {
					onClientTrack(track)
				}
			},
		})
		if err != nil {
			t.Fatalf("client peer %s: %v", peerID, err)
		}

		if err := sfu.AddPeer(ctx, hostPeer); err != nil {
			t.Fatalf("sfu.AddPeer(%s): %v", peerID, err)
		}

		offer, err := clientPeer.CreateOffer(ctx)
		if err != nil {
			t.Fatalf("client %s CreateOffer: %v", peerID, err)
		}
		answer, err := hostPeer.SetRemoteOffer(ctx, offer)
		if err != nil {
			t.Fatalf("host %s SetRemoteOffer: %v", peerID, err)
		}
		if err := clientPeer.SetRemoteAnswer(ctx, answer); err != nil {
			t.Fatalf("client %s SetRemoteAnswer: %v", peerID, err)
		}
		return hostPeer, clientPeer
	}

	hostA, clientA := connectPair("peerA", nil)
	defer func() { _ = hostA.Close(); _ = clientA.Close() }()

	forwardedToB := make(chan struct{}, 1)
	hostB, clientB := connectPair("peerB", func(track *webrtc.TrackRemote) {
		if track.Kind() == webrtc.RTPCodecTypeAudio {
			if _, _, err := track.ReadRTP(); err == nil {
				select {
				case forwardedToB <- struct{}{}:
				default:
				}
			}
		}
	})
	defer func() { _ = hostB.Close(); _ = clientB.Close() }()

	// Client A continuously sends small Opus packets on its audio track so HostMiniSFU
	// sees the remote track and triggers renegotiation on Peer B.
	stopPub := make(chan struct{})
	defer close(stopPub)
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopPub:
				return
			case <-ticker.C:
				_ = clientA.audioTrack.WriteSample(media.Sample{
					Data:     []byte{0xF8, 0xFF, 0xFE},
					Duration: 20 * time.Millisecond,
				})
			}
		}
	}()

	// Wait for Mini-SFU to notify that peerB needs renegotiation for peerA's forwarded track.
	select {
	case pid := <-renegotiateCh:
		if pid != "peerB" {
			// Drain until peerB
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for Mini-SFU renegotiation notification")
	}

	// Perform host-initiated renegotiation on peerB so clientB receives the forwarded track!
	reOffer, err := hostB.pc.CreateOffer(nil)
	if err != nil {
		t.Fatalf("hostB renegotiate offer: %v", err)
	}
	if err := hostB.pc.SetLocalDescription(reOffer); err != nil {
		t.Fatalf("hostB SetLocalDescription: %v", err)
	}
	reAnswer, err := clientB.SetRemoteOffer(ctx, reOffer.SDP)
	if err != nil {
		t.Fatalf("clientB SetRemoteOffer: %v", err)
	}
	if err := hostB.SetRemoteAnswer(ctx, reAnswer); err != nil {
		t.Fatalf("hostB SetRemoteAnswer: %v", err)
	}

	select {
	case <-forwardedToB:
	case <-ctx.Done():
		t.Fatal("timed out waiting for Mini-SFU forwarded RTP packet on peerB")
	}

	stats := sfu.Stats()
	if stats.PeerCount != 2 || stats.ForwardedPackets == 0 {
		t.Fatalf("unexpected Mini-SFU stats: %+v", stats)
	}
}
