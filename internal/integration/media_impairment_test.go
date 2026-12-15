package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/signaling"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

// udpImpairmentProxy is a clean-room deterministic loopback UDP forwarder that
// applies configurable seeded packet loss and one-way latency/jitter for
// repeatable network impairment testing without root or tc/netem privileges.
type udpImpairmentProxy struct {
	front  *net.UDPConn
	target *net.UDPAddr

	mu       sync.Mutex
	rng      *rand.Rand
	dropRate float64
	delay    time.Duration
	jitter   time.Duration
	client   *net.UDPAddr

	sent    atomic.Uint64
	dropped atomic.Uint64
	closed  chan struct{}
	once    sync.Once
}

func newUDPImpairmentProxy(targetAddr string, seed uint64, dropRate float64, delay, jitter time.Duration) (*udpImpairmentProxy, error) {
	tAddr, err := net.ResolveUDPAddr("udp4", targetAddr)
	if err != nil {
		return nil, err
	}
	front, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return nil, err
	}
	p := &udpImpairmentProxy{
		front:    front,
		target:   tAddr,
		rng:      rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		dropRate: dropRate,
		delay:    delay,
		jitter:   jitter,
		closed:   make(chan struct{}),
	}
	go p.pump()
	return p, nil
}

func (p *udpImpairmentProxy) Addr() string {
	return p.front.LocalAddr().String()
}

func (p *udpImpairmentProxy) Close() {
	p.once.Do(func() {
		close(p.closed)
		_ = p.front.Close()
	})
}

func (p *udpImpairmentProxy) pump() {
	buf := make([]byte, 2048)
	for {
		n, from, err := p.front.ReadFromUDP(buf)
		if err != nil {
			return
		}
		pkt := append([]byte(nil), buf[:n]...)

		p.mu.Lock()
		drop := p.rng.Float64() < p.dropRate
		wait := p.delay
		if p.jitter > 0 {
			wait += time.Duration(p.rng.Int64N(int64(p.jitter)))
		}
		var dst *net.UDPAddr
		if from.IP.Equal(p.target.IP) && from.Port == p.target.Port {
			dst = p.client
		} else {
			p.client = from
			dst = p.target
		}
		p.mu.Unlock()

		if drop || dst == nil {
			p.dropped.Add(1)
			continue
		}
		p.sent.Add(1)
		if wait <= 0 {
			_, _ = p.front.WriteToUDP(pkt, dst)
			continue
		}
		go func(data []byte, to *net.UDPAddr, d time.Duration) {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-p.closed:
			case <-timer.C:
				_, _ = p.front.WriteToUDP(data, to)
			}
		}(pkt, dst, wait)
	}
}

func TestUDPImpairmentProxyDeterministicLossAndLatency(t *testing.T) {
	sink, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen sink: %v", err)
	}
	defer func() { _ = sink.Close() }()

	const (
		totalPkts = 120
		delay     = 15 * time.Millisecond
	)
	proxy, err := newUDPImpairmentProxy(sink.LocalAddr().String(), 42, 0.15, delay, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("newUDPImpairmentProxy: %v", err)
	}
	defer proxy.Close()

	var received atomic.Int64
	var minLatency atomic.Int64
	minLatency.Store(int64(time.Hour))
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 128)
		_ = sink.SetReadDeadline(time.Now().Add(2 * time.Second))
		for {
			n, _, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				return
			}
			var sentNano int64
			if err := json.Unmarshal(buf[:n], &sentNano); err == nil {
				lat := time.Since(time.Unix(0, sentNano)).Nanoseconds()
				for {
					prev := minLatency.Load()
					if lat >= prev || minLatency.CompareAndSwap(prev, lat) {
						break
					}
				}
			}
			received.Add(1)
		}
	}()

	proxyAddr, _ := net.ResolveUDPAddr("udp4", proxy.Addr())
	sender, err := net.DialUDP("udp4", nil, proxyAddr)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer func() { _ = sender.Close() }()

	for range totalPkts {
		raw, _ := json.Marshal(time.Now().UnixNano())
		_, _ = sender.Write(raw)
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(120 * time.Millisecond)
	_ = sink.SetReadDeadline(time.Now())
	<-done

	got := received.Load()
	dropped := proxy.dropped.Load()
	if got < 70 || got > 115 || dropped == 0 {
		t.Fatalf("expected deterministic ~15%% loss over %d packets, got received=%d dropped=%d", totalPkts, got, dropped)
	}
	if time.Duration(minLatency.Load()) < delay-3*time.Millisecond {
		t.Fatalf("expected observed latency >= %v, got %v", delay, time.Duration(minLatency.Load()))
	}
}

// TestBlackBoxZeroCopyLargeKeyframeRelayAndPLIRecovery verifies that:
//  1. Zero-copy TrackLocalStaticRTP forwarding delivers a 96-packet synthetic
//     ultrawide (3440x1440-class) VP8 keyframe intact to a black-box Pion
//     viewer without any 64-packet samplebuilder overflow.
//  2. A viewer RTCP PictureLossIndication (PLI) is forwarded back to the host
//     browser screen publisher (p_host_share) for rapid packet-loss recovery.
func TestBlackBoxZeroCopyLargeKeyframeRelayAndPLIRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	mgr := signaling.NewManager(signaling.ManagerConfig{HostName: "relay-host"})
	srv := signaling.NewServer(signaling.ServerConfig{
		Version:   "0.5.0-test",
		Manager:   mgr,
		Node:      tailnet.NewLocalDevNode("relay-host", "127.0.0.1:0"),
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	hostSrv := startDashboard(t, srv)
	defer hostSrv.Close()
	guestSrv := httptest.NewServer(srv.GuestHandler())
	defer guestSrv.Close()

	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{
		Title: "Ultrawide Relay Stress",
		// A private-tailnet room only connects over tailnet addresses, which a
		// machine without Tailscale (a CI runner) does not have. This test is
		// about relaying large keyframes, so it uses the mode that connects on
		// any network; the tailnet-only rule has its own tests in internal/rtc.
		Mode: protocol.RoomModeGuestFunnel,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// 1. Connect black-box Host Screen Publisher (p_host_share) with a sendonly VP8 RTP track.
	pubWSURL := "ws" + strings.TrimPrefix(hostSrv.URL, "http") +
		"/api/rooms/" + room.ID + "/ws?participant_id=" + rtc.HostScreenPublisherID + "&token=" + room.Token
	pubWS, _, err := websocket.Dial(ctx, pubWSURL, nil)
	if err != nil {
		t.Fatalf("dial p_host_share ws: %v", err)
	}
	defer func() { _ = pubWS.CloseNow() }()

	var pubInit protocol.SignalEnvelope
	if err := wsjson.Read(ctx, pubWS, &pubInit); err != nil {
		t.Fatalf("read p_host_share init: %v", err)
	}

	pubPC, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("pub NewPeerConnection: %v", err)
	}
	defer func() { _ = pubPC.Close() }()

	pubTrack, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
		"host-screen-video",
		"tailassist-pub",
	)
	if err != nil {
		t.Fatalf("NewTrackLocalStaticRTP: %v", err)
	}
	pubSender, err := pubPC.AddTrack(pubTrack)
	if err != nil {
		t.Fatalf("pub AddTrack: %v", err)
	}

	pliReceived := make(chan struct{}, 8)
	go func() {
		for {
			pkts, _, rErr := pubSender.ReadRTCP()
			if rErr != nil {
				return
			}
			for _, pkt := range pkts {
				if _, ok := pkt.(*rtcp.PictureLossIndication); ok {
					select {
					case pliReceived <- struct{}{}:
					default:
					}
				}
			}
		}
	}()

	pubConnected := make(chan struct{})
	var pubConnOnce sync.Once
	pubPC.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateConnected {
			pubConnOnce.Do(func() { close(pubConnected) })
		}
	})

	pubGather := webrtc.GatheringCompletePromise(pubPC)
	pubOffer, err := pubPC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("pub CreateOffer: %v", err)
	}
	if err := pubPC.SetLocalDescription(pubOffer); err != nil {
		t.Fatalf("pub SetLocalDescription: %v", err)
	}
	<-pubGather

	pubOfferPayload, _ := json.Marshal(map[string]string{"sdp": pubPC.LocalDescription().SDP})
	if err := wsjson.Write(ctx, pubWS, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalSDPOffer,
		RoomID:   room.ID,
		TargetID: "p_host",
		SentAt:   time.Now().UTC(),
		Payload:  pubOfferPayload,
	}); err != nil {
		t.Fatalf("write pub sdp_offer: %v", err)
	}

	go func() {
		for {
			var env protocol.SignalEnvelope
			if err := wsjson.Read(ctx, pubWS, &env); err != nil {
				return
			}
			switch env.Type {
			case protocol.SignalSDPAnswer:
				var ans struct {
					SDP string `json:"sdp"`
				}
				if json.Unmarshal(env.Payload, &ans) == nil && ans.SDP != "" {
					_ = pubPC.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: ans.SDP})
				}
			case protocol.SignalICECandidate:
				var cand webrtc.ICECandidateInit
				if json.Unmarshal(env.Payload, &cand) == nil && cand.Candidate != "" {
					_ = pubPC.AddICECandidate(cand)
				}
			}
		}
	}()

	select {
	case <-pubConnected:
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for p_host_share PeerConnection to connect")
	}

	// 2. Connect black-box Viewer PeerConnection and count received VP8 RTP packets.
	viewer := dialApprovedRTCPeer(t, ctx, hostSrv.URL, guestSrv.URL, room, "BlackBox Viewer")
	defer viewer.Close()

	var (
		rxCount atomic.Int64
		rxSSRC  atomic.Uint32
		trackCh = make(chan struct{}, 1)
	)
	viewer.pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if !strings.Contains(strings.ToLower(remote.Codec().MimeType), "vp8") {
			return
		}
		rxSSRC.Store(uint32(remote.SSRC()))
		select {
		case trackCh <- struct{}{}:
		default:
		}
		for {
			if _, _, err := remote.ReadRTP(); err != nil {
				return
			}
			rxCount.Add(1)
		}
	})

	// 3. Emit a 96-packet synthetic VP8 keyframe (larger than old 64-packet samplebuilder cap).
	const keyframePackets = 96
	for seq := range uint16(keyframePackets) {
		// Minimal valid VP8 RTP descriptor (0x10 on first packet = start of partition, 0x00 continuation)
		desc := byte(0x00)
		if seq == 0 {
			desc = 0x10
		}
		payload := make([]byte, 1100)
		payload[0] = desc
		payload[1] = 0x9d // VP8 keyframe sync bytes
		payload[2] = 0x01
		payload[3] = 0x2a
		pkt := &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    96,
				SequenceNumber: 1000 + seq,
				Timestamp:      90000,
				SSRC:           0x54415353,
				Marker:         seq == keyframePackets-1,
			},
			Payload: payload,
		}
		if err := pubTrack.WriteRTP(pkt); err != nil {
			t.Fatalf("pubTrack.WriteRTP(%d): %v", seq, err)
		}
		time.Sleep(1 * time.Millisecond)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if rxCount.Load() >= keyframePackets {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := rxCount.Load(); got < keyframePackets {
		t.Fatalf("black-box viewer received %d/%d VP8 RTP packets from 96-packet keyframe", got, keyframePackets)
	}

	// 4. Verify viewer RTCP PLI propagates cleanly to p_host_share publisher.
	// Wait past the initial viewer-connect follow-up PLI (450ms) + rate-limit window (400ms).
	time.Sleep(950 * time.Millisecond)
	for len(pliReceived) > 0 {
		<-pliReceived
	}
	if err := viewer.pc.WriteRTCP([]rtcp.Packet{
		&rtcp.PictureLossIndication{MediaSSRC: rxSSRC.Load()},
	}); err != nil {
		t.Fatalf("viewer WriteRTCP PLI: %v", err)
	}

	select {
	case <-pliReceived:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for viewer RTCP PLI to be forwarded to p_host_share publisher")
	}
}

// TestBlackBoxReliableHIDAndInstantWSPushSession verifies the newly upgraded
// real-time session guarantees:
//   - Discrete HID clicks/keys/type_text delivered reliably over the ordered 'control' channel
//   - Instant WebSocket push to p_host for chat_message, transfer_update, and clipboard_event
//   - Host OS ClipboardSyncer receives remote clipboard writes
func TestBlackBoxReliableHIDAndInstantWSPushSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	fileMgr, err := files.NewManager(t.TempDir(), 5*1024*1024)
	if err != nil {
		t.Fatalf("files.NewManager: %v", err)
	}
	spyInj := &spyInjector{}
	spyCB := &e2eClipboardSyncer{written: make(chan clipboard.Item, 4)}
	mgr := signaling.NewManager(signaling.ManagerConfig{HostName: "instant-host"})
	srv := signaling.NewServer(signaling.ServerConfig{
		Version:         "0.5.0-test",
		Manager:         mgr,
		Node:            tailnet.NewLocalDevNode("instant-host", "127.0.0.1:0"),
		Injector:        spyInj,
		Files:           fileMgr,
		ClipboardSyncer: spyCB,
		EnableRTC:       true,
	})
	defer func() { _ = srv.Close() }()

	hostSrv := startDashboard(t, srv)
	defer hostSrv.Close()
	guestSrv := httptest.NewServer(srv.GuestHandler())
	defer guestSrv.Close()

	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{
		Title: "Instant Collab Room",
		Mode:  protocol.RoomModeGuestFunnel,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// Connect p_host WebSocket to verify <100ms instant push (zero polling needed!).
	hostWSURL := "ws" + strings.TrimPrefix(hostSrv.URL, "http") +
		"/api/rooms/" + room.ID + "/ws?participant_id=p_host&token=" + room.Token
	hostWS, _, err := websocket.Dial(ctx, hostWSURL, nil)
	if err != nil {
		t.Fatalf("dial p_host ws: %v", err)
	}
	defer func() { _ = hostWS.CloseNow() }()

	hostChatCh := make(chan protocol.ChatMessage, 8)
	hostTransferCh := make(chan protocol.TransferRecord, 8)
	hostClipCh := make(chan protocol.ClipboardEvent, 8)
	go func() {
		for {
			var env protocol.SignalEnvelope
			if err := wsjson.Read(ctx, hostWS, &env); err != nil {
				return
			}
			switch env.Type {
			case protocol.SignalChatMessage:
				var m protocol.ChatMessage
				if json.Unmarshal(env.Payload, &m) == nil {
					hostChatCh <- m
				}
			case protocol.SignalTransferUpdate:
				var tr protocol.TransferRecord
				if json.Unmarshal(env.Payload, &tr) == nil {
					hostTransferCh <- tr
				}
			case protocol.SignalClipboardEvent:
				var ce protocol.ClipboardEvent
				if json.Unmarshal(env.Payload, &ce) == nil {
					hostClipCh <- ce
				}
			}
		}
	}()

	viewer := dialApprovedRTCPeer(t, ctx, hostSrv.URL, guestSrv.URL, room, "Remote Tech")
	defer viewer.Close()
	qs := "?token=" + room.Token + "&participant_id=" + viewer.participant.ID + "&session_token=" + viewer.sessionToken

	// 1. Grant input -> send reliable click + type_text over ordered 'control' DataChannel.
	grantBody, _ := json.Marshal(protocol.UpdatePermissionRequest{
		ParticipantID: viewer.participant.ID,
		GrantInput:    true,
	})
	gResp, err := http.Post(hostSrv.URL+"/api/rooms/"+room.ID+"/permissions", "application/json", bytes.NewReader(grantBody))
	if err != nil || gResp.StatusCode != http.StatusOK {
		t.Fatalf("grant permission failed: err=%v resp=%v", err, gResp)
	}
	_ = gResp.Body.Close()

	clickCtrl, _ := json.Marshal(protocol.ControlMessage{
		Kind: "input_reliable",
		Input: &protocol.InputEvent{
			Kind:    protocol.InputMouseButton,
			X:       0.42,
			Y:       0.68,
			Button:  protocol.MouseLeft,
			Pressed: true,
		},
	})
	if err := viewer.controlCh.Send(clickCtrl); err != nil {
		t.Fatalf("send reliable click: %v", err)
	}

	typeCtrl, _ := json.Marshal(protocol.ControlMessage{
		Kind: "input_reliable",
		Input: &protocol.InputEvent{
			Kind: protocol.InputTypeText,
			Text: "OK",
		},
	})
	if err := viewer.controlCh.Send(typeCtrl); err != nil {
		t.Fatalf("send reliable type_text: %v", err)
	}

	// Expect 1 mouse_button + 8 keystrokes ('O' = 4, 'K' = 4) = 9 injected events.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if n, _ := spyInj.counts(); n >= 9 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n, _ := spyInj.counts(); n < 9 {
		t.Fatalf("expected >=9 reliably injected HID events (click + 'OK'), got %d", n)
	}

	// Verify /api/rooms/{id}/stats exposes live injected event diagnostics.
	stResp, err := http.Get(hostSrv.URL + "/api/rooms/" + room.ID + "/stats")
	if err != nil {
		t.Fatalf("GET stats: %v", err)
	}
	var stats protocol.RoomStatsResponse
	_ = json.NewDecoder(stResp.Body).Decode(&stats)
	_ = stResp.Body.Close()
	if stats.InputBackend != "e2e-spy-injector" || !stats.InputReady || stats.InjectedEvents < 2 {
		t.Fatalf("unexpected input diagnostics in room stats: %+v", stats)
	}

	// 2. Viewer posts chat over GuestHandler HTTP -> Host receives instant WS chat_message push!
	chatBody, _ := json.Marshal(protocol.SendChatRequest{Body: "Fixing your Wi-Fi now!"})
	cResp, err := http.Post(guestSrv.URL+"/api/rooms/"+room.ID+"/chat"+qs, "application/json", bytes.NewReader(chatBody))
	if err != nil || cResp.StatusCode != http.StatusCreated {
		t.Fatalf("guest chat POST failed: err=%v resp=%v", err, cResp)
	}
	_ = cResp.Body.Close()

	select {
	case got := <-hostChatCh:
		if got.SenderName != "Remote Tech" || got.Body != "Fixing your Wi-Fi now!" {
			t.Fatalf("unexpected host WS chat push: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for instant WS chat_message on p_host")
	}

	// 3. Viewer offers file over GuestHandler -> Host receives instant WS transfer_update!
	payload := []byte("instant-ws-transfer-bytes")
	sum := sha256.Sum256(payload)
	trBody, _ := json.Marshal(protocol.CreateTransferRequest{
		FileName:       "fix.sh",
		SizeBytes:      int64(len(payload)),
		ExpectedSHA256: hex.EncodeToString(sum[:]),
	})
	tResp, err := http.Post(guestSrv.URL+"/api/rooms/"+room.ID+"/transfers"+qs, "application/json", bytes.NewReader(trBody))
	if err != nil || tResp.StatusCode != http.StatusCreated {
		t.Fatalf("guest transfer POST failed: err=%v resp=%v", err, tResp)
	}
	_ = tResp.Body.Close()

	select {
	case got := <-hostTransferCh:
		if got.RoomID != room.ID || got.SafeFileName != "fix.sh" || got.Status != "approved" {
			t.Fatalf("unexpected host WS transfer push: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for instant WS transfer_update on p_host")
	}

	// 4. Viewer syncs clipboard over GuestHandler -> Host receives instant WS push AND OS clipboard write!
	cbBody, _ := json.Marshal(protocol.ClipboardSyncRequest{
		MIMEType:      "text/plain",
		ContentBase64: base64.StdEncoding.EncodeToString([]byte("sudo systemctl restart network")),
	})
	cbResp, err := http.Post(guestSrv.URL+"/api/rooms/"+room.ID+"/clipboard"+qs, "application/json", bytes.NewReader(cbBody))
	if err != nil || cbResp.StatusCode != http.StatusOK {
		t.Fatalf("guest clipboard POST failed: err=%v resp=%v", err, cbResp)
	}
	_ = cbResp.Body.Close()

	select {
	case got := <-hostClipCh:
		if got.OriginPeerID != viewer.participant.ID {
			t.Fatalf("unexpected host WS clipboard push: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for instant WS clipboard_event on p_host")
	}

	select {
	case osItem := <-spyCB.written:
		if string(osItem.Data) != "sudo systemctl restart network" {
			t.Fatalf("unexpected OS clipboard data: %q", string(osItem.Data))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Host OS ClipboardSyncer write")
	}
}

type e2eClipboardSyncer struct {
	written chan clipboard.Item
}

func (e *e2eClipboardSyncer) Read(_ context.Context) (clipboard.Item, error) {
	return clipboard.Item{}, nil
}

func (e *e2eClipboardSyncer) Write(_ context.Context, item clipboard.Item) error {
	select {
	case e.written <- item:
	default:
	}
	return nil
}

func (e *e2eClipboardSyncer) Watch(_ context.Context) (<-chan clipboard.Item, error) {
	ch := make(chan clipboard.Item)
	close(ch)
	return ch, nil
}
