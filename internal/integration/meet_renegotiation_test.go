package integration_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/signaling"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

type meetPeerHarness struct {
	id         string
	ws         *websocket.Conn
	pc         *webrtc.PeerConnection
	chatCh     *webrtc.DataChannel
	chatMsgs   chan protocol.ChatMessage
	meetVideo  atomic.Int64
	meetAudio  atomic.Int64
	meetStream sync.Map // streamID -> struct{}
	sigMu      sync.Mutex
}

func (m *meetPeerHarness) Close() {
	if m.pc != nil {
		_ = m.pc.Close()
	}
	if m.ws != nil {
		_ = m.ws.CloseNow()
	}
}

func dialMeetPeer(
	t *testing.T,
	ctx context.Context,
	wsURL string,
	roomID string,
	peerID string,
	recvScreen bool,
) *meetPeerHarness {
	t.Helper()

	wsConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial %s: %v", peerID, err)
	}
	var initEnv protocol.SignalEnvelope
	if err := wsjson.Read(ctx, wsConn, &initEnv); err != nil {
		t.Fatalf("read initial ws envelope %s: %v", peerID, err)
	}

	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("NewPeerConnection %s: %v", peerID, err)
	}
	if recvScreen {
		if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
			Direction: webrtc.RTPTransceiverDirectionRecvonly,
		}); err != nil {
			t.Fatalf("AddTransceiver video %s: %v", peerID, err)
		}
		if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{
			Direction: webrtc.RTPTransceiverDirectionRecvonly,
		}); err != nil {
			t.Fatalf("AddTransceiver audio %s: %v", peerID, err)
		}
	}

	h := &meetPeerHarness{
		id:       peerID,
		ws:       wsConn,
		pc:       pc,
		chatMsgs: make(chan protocol.ChatMessage, 8),
	}

	pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		sid := remote.StreamID()
		if !strings.HasPrefix(sid, "meet-") {
			return
		}
		h.meetStream.Store(sid, struct{}{})
		for {
			if _, _, err := remote.ReadRTP(); err != nil {
				return
			}
			if remote.Kind() == webrtc.RTPCodecTypeVideo {
				h.meetVideo.Add(1)
			} else {
				h.meetAudio.Add(1)
			}
		}
	})

	chatOpen := make(chan struct{})
	var chatOpenOnce sync.Once
	dc, err := pc.CreateDataChannel("chat", nil)
	if err != nil {
		t.Fatalf("CreateDataChannel chat %s: %v", peerID, err)
	}
	h.chatCh = dc
	dc.OnOpen(func() { chatOpenOnce.Do(func() { close(chatOpen) }) })
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		var cm protocol.ChatMessage
		if json.Unmarshal(msg.Data, &cm) == nil {
			select {
			case h.chatMsgs <- cm:
			default:
			}
		}
	})

	gather := webrtc.GatheringCompletePromise(pc)
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer %s: %v", peerID, err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatalf("SetLocalDescription %s: %v", peerID, err)
	}
	<-gather

	offerBytes, _ := json.Marshal(map[string]string{"sdp": pc.LocalDescription().SDP})
	if err := wsjson.Write(ctx, wsConn, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalSDPOffer,
		RoomID:   roomID,
		TargetID: "p_host",
		SentAt:   time.Now().UTC(),
		Payload:  offerBytes,
	}); err != nil {
		t.Fatalf("write initial sdp_offer %s: %v", peerID, err)
	}

	// Background signaling reader handling initial answer, trickle ICE, AND
	// host-initiated Mini-SFU renegotiation offers (sdp_offer -> sdp_answer).
	go func() {
		for {
			var env protocol.SignalEnvelope
			if err := wsjson.Read(ctx, wsConn, &env); err != nil {
				return
			}
			switch env.Type {
			case protocol.SignalSDPAnswer:
				var ans struct {
					SDP string `json:"sdp"`
				}
				if json.Unmarshal(env.Payload, &ans) == nil && ans.SDP != "" {
					h.sigMu.Lock()
					if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: ans.SDP}); err != nil {
						t.Logf("%s SetRemoteDescription(answer) err: %v", peerID, err)
					}
					h.sigMu.Unlock()
				}
			case protocol.SignalSDPOffer:
				var off struct {
					SDP string `json:"sdp"`
				}
				if json.Unmarshal(env.Payload, &off) == nil && off.SDP != "" {
					h.sigMu.Lock()
					if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: off.SDP}); err != nil {
						t.Logf("%s SetRemoteDescription(offer) err: %v", peerID, err)
					} else if ans, aErr := pc.CreateAnswer(nil); aErr != nil {
						t.Logf("%s CreateAnswer err: %v", peerID, aErr)
					} else if lErr := pc.SetLocalDescription(ans); lErr != nil {
						t.Logf("%s SetLocalDescription(answer) err: %v", peerID, lErr)
					} else {
						ansBytes, _ := json.Marshal(map[string]string{"sdp": ans.SDP})
						_ = wsjson.Write(ctx, wsConn, protocol.SignalEnvelope{
							Version:  protocol.Version,
							Type:     protocol.SignalSDPAnswer,
							RoomID:   roomID,
							TargetID: "p_host",
							SentAt:   time.Now().UTC(),
							Payload:  ansBytes,
						})
					}
					h.sigMu.Unlock()
				}
			case protocol.SignalError:
				t.Logf("%s received SignalError: %s", peerID, string(env.Payload))
			case protocol.SignalICECandidate:
				var cand webrtc.ICECandidateInit
				if json.Unmarshal(env.Payload, &cand) == nil && cand.Candidate != "" {
					_ = pc.AddICECandidate(cand)
				}
			}
		}
	}()

	select {
	case <-chatOpen:
	case <-time.After(8 * time.Second):
		t.Fatalf("timed out waiting for peer %s DataChannel to open", peerID)
	}
	return h
}

func TestBlackBoxMultiPeerMeetRenegotiationAndRTPForwarding(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	mgr := signaling.NewManager(signaling.ManagerConfig{HostName: "meet-host"})
	srv := signaling.NewServer(signaling.ServerConfig{
		Version:   "0.6.0-test",
		Manager:   mgr,
		Node:      tailnet.NewLocalDevNode("meet-host", "127.0.0.1:0"),
		EnableRTC: true,
	})
	defer func() { _ = srv.Close() }()

	hostSrv := startDashboard(t, srv)
	defer hostSrv.Close()
	guestSrv := httptest.NewServer(srv.GuestHandler())
	defer guestSrv.Close()

	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{
		Title: "Group Support Call",
		Mode:  protocol.RoomModeGuestFunnel,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	joinAndApprove := func(name string) protocol.JoinRoomResponse {
		jb, _ := json.Marshal(protocol.JoinRoomRequest{
			Token:       room.Token,
			PIN:         room.PIN,
			DisplayName: name,
			Role:        protocol.RoleGuest,
		})
		resp, err := http.Post(guestSrv.URL+"/api/rooms/"+room.ID+"/join", "application/json", bytes.NewReader(jb))
		if err != nil || resp.StatusCode != http.StatusAccepted {
			t.Fatalf("join %s failed: err=%v resp=%v", name, err, resp)
		}
		var joined protocol.JoinRoomResponse
		_ = json.NewDecoder(resp.Body).Decode(&joined)
		_ = resp.Body.Close()

		ab, _ := json.Marshal(protocol.ApproveParticipantRequest{ParticipantID: joined.Participant.ID})
		aResp, err := http.Post(hostSrv.URL+"/api/rooms/"+room.ID+"/approve", "application/json", bytes.NewReader(ab))
		if err != nil || aResp.StatusCode != http.StatusOK {
			t.Fatalf("approve %s failed: err=%v resp=%v", name, err, aResp)
		}
		_ = aResp.Body.Close()
		return joined
	}

	aliceJoin := joinAndApprove("Alice")
	bobJoin := joinAndApprove("Bob")
	aliceP, bobP := aliceJoin.Participant, bobJoin.Participant

	guestWSBase := "ws" + strings.TrimPrefix(guestSrv.URL, "http") + "/api/rooms/" + room.ID + "/ws"
	alice := dialMeetPeer(t, ctx, guestWSBase+"?participant_id="+aliceP.ID+"&token="+room.Token+"&session_token="+aliceJoin.SessionToken, room.ID, aliceP.ID, true)
	defer alice.Close()
	bob := dialMeetPeer(t, ctx, guestWSBase+"?participant_id="+bobP.ID+"&token="+room.Token+"&session_token="+bobJoin.SessionToken, room.ID, bobP.ID, true)
	defer bob.Close()

	// 1. Alice dynamically adds camera (VP8) + mic (Opus) mid-session and performs
	// in-place WebRTC renegotiation (same PeerConnection & ICE ufrag).
	camTrack, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
		"alice-cam",
		"local-meet",
	)
	if err != nil {
		t.Fatalf("NewTrackLocalStaticRTP cam: %v", err)
	}
	micTrack, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2},
		"alice-mic",
		"local-meet",
	)
	if err != nil {
		t.Fatalf("NewTrackLocalStaticRTP mic: %v", err)
	}

	alice.sigMu.Lock()
	if _, err := alice.pc.AddTrack(camTrack); err != nil {
		alice.sigMu.Unlock()
		t.Fatalf("alice AddTrack cam: %v", err)
	}
	if _, err := alice.pc.AddTrack(micTrack); err != nil {
		alice.sigMu.Unlock()
		t.Fatalf("alice AddTrack mic: %v", err)
	}
	renegOffer, err := alice.pc.CreateOffer(nil)
	if err != nil {
		alice.sigMu.Unlock()
		t.Fatalf("alice renegotiation CreateOffer: %v", err)
	}
	if err := alice.pc.SetLocalDescription(renegOffer); err != nil {
		alice.sigMu.Unlock()
		t.Fatalf("alice renegotiation SetLocalDescription: %v", err)
	}
	alice.sigMu.Unlock()

	renegBytes, _ := json.Marshal(map[string]string{"sdp": renegOffer.SDP})
	if err := wsjson.Write(ctx, alice.ws, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalSDPOffer,
		RoomID:   room.ID,
		TargetID: "p_host",
		SentAt:   time.Now().UTC(),
		Payload:  renegBytes,
	}); err != nil {
		t.Fatalf("alice write renegotiation offer: %v", err)
	}

	// 2. Continuously pump synthetic VP8 + Opus RTP from Alice while Mini-SFU
	// renegotiates Bob (and later p_host_meet) automatically.
	stopPump := make(chan struct{})
	defer close(stopPump)
	go func() {
		var seq uint16 = 1
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopPump:
				return
			case <-ticker.C:
				_ = camTrack.WriteRTP(&rtp.Packet{
					Header: rtp.Header{
						Version:        2,
						PayloadType:    96,
						SequenceNumber: seq,
						Timestamp:      uint32(seq) * 3000,
						SSRC:           0x11223344,
						Marker:         true,
					},
					Payload: []byte{0x10, 0x9d, 0x01, 0x2a, 0x40, 0x01, 0xb4, 0x00},
				})
				_ = micTrack.WriteRTP(&rtp.Packet{
					Header: rtp.Header{
						Version:        2,
						PayloadType:    111,
						SequenceNumber: seq,
						Timestamp:      uint32(seq) * 960,
						SSRC:           0x55667788,
					},
					Payload: []byte{0xf8, 0xff, 0xfe},
				})
				seq++
			}
		}
	}()

	// Verify Bob automatically received host-initiated sdp_offer and now receives
	// BOTH Alice's Meet video AND audio RTP packets with stream ID "meet-<aliceID>".
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if bob.meetVideo.Load() >= 3 && bob.meetAudio.Load() >= 3 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if bob.meetVideo.Load() < 3 || bob.meetAudio.Load() < 3 {
		t.Fatalf("Bob did not receive forwarded Meet tracks after Mini-SFU renegotiation: video=%d audio=%d",
			bob.meetVideo.Load(), bob.meetAudio.Load())
	}
	if _, ok := bob.meetStream.Load("meet-" + aliceP.ID); !ok {
		t.Fatalf("expected Bob to receive stream meet-%s", aliceP.ID)
	}

	// 3. Verify Alice's existing DataChannel stayed alive across in-place renegotiation!
	chatPayload, _ := json.Marshal(protocol.ChatMessage{
		MessageID:  "msg_post_reneg",
		RoomID:     room.ID,
		SenderID:   aliceP.ID,
		SenderName: "Alice",
		Body:       "DataChannel still open after enabling camera!",
		SentAt:     time.Now().UTC(),
	})
	if err := alice.chatCh.Send(chatPayload); err != nil {
		t.Fatalf("alice DataChannel broke during renegotiation: %v", err)
	}
	select {
	case got := <-bob.chatMsgs:
		if got.Body != "DataChannel still open after enabling camera!" {
			t.Fatalf("unexpected post-renegotiation chat body: %q", got.Body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Bob to receive chat after Alice's renegotiation")
	}

	// 4. Late-joining Host Meet peer (p_host_meet) connects on loopback (Meet-only, recvScreen=false) ->
	// automatically receives Alice's already-active Meet camera + mic via Mini-SFU!
	hostWSURL := "ws" + strings.TrimPrefix(hostSrv.URL, "http") +
		"/api/rooms/" + room.ID + "/ws?participant_id=" + rtc.HostMeetPeerID + "&token=" + room.Token
	hostMeet := dialMeetPeer(t, ctx, hostWSURL, room.ID, rtc.HostMeetPeerID, false)
	defer hostMeet.Close()

	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if hostMeet.meetVideo.Load() >= 3 && hostMeet.meetAudio.Load() >= 3 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if hostMeet.meetVideo.Load() < 3 || hostMeet.meetAudio.Load() < 3 {
		t.Fatalf("late-joining p_host_meet did not receive Alice's active Meet tracks: video=%d audio=%d",
			hostMeet.meetVideo.Load(), hostMeet.meetAudio.Load())
	}

	// 5. Verify guest-accessible GET /api/rooms/{id}/meet exposes live stats + participant names.
	qs := "?token=" + room.Token + "&participant_id=" + bobP.ID
	mResp, err := http.Get(guestSrv.URL + "/api/rooms/" + room.ID + "/meet" + qs)
	if err != nil || mResp.StatusCode != http.StatusOK {
		t.Fatalf("guest GET /meet failed: err=%v resp=%v", err, mResp)
	}
	var meetStatus protocol.MeetStatusResponse
	_ = json.NewDecoder(mResp.Body).Decode(&meetStatus)
	_ = mResp.Body.Close()
	if meetStatus.PeerCount != 3 || meetStatus.ActiveTrackCount < 2 || meetStatus.ForwardedPackets == 0 {
		t.Fatalf("unexpected Meet status: %+v", meetStatus)
	}
	foundHost := false
	for _, p := range meetStatus.Participants {
		if p.ID == rtc.HostMeetPeerID && strings.Contains(p.DisplayName, "meet-host") {
			foundHost = true
		}
	}
	if !foundHost {
		t.Fatalf("expected p_host_meet participant entry in MeetStatusResponse: %+v", meetStatus.Participants)
	}

	// 6. Security check: foreign (non-loopback) caller attempting p_host_meet WS gets 403!
	req := httptest.NewRequest(http.MethodGet,
		"/api/rooms/"+room.ID+"/ws?participant_id="+rtc.HostMeetPeerID+"&token="+room.Token, nil)
	req.RemoteAddr = "198.51.100.77:55555"
	req.Header.Set("Upgrade", "websocket")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign p_host_meet WS status = %d, want 403", rec.Code)
	}
}

type fakeWatchClipboardSyncer struct {
	ch chan clipboard.Item
}

func (f *fakeWatchClipboardSyncer) Read(_ context.Context) (clipboard.Item, error) {
	return clipboard.Item{}, nil
}

func (f *fakeWatchClipboardSyncer) Write(_ context.Context, _ clipboard.Item) error {
	return nil
}

func (f *fakeWatchClipboardSyncer) Watch(ctx context.Context) (<-chan clipboard.Item, error) {
	out := make(chan clipboard.Item, 8)
	go func() {
		defer close(out)
		for {
			select {
			case <-ctx.Done():
				return
			case item, ok := <-f.ch:
				if !ok {
					return
				}
				select {
				case out <- item:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}

func TestHostOSClipboardWatcherAutoSyncAndSensitiveFilter(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	watchSyncer := &fakeWatchClipboardSyncer{ch: make(chan clipboard.Item, 8)}
	mgr := signaling.NewManager(signaling.ManagerConfig{HostName: "clip-host"})
	srv := signaling.NewServer(signaling.ServerConfig{
		Version:              "0.6.0-test",
		Manager:              mgr,
		Node:                 tailnet.NewLocalDevNode("clip-host", "127.0.0.1:0"),
		ClipboardSyncer:      watchSyncer,
		EnableClipboardWatch: true,
	})
	defer func() { _ = srv.Close() }()

	hostSrv := startDashboard(t, srv)
	defer hostSrv.Close()
	guestSrv := httptest.NewServer(srv.GuestHandler())
	defer guestSrv.Close()

	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{Title: "Clipboard AutoWatch", Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	// Join over HTTP like a real viewer: only that response carries the
	// credential the participant's own socket must present.
	joinBody, _ := json.Marshal(protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: "Viewer",
		Role:        protocol.RoleGuest,
	})
	joinResp, err := http.Post(guestSrv.URL+"/api/rooms/"+room.ID+"/join", "application/json", bytes.NewReader(joinBody))
	if err != nil || joinResp.StatusCode != http.StatusAccepted {
		t.Fatalf("join failed: err=%v resp=%v", err, joinResp)
	}
	var joined protocol.JoinRoomResponse
	if err := json.NewDecoder(joinResp.Body).Decode(&joined); err != nil {
		t.Fatalf("decode join: %v", err)
	}
	_ = joinResp.Body.Close()
	viewer := joined.Participant
	if _, err := mgr.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: viewer.ID}); err != nil {
		t.Fatalf("ApproveParticipant: %v", err)
	}

	wsURL := "ws" + strings.TrimPrefix(guestSrv.URL, "http") +
		"/api/rooms/" + room.ID + "/ws?participant_id=" + viewer.ID + "&token=" + room.Token +
		"&session_token=" + joined.SessionToken
	wsConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer func() { _ = wsConn.CloseNow() }()

	clipCh := make(chan protocol.ClipboardEvent, 4)
	go func() {
		for {
			var env protocol.SignalEnvelope
			if err := wsjson.Read(ctx, wsConn, &env); err != nil {
				return
			}
			if env.Type == protocol.SignalClipboardEvent {
				var ce protocol.ClipboardEvent
				if json.Unmarshal(env.Payload, &ce) == nil {
					clipCh <- ce
				}
			}
		}
	}()

	// 0. Before remote control is granted, Host OS clipboard changes MUST NOT auto-sync.
	watchSyncer.ch <- clipboard.Item{
		MIMEType:  "text/plain",
		Data:      []byte("view-only-private-copy"),
		Sensitive: false,
	}
	select {
	case leaked := <-clipCh:
		t.Fatalf("clipboard must not auto-sync when remote control is not granted, got: %+v", leaked)
	case <-time.After(150 * time.Millisecond):
	}

	// Grant remote control so AnyDesk/TeamViewer-style automatic clipboard sync activates.
	permBody, _ := json.Marshal(protocol.UpdatePermissionRequest{
		ParticipantID: viewer.ID,
		GrantInput:    true,
	})
	permResp, err := http.Post(hostSrv.URL+"/api/rooms/"+room.ID+"/permissions", "application/json", bytes.NewReader(permBody))
	if err != nil {
		t.Fatalf("grant remote control: %v", err)
	}
	_ = permResp.Body.Close()
	if permResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 granting remote control, got %d", permResp.StatusCode)
	}

	// 1. Sensitive OS clipboard entry (password manager) -> MUST NOT sync!
	watchSyncer.ch <- clipboard.Item{
		MIMEType:  "text/plain",
		Data:      []byte("top-secret-password"),
		Sensitive: true,
	}

	// 2. Normal Host Ctrl+C clipboard item -> auto-pushed over WS once remote control is active!
	watchSyncer.ch <- clipboard.Item{
		MIMEType:  "text/plain",
		Data:      []byte("auto-synced-from-host-os"),
		Sensitive: false,
	}

	select {
	case ev := <-clipCh:
		if ev.OriginPeerID != "p_host" {
			t.Fatalf("expected origin p_host, got %q", ev.OriginPeerID)
		}
		if ev.ContentBase64 != base64.StdEncoding.EncodeToString([]byte("auto-synced-from-host-os")) {
			t.Fatalf("unexpected clipboard payload (sensitive may have leaked): %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for auto-watched Host OS clipboard push")
	}

	// 3. Duplicate echo suppressed by LoopGuard.
	watchSyncer.ch <- clipboard.Item{
		MIMEType: "text/plain",
		Data:     []byte("auto-synced-from-host-os"),
	}
	deadline := time.Now().Add(2 * time.Second)
	var st protocol.ClipboardStatusResponse
	for time.Now().Before(deadline) {
		resp, _ := http.Get(hostSrv.URL + "/api/clipboard")
		if resp != nil {
			_ = json.NewDecoder(resp.Body).Decode(&st)
			_ = resp.Body.Close()
		}
		if st.BlockedSensitive >= 1 && st.SuppressedLoops >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if st.BlockedSensitive < 1 || st.SuppressedLoops < 1 {
		t.Fatalf("expected BlockedSensitive>=1 and SuppressedLoops>=1, got %+v", st)
	}
}
