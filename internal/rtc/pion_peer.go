package rtc

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

const (
	HostScreenPublisherID     = "p_host_share"
	HostMeetPeerID            = "p_host_meet"
	PeerScreenPublisherPrefix = "p_share_"

	videoRTPClockRate       = 90000
	opusClockRate           = 48000
	opusDefaultFrameSamples = 960

	nackResponderHistory     = 1024
	nackGeneratorHistory     = 512
	nackGeneratorInterval    = 50 * time.Millisecond
	nackMaxRetriesPerPacket  = 3
	sctpMaxReceiveBufferSize = 16 * 1024 * 1024
	sctpMaxMessageSize       = 256 * 1024

	h265Main10Fmtp             = "level-id=156;profile-id=2;tier-flag=0;tx-mode=SRST"
	h265MainFmtp               = "level-id=156;profile-id=1;tier-flag=0;tx-mode=SRST"
	h264HighL52Fmtp            = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640034"
	h264ConstrainedHighL52Fmtp = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640c34"
	h264ConstrainedBaseL52Fmtp = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e034"
	h264BaselineL52Fmtp        = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=420034"
	h264MainL52Fmtp            = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=4d0034"
)

func IsPeerScreenPublisher(peerID string) bool {
	return strings.HasPrefix(peerID, PeerScreenPublisherPrefix) && len(peerID) > len(PeerScreenPublisherPrefix)
}

func PeerScreenPublisherOwner(peerID string) string {
	if IsPeerScreenPublisher(peerID) {
		return strings.TrimPrefix(peerID, PeerScreenPublisherPrefix)
	}
	return peerID
}

type PionPeerConfig struct {
	RoomID             string
	PeerID             string
	ICE                ICEConfig
	Router             *DataChannelRouter
	PublisherOnly      bool
	VideoCodec         string
	TailnetOnly        bool
	SameMachine        bool
	TailnetListen      TailnetListenFunc
	OnICECandidate     func(peerID string, candidateJSON string)
	OnStateChange      func(peerID string, state webrtc.PeerConnectionState, stats QualityStats)
	OnDataChannelOpen  func(peerID string, label DataChannelLabel)
	OnDataChannelClose func(peerID string, label DataChannelLabel)
	OnTrack            func(peerID string, track *webrtc.TrackRemote, receiver *webrtc.RTPReceiver)
	OnKeyframeRequest  func(peerID string)
}

type PionPeerSession struct {
	peerID      string
	cfg         PionPeerConfig
	pc          *webrtc.PeerConnection
	sockets     *tailnetSockets
	videoCodec  string
	videoTrack  *webrtc.TrackLocalStaticRTP
	videoSender *webrtc.RTPSender
	videoOut    atomic.Pointer[videoQueue]
	audioTrack  *webrtc.TrackLocalStaticRTP
	bwe         *sendEstimator
	playout     *playoutDelay

	sampleMu          sync.Mutex
	videoPacketizer   rtp.Packetizer
	audioPacketizer   rtp.Packetizer
	lastVideoSampleAt time.Time

	sigMu              sync.Mutex
	pendingRenegotiate bool
	remoteICEUfrag     string

	mu                sync.RWMutex
	channels          map[DataChannelLabel]*webrtc.DataChannel
	channelCancel     map[DataChannelLabel]context.CancelFunc
	channelLowCh      map[DataChannelLabel]chan struct{}
	pendingICE        []webrtc.ICECandidateInit
	localICEAddresses map[netip.AddrPort]struct{}
	iceTally          iceTally
	remoteDescOK      bool
	remoteVideoCodecs map[string]bool
	remoteCodecCaps   PeerCodecCaps
	closed            bool
	everRelayed       bool
	packetLoss        float64
	prevBytesSent     uint64
	prevStatsAt       time.Time
}

func NewPionAPI(tailnetOnly bool) (*webrtc.API, error) {
	return newPionAPI(tailnetOnly, nil)
}

type sessionInterceptors struct {
	bwe     *sendEstimator
	playout *playoutDelay
}

func (si *sessionInterceptors) estimator() *sendEstimator {
	if si == nil {
		return nil
	}
	return si.bwe
}

func newPionAPI(tailnetOnly bool, si *sessionInterceptors) (*webrtc.API, error) {
	return newPeerAPI(tailnetOnly, si, false, nil, false)
}

func newPeerAPI(tailnetOnly bool, si *sessionInterceptors, screenRelay bool, sockets *tailnetSockets, sameMachine bool) (*webrtc.API, error) {
	m := &webrtc.MediaEngine{}
	videoRTCPFeedback := []webrtc.RTCPFeedback{
		{Type: "goog-remb", Parameter: ""},
		{Type: "ccm", Parameter: "fir"},
		{Type: "nack", Parameter: ""},
		{Type: "nack", Parameter: "pli"},
	}
	for _, c := range []webrtc.RTPCodecParameters{
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:    webrtc.MimeTypeOpus,
				ClockRate:   opusClockRate,
				Channels:    2,
				SDPFmtpLine: "minptime=10;useinbandfec=1",
			},
			PayloadType: 111,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeG722, ClockRate: 8000},
			PayloadType:        rtp.PayloadTypeG722,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypePCMU, ClockRate: 8000},
			PayloadType:        rtp.PayloadTypePCMU,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypePCMA, ClockRate: 8000},
			PayloadType:        rtp.PayloadTypePCMA,
		},
	} {
		if screenRelay && c.MimeType != webrtc.MimeTypeOpus {
			continue
		}
		if err := m.RegisterCodec(c, webrtc.RTPCodecTypeAudio); err != nil {
			return nil, err
		}
	}

	// Omit Pion's default packetization-mode=0 H.264 entries because RFC 6184 FU-A fragmentation requires packetization-mode=1, and register H.265 and H.264 Level 5.2 profiles for 4K/120fps browsers.
	for _, c := range []webrtc.RTPCodecParameters{
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeH265,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  h265Main10Fmtp,
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 118,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  "apt=118",
				RTCPFeedback: nil,
			},
			PayloadType: 119,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeH265,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  h265MainFmtp,
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 116,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  "apt=116",
				RTCPFeedback: nil,
			},
			PayloadType: 117,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeH264,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  h264HighL52Fmtp,
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 112,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  "apt=112",
				RTCPFeedback: nil,
			},
			PayloadType: 113,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeH264,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  h264ConstrainedHighL52Fmtp,
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 114,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  "apt=114",
				RTCPFeedback: nil,
			},
			PayloadType: 115,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeH264,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  h264ConstrainedBaseL52Fmtp,
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 106,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  "apt=106",
				RTCPFeedback: nil,
			},
			PayloadType: 107,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeH264,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  h264BaselineL52Fmtp,
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 102,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  "apt=102",
				RTCPFeedback: nil,
			},
			PayloadType: 103,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeH264,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  h264MainL52Fmtp,
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 127,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  "apt=127",
				RTCPFeedback: nil,
			},
			PayloadType: 125,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeVP8,
				ClockRate:    videoRTPClockRate,
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 96,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  "apt=96",
				RTCPFeedback: nil,
			},
			PayloadType: 97,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeVP9,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  "profile-id=0",
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 98,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  "apt=98",
				RTCPFeedback: nil,
			},
			PayloadType: 99,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeVP9,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  "profile-id=2",
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 100,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  "apt=100",
				RTCPFeedback: nil,
			},
			PayloadType: 101,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeAV1,
				ClockRate:    videoRTPClockRate,
				RTCPFeedback: videoRTCPFeedback,
			},
			PayloadType: 45,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     webrtc.MimeTypeRTX,
				ClockRate:    videoRTPClockRate,
				SDPFmtpLine:  "apt=45",
				RTCPFeedback: nil,
			},
			PayloadType: 46,
		},
	} {
		// relayHostScreenTrack forwards only VP8 and Opus without transcoding.
		if screenRelay && c.MimeType != webrtc.MimeTypeVP8 && !(c.MimeType == webrtc.MimeTypeRTX && c.SDPFmtpLine == "apt=96") {
			continue
		}
		if err := m.RegisterCodec(c, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
	}
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptorsWithOptions(
		m,
		ir,
		webrtc.WithNackResponderOptions(nack.ResponderSize(nackResponderHistory)),
		webrtc.WithNackGeneratorOptions(nack.GeneratorSize(nackGeneratorHistory),
			nack.GeneratorInterval(nackGeneratorInterval), nack.GeneratorMaxNacksPerPacket(nackMaxRetriesPerPacket)),
	); err != nil {
		return nil, err
	}
	for _, uri := range []string{
		"urn:ietf:params:rtp-hdrext:sdes:mid",
		"urn:ietf:params:rtp-hdrext:sdes:rtp-stream-id",
		"urn:ietf:params:rtp-hdrext:sdes:repaired-rtp-stream-id",
	} {
		if err := m.RegisterHeaderExtension(
			webrtc.RTPHeaderExtensionCapability{URI: uri}, webrtc.RTPCodecTypeVideo,
		); err != nil {
			return nil, err
		}
	}
	if si != nil && si.playout != nil {
		if err := m.RegisterHeaderExtension(
			webrtc.RTPHeaderExtensionCapability{URI: playoutDelayURI}, webrtc.RTPCodecTypeVideo,
		); err != nil {
			return nil, err
		}
		ir.Add(playoutDelayFactory{si.playout})
	}
	if bwe := si.estimator(); bwe != nil {
		if err := bwe.register(m, ir); err != nil {
			return nil, err
		}
	}

	se := webrtc.SettingEngine{}
	se.SetReceiveMTU(rtpReceiveMTU)
	se.SetSCTPMaxReceiveBufferSize(sctpMaxReceiveBufferSize)
	se.SetSCTPMaxMessageSize(sctpMaxMessageSize)
	switch {
	case sameMachine:
		se.SetRemoteIPFilter(sameMachineIPFilter())
	case tailnetOnly:
		se.SetIPFilter(TailnetIPFilter(true))
		se.SetRemoteIPFilter(TailnetIPFilter(false))
		sockets.apply(&se)
	}
	opts := []func(*webrtc.API){
		webrtc.WithMediaEngine(m),
		webrtc.WithInterceptorRegistry(ir),
		webrtc.WithSettingEngine(se),
	}
	return webrtc.NewAPI(opts...), nil
}

func NewPionPeerSession(cfg PionPeerConfig) (*PionPeerSession, error) {
	if strings.TrimSpace(cfg.PeerID) == "" {
		return nil, errors.New("peer ID is required")
	}

	rtcCfg := webrtc.Configuration{}
	if !cfg.TailnetOnly {
		rtcCfg = buildWebRTCConfig(cfg.ICE)
	}
	bwe, playout := newSendEstimator(), &playoutDelay{}
	var sockets *tailnetSockets
	sameMachine := cfg.TailnetOnly && cfg.SameMachine
	if cfg.TailnetOnly && !sameMachine {
		sockets = openTailnetSockets(cfg.TailnetListen)
	}
	created := false
	defer func() {
		if !created {
			_ = sockets.Close()
		}
	}()
	api, err := newPeerAPI(cfg.TailnetOnly, &sessionInterceptors{bwe: bwe, playout: playout}, cfg.PeerID == HostScreenPublisherID, sockets, sameMachine)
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
		playout.setScreenSender(videoSender)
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
			videoMTU,
			111,
			0,
			&codecs.OpusPayloader{},
			rtp.NewRandomSequencer(),
			opusClockRate,
		)
	}

	sess := &PionPeerSession{
		peerID:          cfg.PeerID,
		cfg:             cfg,
		pc:              pc,
		sockets:         sockets,
		videoCodec:      videoCodec,
		videoTrack:      videoTrack,
		videoSender:     videoSender,
		audioTrack:      audioTrack,
		bwe:             bwe,
		playout:         playout,
		videoPacketizer: videoPacketizer,
		audioPacketizer: audioPacketizer,
		channels:        make(map[DataChannelLabel]*webrtc.DataChannel),
		channelCancel:   make(map[DataChannelLabel]context.CancelFunc),
		channelLowCh:    make(map[DataChannelLabel]chan struct{}),
	}

	if videoTrack != nil {
		sess.installVideoQueue(videoTrack, videoCodec, nil)
	}

	pc.OnICEGatheringStateChange(func(state webrtc.ICEGatheringState) {
		if state == webrtc.ICEGatheringStateGathering {
			sess.mu.Lock()
			sess.localICEAddresses = nil
			sess.mu.Unlock()
		}
	})
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		sess.rememberGatheredLocalICEAddress(c)
		sess.countCandidate(true, candidateKind(c.Typ.String(), c.Address))
		if cfg.OnICECandidate == nil {
			return
		}
		raw, err := json.Marshal(c.ToJSON())
		if err == nil {
			cfg.OnICECandidate(sess.peerID, string(raw))
		}
	})

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		st := sess.Stats()
		sess.mu.RLock()
		st.Candidates = sess.iceTally.String()
		sess.mu.RUnlock()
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

	created = true
	return sess, nil
}

func (s *PionPeerSession) countCandidate(local bool, kind string) {
	s.mu.Lock()
	s.iceTally.add(local, kind)
	s.mu.Unlock()
}

func (s *PionPeerSession) rememberGatheredLocalICEAddress(c *webrtc.ICECandidate) {
	if c.Typ != webrtc.ICECandidateTypeHost || c.Protocol != webrtc.ICEProtocolUDP || c.Port == 0 {
		return
	}
	ip, err := netip.ParseAddr(c.Address)
	ip = ip.Unmap()
	if err != nil || ip.IsUnspecified() || ip.IsMulticast() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.localICEAddresses == nil {
		s.localICEAddresses = make(map[netip.AddrPort]struct{})
	}
	s.localICEAddresses[netip.AddrPortFrom(ip, c.Port)] = struct{}{}
}

func (s *PionPeerSession) PeerID() string {
	return s.peerID
}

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

func (s *PionPeerSession) SetRemoteAnswer(_ context.Context, answerSDP string) error {
	_, err := s.ApplyRemoteAnswer(answerSDP)
	return err
}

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
	s.flushPendingICE()
	needsFollowUp = s.pendingRenegotiate
	s.pendingRenegotiate = false
	return needsFollowUp, nil
}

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

func (s *PionPeerSession) SetRemoteOffer(ctx context.Context, offerSDP string) (string, error) {
	answer, _, err := s.ApplyRemoteOffer(ctx, offerSDP)
	return answer, err
}

func (s *PionPeerSession) ApplyRemoteOffer(_ context.Context, offerSDP string) (answerSDP string, needsFollowUp bool, err error) {
	if strings.TrimSpace(offerSDP) == "" {
		return "", false, errors.New("offer SDP must not be empty")
	}
	s.sigMu.Lock()
	defer s.sigMu.Unlock()

	// The browser rolls back its colliding offer and retries after answering ours.
	if s.pc.SignalingState() == webrtc.SignalingStateHaveLocalOffer {
		return "", false, ErrOfferCollision
	}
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
	s.flushPendingICE()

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
	s.iceTally.add(false, remoteCandidateKind(init.Candidate))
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

func (s *PionPeerSession) SendData(ctx context.Context, label DataChannelLabel, payload []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.RLock()
	dc, ok := s.channels[label]
	closed := s.closed
	s.mu.RUnlock()

	if closed || !ok || dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return fmt.Errorf("%w: %s", ErrChannelNotOpen, label)
	}
	return dc.SendText(string(payload))
}

const (
	fileDataBufferedHighWater uint64 = 4 * 1024 * 1024
	fileDataBufferedLowWater  uint64 = 512 * 1024
)

var errSendPermissionRevoked = errors.New("data channel send permission revoked")

func (s *PionPeerSession) SendBinary(ctx context.Context, label DataChannelLabel, payload []byte) error {
	return s.sendBinaryIf(ctx, label, payload, nil)
}

func (s *PionPeerSession) sendBinaryIf(ctx context.Context, label DataChannelLabel, payload []byte, allowed func() bool) error {
	s.mu.RLock()
	dc, ok := s.channels[label]
	lowCh := s.channelLowCh[label]
	closed := s.closed
	s.mu.RUnlock()

	if closed || !ok || dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return fmt.Errorf("%w: %s", ErrChannelNotOpen, label)
	}

	if dc.BufferedAmount() >= fileDataBufferedHighWater {
		if err := waitForDataChannelDrain(ctx, dc, label, lowCh, allowed); err != nil {
			return err
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if allowed != nil && !allowed() {
		return errSendPermissionRevoked
	}
	return dc.Send(payload)
}

type dataChannelBuffer interface {
	ReadyState() webrtc.DataChannelState
	BufferedAmount() uint64
}

func waitForDataChannelDrain(ctx context.Context, dc dataChannelBuffer, label DataChannelLabel, lowCh <-chan struct{}, allowed func() bool) error {
	interval := 15 * time.Millisecond
	if lowCh == nil {
		interval = 5 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for dc.BufferedAmount() >= fileDataBufferedHighWater {
		if dc.ReadyState() != webrtc.DataChannelStateOpen {
			return fmt.Errorf("%w: %s", ErrChannelNotOpen, label)
		}
		if allowed != nil && !allowed() {
			return errSendPermissionRevoked
		}
		select {
		case <-lowCh:
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return nil
}

func (s *PionPeerSession) RemoteCodecCaps() PeerCodecCaps {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.remoteCodecCaps
}

func (s *PionPeerSession) VideoCodec() string {
	s.sampleMu.Lock()
	defer s.sampleMu.Unlock()
	return s.videoCodec
}

func (s *PionPeerSession) installVideoQueue(track *webrtc.TrackLocalStaticRTP, codec string, publisher *PionPeerSession) {
	q := newVideoQueue(track, codec, func() {
		if s.cfg.OnKeyframeRequest != nil {
			s.cfg.OnKeyframeRequest(s.peerID)
		}
	})
	q.setPublisher(publisher)
	if s.videoSender != nil {
		if enc := s.videoSender.GetParameters().Encodings; len(enc) == 1 {
			q.ssrc = enc[0].SSRC
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.videoOut.Swap(q).close()
		if s.videoSender != nil {
			go q.drainFeedback(s.videoSender)
		}
	}
}

// Replacing the track allocates a fresh RFC 3550 SSRC so independent sources cannot collide on sequence numbers or RFC 3711 SRTP replay state.
func (s *PionPeerSession) syncScreenSource(resolve func(PeerCodecCaps) (string, *PionPeerSession)) (bool, error) {
	s.sampleMu.Lock()
	defer s.sampleMu.Unlock()
	target, publisher := resolve(s.RemoteCodecCaps())
	q := s.videoOut.Load()
	if s.cfg.PublisherOnly || (q != nil && q.codec == target && q.matchesPublisher(publisher)) {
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
	q.close()
	if s.videoSender != nil {
		if err = s.pc.RemoveTrack(s.videoSender); err != nil {
			return false, err
		}
		s.videoSender = nil
	}
	sender, err := s.pc.AddTrack(newTrack)
	if err != nil {
		return false, err
	}
	s.videoCodec = target
	s.videoTrack = newTrack
	s.videoSender = sender
	s.playout.setScreenSender(sender)
	s.videoPacketizer = newPacketizer
	s.lastVideoSampleAt = time.Time{}
	s.installVideoQueue(newTrack, target, publisher)
	return true, nil
}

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

const rtpReceiveMTU = 1500

type syncAudioRTPReader struct {
	buf    [rtpReceiveMTU]byte
	packet rtp.Packet
}

func (r *syncAudioRTPReader) read(read func([]byte) (int, interceptor.Attributes, error), handle func(*rtp.Packet) error) error {
	n, _, err := read(r.buf[:])
	if err != nil {
		return err
	}
	r.packet = rtp.Packet{}
	if err := r.packet.Unmarshal(r.buf[:n]); err != nil {
		return err
	}
	return handle(&r.packet)
}

func (s *PionPeerSession) WriteAudioRTP(pkt *rtp.Packet) error {
	if s.audioTrack == nil || pkt == nil {
		return errors.New("audio track not initialized")
	}
	pktCopy := *pkt
	return s.audioTrack.WriteRTP(&pktCopy)
}

func (s *PionPeerSession) WriteVideoSample(data []byte, duration time.Duration) error {
	return s.WriteVideoSampleForCodec("vp8", data, duration)
}

func (s *PionPeerSession) WriteVideoSampleForCodec(codec string, data []byte, duration time.Duration) error {
	reqCodec := normalizeVideoCodec(codec)
	s.sampleMu.Lock()
	if s.videoTrack == nil || s.videoPacketizer == nil {
		s.sampleMu.Unlock()
		return errors.New("video track not initialized")
	}
	if s.videoCodec != reqCodec {
		s.sampleMu.Unlock()
		return nil
	}
	packets := packetizeVideo(s.videoPacketizer, &s.lastVideoSampleAt, data, duration)
	track := s.videoTrack
	s.sampleMu.Unlock()
	return writePacedVideo(track, packets, videoPace, nil)
}

func packetizeVideo(packetizer rtp.Packetizer, last *time.Time, data []byte, duration time.Duration) []*rtp.Packet {
	now := time.Now()
	if !last.IsZero() {
		duration = now.Sub(*last)
	}
	*last = now
	duration = min(max(duration, time.Millisecond), 500*time.Millisecond)
	// Pion rtp.Packetizer.Packetize advances the RTP clock after stamping packets, so SkipSamples must precede Packetize(data, 0) to apply elapsed time to the current frame.
	packetizer.SkipSamples(uint32((duration*videoRTPClockRate + time.Second/2) / time.Second))
	return packetizer.Packetize(data, 0)
}

func normalizeVideoCodec(codec string) string {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "av1", "video/av1":
		return "av1"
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

func ParseSDPCodecCaps(rawSDP string) PeerCodecCaps {
	var caps PeerCodecCaps
	for _, section := range strings.Split(rawSDP, "\nm=") {
		section = strings.TrimSpace(section)
		if !strings.HasPrefix(section, "m=") {
			section = "m=" + section
		}
		lines := strings.Split(section, "\n")
		media := strings.Fields(lines[0])
		if len(media) < 4 || media[0] != "m=video" || media[1] == "0" {
			continue
		}
		offered := map[string]bool{}
		for _, pt := range media[3:] {
			offered[pt] = true
		}
		encodings := map[string]string{}
		formats := map[string]map[string]string{}
		receive := true
		for _, raw := range lines[1:] {
			line := strings.ToLower(strings.TrimSpace(raw))
			if line == "a=inactive" || line == "a=sendonly" {
				receive = false
			}
			if strings.HasPrefix(line, "a=rtpmap:") {
				parts := strings.Fields(strings.TrimPrefix(line, "a=rtpmap:"))
				if len(parts) == 2 && offered[parts[0]] {
					encodings[parts[0]] = parts[1]
				}
			}
			if strings.HasPrefix(line, "a=fmtp:") {
				parts := strings.Fields(strings.TrimPrefix(line, "a=fmtp:"))
				if len(parts) < 2 || !offered[parts[0]] {
					continue
				}
				params := map[string]string{}
				for _, item := range strings.Split(strings.Join(parts[1:], ""), ";") {
					key, value, ok := strings.Cut(item, "=")
					if ok {
						params[key] = value
					}
				}
				formats[parts[0]] = params
			}
		}
		if !receive {
			continue
		}
		for pt, encoding := range encodings {
			params := formats[pt]
			switch encoding {
			case "vp8/90000":
				caps.VP8 = true
			case "av1/90000":
				if profile := params["profile"]; profile == "" || profile == "0" {
					caps.AV1 = true
				}
			case "h265/90000":
				// HEVC Main (profile-id=1) and Main10 (profile-id=2) are distinct RTP profiles; only tier-flag=0 and tx-mode=SRST match registered capabilities.
				if mode := params["tx-mode"]; mode != "" && mode != "srst" {
					continue
				}
				if tier := params["tier-flag"]; tier != "" && tier != "0" {
					continue
				}
				switch params["profile-id"] {
				case "", "1":
					caps.H265 = true
				case "2":
					caps.H265Main10 = true
				}
			case "h264/90000":
				// FU-A fragmentation requires packetization-mode=1, and Pion MediaEngine requires a matching non-empty profile-level-id.
				if params["packetization-mode"] != "1" {
					continue
				}
				profile := params["profile-level-id"]
				if !isSupportedH264ProfileLevelID(profile) {
					continue
				}
				caps.H264 = true
				caps.H264High = caps.H264High || strings.HasPrefix(profile, "6400") || strings.HasPrefix(profile, "640c")
			}
		}
		break
	}
	return caps
}

func isSupportedH264ProfileLevelID(profile string) bool {
	if len(profile) != 6 {
		return false
	}
	if _, err := hex.DecodeString(profile); err != nil {
		return false
	}
	switch profile[:4] {
	case "4200", "42e0", "4d00", "6400", "640c":
		return true
	default:
		return false
	}
}

func sdpSupportsH264(offerSDP string) bool { return sdpSupportsVideoCodec(offerSDP, "h264") }

func SDPAdvertisesVideoCodec(offerSDP, codec string) bool {
	return sdpSupportsVideoCodec(offerSDP, normalizeVideoCodec(codec))
}

func sdpSupportsVideoCodec(offerSDP, codec string) bool {
	caps := ParseSDPCodecCaps(offerSDP)
	switch normalizeVideoCodec(codec) {
	case "av1":
		return caps.AV1
	case "h265_hdr":
		return caps.H265Main10
	case "h265":
		return caps.H265
	case "h264":
		return caps.H264
	case "vp8":
		return caps.VP8
	default:
		return false
	}
}

func effectivePeerCodec(preferred string, caps PeerCodecCaps) string {
	switch normalizeVideoCodec(preferred) {
	case "av1":
		if caps.AV1 {
			return "av1"
		}
		if caps.H265 {
			return "h265"
		}
		if caps.H264 {
			return "h264"
		}
		return "vp8"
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

func pickNegotiableCodecForOffer(preferred, offerSDP string) string {
	return effectivePeerCodec(preferred, ParseSDPCodecCaps(offerSDP))
}

func (s *PionPeerSession) recordRemoteSDPCodecs(rawSDP string) {
	caps := ParseSDPCodecCaps(rawSDP)
	codecsMap := map[string]bool{
		"vp8":      caps.VP8,
		"av1":      caps.AV1,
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
	case "av1":
		return NewScreenTrackForCodec("av1", "screen-video-av1", "tailassist-host")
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

func NewScreenTrackForCodec(codec, trackID, streamID string) (*webrtc.TrackLocalStaticRTP, rtp.Packetizer, error) {
	codec = normalizeVideoCodec(codec)
	var capability webrtc.RTPCodecCapability
	switch codec {
	case "av1":
		capability = webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeAV1, ClockRate: videoRTPClockRate}
	case "h265_hdr":
		capability = webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypeH265, ClockRate: videoRTPClockRate,
			SDPFmtpLine: h265Main10Fmtp,
		}
	case "h265":
		capability = webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypeH265, ClockRate: videoRTPClockRate,
			SDPFmtpLine: h265MainFmtp,
		}
	case "h264":
		capability = webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypeH264, ClockRate: videoRTPClockRate,
			SDPFmtpLine: h264ConstrainedBaseL52Fmtp,
		}
	default:
		capability = webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8}
	}
	track, err := webrtc.NewTrackLocalStaticRTP(capability, trackID, streamID)
	if err != nil {
		return nil, nil, err
	}
	return track, newVideoPacketizer(codec), nil
}

const videoMTU = 1140

func newVideoPacketizer(codec string) rtp.Packetizer {
	return videoPacketizerWithSequencer(codec, rtp.NewRandomSequencer())
}

func videoPacketizerWithSequencer(codec string, seq rtp.Sequencer) rtp.Packetizer {
	var payloadType uint8
	var payloader rtp.Payloader
	switch codec {
	case "av1":
		payloadType, payloader = 45, &codecs.AV1Payloader{}
	case "h265_hdr":
		payloadType, payloader = 118, &codecs.H265Payloader{}
	case "h265":
		payloadType, payloader = 116, &codecs.H265Payloader{}
	case "h264":
		payloadType, payloader = 106, &h264Payloader{}
	default:
		payloadType, payloader = 96, &codecs.VP8Payloader{EnablePictureID: true}
	}
	return rtp.NewPacketizer(videoMTU, payloadType, 0, payloader, seq, videoRTPClockRate)
}

func (s *PionPeerSession) WriteAudioSample(data []byte, duration time.Duration) error {
	if s.audioTrack == nil || s.audioPacketizer == nil {
		return errors.New("audio track not initialized")
	}
	samples := uint32(duration.Seconds() * opusClockRate)
	if samples == 0 {
		samples = opusDefaultFrameSamples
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

func (q *videoQueue) drainFeedback(sender *webrtc.RTPSender) {
	for {
		pkts, _, err := sender.ReadRTCP()
		if err != nil || q.closed.Load() {
			return
		}
		for _, pkt := range pkts {
			q.feedback(pkt)
		}
	}
}

func (q *videoQueue) feedback(packet rtcp.Packet) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch p := packet.(type) {
	case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
		q.requestLocked()
	case *rtcp.ReceiverReport:
		q.recordLossLocked(p.Reports)
	case *rtcp.SenderReport:
		q.recordLossLocked(p.Reports)
	case *rtcp.ReceiverEstimatedMaximumBitrate:
		if p.Bitrate > 0 && p.Bitrate <= 1e10 {
			q.bitrateKbps, q.bitrateAt = max(1, int(p.Bitrate/1000)), time.Now()
		}
	}
}

func (q *videoQueue) recordLossLocked(reports []rtcp.ReceptionReport) {
	for _, report := range reports {
		if report.SSRC == uint32(q.ssrc) {
			q.loss, q.lossAt = float64(report.FractionLost)/256, time.Now()
			break
		}
	}
}

func (s *PionPeerSession) SendEstimateKbps() int {
	if s == nil {
		return 0
	}
	return s.bwe.estimateKbps()
}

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
		st.bitrateIsTarget = true
		return st
	}

	q := s.videoOut.Load()
	report := s.pc.GetStats()
	if pair, ok := s.pc.SCTP().Transport().ICETransport().GetSelectedCandidatePairStats(); ok {
		applySelectedPair(&st, report, pair)
	}

	var (
		rrLoss       float64
		rrRTT        float64
		bytesSent    uint64
		sampledAt    = time.Now()
		haveRemote   bool
		haveOutbound bool
	)
	for _, entry := range report {
		switch stat := entry.(type) {
		case webrtc.RemoteInboundRTPStreamStats:
			if stat.Kind != "video" || (q != nil && q.ssrc != 0 && stat.SSRC != q.ssrc) {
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
			if stat.Kind == "video" && (q == nil || q.ssrc == 0 || stat.SSRC == q.ssrc) {
				bytesSent = stat.BytesSent
				haveOutbound = true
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
	} else if rtcpRTT, ok := s.bwe.rtcpRTTMillis(); ok {
		// Pion WebRTC v4 GetStats does not populate RemoteInboundRTPStreamStats, so fall back to RFC 3550 RTCP Receiver Report RTT to avoid stale ICE STUN RTT.
		st.RTTMillis = rtcpRTT
	}
	if haveOutbound {
		if prevBytes > 0 && !prevAt.IsZero() && bytesSent >= prevBytes {
			if elapsed := sampledAt.Sub(prevAt).Seconds(); elapsed > 0 {
				st.SendBitrateKbps = int(float64(bytesSent-prevBytes) * 8 / elapsed / 1000)
			}
		}
		s.mu.Lock()
		s.prevBytesSent = bytesSent
		s.prevStatsAt = sampledAt
		s.mu.Unlock()
	} else if kbps := s.bwe.sendBitrateKbps(); kbps > 0 {
		st.SendBitrateKbps = kbps
	}

	if kbps := s.bwe.estimateKbps(); kbps > 0 {
		st.BitrateKbps = kbps
	}
	if q != nil {
		q.observe(&st)
	}
	profile := SelectVideoProfile(st)
	st.QualityProfile = profile.Name
	st.TargetFPS = profile.TargetFPS
	if st.BitrateKbps == 0 && st.SendBitrateKbps == 0 {
		st.BitrateKbps = profile.BitrateKbps
		st.bitrateIsTarget = true
	}
	return st
}

func applySelectedPair(st *QualityStats, report webrtc.StatsReport, pair webrtc.ICECandidatePairStats) {
	st.RTTMillis = pair.CurrentRoundTripTime * 1000
	st.BitrateKbps = int(pair.AvailableOutgoingBitrate / 1000)
	local, _ := report[pair.LocalCandidateID].(webrtc.ICECandidateStats)
	remote, _ := report[pair.RemoteCandidateID].(webrtc.ICECandidateStats)
	st.RelayedViaDERP = local.CandidateType == webrtc.ICECandidateTypeRelay ||
		remote.CandidateType == webrtc.ICECandidateTypeRelay
	if local.CandidateType != webrtc.ICECandidateTypeUnknown {
		st.CandidateType = local.CandidateType.String()
	} else if remote.CandidateType != webrtc.ICECandidateTypeUnknown {
		st.CandidateType = remote.CandidateType.String()
	}
}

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

func (s *PionPeerSession) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.localICEAddresses = nil
	s.videoOut.Swap(nil).close()
	for _, cancel := range s.channelCancel {
		cancel()
	}
	closedChannels := s.channels
	s.channels = nil
	clear(s.channelCancel)
	clear(s.channelLowCh)
	s.mu.Unlock()

	for label := range closedChannels {
		s.channelClosed(label)
	}
	err := s.pc.Close()
	_ = s.sockets.Close()
	return err
}

func (s *PionPeerSession) channelClosed(label DataChannelLabel) {
	if s.cfg.OnDataChannelClose != nil {
		s.cfg.OnDataChannelClose(s.peerID, label)
	}
}

func (s *PionPeerSession) attachDataChannel(dc *webrtc.DataChannel) {
	label := DataChannelLabel(dc.Label())
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = dc.Close()
		return
	}
	prev := s.channels[label]
	if prev == dc {
		s.mu.Unlock()
		return
	}
	// DataChannel.Close stops writes but Pion can still deliver OnMessage callbacks until the remote SCTP reset arrives, so cancel the previous channel context first.
	if stop := s.channelCancel[label]; stop != nil {
		stop()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.channelCancel[label] = cancel
	s.channels[label] = dc
	if label == ChannelFileData {
		lowCh := make(chan struct{}, 1)
		s.channelLowCh[label] = lowCh
		dc.SetBufferedAmountLowThreshold(fileDataBufferedLowWater)
		dc.OnBufferedAmountLow(func() {
			select {
			case lowCh <- struct{}{}:
			default:
			}
		})
	}
	s.mu.Unlock()

	if prev != nil {
		s.channelClosed(label)
		_ = prev.Close()
	}
	dc.OnClose(func() {
		cancel()
		s.mu.Lock()
		current := s.channels[label] == dc
		if current {
			delete(s.channels, label)
			delete(s.channelCancel, label)
			delete(s.channelLowCh, label)
		}
		s.mu.Unlock()
		if current {
			s.channelClosed(label)
		}
	})
	dc.OnOpen(func() {
		if s.cfg.OnDataChannelOpen != nil && ctx.Err() == nil {
			s.cfg.OnDataChannelOpen(s.peerID, label)
		}
	})

	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		if s.cfg.Router != nil && ctx.Err() == nil {
			_ = s.cfg.Router.Route(ctx, s.cfg.RoomID, s.peerID, label, msg.Data)
		}
	})
}

func (s *PionPeerSession) flushPendingICE() {
	s.mu.Lock()
	s.remoteDescOK = true
	queued := s.pendingICE
	s.pendingICE = nil
	s.mu.Unlock()

	for _, cand := range queued {
		_ = s.pc.AddICECandidate(cand)
	}
}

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

func (s *PionPeerSession) SupportsVideoCodec(codec string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.remoteVideoCodecs[normalizeVideoCodec(codec)]
}
