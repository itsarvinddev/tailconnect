package rtc

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// TestHostMiniSFUSimulcastEndToEndLivePionMultiRID verifies real DTLS/SRTP
// Simulcast delivery across Pion PeerConnections: one publisher sends two
// distinct spatial RIDs ("q" and "f") with real SDES rtp-stream-id header
// extensions, HostMiniSFU groups them into a single logical track (so each
// subscriber receives exactly 1 video track), and routes "f" packets to the
// fast subscriber while routing "q" packets to the slow subscriber.
func TestHostMiniSFUSimulcastEndToEndLivePionMultiRID(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	renegotiateCh := make(chan string, 16)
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

	// Build a Simulcast-capable publisher PeerConnection using the same MediaEngine
	// (which registers SDES mid + rtp-stream-id extensions).
	pubAPI, err := newPionAPI(false, nil)
	if err != nil {
		t.Fatalf("newPionAPI: %v", err)
	}
	pubPC, err := pubAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("pubPC: %v", err)
	}
	defer func() { _ = pubPC.Close() }()

	vp8Cap := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000}
	trackQ, err := webrtc.NewTrackLocalStaticRTP(vp8Cap, "cam-sim", "meet-cam", webrtc.WithRTPStreamID(SimulcastRIDLow))
	if err != nil {
		t.Fatalf("NewTrackLocalStaticRTP(q): %v", err)
	}
	trackF, err := webrtc.NewTrackLocalStaticRTP(vp8Cap, "cam-sim", "meet-cam", webrtc.WithRTPStreamID(SimulcastRIDHigh))
	if err != nil {
		t.Fatalf("NewTrackLocalStaticRTP(f): %v", err)
	}
	senderQ, err := pubPC.AddTrack(trackQ)
	if err != nil {
		t.Fatalf("AddTrack(q): %v", err)
	}
	if err := senderQ.AddEncoding(trackF); err != nil {
		t.Fatalf("AddEncoding(f): %v", err)
	}

	// Host-side peer for the publisher.
	hostPub, err := NewPionPeerSession(PionPeerConfig{
		PeerID: "pubA",
		OnICECandidate: func(_, cand string) {
			_ = pubPC.AddICECandidate(webrtc.ICECandidateInit{Candidate: cand})
		},
	})
	if err != nil {
		t.Fatalf("hostPub: %v", err)
	}
	defer func() { _ = hostPub.Close() }()
	pubPC.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			_ = hostPub.AddICECandidate(ctx, c.ToJSON().Candidate)
		}
	})
	if err := sfu.AddPeer(ctx, hostPub); err != nil {
		t.Fatalf("sfu.AddPeer(pubA): %v", err)
	}

	pubOffer, err := pubPC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("pubPC.CreateOffer: %v", err)
	}
	if !strings.Contains(pubOffer.SDP, "a=simulcast:send") {
		t.Fatalf("expected publisher offer SDP to advertise a=simulcast:send, got:\n%s", pubOffer.SDP)
	}
	if err := pubPC.SetLocalDescription(pubOffer); err != nil {
		t.Fatalf("pubPC.SetLocalDescription: %v", err)
	}
	pubAnswer, err := hostPub.SetRemoteOffer(ctx, pubOffer.SDP)
	if err != nil {
		t.Fatalf("hostPub.SetRemoteOffer: %v", err)
	}
	if err := pubPC.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: pubAnswer}); err != nil {
		t.Fatalf("pubPC.SetRemoteDescription: %v", err)
	}

	// Connect two subscribers (fastViewer and slowViewer).
	connectViewer := func(peerID string) (*PionPeerSession, *PionPeerSession, *atomic.Int32, chan byte) {
		var hostPeer, cliPeer *PionPeerSession
		var mu sync.Mutex
		var trackCount atomic.Int32
		markers := make(chan byte, 64)

		hostPeer, err = NewPionPeerSession(PionPeerConfig{
			PeerID: peerID,
			OnICECandidate: func(_, cand string) {
				mu.Lock()
				cp := cliPeer
				mu.Unlock()
				if cp != nil {
					_ = cp.AddICECandidate(ctx, cand)
				}
			},
		})
		if err != nil {
			t.Fatalf("host %s: %v", peerID, err)
		}
		cliPeer, err = NewPionPeerSession(PionPeerConfig{
			PeerID: peerID + "-cli",
			OnICECandidate: func(_, cand string) {
				_ = hostPeer.AddICECandidate(ctx, cand)
			},
			OnTrack: func(_ string, remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
				if remote.Kind() != webrtc.RTPCodecTypeVideo {
					return
				}
				trackCount.Add(1)
				go func() {
					for {
						pkt, _, rErr := remote.ReadRTP()
						if rErr != nil {
							return
						}
						if len(pkt.Payload) > 1 {
							select {
							case markers <- pkt.Payload[len(pkt.Payload)-1]:
							default:
							}
						}
					}
				}()
			},
		})
		if err != nil {
			t.Fatalf("cli %s: %v", peerID, err)
		}
		if err := sfu.AddPeer(ctx, hostPeer); err != nil {
			t.Fatalf("sfu.AddPeer(%s): %v", peerID, err)
		}
		offer, err := cliPeer.CreateOffer(ctx)
		if err != nil {
			t.Fatalf("cli %s CreateOffer: %v", peerID, err)
		}
		ans, err := hostPeer.SetRemoteOffer(ctx, offer)
		if err != nil {
			t.Fatalf("host %s SetRemoteOffer: %v", peerID, err)
		}
		if err := cliPeer.SetRemoteAnswer(ctx, ans); err != nil {
			t.Fatalf("cli %s SetRemoteAnswer: %v", peerID, err)
		}
		return hostPeer, cliPeer, &trackCount, markers
	}

	hostFast, cliFast, fastTracks, fastMarkers := connectViewer("fastViewer")
	defer func() { _ = hostFast.Close(); _ = cliFast.Close() }()
	hostSlow, cliSlow, slowTracks, slowMarkers := connectViewer("slowViewer")
	defer func() { _ = hostSlow.Close(); _ = cliSlow.Close() }()

	// Look up the negotiated SDES mid and rtp-stream-id header extension IDs so
	// our test publisher stamps real RFC 8852 Simulcast RTP extensions just like Chrome/Safari.
	var midExtID, ridExtID uint8
	for _, ext := range senderQ.GetParameters().HeaderExtensions {
		switch ext.URI {
		case "urn:ietf:params:rtp-hdrext:sdes:mid":
			midExtID = uint8(ext.ID)
		case "urn:ietf:params:rtp-hdrext:sdes:rtp-stream-id":
			ridExtID = uint8(ext.ID)
		}
	}
	var pubMid string
	for _, tr := range pubPC.GetTransceivers() {
		if tr.Sender() == senderQ {
			pubMid = tr.Mid()
			break
		}
	}
	if ridExtID == 0 {
		t.Fatalf("expected negotiated rtp-stream-id header extension in sender params: %+v", senderQ.GetParameters().HeaderExtensions)
	}

	// Stream distinctive VP8 RTP packets on both Simulcast layers ("q" ends in 0x11, "f" ends in 0xFF).
	stopPub := make(chan struct{})
	defer close(stopPub)
	go func() {
		var seqQ uint16 = 100
		var seqF uint16 = 2000
		var ts uint32 = 90000
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopPub:
				return
			case <-ticker.C:
				seqQ++
				seqF++
				ts += 3000
				pQ := &rtp.Packet{
					Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: seqQ, Timestamp: ts, Marker: true},
					Payload: []byte{0x10, 0x00, 0x00, 0x11},
				}
				_ = pQ.Header.SetExtension(ridExtID, []byte(SimulcastRIDLow))
				if midExtID != 0 && pubMid != "" {
					_ = pQ.Header.SetExtension(midExtID, []byte(pubMid))
				}
				_ = trackQ.WriteRTP(pQ)

				pF := &rtp.Packet{
					Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: seqF, Timestamp: ts, Marker: true},
					Payload: []byte{0x10, 0x00, 0x00, 0xFF},
				}
				_ = pF.Header.SetExtension(ridExtID, []byte(SimulcastRIDHigh))
				if midExtID != 0 && pubMid != "" {
					_ = pF.Header.SetExtension(midExtID, []byte(pubMid))
				}
				_ = trackF.WriteRTP(pF)
			}
		}
	}()

	// Wait for HostMiniSFU to receive BOTH Simulcast RIDs ("q" and "f") under ONE track.
	renegotiated := map[string]bool{}
	renegotiate := func(peerID string) {
		if renegotiated[peerID] {
			return
		}
		var hPeer, cPeer *PionPeerSession
		switch peerID {
		case "fastViewer":
			hPeer, cPeer = hostFast, cliFast
		case "slowViewer":
			hPeer, cPeer = hostSlow, cliSlow
		default:
			return
		}
		reOffer, rErr := hPeer.pc.CreateOffer(nil)
		if rErr != nil {
			t.Errorf("renegotiate %s offer: %v", peerID, rErr)
			return
		}
		if rErr = hPeer.pc.SetLocalDescription(reOffer); rErr != nil {
			t.Errorf("renegotiate %s SetLocal: %v", peerID, rErr)
			return
		}
		reAns, rErr := cPeer.SetRemoteOffer(ctx, reOffer.SDP)
		if rErr != nil {
			t.Errorf("renegotiate %s SetRemoteOffer: %v", peerID, rErr)
			return
		}
		if rErr = hPeer.SetRemoteAnswer(ctx, reAns); rErr != nil {
			t.Errorf("renegotiate %s SetRemoteAnswer: %v", peerID, rErr)
			return
		}
		renegotiated[peerID] = true
	}

	deadline := time.Now().Add(12 * time.Second)
	bothLayersUp := false
	for time.Now().Before(deadline) {
		select {
		case pid := <-renegotiateCh:
			renegotiate(pid)
		case <-time.After(30 * time.Millisecond):
		}
		sfu.mu.RLock()
		if len(sfu.tracks) == 1 {
			for _, tr := range sfu.tracks {
				tr.rembMu.Lock()
				nLayers := len(tr.layers)
				tr.rembMu.Unlock()
				if tr.isSimulcast && nLayers == 2 && renegotiated["fastViewer"] && renegotiated["slowViewer"] {
					bothLayersUp = true
				}
			}
		}
		sfu.mu.RUnlock()
		if bothLayersUp {
			break
		}
	}
	if !bothLayersUp {
		t.Fatalf("expected 1 Simulcast publishedTrack with 2 live RID layers, stats=%+v renegotiated=%v", sfu.Stats(), renegotiated)
	}

	if !sfu.HasSimulcastPublisher("pubA") {
		t.Fatal("expected HasSimulcastPublisher(pubA) == true")
	}

	// Simulate fastViewer at 8 Mbps (stays on "f") and slowViewer at 350 kbps (switches to "q").
	sfu.mu.RLock()
	var simTrack *publishedTrack
	for _, tr := range sfu.tracks {
		simTrack = tr
	}
	fastSub := simTrack.subscribers[sfu.peers["fastViewer"]]
	slowSub := simTrack.subscribers[sfu.peers["slowViewer"]]
	sfu.mu.RUnlock()

	now := time.Now()
	simTrack.noteSubscriberEstimate(fastSub.sender, 8_000_000, now)
	simTrack.noteSubscriberEstimate(slowSub.sender, 350_000, now)

	// Drain any pre-switch packets and verify fastViewer receives 0xFF ("f") while slowViewer receives 0x11 ("q").
	waitForMarker := func(ch <-chan byte, want byte, label string) error {
		timer := time.NewTimer(6 * time.Second)
		defer timer.Stop()
		for {
			select {
			case m := <-ch:
				if m == want {
					return nil
				}
			case <-timer.C:
				return fmt.Errorf("%s never received marker 0x%02x", label, want)
			}
		}
	}
	if err := waitForMarker(fastMarkers, 0xFF, "fastViewer(f)"); err != nil {
		t.Fatal(err)
	}
	if err := waitForMarker(slowMarkers, 0x11, "slowViewer(q)"); err != nil {
		t.Fatal(err)
	}

	// Each subscriber MUST have received ONLY 1 video track (not 2 duplicate Simulcast tiles).
	if got := fastTracks.Load(); got != 1 {
		t.Fatalf("fastViewer video track count = %d, want 1", got)
	}
	if got := slowTracks.Load(); got != 1 {
		t.Fatalf("slowViewer video track count = %d, want 1", got)
	}
}
