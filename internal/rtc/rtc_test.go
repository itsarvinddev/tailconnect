package rtc

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

func TestDataChannelRouterDispatch(t *testing.T) {
	router := NewDataChannelRouter()

	var gotPeer string
	var gotPayload string
	if err := router.Register(ChannelChat, func(_ context.Context, _, peerID string, payload []byte) error {
		gotPeer = peerID
		gotPayload = string(payload)
		return nil
	}); err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	if err := router.Route(context.Background(), "room", "p_1", ChannelChat, []byte("hello")); err != nil {
		t.Fatalf("Route failed: %v", err)
	}
	if gotPeer != "p_1" || gotPayload != "hello" {
		t.Fatalf("unexpected dispatch: peer=%q payload=%q", gotPeer, gotPayload)
	}

	if err := router.Route(context.Background(), "room", "p_1", ChannelFiles, []byte("{}")); !errors.Is(err, ErrChannelUnhandled) {
		t.Fatalf("expected ErrChannelUnhandled, got %v", err)
	}
}

func TestSelectVideoProfileAdaptiveLadder(t *testing.T) {
	if got := SelectVideoProfile(QualityStats{RTTMillis: 12, BitrateKbps: 15000}); got.Name != "4k_60" {
		t.Fatalf("LAN stats expected 4k_60, got %+v", got)
	}
	if got := SelectVideoProfile(QualityStats{RTTMillis: 60, BitrateKbps: 6000}); got.Name != "1080p_30" {
		t.Fatalf("moderate WAN expected 1080p_30, got %+v", got)
	}
	// A measured estimate with room for 4K outweighs the round trip.
	if got := SelectVideoProfile(QualityStats{RTTMillis: 60, BitrateKbps: 30000}); got.Name != "4k_60" {
		t.Fatalf("fast WAN with a measured estimate expected 4k_60, got %+v", got)
	}
	// Without a measurement the round trip still stands in for one.
	if got := SelectVideoProfile(QualityStats{RTTMillis: 60}); got.Name != "1080p_30" {
		t.Fatalf("unmeasured WAN expected 1080p_30, got %+v", got)
	}
	if got := SelectVideoProfile(QualityStats{RTTMillis: 90, RelayedViaDERP: true}); got.Name != "720p_15" || !got.PrioritizeAudioAndInput {
		t.Fatalf("DERP relay expected 720p_15 + prioritize audio/input, got %+v", got)
	}
	if got := SelectVideoProfile(QualityStats{RTTMillis: 210, PacketLossRatio: 0.06, RelayedViaDERP: true}); got.Name != "static_clarity" {
		t.Fatalf("high-RTT DERP expected static_clarity, got %+v", got)
	}
}

func TestPionLoopbackNegotiationAndFiveDataChannels(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	hostRouter := NewDataChannelRouter()
	inputReceived := make(chan string, 1)
	inputContext := make(chan context.Context, 1)
	inputClosed := make(chan struct{}, 4)
	if err := hostRouter.Register(ChannelInput, func(ctx context.Context, roomID, peerID string, payload []byte) error {
		inputContext <- ctx
		inputReceived <- roomID + ":" + peerID + ":" + string(payload)
		return nil
	}); err != nil {
		t.Fatalf("register input handler: %v", err)
	}

	guestRouter := NewDataChannelRouter()
	controlReceived := make(chan string, 1)
	if err := guestRouter.Register(ChannelControl, func(_ context.Context, _, peerID string, payload []byte) error {
		controlReceived <- peerID + ":" + string(payload)
		return nil
	}); err != nil {
		t.Fatalf("register control handler: %v", err)
	}

	var (
		mu         sync.Mutex
		openedHost = make(map[DataChannelLabel]bool)
		allOpen    = make(chan struct{})
		closeOnce  sync.Once
		hostMgr    *Manager
		guestPeer  *PionPeerSession
	)

	hostMgr = NewManager(ManagerConfig{
		Router: hostRouter,
		OnChannelClose: func(_, _ string, label DataChannelLabel) {
			if label == ChannelInput {
				inputClosed <- struct{}{}
			}
		},
		OnICECandidate: func(_, _, candidateJSON string) {
			mu.Lock()
			gp := guestPeer
			mu.Unlock()
			if gp != nil {
				_ = gp.AddICECandidate(ctx, candidateJSON)
			}
		},
		OnChannelOpen: func(_, _ string, label DataChannelLabel) {
			mu.Lock()
			openedHost[label] = true
			if len(openedHost) == len(AllDataChannels) {
				closeOnce.Do(func() { close(allOpen) })
			}
			mu.Unlock()
		},
	})
	defer func() { _ = hostMgr.Close() }()

	var err error
	guestPeer, err = NewPionPeerSession(PionPeerConfig{
		PeerID: "p_guest_1",
		Router: guestRouter,
		OnICECandidate: func(peerID, candidateJSON string) {
			_ = hostMgr.HandleICECandidate(ctx, "rm_loopback", peerID, candidateJSON)
		},
	})
	if err != nil {
		t.Fatalf("NewPionPeerSession failed: %v", err)
	}
	defer func() { _ = guestPeer.Close() }()

	offerSDP, err := guestPeer.CreateOffer(ctx)
	if err != nil {
		t.Fatalf("CreateOffer failed: %v", err)
	}

	answerSDP, err := hostMgr.HandleOffer(ctx, "rm_loopback", "p_guest_1", offerSDP)
	if err != nil {
		t.Fatalf("HandleOffer failed: %v", err)
	}

	if err := guestPeer.SetRemoteAnswer(ctx, answerSDP); err != nil {
		t.Fatalf("SetRemoteAnswer failed: %v", err)
	}

	// Wait for all 5 labeled SCTP DataChannels to open on the host!
	select {
	case <-allOpen:
	case <-ctx.Done():
		mu.Lock()
		t.Fatalf("timed out waiting for 5 DataChannels to open; opened=%v", openedHost)
		mu.Unlock()
	}

	// Verify bidirectional SCTP messaging: guest -> host on "input" and host -> guest on "control".
	if err := guestPeer.SendData(ctx, ChannelInput, []byte(`{"kind":"mouse_move","x":0.5,"y":0.5}`)); err != nil {
		t.Fatalf("guest SendData(input) failed: %v", err)
	}
	select {
	case got := <-inputReceived:
		if got != `rm_loopback:p_guest_1:{"kind":"mouse_move","x":0.5,"y":0.5}` {
			t.Fatalf("unexpected host input payload: %q", got)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for input DataChannel message on host")
	}

	if err := hostMgr.SendToPeer(ctx, "rm_loopback", "p_guest_1", ChannelControl, []byte(`{"kind":"permission_update","input_granted":true}`)); err != nil {
		t.Fatalf("host SendToPeer(control) failed: %v", err)
	}
	select {
	case got := <-controlReceived:
		if got != `p_guest_1:{"kind":"permission_update","input_granted":true}` {
			t.Fatalf("unexpected guest control payload: %q", got)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for control DataChannel message on guest")
	}

	// Verify live stats & transport summary report connected P2P (non-relayed loopback).
	stats := hostMgr.StatsForRoom("rm_loopback")
	if len(stats) != 1 || stats[0].OpenChannels != len(AllDataChannels) || stats[0].RelayedViaDERP {
		t.Fatalf("unexpected host room stats: %+v", stats)
	}
	if stats[0].ICEState != webrtc.ICEConnectionStateConnected.String() &&
		stats[0].ICEState != webrtc.ICEConnectionStateCompleted.String() {
		// Poll briefly if DataChannels opened just ahead of ICE state callback.
		time.Sleep(50 * time.Millisecond)
		stats = hostMgr.StatsForRoom("rm_loopback")
	}
	if stats[0].QualityProfile == "" || stats[0].TargetFPS <= 0 {
		t.Fatalf("expected populated adaptive profile in stats: %+v", stats[0])
	}

	// A replaced channel may take an unbounded time to acknowledge the
	// SCTP reset. Stop any handlers before the replacement becomes usable.
	previous := <-inputContext
	host := hostMgr.getPeer("rm_loopback", "p_guest_1")
	replacement, err := host.pc.CreateDataChannel(string(ChannelInput), DataChannelOptions(ChannelInput))
	if err != nil {
		t.Fatal(err)
	}
	host.attachDataChannel(replacement)
	select {
	case <-inputClosed:
	default:
		t.Fatal("replacement did not notify the input owner")
	}
	if err := replacement.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-inputClosed:
	case <-ctx.Done():
		t.Fatal("channel loss did not notify the input owner")
	}
	if previous.Err() != context.Canceled {
		t.Fatal("replacing a data channel left its previous handler active")
	}
}

func TestHostScreenPublisherRelayToViewer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		hostMgr *Manager
		pubPC   *webrtc.PeerConnection
		viewPC  *webrtc.PeerConnection
	)
	hostMgr = NewManager(ManagerConfig{
		OnICECandidate: func(_ string, peerID, candJSON string) {
			var init webrtc.ICECandidateInit
			if json.Unmarshal([]byte(candJSON), &init) != nil {
				return
			}
			if peerID == HostScreenPublisherID && pubPC != nil {
				_ = pubPC.AddICECandidate(init)
			}
			if peerID == "p_viewer" && viewPC != nil {
				_ = viewPC.AddICECandidate(init)
			}
		},
	})
	defer func() { _ = hostMgr.Close() }()

	var err error
	// 1. Connect viewer PeerConnection (recvonly video).
	viewPC, err = webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("viewer NewPeerConnection: %v", err)
	}
	defer func() { _ = viewPC.Close() }()
	_, _ = viewPC.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	})
	viewPC.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			raw, _ := json.Marshal(c.ToJSON())
			_ = hostMgr.HandleICECandidate(ctx, "rm_share", "p_viewer", string(raw))
		}
	})
	receivedRTP := make(chan struct{}, 4)
	viewPC.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if tr.Kind() != webrtc.RTPCodecTypeVideo {
			return
		}
		go func() {
			if _, _, rErr := tr.ReadRTP(); rErr == nil {
				select {
				case receivedRTP <- struct{}{}:
				default:
				}
			}
		}()
	})

	vOffer, err := viewPC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("viewer CreateOffer: %v", err)
	}
	_ = viewPC.SetLocalDescription(vOffer)
	vAns, err := hostMgr.HandleOffer(ctx, "rm_share", "p_viewer", vOffer.SDP)
	if err != nil {
		t.Fatalf("HandleOffer viewer: %v", err)
	}
	_ = viewPC.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: vAns})

	// 2. Connect Host Browser Screen Publisher (p_host_share) publishing VP8 track.
	pubPC, err = webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("publisher NewPeerConnection: %v", err)
	}
	defer func() { _ = pubPC.Close() }()
	pubTrack, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8},
		"browser-screen",
		"host-display",
	)
	if err != nil {
		t.Fatalf("NewTrackLocalStaticSample: %v", err)
	}
	pubSender, err := pubPC.AddTrack(pubTrack)
	if err != nil {
		t.Fatalf("publisher AddTrack: %v", err)
	}
	go drainRTCP(pubSender)
	pubPC.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			raw, _ := json.Marshal(c.ToJSON())
			_ = hostMgr.HandleICECandidate(ctx, "rm_share", HostScreenPublisherID, string(raw))
		}
	})

	pOffer, err := pubPC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("publisher CreateOffer: %v", err)
	}
	_ = pubPC.SetLocalDescription(pOffer)
	pAns, err := hostMgr.HandleOffer(ctx, "rm_share", HostScreenPublisherID, pOffer.SDP)
	if err != nil {
		t.Fatalf("HandleOffer publisher: %v", err)
	}
	_ = pubPC.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: pAns})

	// 3. Stream synthetic VP8 keyframe samples from publisher -> verify viewer receives RTP!
	go func() {
		vp8Key := []byte{0x10, 0x00, 0x00, 0x9d, 0x01, 0x2a, 0x80, 0x02, 0xe0, 0x01}
		ticker := time.NewTicker(33 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = pubTrack.WriteSample(media.Sample{Data: vp8Key, Duration: 33 * time.Millisecond})
			}
		}
	}()

	select {
	case <-receivedRTP:
	case <-ctx.Done():
		t.Fatal("timed out waiting for viewer to receive relayed VP8 screen video from p_host_share")
	}
}

func TestPionSendDataUsesTextFraming(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var hostMgr *Manager
	var browserPC *webrtc.PeerConnection
	opened := make(chan struct{}, 1)

	hostMgr = NewManager(ManagerConfig{
		OnICECandidate: func(_, _, candJSON string) {
			var init webrtc.ICECandidateInit
			if json.Unmarshal([]byte(candJSON), &init) == nil && browserPC != nil {
				_ = browserPC.AddICECandidate(init)
			}
		},
		OnChannelOpen: func(_, _ string, label DataChannelLabel) {
			if label == ChannelControl {
				select {
				case opened <- struct{}{}:
				default:
				}
			}
		},
	})
	defer func() { _ = hostMgr.Close() }()

	var err error
	browserPC, err = webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("NewPeerConnection: %v", err)
	}
	defer func() { _ = browserPC.Close() }()

	browserPC.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			raw, _ := json.Marshal(c.ToJSON())
			_ = hostMgr.HandleICECandidate(ctx, "rm_text", "p_browser", string(raw))
		}
	})

	ctrlDC, err := browserPC.CreateDataChannel(string(ChannelControl), DataChannelOptions(ChannelControl))
	if err != nil {
		t.Fatalf("CreateDataChannel: %v", err)
	}
	gotMsg := make(chan webrtc.DataChannelMessage, 1)
	ctrlDC.OnMessage(func(msg webrtc.DataChannelMessage) {
		select {
		case gotMsg <- msg:
		default:
		}
	})

	offer, err := browserPC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	_ = browserPC.SetLocalDescription(offer)
	ans, err := hostMgr.HandleOffer(ctx, "rm_text", "p_browser", offer.SDP)
	if err != nil {
		t.Fatalf("HandleOffer: %v", err)
	}
	_ = browserPC.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: ans})

	select {
	case <-opened:
	case <-ctx.Done():
		t.Fatal("timed out waiting for control DataChannel open")
	}

	payload := []byte(`{"kind":"cursor_shape","cursor_shape":{"shape":"text"}}`)
	if err := hostMgr.SendToPeer(ctx, "rm_text", "p_browser", ChannelControl, payload); err != nil {
		t.Fatalf("SendToPeer(control): %v", err)
	}

	select {
	case msg := <-gotMsg:
		if !msg.IsString {
			t.Fatalf("expected SCTP text frame (IsString=true) so browser receives string event.data, got binary frame")
		}
		if string(msg.Data) != string(payload) {
			t.Fatalf("unexpected payload: got %q want %q", string(msg.Data), string(payload))
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for control DataChannel text frame")
	}
}

func TestPionNegotiatesH264Level52For120FPS(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hostMgr := NewManager(ManagerConfig{})
	defer func() { _ = hostMgr.Close() }()
	hostMgr.SetPreferredVideoCodec("h264")

	viewerPC, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("NewPeerConnection: %v", err)
	}
	defer func() { _ = viewerPC.Close() }()
	_, _ = viewerPC.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	})
	offer, err := viewerPC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	upgradedOfferSDP := strings.ReplaceAll(offer.SDP, "profile-level-id=42e01f", "profile-level-id=42e034")
	_ = viewerPC.SetLocalDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: upgradedOfferSDP})

	ansSDP, err := hostMgr.HandleOffer(ctx, "rm_120", "p_viewer", upgradedOfferSDP)
	if err != nil {
		t.Fatalf("HandleOffer: %v", err)
	}
	lowerAns := strings.ToLower(ansSDP)
	if !strings.Contains(lowerAns, "profile-level-id=42e034") {
		t.Fatalf("expected H.264 Level 5.2 (42e034) in host SDP answer for 120fps support, got:\n%s", ansSDP)
	}
}

func TestPionNegotiatesH265MainAndMain10HDR(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	makeViewerOffer := func(t *testing.T, withMain10 bool) (*webrtc.PeerConnection, string) {
		t.Helper()
		m := &webrtc.MediaEngine{}
		if err := m.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:    webrtc.MimeTypeH265,
				ClockRate:   90000,
				SDPFmtpLine: "level-id=156;profile-id=1;tier-flag=0;tx-mode=SRST",
			},
			PayloadType: 116,
		}, webrtc.RTPCodecTypeVideo); err != nil {
			t.Fatalf("RegisterCodec H265 Main: %v", err)
		}
		if withMain10 {
			if err := m.RegisterCodec(webrtc.RTPCodecParameters{
				RTPCodecCapability: webrtc.RTPCodecCapability{
					MimeType:    webrtc.MimeTypeH265,
					ClockRate:   90000,
					SDPFmtpLine: "level-id=156;profile-id=2;tier-flag=0;tx-mode=SRST",
				},
				PayloadType: 118,
			}, webrtc.RTPCodecTypeVideo); err != nil {
				t.Fatalf("RegisterCodec H265 Main10: %v", err)
			}
		}
		if err := m.RegisterDefaultCodecs(); err != nil {
			t.Fatalf("RegisterDefaultCodecs: %v", err)
		}
		api := webrtc.NewAPI(webrtc.WithMediaEngine(m))
		pc, err := api.NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatalf("NewPeerConnection: %v", err)
		}
		_, _ = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
			Direction: webrtc.RTPTransceiverDirectionRecvonly,
		})
		offer, err := pc.CreateOffer(nil)
		if err != nil {
			t.Fatalf("CreateOffer: %v", err)
		}
		_ = pc.SetLocalDescription(offer)
		return pc, offer.SDP
	}

	// 1. HEVC Main10 HDR negotiation
	hostHDR := NewManager(ManagerConfig{})
	defer func() { _ = hostHDR.Close() }()
	hostHDR.SetPreferredVideoCodec("h265_hdr")

	viewerHDR, offerHDR := makeViewerOffer(t, true)
	defer func() { _ = viewerHDR.Close() }()
	ansHDR, err := hostHDR.HandleOffer(ctx, "rm_hdr", "p_hdr", offerHDR)
	if err != nil {
		t.Fatalf("HandleOffer HDR: %v", err)
	}
	lowerHDR := strings.ToLower(ansHDR)
	if !strings.Contains(lowerHDR, "h265/90000") || !strings.Contains(lowerHDR, "profile-id=2") {
		t.Fatalf("expected H265 Main10 HDR (profile-id=2) in SDP answer, got:\n%s", ansHDR)
	}
	caps, hasViewers := hostHDR.CommonViewerCodecCaps()
	if !hasViewers || !caps.H265Main10 || !caps.H265 {
		t.Fatalf("expected CommonViewerCodecCaps to detect H265Main10+H265, got hasViewers=%v caps=%+v", hasViewers, caps)
	}

	// 2. Graceful fallback from h265_hdr to h265 Main when viewer only supports Main (profile-id=1)
	viewerMain, offerMain := makeViewerOffer(t, false)
	defer func() { _ = viewerMain.Close() }()
	ansMain, err := hostHDR.HandleOffer(ctx, "rm_hdr", "p_main_only", offerMain)
	if err != nil {
		t.Fatalf("HandleOffer Main fallback: %v", err)
	}
	if !strings.Contains(strings.ToLower(ansMain), "profile-id=1") {
		t.Fatalf("expected H265 Main (profile-id=1) fallback in SDP answer, got:\n%s", ansMain)
	}
	capsAfter, _ := hostHDR.CommonViewerCodecCaps()
	if capsAfter.H265Main10 || !capsAfter.H265 {
		t.Fatalf("expected intersection caps H265Main10=false H265=true, got %+v", capsAfter)
	}
}

func TestPionNegotiatesH264High640034(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hostMgr := NewManager(ManagerConfig{})
	defer func() { _ = hostMgr.Close() }()
	hostMgr.SetPreferredVideoCodec("h264")

	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640034",
		},
		PayloadType: 112,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatalf("RegisterCodec H264 High: %v", err)
	}
	if err := m.RegisterDefaultCodecs(); err != nil {
		t.Fatalf("RegisterDefaultCodecs: %v", err)
	}
	viewerPC, err := webrtc.NewAPI(webrtc.WithMediaEngine(m)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("NewPeerConnection: %v", err)
	}
	defer func() { _ = viewerPC.Close() }()
	_, _ = viewerPC.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	})
	offer, err := viewerPC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	_ = viewerPC.SetLocalDescription(offer)

	ansSDP, err := hostMgr.HandleOffer(ctx, "rm_high", "p_high", offer.SDP)
	if err != nil {
		t.Fatalf("HandleOffer High: %v", err)
	}
	if !strings.Contains(strings.ToLower(ansSDP), "profile-level-id=640034") {
		t.Fatalf("expected H.264 High Level 5.2 (640034) in answer, got:\n%s", ansSDP)
	}
}
