package rtc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

// HostScreenPublisherID is the dedicated signaling ID used by the host's local
// browser (getDisplayMedia) to publish real OS screen video/audio into Pion
// without colliding with the host dashboard's p_host presence WebSocket.
const HostScreenPublisherID = "p_host_share"

// HostMeetPeerID is the dedicated signaling ID used by the host's browser to
// participate in interactive Meet voice/video via the room's HostMiniSFU
// without colliding with p_host (presence WS) or p_host_share (screen relay).
const HostMeetPeerID = "p_host_meet"

// PeerScreenPublisherPrefix identifies a joined member's dedicated native
// screen-share PeerConnection (e.g. "p_share_p_abc123"), allowing any room
// member to share their OS display via HostMiniSFU (including macOS WKWebView
// where navigator.mediaDevices.getDisplayMedia is unavailable).
const PeerScreenPublisherPrefix = "p_share_"

// IsPeerScreenPublisher reports whether peerID is a non-host member's native
// screen-share publisher PeerConnection ("p_share_<participantID>").
func IsPeerScreenPublisher(peerID string) bool {
	return strings.HasPrefix(peerID, PeerScreenPublisherPrefix) && len(peerID) > len(PeerScreenPublisherPrefix)
}

// PeerScreenPublisherOwner strips the PeerScreenPublisherPrefix if present,
// returning the underlying participant ID.
func PeerScreenPublisherOwner(peerID string) string {
	if IsPeerScreenPublisher(peerID) {
		return strings.TrimPrefix(peerID, PeerScreenPublisherPrefix)
	}
	return peerID
}

// PionPeerConfig configures a production Pion WebRTC PeerConnection session.
type PionPeerConfig struct {
	PeerID            string
	ICE               ICEConfig
	Router            *DataChannelRouter
	PublisherOnly     bool
	VideoCodec        string // "vp8" (default), "h264", "h265", or "h265_hdr"
	TailnetOnly       bool   // restrict ICE candidates to Tailscale ranges
	OnICECandidate    func(peerID string, candidateJSON string)
	OnStateChange     func(peerID string, state webrtc.PeerConnectionState, stats QualityStats)
	OnDataChannelOpen func(peerID string, label DataChannelLabel)
	OnTrack           func(peerID string, track *webrtc.TrackRemote, receiver *webrtc.RTPReceiver)
	OnKeyframeRequest func(peerID string)
}

// PionPeerSession wraps a github.com/pion/webrtc/v4 PeerConnection with
// labeled SCTP DataChannels, zero-copy RTP screen/audio tracks, buffered
// trickle ICE, and live candidate-pair quality telemetry.
type PionPeerSession struct {
	peerID      string
	cfg         PionPeerConfig
	pc          *webrtc.PeerConnection
	videoCodec  string
	videoTrack  *webrtc.TrackLocalStaticRTP
	videoSender *webrtc.RTPSender
	audioTrack  *webrtc.TrackLocalStaticRTP

	sampleMu          sync.Mutex
	videoPacketizer   rtp.Packetizer
	audioPacketizer   rtp.Packetizer
	lastVideoSampleAt time.Time

	sigMu              sync.Mutex
	pendingRenegotiate bool
	remoteICEUfrag     string

	mu                sync.RWMutex
	channels          map[DataChannelLabel]*webrtc.DataChannel
	pendingICE        []webrtc.ICECandidateInit
	remoteDescOK      bool
	remoteVideoCodecs map[string]bool
	remoteCodecCaps   PeerCodecCaps
	closed            bool
	everRelayed       bool
	packetLoss        float64
	// Previous outbound byte counter, used to derive a real send bitrate.
	prevBytesSent uint64
	prevStatsAt   time.Time
}

// newPionAPI builds a Pion WebRTC API with HEVC/H.265 Main + Main10 HDR
// (level-id=156, 4K@120fps) and H.264 High + Constrained Baseline Level 5.2
// (640034 / 42e034 / 420034 supporting 4K@60fps and 1080p@120fps on Safari,
// WKWebView, and Chrome) plus a 2048-packet NACK retransmission responder cache
// (~600ms at 6 Mbps) so single UDP drops during fast dragging heal in 1 RTT.
func newPionAPI(tailnetOnly bool) (*webrtc.API, error) {
	m := &webrtc.MediaEngine{}
	videoRTCPFeedback := []webrtc.RTCPFeedback{
		{Type: "goog-remb", Parameter: ""},
		{Type: "ccm", Parameter: "fir"},
		{Type: "nack", Parameter: ""},
		{Type: "nack", Parameter: "pli"},
	}
	// Register HEVC (Main10 HDR + Main) and Level 5.2 H.264 High/Baseline
	// BEFORE RegisterDefaultCodecs so they supersede Pion's default Level 3.1
	// H.264 and parameter-less H.265 entries.
	for _, c := range []webrtc.RTPCodecParameters{
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeH265,
				ClockRate:    90000,
				SDPFmtpLine:  "level-id=156;profile-id=2;tier-flag=0;tx-mode=SRST",
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 118,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    90000,
				SDPFmtpLine:  "apt=118",
				RTCPFeedback: nil,
			},
			PayloadType: 119,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeH265,
				ClockRate:    90000,
				SDPFmtpLine:  "level-id=156;profile-id=1;tier-flag=0;tx-mode=SRST",
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 116,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    90000,
				SDPFmtpLine:  "apt=116",
				RTCPFeedback: nil,
			},
			PayloadType: 117,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeH264,
				ClockRate:    90000,
				SDPFmtpLine:  "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640034",
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 112,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    90000,
				SDPFmtpLine:  "apt=112",
				RTCPFeedback: nil,
			},
			PayloadType: 113,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeH264,
				ClockRate:    90000,
				SDPFmtpLine:  "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e034",
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 106,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    90000,
				SDPFmtpLine:  "apt=106",
				RTCPFeedback: nil,
			},
			PayloadType: 107,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeH264,
				ClockRate:    90000,
				SDPFmtpLine:  "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=420034",
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 102,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    90000,
				SDPFmtpLine:  "apt=102",
				RTCPFeedback: nil,
			},
			PayloadType: 103,
		},
	} {
		if err := m.RegisterCodec(c, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
	}
	if err := m.RegisterDefaultCodecs(); err != nil {
		return nil, err
	}
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptorsWithOptions(
		m,
		ir,
		webrtc.WithNackResponderOptions(nack.ResponderSize(2048)),
		webrtc.WithNackGeneratorOptions(nack.GeneratorSize(512)),
	); err != nil {
		return nil, err
	}

	opts := []func(*webrtc.API){
		webrtc.WithMediaEngine(m),
		webrtc.WithInterceptorRegistry(ir),
	}
	if tailnetOnly {
		// Keep both directions on the WireGuard tunnel: the host stops
		// advertising its public/LAN addresses (so its real IP never reaches a
		// peer) and refuses remote candidates that are not tailnet addresses.
		se := webrtc.SettingEngine{}
		se.SetIPFilter(TailnetIPFilter(true))
		se.SetRemoteIPFilter(TailnetIPFilter(false))
		opts = append(opts, webrtc.WithSettingEngine(se))
	}
	return webrtc.NewAPI(opts...), nil
}

// NewPionPeerSession creates a Pion WebRTC PeerConnection equipped with host
// screen video (VP8/H.264) and system audio (Opus) tracks and DataChannel routing.
func NewPionPeerSession(cfg PionPeerConfig) (*PionPeerSession, error) {
	if strings.TrimSpace(cfg.PeerID) == "" {
		return nil, errors.New("peer ID is required")
	}

	rtcCfg := buildWebRTCConfig(cfg.ICE)
	api, err := newPionAPI(cfg.TailnetOnly)
	if err != nil {
		return nil, fmt.Errorf("init pion WebRTC API: %w", err)
	}
	pc, err := api.NewPeerConnection(rtcCfg)
	if err != nil {
		return nil, fmt.Errorf("create pion PeerConnection: %w", err)
	}

	var (
		videoCodec      = normalizeVideoCodec(cfg.VideoCodec)
		videoTrack      *webrtc.TrackLocalStaticRTP
		videoSender     *webrtc.RTPSender
		audioTrack      *webrtc.TrackLocalStaticRTP
		videoPacketizer rtp.Packetizer
		audioPacketizer rtp.Packetizer
	)
	if !cfg.PublisherOnly {
		videoTrack, videoPacketizer, err = newScreenVideoTrack(videoCodec)
		if err != nil {
			_ = pc.Close()
			return nil, fmt.Errorf("create screen video track: %w", err)
		}
		videoSender, err = pc.AddTrack(videoTrack)
		if err != nil {
			_ = pc.Close()
			return nil, fmt.Errorf("add screen video track: %w", err)
		}
		go drainRTCPWithPLI(videoSender, func() {
			if cfg.OnKeyframeRequest != nil {
				cfg.OnKeyframeRequest(cfg.PeerID)
			}
		})

		audioTrack, err = webrtc.NewTrackLocalStaticRTP(
			webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus},
			"screen-audio",
			"tailassist-host",
		)
		if err != nil {
			_ = pc.Close()
			return nil, fmt.Errorf("create screen audio track: %w", err)
		}
		audioSender, err := pc.AddTrack(audioTrack)
		if err != nil {
			_ = pc.Close()
			return nil, fmt.Errorf("add screen audio track: %w", err)
		}
		go drainRTCP(audioSender)
		audioPacketizer = rtp.NewPacketizer(
			1140,
			111,
			0,
			&codecs.OpusPayloader{},
			rtp.NewRandomSequencer(),
			48000,
		)
	}

	sess := &PionPeerSession{
		peerID:          cfg.PeerID,
		cfg:             cfg,
		pc:              pc,
		videoCodec:      videoCodec,
		videoTrack:      videoTrack,
		videoSender:     videoSender,
		audioTrack:      audioTrack,
		videoPacketizer: videoPacketizer,
		audioPacketizer: audioPacketizer,
		channels:        make(map[DataChannelLabel]*webrtc.DataChannel),
	}

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil || cfg.OnICECandidate == nil {
			return
		}
		raw, err := json.Marshal(c.ToJSON())
		if err == nil {
			cfg.OnICECandidate(sess.peerID, string(raw))
		}
	})

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		st := sess.Stats()
		if st.RelayedViaDERP {
			sess.mu.Lock()
			sess.everRelayed = true
			sess.mu.Unlock()
		}
		if cfg.OnStateChange != nil {
			cfg.OnStateChange(sess.peerID, state, st)
		}
	})

	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		sess.attachDataChannel(dc)
	})

	pc.OnTrack(func(track *webrtc.TrackRemote, receiver *webrtc.RTPReceiver) {
		if cfg.OnTrack != nil {
			cfg.OnTrack(sess.peerID, track, receiver)
		}
	})

	return sess, nil
}

// PeerID returns the signaling participant ID for this session.
func (s *PionPeerSession) PeerID() string {
	return s.peerID
}

// CreateOffer initializes the 5 canonical SCTP DataChannels and produces a
// local SDP offer (used when initiating a connection from Go or in loopback tests).
func (s *PionPeerSession) CreateOffer(_ context.Context) (string, error) {
	for _, label := range AllDataChannels {
		dc, err := s.pc.CreateDataChannel(string(label), DataChannelOptions(label))
		if err != nil {
			return "", fmt.Errorf("create data channel %s: %w", label, err)
		}
		s.attachDataChannel(dc)
	}

	offer, err := s.pc.CreateOffer(nil)
	if err != nil {
		return "", fmt.Errorf("create SDP offer: %w", err)
	}
	if err := s.pc.SetLocalDescription(offer); err != nil {
		return "", fmt.Errorf("set local offer description: %w", err)
	}
	return offer.SDP, nil
}

// SetRemoteAnswer applies an answer SDP to an initiating PeerConnection and
// flushes any buffered trickle ICE candidates.
func (s *PionPeerSession) SetRemoteAnswer(_ context.Context, answerSDP string) error {
	_, err := s.ApplyRemoteAnswer(answerSDP)
	return err
}

// ApplyRemoteAnswer applies a remote SDP answer (for either an initial offer or
// a host-initiated Mini-SFU renegotiation offer) and reports whether another
// renegotiation offer was queued while waiting for this answer.
func (s *PionPeerSession) ApplyRemoteAnswer(answerSDP string) (needsFollowUp bool, err error) {
	if strings.TrimSpace(answerSDP) == "" {
		return false, errors.New("answer SDP must not be empty")
	}
	s.sigMu.Lock()
	defer s.sigMu.Unlock()

	if err := s.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  answerSDP,
	}); err != nil {
		return false, fmt.Errorf("set remote answer: %w", err)
	}
	if err := s.flushPendingICE(); err != nil {
		return false, err
	}
	needsFollowUp = s.pendingRenegotiate
	s.pendingRenegotiate = false
	return needsFollowUp, nil
}

// CreateRenegotiationOffer generates a host-initiated SDP offer on an already
// established PeerConnection (used by HostMiniSFU when remote participants add
// or remove Meet mic/camera tracks). If the signaling state is not stable yet,
// it queues the request and returns ok=false so ApplyRemoteAnswer/SetRemoteOffer
// will trigger it once signaling stabilizes.
func (s *PionPeerSession) CreateRenegotiationOffer() (offerSDP string, ok bool, err error) {
	s.sigMu.Lock()
	defer s.sigMu.Unlock()

	s.mu.RLock()
	closed := s.closed
	remoteOK := s.remoteDescOK
	s.mu.RUnlock()

	if closed {
		return "", false, nil
	}
	connState := s.pc.ConnectionState()
	if connState == webrtc.PeerConnectionStateClosed || connState == webrtc.PeerConnectionStateFailed {
		return "", false, nil
	}
	if !remoteOK || s.pc.SignalingState() != webrtc.SignalingStateStable {
		s.pendingRenegotiate = true
		return "", false, nil
	}

	s.pendingRenegotiate = false
	offer, err := s.pc.CreateOffer(nil)
	if err != nil {
		return "", false, fmt.Errorf("create renegotiation offer: %w", err)
	}
	if err := s.pc.SetLocalDescription(offer); err != nil {
		return "", false, fmt.Errorf("set local renegotiation offer: %w", err)
	}
	return offer.SDP, true, nil
}

// MatchesRemoteICEUfrag returns true when offerSDP carries the same ICE ufrag
// as the session's active remote description (indicating an in-place WebRTC
// renegotiation on the same PeerConnection rather than a fresh reconnect).
func (s *PionPeerSession) MatchesRemoteICEUfrag(offerSDP string) bool {
	incoming := extractSDPICEUfrag(offerSDP)
	if incoming == "" {
		return false
	}
	s.sigMu.Lock()
	defer s.sigMu.Unlock()
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed || s.remoteICEUfrag == "" {
		return false
	}
	return s.remoteICEUfrag == incoming
}

// SetRemoteOffer applies an incoming browser/peer SDP offer, flushes buffered
// ICE candidates, creates the host's SDP answer, and returns answerSDP.
func (s *PionPeerSession) SetRemoteOffer(ctx context.Context, offerSDP string) (string, error) {
	answer, _, err := s.ApplyRemoteOffer(ctx, offerSDP)
	return answer, err
}

// ApplyRemoteOffer applies an incoming offer under sigMu (handling both initial
// negotiation and glare-safe in-place renegotiation) and reports whether a
// queued host-initiated renegotiation should run immediately afterward.
func (s *PionPeerSession) ApplyRemoteOffer(_ context.Context, offerSDP string) (answerSDP string, needsFollowUp bool, err error) {
	if strings.TrimSpace(offerSDP) == "" {
		return "", false, errors.New("offer SDP must not be empty")
	}
	s.sigMu.Lock()
	defer s.sigMu.Unlock()

	if err := s.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  offerSDP,
	}); err != nil {
		return "", false, fmt.Errorf("set remote offer: %w", err)
	}
	s.recordRemoteSDPCodecs(offerSDP)
	if ufrag := extractSDPICEUfrag(offerSDP); ufrag != "" {
		s.remoteICEUfrag = ufrag
	}
	if err := s.flushPendingICE(); err != nil {
		return "", false, err
	}

	answer, err := s.pc.CreateAnswer(nil)
	if err != nil {
		return "", false, fmt.Errorf("create SDP answer: %w", err)
	}
	if err := s.pc.SetLocalDescription(answer); err != nil {
		return "", false, fmt.Errorf("set local answer: %w", err)
	}
	needsFollowUp = s.pendingRenegotiate
	s.pendingRenegotiate = false
	return answer.SDP, needsFollowUp, nil
}

func extractSDPICEUfrag(sdp string) string {
	for _, line := range strings.Split(sdp, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "a=ice-ufrag:") {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "a=ice-ufrag:"))
		}
	}
	return ""
}

// AddICECandidate applies a trickle ICE candidate JSON or raw candidate string,
// buffering cleanly if called before SetRemoteOffer / SetRemoteAnswer.
func (s *PionPeerSession) AddICECandidate(_ context.Context, candidate string) error {
	trimmed := strings.TrimSpace(candidate)
	if trimmed == "" {
		return nil
	}
	var init webrtc.ICECandidateInit
	if strings.HasPrefix(trimmed, "{") {
		if err := json.Unmarshal([]byte(trimmed), &init); err != nil {
			return fmt.Errorf("decode ICE candidate JSON: %w", err)
		}
	} else {
		init = webrtc.ICECandidateInit{Candidate: trimmed}
	}
	if strings.TrimSpace(init.Candidate) == "" {
		return nil
	}

	s.mu.Lock()
	if !s.remoteDescOK {
		s.pendingICE = append(s.pendingICE, init)
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	if err := s.pc.AddICECandidate(init); err != nil {
		return fmt.Errorf("add ICE candidate: %w", err)
	}
	return nil
}

// SendData transmits a UTF-8 JSON payload as an SCTP text frame over the open
// labeled WebRTC DataChannel so browser clients receive string event.data.
func (s *PionPeerSession) SendData(_ context.Context, label DataChannelLabel, payload []byte) error {
	s.mu.RLock()
	dc, ok := s.channels[label]
	closed := s.closed
	s.mu.RUnlock()

	if closed || !ok || dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return fmt.Errorf("%w: %s", ErrChannelNotOpen, label)
	}
	return dc.SendText(string(payload))
}

// RemoteCodecCaps returns the video codecs advertised in this peer's latest SDP.
func (s *PionPeerSession) RemoteCodecCaps() PeerCodecCaps {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.remoteCodecCaps
}

// VideoCodec returns the active screen video codec ("vp8", "h264", "h265", or "h265_hdr").
func (s *PionPeerSession) VideoCodec() string {
	s.sampleMu.Lock()
	defer s.sampleMu.Unlock()
	return s.videoCodec
}

// SetVideoCodec switches the outbound screen track between VP8 and H.264.
// When changed is true, the caller must trigger a host-initiated SDP
// renegotiation so the remote peer binds the new RTP sender.
func (s *PionPeerSession) SetVideoCodec(codec string) (changed bool, err error) {
	target := normalizeVideoCodec(codec)
	s.sampleMu.Lock()
	defer s.sampleMu.Unlock()
	if s.cfg.PublisherOnly || s.videoCodec == target {
		return false, nil
	}
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		return false, nil
	}

	newTrack, newPacketizer, err := newScreenVideoTrack(target)
	if err != nil {
		return false, err
	}
	if s.videoSender != nil {
		_ = s.pc.RemoveTrack(s.videoSender)
	}
	sender, err := s.pc.AddTrack(newTrack)
	if err != nil {
		return false, err
	}
	go drainRTCPWithPLI(sender, func() {
		if s.cfg.OnKeyframeRequest != nil {
			s.cfg.OnKeyframeRequest(s.cfg.PeerID)
		}
	})
	s.videoCodec = target
	s.videoTrack = newTrack
	s.videoSender = sender
	s.videoPacketizer = newPacketizer
	s.lastVideoSampleAt = time.Time{}
	return true, nil
}

// WriteVideoRTP forwards a raw video RTP packet directly to the outbound track
// with zero buffering and zero depacketization overhead (safe for 4K keyframes).
func (s *PionPeerSession) WriteVideoRTP(pkt *rtp.Packet) error {
	s.sampleMu.Lock()
	track := s.videoTrack
	s.sampleMu.Unlock()
	if track == nil || pkt == nil {
		return errors.New("video track not initialized")
	}
	pktCopy := *pkt
	return track.WriteRTP(&pktCopy)
}

// WriteAudioRTP forwards a raw Opus RTP packet directly to the outbound track.
func (s *PionPeerSession) WriteAudioRTP(pkt *rtp.Packet) error {
	if s.audioTrack == nil || pkt == nil {
		return errors.New("audio track not initialized")
	}
	pktCopy := *pkt
	return s.audioTrack.WriteRTP(&pktCopy)
}

// WriteVideoSample packetizes an encoded VP8 frame (e.g. from ffmpeg IVF capture)
// and writes its RTP packets to the outbound screen track.
func (s *PionPeerSession) WriteVideoSample(data []byte, duration time.Duration) error {
	return s.WriteVideoSampleForCodec("vp8", data, duration)
}

// WriteVideoSampleForCodec packetizes an encoded VP8 or H.264 Annex-B frame and
// writes its RTP packets to the outbound screen track when codecs match.
// Uses actual wall-clock frame arrival intervals (clamped to [1ms, 500ms]) so
// RTP 90kHz timestamps stay locked to real time even on variable-rate captures.
func (s *PionPeerSession) WriteVideoSampleForCodec(codec string, data []byte, duration time.Duration) error {
	reqCodec := normalizeVideoCodec(codec)
	s.sampleMu.Lock()
	if s.videoTrack == nil || s.videoPacketizer == nil {
		s.sampleMu.Unlock()
		return errors.New("video track not initialized")
	}
	if s.videoCodec != reqCodec {
		// Drop mismatched frames cleanly while renegotiation swaps tracks.
		s.sampleMu.Unlock()
		return nil
	}
	now := time.Now()
	effectiveDur := duration
	if !s.lastVideoSampleAt.IsZero() {
		elapsed := now.Sub(s.lastVideoSampleAt)
		if elapsed < time.Millisecond {
			elapsed = time.Millisecond
		} else if elapsed > 500*time.Millisecond {
			elapsed = 500 * time.Millisecond
		}
		effectiveDur = elapsed
	}
	s.lastVideoSampleAt = now
	samples := uint32(effectiveDur.Seconds() * 90000)
	if samples == 0 {
		samples = 90 // 1ms minimum step at 90kHz
	}
	packets := s.videoPacketizer.Packetize(data, samples)
	track := s.videoTrack
	s.sampleMu.Unlock()
	// Only micro-pace giant keyframes (>40 KB) so 60/120fps P-frames transmit
	// with zero artificial sleep on low-RTT LAN links.
	paceGiantKey := len(packets) > 36
	for idx, pkt := range packets {
		if paceGiantKey && idx > 0 && idx%16 == 0 {
			time.Sleep(80 * time.Microsecond)
		}
		if err := track.WriteRTP(pkt); err != nil {
			return err
		}
	}
	return nil
}

func normalizeVideoCodec(codec string) string {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "h265_hdr", "hevc_hdr", "hevc_main10", "h265-hdr":
		return "h265_hdr"
	case "h265", "hevc", "video/h265", "video/hevc":
		return "h265"
	case "h264", "h264_high", "avc", "video/h264":
		return "h264"
	default:
		return "vp8"
	}
}

// ParseSDPCodecCaps inspects active video m-lines in an SDP offer/answer for
// supported codecs (HEVC Main10 HDR, HEVC Main, H.264 High, and H.264),
// ignoring rejected sections (port 0) and non-video sections.
func ParseSDPCodecCaps(rawSDP string) PeerCodecCaps {
	var caps PeerCodecCaps
	activeVideo := false
	payloads := make(map[string]bool)
	hevcPTs := make(map[string]bool)
	h264PTs := make(map[string]bool)
	for _, rawLine := range strings.Split(rawSDP, "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "m=") {
			parts := strings.Fields(line)
			activeVideo = len(parts) >= 4 && parts[0] == "m=video" && parts[1] != "0"
			clear(payloads)
			clear(hevcPTs)
			clear(h264PTs)
			if activeVideo {
				for _, pt := range parts[3:] {
					payloads[pt] = true
				}
			}
			continue
		}
		if !activeVideo {
			continue
		}
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "a=rtpmap:") {
			parts := strings.Fields(strings.TrimPrefix(lower, "a=rtpmap:"))
			if len(parts) < 2 || !payloads[parts[0]] {
				continue
			}
			pt, enc := parts[0], parts[1]
			switch {
			case strings.HasPrefix(enc, "h265/90000"), strings.HasPrefix(enc, "hevc/90000"):
				caps.H265 = true
				hevcPTs[pt] = true
			case strings.HasPrefix(enc, "h264/90000"):
				caps.H264 = true
				h264PTs[pt] = true
			}
		} else if strings.HasPrefix(lower, "a=fmtp:") {
			rest := strings.TrimPrefix(lower, "a=fmtp:")
			parts := strings.SplitN(rest, " ", 2)
			if len(parts) < 2 {
				continue
			}
			pt, params := parts[0], parts[1]
			if hevcPTs[pt] && strings.Contains(params, "profile-id=2") {
				caps.H265Main10 = true
			}
			if h264PTs[pt] && (strings.Contains(params, "profile-level-id=6400") || strings.Contains(params, "profile-level-id=640c")) {
				caps.H264High = true
			}
		}
	}
	return caps
}

func sdpSupportsH264(offerSDP string) bool { return sdpSupportsVideoCodec(offerSDP, "h264") }

// SDPAdvertisesVideoCodec checks active video media sections only, excluding
// rejected sections and stray codec names in session metadata.
func SDPAdvertisesVideoCodec(offerSDP, codec string) bool {
	return sdpSupportsVideoCodec(offerSDP, normalizeVideoCodec(codec))
}

func sdpSupportsVideoCodec(offerSDP, codec string) bool {
	norm := normalizeVideoCodec(codec)
	if norm == "h265_hdr" {
		return ParseSDPCodecCaps(offerSDP).H265Main10
	}
	if norm == "h265" {
		return ParseSDPCodecCaps(offerSDP).H265
	}
	if norm == "h264" {
		return ParseSDPCodecCaps(offerSDP).H264
	}
	activeVideo := false
	payloads := map[string]bool{}
	for _, line := range strings.Split(offerSDP, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "m=") {
			parts := strings.Fields(line)
			activeVideo = len(parts) >= 4 && parts[0] == "m=video" && parts[1] != "0"
			clear(payloads)
			if activeVideo {
				for _, pt := range parts[3:] {
					payloads[pt] = true
				}
			}
		}
		if activeVideo && strings.HasPrefix(line, "a=rtpmap:") {
			parts := strings.Fields(strings.TrimPrefix(line, "a=rtpmap:"))
			if len(parts) == 2 && payloads[parts[0]] && strings.EqualFold(parts[1], norm+"/90000") {
				return true
			}
		}
	}
	return false
}

func pickNegotiableCodecForOffer(preferred, offerSDP string) string {
	caps := ParseSDPCodecCaps(offerSDP)
	switch normalizeVideoCodec(preferred) {
	case "h265_hdr":
		if caps.H265Main10 {
			return "h265_hdr"
		}
		if caps.H265 {
			return "h265"
		}
		if caps.H264 {
			return "h264"
		}
		return "vp8"
	case "h265":
		if caps.H265 {
			return "h265"
		}
		if caps.H264 {
			return "h264"
		}
		return "vp8"
	case "h264":
		if caps.H264 {
			return "h264"
		}
		return "vp8"
	default:
		return "vp8"
	}
}

func (s *PionPeerSession) recordRemoteSDPCodecs(rawSDP string) {
	caps := ParseSDPCodecCaps(rawSDP)
	codecsMap := map[string]bool{
		"vp8":      sdpSupportsVideoCodec(rawSDP, "vp8"),
		"h264":     caps.H264,
		"h265":     caps.H265,
		"h265_hdr": caps.H265Main10,
	}
	s.mu.Lock()
	s.remoteCodecCaps = caps
	s.remoteVideoCodecs = codecsMap
	s.mu.Unlock()
}

func newScreenVideoTrack(codec string) (*webrtc.TrackLocalStaticRTP, rtp.Packetizer, error) {
	switch normalizeVideoCodec(codec) {
	case "h265_hdr":
		return NewScreenTrackForCodec("h265_hdr", "screen-video-h265-hdr", "tailassist-host")
	case "h265":
		return NewScreenTrackForCodec("h265", "screen-video-h265", "tailassist-host")
	case "h264":
		return NewScreenTrackForCodec("h264", "screen-video-h264", "tailassist-host")
	default:
		return NewScreenTrackForCodec("vp8", "screen-video", "tailassist-host")
	}
}

// NewScreenTrackForCodec creates a Pion RTP video track and matching packetizer
// for HEVC Main10 HDR, HEVC Main, H.264 High/Baseline Annex-B, or VP8 frames.
func NewScreenTrackForCodec(codec, trackID, streamID string) (*webrtc.TrackLocalStaticRTP, rtp.Packetizer, error) {
	switch normalizeVideoCodec(codec) {
	case "h265_hdr":
		track, err := webrtc.NewTrackLocalStaticRTP(
			webrtc.RTPCodecCapability{
				MimeType:    webrtc.MimeTypeH265,
				ClockRate:   90000,
				SDPFmtpLine: "level-id=156;profile-id=2;tier-flag=0;tx-mode=SRST",
			},
			trackID,
			streamID,
		)
		if err != nil {
			return nil, nil, err
		}
		return track, rtp.NewPacketizer(1140, 118, 0, &codecs.H265Payloader{}, rtp.NewRandomSequencer(), 90000), nil

	case "h265":
		track, err := webrtc.NewTrackLocalStaticRTP(
			webrtc.RTPCodecCapability{
				MimeType:    webrtc.MimeTypeH265,
				ClockRate:   90000,
				SDPFmtpLine: "level-id=156;profile-id=1;tier-flag=0;tx-mode=SRST",
			},
			trackID,
			streamID,
		)
		if err != nil {
			return nil, nil, err
		}
		return track, rtp.NewPacketizer(1140, 116, 0, &codecs.H265Payloader{}, rtp.NewRandomSequencer(), 90000), nil

	case "h264":
		// Prefer H.264 High Profile Level 5.2 (640034); Pion falls back
		// automatically to Constrained Baseline (42e034) when a peer does not
		// offer High Profile.
		track, err := webrtc.NewTrackLocalStaticRTP(
			webrtc.RTPCodecCapability{
				MimeType:    webrtc.MimeTypeH264,
				ClockRate:   90000,
				SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640034",
			},
			trackID,
			streamID,
		)
		if err != nil {
			return nil, nil, err
		}
		packetizer := rtp.NewPacketizer(
			1140,
			112,
			0,
			&codecs.H264Payloader{},
			rtp.NewRandomSequencer(),
			90000,
		)
		return track, packetizer, nil
	}

	track, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8},
		trackID,
		streamID,
	)
	if err != nil {
		return nil, nil, err
	}
	packetizer := rtp.NewPacketizer(
		1140,
		96,
		0,
		&codecs.VP8Payloader{EnablePictureID: true},
		rtp.NewRandomSequencer(),
		90000,
	)
	return track, packetizer, nil
}

// WriteAudioSample packetizes an encoded Opus frame and writes its RTP packets
// to the outbound audio track.
func (s *PionPeerSession) WriteAudioSample(data []byte, duration time.Duration) error {
	if s.audioTrack == nil || s.audioPacketizer == nil {
		return errors.New("audio track not initialized")
	}
	samples := uint32(duration.Seconds() * 48000)
	if samples == 0 {
		samples = 960 // 20ms at 48kHz
	}
	s.sampleMu.Lock()
	packets := s.audioPacketizer.Packetize(data, samples)
	s.sampleMu.Unlock()
	for _, pkt := range packets {
		if err := s.audioTrack.WriteRTP(pkt); err != nil {
			return err
		}
	}
	return nil
}

func drainRTCPWithPLI(sender *webrtc.RTPSender, onPLI func()) {
	for {
		pkts, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		if onPLI == nil {
			continue
		}
		for _, p := range pkts {
			switch p.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				onPLI()
			}
		}
	}
}

// SendPLI sends a Picture Loss Indication RTCP packet to request an immediate
// video keyframe from this peer (used when a new viewer joins a live screen share).
func (s *PionPeerSession) SendPLI(mediaSSRC uint32) error {
	if mediaSSRC == 0 {
		return nil
	}
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed || s.pc.ConnectionState() == webrtc.PeerConnectionStateClosed {
		return nil
	}
	return s.pc.WriteRTCP([]rtcp.Packet{
		&rtcp.PictureLossIndication{MediaSSRC: mediaSSRC},
	})
}

// SetPacketLossRatio updates observed RTCP loss ratio for adaptive profile selection.
func (s *PionPeerSession) SetPacketLossRatio(ratio float64) {
	if ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}
	s.mu.Lock()
	s.packetLoss = ratio
	s.mu.Unlock()
}

// Stats inspects Pion's ICE candidate-pair statistics to report RTT, relay status,
// open DataChannel count, and the active adaptive VideoProfile rung.
func (s *PionPeerSession) Stats() QualityStats {
	s.mu.RLock()
	closed := s.closed
	loss := s.packetLoss
	prevBytes := s.prevBytesSent
	prevAt := s.prevStatsAt
	openCount := 0
	for _, dc := range s.channels {
		if dc != nil && dc.ReadyState() == webrtc.DataChannelStateOpen {
			openCount++
		}
	}
	s.mu.RUnlock()

	activeCodec := s.VideoCodec()
	st := QualityStats{
		PeerID:          s.peerID,
		ICEState:        s.pc.ICEConnectionState().String(),
		PacketLossRatio: loss,
		ActiveCodec:     activeCodec,
		ActiveHDR:       activeCodec == "h265_hdr",
		OpenChannels:    openCount,
	}
	if closed || s.pc.ConnectionState() == webrtc.PeerConnectionStateClosed {
		profile := SelectVideoProfile(st)
		st.QualityProfile = profile.Name
		st.TargetFPS = profile.TargetFPS
		st.BitrateKbps = profile.BitrateKbps
		return st
	}

	report := s.pc.GetStats()
	candidates := make(map[string]webrtc.ICECandidateStats)
	for _, entry := range report {
		if cs, ok := entry.(webrtc.ICECandidateStats); ok {
			candidates[cs.ID] = cs
		}
	}

	for _, entry := range report {
		pair, ok := entry.(webrtc.ICECandidatePairStats)
		if !ok {
			continue
		}
		if !pair.Nominated && pair.State != webrtc.StatsICECandidatePairStateSucceeded {
			continue
		}
		if pair.CurrentRoundTripTime > 0 {
			st.RTTMillis = pair.CurrentRoundTripTime * 1000
		}
		if pair.AvailableOutgoingBitrate > 0 {
			st.BitrateKbps = int(pair.AvailableOutgoingBitrate / 1000)
		}
		localCand := candidates[pair.LocalCandidateID]
		remoteCand := candidates[pair.RemoteCandidateID]
		var candType string
		if localCand.CandidateType != webrtc.ICECandidateTypeUnknown {
			candType = localCand.CandidateType.String()
		} else if remoteCand.CandidateType != webrtc.ICECandidateTypeUnknown {
			candType = remoteCand.CandidateType.String()
		}
		st.CandidateType = candType
		if localCand.CandidateType == webrtc.ICECandidateTypeRelay ||
			remoteCand.CandidateType == webrtc.ICECandidateTypeRelay {
			st.RelayedViaDERP = true
		}
		if pair.Nominated {
			break
		}
	}

	// RTCP receiver reports describe what the viewer actually received on our
	// outbound video: real loss and a per-stream RTT, which the candidate pair
	// alone cannot provide.
	var (
		rrLoss      float64
		rrRTT       float64
		bytesSent   uint64
		sampledAt   = time.Now()
		haveRemote  bool
		haveOutboud bool
	)
	for _, entry := range report {
		switch stat := entry.(type) {
		case webrtc.RemoteInboundRTPStreamStats:
			if stat.Kind != "video" {
				continue
			}
			haveRemote = true
			if total := int64(stat.PacketsLost) + int64(stat.PacketsReceived); total > 0 && stat.PacketsLost > 0 {
				rrLoss = float64(stat.PacketsLost) / float64(total)
			} else if stat.FractionLost > 0 {
				rrLoss = stat.FractionLost
			}
			if stat.RoundTripTime > 0 {
				rrRTT = stat.RoundTripTime * 1000
			}
		case webrtc.OutboundRTPStreamStats:
			if stat.Kind == "video" {
				bytesSent = stat.BytesSent
				haveOutboud = true
			}
		}
	}

	if haveRemote {
		if rrLoss > 0 {
			st.PacketLossRatio = rrLoss
		}
		if rrRTT > 0 {
			st.RTTMillis = rrRTT
		}
	}
	if haveOutboud {
		if prevBytes > 0 && !prevAt.IsZero() && bytesSent >= prevBytes {
			if elapsed := sampledAt.Sub(prevAt).Seconds(); elapsed > 0 {
				// Record actual outbound throughput separately so a quiet/static
				// desktop sending <2.5 Mbps is never mistaken for network congestion
				// by SelectVideoProfile's available-bandwidth thresholds.
				st.SendBitrateKbps = int(float64(bytesSent-prevBytes) * 8 / elapsed / 1000)
			}
		}
		s.mu.Lock()
		s.prevBytesSent = bytesSent
		s.prevStatsAt = sampledAt
		s.mu.Unlock()
	}

	profile := SelectVideoProfile(st)
	st.QualityProfile = profile.Name
	st.TargetFPS = profile.TargetFPS
	if st.BitrateKbps == 0 && st.SendBitrateKbps == 0 {
		st.BitrateKbps = profile.BitrateKbps
	}
	return st
}

// WasRelayed returns true if this session ever negotiated a relayed candidate path.
// Fast-paths the cached everRelayed latch before inspecting Pion's full stats report.
func (s *PionPeerSession) WasRelayed() bool {
	s.mu.RLock()
	relayed := s.everRelayed
	s.mu.RUnlock()
	if relayed {
		return true
	}
	if s.Stats().RelayedViaDERP {
		s.mu.Lock()
		s.everRelayed = true
		s.mu.Unlock()
		return true
	}
	return false
}

// OpenChannels returns the labels of currently open SCTP DataChannels.
func (s *PionPeerSession) OpenChannels() []DataChannelLabel {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]DataChannelLabel, 0, len(s.channels))
	for label, dc := range s.channels {
		if dc != nil && dc.ReadyState() == webrtc.DataChannelStateOpen {
			out = append(out, label)
		}
	}
	return out
}

// Close closes all DataChannels and tears down the underlying PeerConnection.
func (s *PionPeerSession) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	clear(s.channels)
	s.mu.Unlock()

	return s.pc.Close()
}

func (s *PionPeerSession) attachDataChannel(dc *webrtc.DataChannel) {
	label := DataChannelLabel(dc.Label())
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = dc.Close()
		return
	}
	s.channels[label] = dc
	s.mu.Unlock()

	dc.OnOpen(func() {
		if s.cfg.OnDataChannelOpen != nil {
			s.cfg.OnDataChannelOpen(s.peerID, label)
		}
	})

	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		if s.cfg.Router == nil {
			return
		}
		_ = s.cfg.Router.Route(context.Background(), s.peerID, label, msg.Data)
	})
}

func (s *PionPeerSession) flushPendingICE() error {
	s.mu.Lock()
	s.remoteDescOK = true
	queued := s.pendingICE
	s.pendingICE = nil
	s.mu.Unlock()

	for _, cand := range queued {
		if err := s.pc.AddICECandidate(cand); err != nil {
			return fmt.Errorf("flush buffered ICE candidate: %w", err)
		}
	}
	return nil
}

// DataChannelOptions returns the reliability configuration defined by docs/protocol.md.
func DataChannelOptions(label DataChannelLabel) *webrtc.DataChannelInit {
	orderedTrue := true
	orderedFalse := false
	zeroRetransmits := uint16(0)

	switch label {
	case ChannelInput:
		return &webrtc.DataChannelInit{
			Ordered:        &orderedFalse,
			MaxRetransmits: &zeroRetransmits,
		}
	default:
		return &webrtc.DataChannelInit{
			Ordered: &orderedTrue,
		}
	}
}

func buildWebRTCConfig(ice ICEConfig) webrtc.Configuration {
	var servers []webrtc.ICEServer
	if len(ice.STUNURLs) > 0 {
		servers = append(servers, webrtc.ICEServer{URLs: ice.STUNURLs})
	}
	if len(ice.TURNURLs) > 0 {
		servers = append(servers, webrtc.ICEServer{
			URLs:           ice.TURNURLs,
			Username:       ice.TURNUsername,
			Credential:     ice.TURNCred,
			CredentialType: webrtc.ICECredentialTypePassword,
		})
	}
	cfg := webrtc.Configuration{ICEServers: servers}
	if ice.ForceRelay {
		cfg.ICETransportPolicy = webrtc.ICETransportPolicyRelay
	}
	return cfg
}

// SupportsVideoCodec reports a codec actually advertised by this receiver.
func (s *PionPeerSession) SupportsVideoCodec(codec string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.remoteVideoCodecs[normalizeVideoCodec(codec)]
}
