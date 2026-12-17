package rtc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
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
				_ = clientA.WriteAudioSample([]byte{0xF8, 0xFF, 0xFE}, 20*time.Millisecond)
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

func TestStripForeignRTPExtensionsPreventsCrossBrowserIDCorruption(t *testing.T) {
	pkt := &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    106,
			SequenceNumber: 42,
			Timestamp:      90000,
			SSRC:           12345,
		},
		Payload: []byte{0x65, 0x88, 0x84},
	}
	if err := pkt.Header.SetExtension(3, []byte{0x01, 0x02}); err != nil {
		t.Fatalf("SetExtension(3): %v", err)
	}
	if err := pkt.Header.SetExtension(5, []byte{0xAA, 0xBB, 0xCC}); err != nil {
		t.Fatalf("SetExtension(5): %v", err)
	}

	stripForeignRTPExtensions(pkt)

	if pkt.Header.Extension || len(pkt.Header.Extensions) != 0 || pkt.Header.ExtensionProfile != 0 {
		t.Fatalf("expected foreign RTP extensions stripped, got ext=%v profile=%x count=%d",
			pkt.Header.Extension, pkt.Header.ExtensionProfile, len(pkt.Header.Extensions))
	}
	if len(pkt.Payload) != 3 || pkt.Header.SequenceNumber != 42 || pkt.Header.Timestamp != 90000 {
		t.Fatalf("payload or core RTP header unexpectedly altered: seq=%d ts=%d len=%d",
			pkt.Header.SequenceNumber, pkt.Header.Timestamp, len(pkt.Payload))
	}
}

func TestHostMiniSFUSimulcastPerSubscriberIsolation(t *testing.T) {
	now := time.Now()
	layerQ := &simulcastLayer{rid: SimulcastRIDLow, remoteSSRC: 1001, stopCh: make(chan struct{})}
	layerH := &simulcastLayer{rid: SimulcastRIDMid, remoteSSRC: 1002, stopCh: make(chan struct{})}
	layerF := &simulcastLayer{rid: SimulcastRIDHigh, remoteSSRC: 1003, stopCh: make(chan struct{})}

	tr := &publishedTrack{
		publisherID: "p_alice",
		trackID:     "p_alice-cam",
		kind:        webrtc.RTPCodecTypeVideo.String(),
		isSimulcast: true,
		stopCh:      make(chan struct{}),
		subscribers: make(map[*sfuPeerEntry]sfuSubscription),
		layers: map[string]*simulcastLayer{
			SimulcastRIDLow:  layerQ,
			SimulcastRIDMid:  layerH,
			SimulcastRIDHigh: layerF,
		},
		simSubs: make(map[*webrtc.RTPSender]*simulcastSubState),
	}

	fastSender := new(webrtc.RTPSender)
	midSender := new(webrtc.RTPSender)
	slowSender := new(webrtc.RTPSender)

	fastWriter := &simulcastWriter{}
	midWriter := &simulcastWriter{}
	slowWriter := &simulcastWriter{}

	tr.addSimulcastSubscriber(fastSender, fastWriter)
	tr.addSimulcastSubscriber(midSender, midWriter)
	tr.addSimulcastSubscriber(slowSender, slowWriter)

	// Fast viewer at 10 Mbps stays on "f"; mid viewer at 1 Mbps selects "h";
	// slow viewer on 400 kbps 3G drops onto "q".
	if got, _ := tr.noteSubscriberEstimateWithSwitch(fastSender, 10_000_000, now); got != 10_000_000 {
		t.Fatalf("fast viewer publisher target = %.0f, want 10000000", got)
	}
	if got, switched := tr.noteSubscriberEstimateWithSwitch(midSender, 1_000_000, now.Add(100*time.Millisecond)); got != 10_000_000 || switched != layerH {
		t.Fatalf("mid viewer target=%.0f switched=%v, want 10000000 & layerH", got, switched)
	}
	if got, switched := tr.noteSubscriberEstimateWithSwitch(slowSender, 400_000, now.Add(200*time.Millisecond)); got != 10_000_000 || switched != layerQ {
		t.Fatalf("slow viewer must NOT drag publisher below fast viewer: target=%.0f switched=%v", got, switched)
	}

	if tr.SubscriberLayer(fastSender) != SimulcastRIDHigh {
		t.Fatalf("fastSender layer = %q, want %q", tr.SubscriberLayer(fastSender), SimulcastRIDHigh)
	}
	if tr.SubscriberLayer(midSender) != SimulcastRIDMid {
		t.Fatalf("midSender layer = %q, want %q", tr.SubscriberLayer(midSender), SimulcastRIDMid)
	}
	if tr.SubscriberLayer(slowSender) != SimulcastRIDLow {
		t.Fatalf("slowSender layer = %q, want %q", tr.SubscriberLayer(slowSender), SimulcastRIDLow)
	}

	// Verify layer writer fan-out isolation: each layer only fans out to its assigned subscribers.
	if w := layerF.writers.Load(); w == nil || len(*w) != 1 || (*w)[0] != fastWriter {
		t.Fatalf("layerF writers mismatch: %+v", w)
	}
	if w := layerH.writers.Load(); w == nil || len(*w) != 1 || (*w)[0] != midWriter {
		t.Fatalf("layerH writers mismatch: %+v", w)
	}
	if w := layerQ.writers.Load(); w == nil || len(*w) != 1 || (*w)[0] != slowWriter {
		t.Fatalf("layerQ writers mismatch: %+v", w)
	}

	// Hysteresis: bouncing slow viewer to 580 kbps stays on "q" (upgrade threshold is 700 kbps).
	if _, switched := tr.noteSubscriberEstimateWithSwitch(slowSender, 580_000, now.Add(500*time.Millisecond)); switched != nil {
		t.Fatalf("expected hysteresis to prevent flap at 580 kbps, switched to %q", switched.rid)
	}
	// Crossing 800 kbps upgrades slow viewer cleanly to "h".
	if _, switched := tr.noteSubscriberEstimateWithSwitch(slowSender, 800_000, now.Add(800*time.Millisecond)); switched != layerH {
		t.Fatalf("expected upgrade to layerH at 800 kbps, got %v", switched)
	}

	// Detaching layerH rebalances midSender and slowSender without dropping the track.
	rem, needKey := tr.detachSimulcastLayer(layerH)
	if rem != 2 || len(needKey) == 0 {
		t.Fatalf("detachSimulcastLayer: rem=%d needKey=%d", rem, len(needKey))
	}
	if tr.SubscriberLayer(fastSender) != SimulcastRIDHigh {
		t.Fatalf("fastSender should remain on layerF, got %q", tr.SubscriberLayer(fastSender))
	}
	if got := tr.SubscriberLayer(slowSender); got != SimulcastRIDLow && got != SimulcastRIDHigh {
		t.Fatalf("slowSender should fall back to remaining layer, got %q", got)
	}

	// Verify RTP sequence & timestamp continuity across Simulcast layer switch.
	local, _, err := newScreenVideoTrack("vp8")
	if err != nil {
		t.Fatal(err)
	}
	q := newVideoQueue(local, "vp8", nil)
	defer q.close()
	sw := &simulcastWriter{queue: q}

	// Layer F sends seq 100, ts 90000 -> Layer Q starts at arbitrary seq 5000, ts 123456.
	pktF := &rtp.Packet{
		Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: 100, Timestamp: 90000, SSRC: 1003},
		Payload: []byte{0x10, 0x20, 0x30},
	}
	pktQ := &rtp.Packet{
		Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: 5000, Timestamp: 123456, SSRC: 1001},
		Payload: []byte{0x40, 0x50},
	}
	sw.push(1003, pktF)
	sw.push(1001, pktQ)
	if sw.lastOutSeq != 101 || sw.lastOutTS != 93000 {
		t.Fatalf("layer switch discontinuity: got seq=%d ts=%d, want seq=101 ts=93000", sw.lastOutSeq, sw.lastOutTS)
	}
	// Original pktQ must NEVER be mutated (shared across subscribers).
	if pktQ.Header.SequenceNumber != 5000 || pktQ.Header.Timestamp != 123456 {
		t.Fatalf("original RTP packet was mutated: seq=%d ts=%d", pktQ.Header.SequenceNumber, pktQ.Header.Timestamp)
	}
}

func TestHostMiniSFUSubscribeUsesDedicatedSendonlyTransceiver(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sfu := NewHostMiniSFU(MiniSFUConfig{MaxPeers: 6})
	defer func() { _ = sfu.Close() }()

	// Simulate p_host_meet: client already has an outbound video transceiver (e.g. local camera).
	hostPeer, err := NewPionPeerSession(PionPeerConfig{PeerID: HostMeetPeerID, PublisherOnly: true})
	if err != nil {
		t.Fatalf("hostPeer: %v", err)
	}
	defer func() { _ = hostPeer.Close() }()

	clientPeer, err := NewPionPeerSession(PionPeerConfig{PeerID: "client-meet", PublisherOnly: true})
	if err != nil {
		t.Fatalf("clientPeer: %v", err)
	}
	defer func() { _ = clientPeer.Close() }()

	localCam, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e034"},
		"cam-local", "meet-local",
	)
	if err != nil {
		t.Fatalf("localCam: %v", err)
	}
	if _, err := clientPeer.pc.AddTransceiverFromTrack(localCam, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
		t.Fatalf("AddTransceiverFromTrack localCam: %v", err)
	}
	if err := sfu.AddPeer(ctx, hostPeer); err != nil {
		t.Fatalf("sfu.AddPeer: %v", err)
	}
	offer, err := clientPeer.CreateOffer(ctx)
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	answer, err := hostPeer.SetRemoteOffer(ctx, offer)
	if err != nil {
		t.Fatalf("SetRemoteOffer: %v", err)
	}
	if err := clientPeer.SetRemoteAnswer(ctx, answer); err != nil {
		t.Fatalf("SetRemoteAnswer: %v", err)
	}

	// HostPeer now has a recvonly video transceiver for clientPeer's outbound camera.
	beforeCount := len(hostPeer.pc.GetTransceivers())
	if beforeCount == 0 {
		t.Fatal("expected at least 1 transceiver from client camera offer")
	}
	uplinkMid := hostPeer.pc.GetTransceivers()[0].Mid()

	// Subscribe hostPeer to a remote peer's camera track.
	remoteCam, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e034"},
		"p_guest-cam", "meet-p_guest",
	)
	if err != nil {
		t.Fatalf("remoteCam: %v", err)
	}
	pub := &publishedTrack{
		publisherID: "p_guest",
		trackID:     "p_guest-cam",
		kind:        webrtc.RTPCodecTypeVideo.String(),
		local:       remoteCam,
		stopCh:      make(chan struct{}),
		subscribers: make(map[*sfuPeerEntry]sfuSubscription),
	}
	sfu.mu.Lock()
	sfu.tracks["p_guest:p_guest-cam"] = pub
	entry := sfu.peers[HostMeetPeerID]
	sfu.mu.Unlock()

	if !sfu.subscribe(entry, pub) {
		t.Fatal("subscribe returned false")
	}

	transceivers := hostPeer.pc.GetTransceivers()
	if len(transceivers) != beforeCount+1 {
		t.Fatalf("expected dedicated new sendonly transceiver (count %d), got %d (reused uplink transceiver mid=%q!)",
			beforeCount+1, len(transceivers), uplinkMid)
	}
	added := transceivers[len(transceivers)-1]
	if added.Direction() != webrtc.RTPTransceiverDirectionSendonly {
		t.Fatalf("added transceiver direction = %v, want sendonly", added.Direction())
	}
	if added.Mid() == uplinkMid && uplinkMid != "" {
		t.Fatalf("SFU reused uplink camera mid %q instead of allocating a dedicated transceiver", uplinkMid)
	}
}

func TestHostMiniSFUReleaseSubscriberEstimateUnclampsREMB(t *testing.T) {
	now := time.Now()
	tr := &publishedTrack{
		publisherID: "p_host_meet",
		trackID:     "p_host_meet-cam",
		kind:        webrtc.RTPCodecTypeVideo.String(),
		remoteSSRC:  4242,
		stopCh:      make(chan struct{}),
		subscribers: make(map[*sfuPeerEntry]sfuSubscription),
	}
	sub1 := new(webrtc.RTPSender)
	sub2 := new(webrtc.RTPSender)

	// Sub1 dips to 450 kbps, sub2 is at 4 Mbps -> single-layer target is 450 kbps.
	if got := tr.noteSubscriberEstimate(sub1, 450_000, now); got != 450_000 {
		t.Fatalf("target with sub1 cap = %.0f, want 450000", got)
	}
	if got := tr.noteSubscriberEstimate(sub2, 4_000_000, now); got != 450_000 {
		t.Fatalf("target with sub1+sub2 = %.0f, want 450000", got)
	}
	// Releasing sub1 removes its stale low cap; sub2's 4 Mbps becomes effective.
	tr.releaseSubscriberEstimate(sub1, now.Add(500*time.Millisecond))
	tr.rembMu.Lock()
	target, hasTarget := tr.effectiveREMBTargetLocked(now.Add(500 * time.Millisecond))
	tr.rembMu.Unlock()
	if !hasTarget || target != 4_000_000 {
		t.Fatalf("after releasing sub1: target=%.0f hasTarget=%v, want 4000000/true", target, hasTarget)
	}
	// Releasing sub2 clears all caps so effective target falls back to release REMB.
	tr.releaseSubscriberEstimate(sub2, now.Add(time.Second))
	tr.rembMu.Lock()
	_, hasTarget = tr.effectiveREMBTargetLocked(now.Add(time.Second))
	tr.rembMu.Unlock()
	if hasTarget {
		t.Fatal("expected zero remaining subscriber caps after releasing sub2")
	}
}

func BenchmarkHostMiniSFUSimulcastLayerSwitch(b *testing.B) {
	now := time.Now()
	layers := map[string]*simulcastLayer{
		SimulcastRIDLow:  {rid: SimulcastRIDLow, remoteSSRC: 1001},
		SimulcastRIDMid:  {rid: SimulcastRIDMid, remoteSSRC: 1002},
		SimulcastRIDHigh: {rid: SimulcastRIDHigh, remoteSSRC: 1003},
	}
	b.ReportAllocs()
	b.ResetTimer()
	cur := SimulcastRIDHigh
	for i := 0; i < b.N; i++ {
		bw := float32(400_000)
		if i&1 == 0 {
			bw = 4_000_000
		}
		cur = selectSimulcastRID(layers, cur, bw)
	}
	_ = now
	_ = cur
}
