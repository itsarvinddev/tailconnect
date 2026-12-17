package rtc

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// ManagerConfig configures the host-side WebRTC PeerConnection registry.
type ManagerConfig struct {
	ICE                     ICEConfig
	Router                  *DataChannelRouter
	OnICECandidate          func(roomID, peerID, candidateJSON string)
	OnStateChange           func(roomID, peerID string, state webrtc.PeerConnectionState, stats QualityStats)
	OnChannelOpen           func(roomID, peerID string, label DataChannelLabel)
	OnChannelClose          func(roomID, peerID string, label DataChannelLabel)
	OnRenegotiateOffer      func(roomID, peerID, offerSDP string)
	OnNativeKeyframeRequest func()
	OnViewerCodecCaps       func(roomID, peerID string, caps PeerCodecCaps)
}

type roomRTCState struct {
	peers         map[string]*PionPeerSession
	allPeers      []*PionPeerSession // immutable until the next membership change
	peerSnap      []*PionPeerSession // viewer-only prefix of allPeers for RTP fan-out
	screenPub     *PionPeerSession
	screenPubSSRC uint32
	lastPLIAt     time.Time
	renegTimers   map[string]*time.Timer
	sfu           *HostMiniSFU
	anyConnected  bool
	anyRelayed    bool
}

// Manager owns active PionPeerSession instances per signaling room.
type Manager struct {
	cfg ManagerConfig

	mu                  sync.RWMutex
	rooms               map[string]*roomRTCState
	tailnetOnly         map[string]bool
	nativeTargets       atomic.Pointer[[]*PionPeerSession]
	preferredVideoCodec string
	lastNativeRequest   time.Time
	requestingNative    bool

	// One native encoder feeds all compatible viewers. Serialize complete
	// frames independently of membership changes, audio and control traffic.
	videoMu     sync.Mutex
	nativeVideo map[string]*videoSource
}

type videoSource struct {
	seq          rtp.Sequencer
	workspace    h264Workspace
	packetizer   rtp.Packetizer
	lastSampleAt time.Time
}

// NewManager constructs a host WebRTC Manager.
func NewManager(cfg ManagerConfig) *Manager {
	if cfg.Router == nil {
		cfg.Router = NewDataChannelRouter()
	}
	return &Manager{
		cfg:                 cfg,
		rooms:               make(map[string]*roomRTCState),
		tailnetOnly:         make(map[string]bool),
		preferredVideoCodec: "vp8",
	}
}

// SetRoomTailnetOnly records whether roomID's PeerConnections must restrict ICE
// to Tailscale addresses. The policy is stored separately from roomRTCState so
// it can be set before the first SDP offer creates the room.
func (m *Manager) SetRoomTailnetOnly(roomID string, enabled bool) {
	if roomID == "" {
		return
	}
	m.mu.Lock()
	if enabled {
		m.tailnetOnly[roomID] = true
	} else {
		delete(m.tailnetOnly, roomID)
	}
	m.mu.Unlock()
}

// RoomTailnetOnly reports whether roomID enforces Tailscale-only ICE.
func (m *Manager) RoomTailnetOnly(roomID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.tailnetOnly[roomID]
}

// PreferredVideoCodec returns the current screen video codec ("vp8" or "h264").
func (m *Manager) PreferredVideoCodec() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.preferredVideoCodec == "" {
		return "vp8"
	}
	return m.preferredVideoCodec
}

// SetPreferredVideoCodec updates the preferred screen codec for native capture
// and renegotiates any existing viewer PeerConnections whose active track codec
// differs from the best negotiable codec for their advertised capabilities.
func (m *Manager) SetPreferredVideoCodec(codec string) {
	target := normalizeVideoCodec(codec)
	m.mu.Lock()
	m.preferredVideoCodec = target
	type peerRef struct {
		roomID string
		peerID string
		sess   *PionPeerSession
	}
	var toUpdate []peerRef
	for roomID, rs := range m.rooms {
		if rs.screenPub != nil {
			continue
		}
		for peerID, sess := range rs.peers {
			if sess.cfg.PublisherOnly {
				continue
			}
			toUpdate = append(toUpdate, peerRef{roomID: roomID, peerID: peerID, sess: sess})
		}
	}
	m.mu.Unlock()

	for _, ref := range toUpdate {
		if m.syncViewerSource(ref.roomID, ref.sess) {
			m.schedulePeerRenegotiation(ref.roomID, ref.peerID)
		}
	}
}

func (m *Manager) screenSource(roomID string) (string, *PionPeerSession) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if rs := m.rooms[roomID]; rs != nil && rs.screenPub != nil {
		return "vp8", rs.screenPub
	}
	return m.preferredVideoCodec, nil
}

func (m *Manager) syncViewerSource(roomID string, peer *PionPeerSession) bool {
	peer.sampleMu.Lock()
	defer peer.sampleMu.Unlock()
	codec, pub := m.screenSource(roomID)
	changed, err := peer.setScreenSourceLocked(effectivePeerCodec(codec, peer.RemoteCodecCaps()), pub)
	return err == nil && changed
}

func (m *Manager) syncRoomSource(roomID string) {
	for _, peer := range m.relayTargets(roomID, nil) {
		if m.syncViewerSource(roomID, peer) {
			m.schedulePeerRenegotiation(roomID, peer.peerID)
		}
	}
}

// Cut off a stale writer immediately, before doing SDP work outside m.mu.
func (rs *roomRTCState) setScreenPublisher(pub *PionPeerSession) {
	if rs.screenPub == pub {
		return
	}
	rs.screenPub = pub
	rs.screenPubSSRC = 0
	rs.lastPLIAt = time.Time{}
	for _, peer := range rs.peerSnap {
		peer.videoOut.Load().switchPublisher(pub)
	}
}

// CommonViewerCodecCaps returns the intersection of SDP video codec support
// across all connected non-publisher viewers across active rooms.
func (m *Manager) CommonViewerCodecCaps() (caps PeerCodecCaps, hasViewers bool) {
	return m.CommonViewerCodecCapsForRoom("")
}

// CommonViewerCodecCapsForRoom considers only the audience of this native
// capture. An empty owner preserves legacy unscoped capture.
func (m *Manager) CommonViewerCodecCapsForRoom(owner string) (caps PeerCodecCaps, hasViewers bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for roomID, rs := range m.rooms {
		if (owner != "" && roomID != owner) || rs.screenPub != nil {
			continue
		}
		for _, sess := range rs.peers {
			if sess.cfg.PublisherOnly {
				continue
			}
			c := sess.RemoteCodecCaps()
			if !hasViewers {
				caps = c
				hasViewers = true
			} else {
				caps.VP8 = caps.VP8 && c.VP8
				caps.AV1 = caps.AV1 && c.AV1
				caps.H265Main10 = caps.H265Main10 && c.H265Main10
				caps.H265 = caps.H265 && c.H265
				caps.H264High = caps.H264High && c.H264High
				caps.H264 = caps.H264 && c.H264
			}
		}
	}
	return caps, hasViewers
}

// Router returns the shared DataChannelRouter for registering subsystem handlers.
func (m *Manager) Router() *DataChannelRouter {
	return m.cfg.Router
}

// HandleOffer creates (or renegotiates/replaces) a PionPeerSession for (roomID, peerID)
// and returns the host's SDP answer.
//
//   - If peerID already has an active PeerConnection carrying the same ICE ufrag,
//     the offer is applied in-place as a WebRTC renegotiation (for example, when a
//     participant enables their Meet microphone or camera mid-session) without
//     interrupting DataChannels or screen video.
//   - When peerID is HostScreenPublisherID, the session acts as the room's screen
//     publisher and relays VP8/Opus frames directly to viewers.
//   - When peerID is HostMeetPeerID, the session joins the room's HostMiniSFU for
//     bidirectional voice/video without receiving the host's own screen back.
func (m *Manager) HandleOffer(ctx context.Context, roomID, peerID, offerSDP string) (string, error) {
	isHostPublisher := peerID == HostScreenPublisherID
	isHostMeet := peerID == HostMeetPeerID
	isPeerScreenPub := IsPeerScreenPublisher(peerID)

	// Fast path: in-place renegotiation on an existing PeerConnection (matching ICE ufrag).
	if !isHostPublisher && !isPeerScreenPub {
		if existing := m.getPeer(roomID, peerID); existing != nil && existing.MatchesRemoteICEUfrag(offerSDP) {
			answerSDP, needsFollowUp, err := existing.ApplyRemoteOffer(ctx, offerSDP)
			if err != nil {
				return "", err
			}
			if m.getPeer(roomID, peerID) != existing {
				return "", ErrPeerNotFound
			}
			if !isHostMeet && !existing.cfg.PublisherOnly {
				if m.syncViewerSource(roomID, existing) {
					needsFollowUp = true
				}
			}
			if needsFollowUp {
				m.schedulePeerRenegotiation(roomID, peerID)
			}
			if !isHostMeet && m.cfg.OnViewerCodecCaps != nil {
				m.cfg.OnViewerCodecCaps(roomID, peerID, existing.RemoteCodecCaps())
			}
			return answerSDP, nil
		}
	}

	preferred, source := m.screenSource(roomID)
	videoCodec := pickNegotiableCodecForOffer(preferred, offerSDP)

	var sess *PionPeerSession
	var err error
	// Peer IDs survive reconnects. A late callback or offer result must
	// belong to the connection currently registered for this ID.
	current := func() bool { return m.getPeer(roomID, peerID) == sess }
	sess, err = NewPionPeerSession(PionPeerConfig{
		RoomID:        roomID,
		PeerID:        peerID,
		ICE:           m.cfg.ICE,
		Router:        m.cfg.Router,
		PublisherOnly: isHostPublisher || isHostMeet || isPeerScreenPub,
		VideoCodec:    videoCodec,
		TailnetOnly:   m.RoomTailnetOnly(roomID),
		OnICECandidate: func(pid, candidateJSON string) {
			if m.cfg.OnICECandidate != nil && current() {
				m.cfg.OnICECandidate(roomID, pid, candidateJSON)
			}
		},
		OnStateChange: func(pid string, state webrtc.PeerConnectionState, stats QualityStats) {
			if !current() {
				return
			}
			if state == webrtc.PeerConnectionStateConnected {
				m.mu.Lock()
				if rs, ok := m.rooms[roomID]; ok && rs.peers[pid] == sess {
					if !isHostPublisher && !isPeerScreenPub {
						rs.anyConnected = true
						if stats.RelayedViaDERP {
							rs.anyRelayed = true
						}
					}
				}
				m.mu.Unlock()
				if !isHostPublisher && !isHostMeet && !isPeerScreenPub {
					// Immediately request a fresh keyframe from the host screen publisher
					// (with one short follow-up) so newly connected viewers render crisp video immediately.
					m.RequestRoomKeyframe(roomID)
					go func() {
						time.Sleep(450 * time.Millisecond)
						if current() {
							m.RequestRoomKeyframe(roomID)
						}
					}()
				}
			}
			if m.cfg.OnStateChange != nil {
				m.cfg.OnStateChange(roomID, pid, state, stats)
			}
		},
		OnDataChannelClose: func(pid string, label DataChannelLabel) {
			if m.cfg.OnChannelClose != nil {
				m.cfg.OnChannelClose(roomID, pid, label)
			}
		},
		OnDataChannelOpen: func(pid string, label DataChannelLabel) {
			if m.cfg.OnChannelOpen != nil && current() {
				m.cfg.OnChannelOpen(roomID, pid, label)
			}
		},
		OnTrack: func(_ string, remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
			if isHostPublisher && current() {
				go m.relayHostScreenTrack(roomID, sess, remote)
			}
		},
		OnKeyframeRequest: func(_ string) {
			if !isHostPublisher && !isHostMeet && !isPeerScreenPub && current() {
				m.RequestRoomKeyframe(roomID)
			}
		},
	})
	if err != nil {
		return "", err
	}

	if q := sess.videoOut.Load(); q != nil {
		q.publisher = source
	} // not published to any producer yet
	m.mu.Lock()
	rs, ok := m.rooms[roomID]
	if !ok {
		rs = &roomRTCState{
			peers:       make(map[string]*PionPeerSession),
			renegTimers: make(map[string]*time.Timer),
			sfu: NewHostMiniSFU(MiniSFUConfig{
				MaxPeers: m.cfg.ICE.MaxMeetPeers,
				OnPeerNeedsOffer: func(targetPeerID string) {
					m.schedulePeerRenegotiation(roomID, targetPeerID)
				},
			}),
		}
		m.rooms[roomID] = rs
	}
	var prev *PionPeerSession
	if isHostPublisher {
		prev = rs.screenPub
		rs.setScreenPublisher(sess)
	} else {
		prev = rs.peers[peerID]
		if timer := rs.renegTimers[peerID]; timer != nil {
			timer.Stop()
			delete(rs.renegTimers, peerID)
		}
		rs.peers[peerID] = sess
		rs.rebuildPeerSnapLocked()
	}
	m.rebuildNativeTargetsLocked()
	sfu := rs.sfu
	m.mu.Unlock()
	m.releaseUnusedVideo()

	if prev != nil {
		if !isHostPublisher && sfu != nil {
			sfu.removePeerIfCurrent(peerID, prev)
		}
		_ = prev.Close()
	}

	// Complete initial SDP offer/answer FIRST before attaching already-published
	// Meet tracks in HostMiniSFU so the initial answer matches the browser's
	// offer m-lines cleanly; any existing Meet tracks then trigger a single
	// host-initiated renegotiation offer via OnPeerNeedsOffer.
	answerSDP, needsFollowUp, err := sess.ApplyRemoteOffer(ctx, offerSDP)
	if err != nil {
		m.removePeerIfCurrent(roomID, peerID, sess)
		return "", err
	}
	if !current() {
		return "", ErrPeerNotFound
	}
	if isHostPublisher {
		m.syncRoomSource(roomID)
	} else {
		if !sess.cfg.PublisherOnly && m.syncViewerSource(roomID, sess) {
			needsFollowUp = true
		}
		if sfu != nil {
			_ = sfu.addPeerIfCurrent(sess, current)
		}
	}
	if !current() {
		return "", ErrPeerNotFound
	}
	if needsFollowUp {
		m.schedulePeerRenegotiation(roomID, peerID)
	}
	if !isHostPublisher && !isHostMeet && !isPeerScreenPub && m.cfg.OnViewerCodecCaps != nil {
		m.cfg.OnViewerCodecCaps(roomID, peerID, sess.RemoteCodecCaps())
	}
	return answerSDP, nil
}

// HandleAnswer applies a browser/peer SDP answer to a host-initiated Mini-SFU
// renegotiation offer.
func (m *Manager) HandleAnswer(_ context.Context, roomID, peerID, answerSDP string) error {
	sess := m.getPeer(roomID, peerID)
	if sess == nil {
		return ErrPeerNotFound
	}
	needsFollowUp, err := sess.ApplyRemoteAnswer(answerSDP)
	if err != nil {
		return err
	}
	if needsFollowUp {
		m.schedulePeerRenegotiation(roomID, peerID)
	}
	if !sess.cfg.PublisherOnly {
		m.RequestRoomKeyframe(roomID)
	}
	return nil
}

// schedulePeerRenegotiation coalesces rapid track additions/removals (such as
// simultaneous mic + camera activation) into a single host-initiated SDP offer.
func (m *Manager) schedulePeerRenegotiation(roomID, peerID string) {
	if m.cfg.OnRenegotiateOffer == nil || peerID == HostScreenPublisherID || IsPeerScreenPublisher(peerID) {
		return
	}
	m.mu.Lock()
	rs, ok := m.rooms[roomID]
	if !ok {
		m.mu.Unlock()
		return
	}
	if rs.renegTimers == nil {
		rs.renegTimers = make(map[string]*time.Timer)
	}
	if prev := rs.renegTimers[peerID]; prev != nil {
		prev.Stop()
	}
	rs.renegTimers[peerID] = time.AfterFunc(40*time.Millisecond, func() {
		sess := m.getPeer(roomID, peerID)
		if sess == nil {
			return
		}
		offerSDP, ok, err := sess.CreateRenegotiationOffer()
		if err != nil || !ok || offerSDP == "" {
			return
		}
		m.cfg.OnRenegotiateOffer(roomID, peerID, offerSDP)
	})
	m.mu.Unlock()
}

// HandleICECandidate forwards an incoming trickle ICE candidate to (roomID, peerID).
func (m *Manager) HandleICECandidate(ctx context.Context, roomID, peerID, candidate string) error {
	sess := m.getPeer(roomID, peerID)
	if sess == nil {
		return ErrPeerNotFound
	}
	return sess.AddICECandidate(ctx, candidate)
}

// SendToPeer sends payload to one peer over the specified DataChannel label.
func (m *Manager) SendToPeer(ctx context.Context, roomID, peerID string, label DataChannelLabel, payload []byte) error {
	sess := m.getPeer(roomID, peerID)
	if sess == nil {
		return ErrPeerNotFound
	}
	return sess.SendData(ctx, label, payload)
}

// SendBinaryToPeer sends raw binary bytes to one peer over the specified
// DataChannel label with SCTP send-queue backpressure.
func (m *Manager) SendBinaryToPeer(ctx context.Context, roomID, peerID string, label DataChannelLabel, payload []byte) error {
	return m.SendBinaryToPeerIf(ctx, roomID, peerID, label, payload, nil)
}

// SendBinaryToPeerIf rechecks permission after waiting for SCTP backpressure.
func (m *Manager) SendBinaryToPeerIf(ctx context.Context, roomID, peerID string, label DataChannelLabel, payload []byte, allowed func() bool) error {
	sess := m.getPeer(roomID, peerID)
	if sess == nil {
		return ErrPeerNotFound
	}
	return sess.sendBinaryIf(ctx, label, payload, allowed)
}

func (m *Manager) roomPeers(roomID string) []*PionPeerSession {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if rs := m.rooms[roomID]; rs != nil {
		return rs.allPeers
	}
	return nil
}

// BroadcastRoom sends payload to every peer in roomID (optionally excluding excludePeerID).
func (m *Manager) BroadcastRoom(ctx context.Context, roomID, excludePeerID string, label DataChannelLabel, payload []byte) {
	for _, p := range m.roomPeers(roomID) {
		if p.peerID != excludePeerID {
			_ = p.SendData(ctx, label, payload)
		}
	}
}

// BroadcastAll sends payload to every active WebRTC peer across all rooms (e.g. panic cut).
func (m *Manager) BroadcastAll(ctx context.Context, label DataChannelLabel, payload []byte) {
	m.mu.RLock()
	var peers []*PionPeerSession
	for _, rs := range m.rooms {
		for _, p := range rs.peers {
			peers = append(peers, p)
		}
	}
	m.mu.RUnlock()

	for _, p := range peers {
		_ = p.SendData(ctx, label, payload)
	}
}

// The optional publisher must still own this room. A delayed OnTrack
// callback from an old session must never forward to its replacement.
func (m *Manager) relayTargets(roomID string, publisher *PionPeerSession) []*PionPeerSession {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rs := m.rooms[roomID]
	if rs == nil || (publisher != nil && rs.screenPub != publisher) {
		return nil
	}
	if rs.peerSnap != nil {
		return rs.peerSnap
	}
	peers := make([]*PionPeerSession, 0, len(rs.peers))
	for _, p := range rs.peers {
		if !p.cfg.PublisherOnly {
			peers = append(peers, p)
		}
	}
	return peers
}

// BroadcastVideoRTPForRoom hands off immutable VP8 packets to independent writers.
func (m *Manager) BroadcastVideoRTPForRoom(roomID string, pkt *rtp.Packet) {
	_, pub := m.screenSource(roomID)
	relayPacket(m.relayTargets(roomID, pub), pkt, true, pub)
}

// BroadcastAudioRTPForRoom forwards a raw Opus packet to the current viewers.
func (m *Manager) BroadcastAudioRTPForRoom(roomID string, pkt *rtp.Packet) {
	relayPacket(m.relayTargets(roomID, nil), pkt, false, nil)
}

func relayPacket(peers []*PionPeerSession, pkt *rtp.Packet, video bool, publisher *PionPeerSession) {
	if pkt == nil {
		return
	}
	for _, p := range peers {
		if !video {
			_ = p.WriteAudioRTP(pkt)
		} else if q := p.videoOut.Load(); q != nil && q.codec == "vp8" {
			q.push(videoBatch{publisher: publisher, packet: pkt, bytes: len(pkt.Payload)})
		}
	}
}

// RequestRoomKeyframe sends a rate-limited PLI keyframe request to the room's
// host browser screen publisher if active, or triggers an immediate hardware
// IDR keyframe on the native OS capturer (at most once per 400ms to prevent
// periodic keyframe stutter while ensuring instant recovery on packet loss).
func (m *Manager) RequestRoomKeyframe(roomID string) {
	now := time.Now()
	m.mu.Lock()
	rs := m.rooms[roomID]
	var pub *PionPeerSession
	var ssrc uint32
	var triggerNative bool
	if rs != nil && now.Sub(rs.lastPLIAt) >= keyRequestInterval {
		if rs.screenPub != nil && rs.screenPubSSRC != 0 {
			rs.lastPLIAt = now
			pub = rs.screenPub
			ssrc = rs.screenPubSSRC
		} else if rs.screenPub == nil && m.cfg.OnNativeKeyframeRequest != nil &&
			!m.requestingNative && now.Sub(m.lastNativeRequest) >= keyRequestInterval {
			// All native rooms share the same encoder. Limit refreshes across
			// rooms as well as viewers, even if the encoder call stalls.
			m.lastNativeRequest = now
			m.requestingNative = true
			triggerNative = true
		}
	}
	m.mu.Unlock()

	if pub != nil && ssrc != 0 {
		_ = pub.SendPLI(ssrc)
	} else if triggerNative {
		go func() {
			m.cfg.OnNativeKeyframeRequest()
			m.mu.Lock()
			m.requestingNative = false
			m.mu.Unlock()
		}()
	}
}

// relayHostScreenTrack forwards RTP packets directly from p_host_share to all
// room viewers without depacketization. Each video writer has a bounded queue.
func (m *Manager) relayHostScreenTrack(roomID string, pub *PionPeerSession, remote *webrtc.TrackRemote) {
	mime := strings.ToLower(remote.Codec().MimeType)
	switch {
	case strings.Contains(mime, "vp8"):
		ssrc := uint32(remote.SSRC())
		m.mu.Lock()
		if rs, ok := m.rooms[roomID]; ok && rs.screenPub == pub {
			rs.screenPubSSRC = ssrc
			rs.lastPLIAt = time.Time{}
		}
		m.mu.Unlock()

		// Request one clean initial keyframe right as the stream begins.
		_ = pub.SendPLI(ssrc)

		var forwarded rtpSeqWindow
		for {
			pkt, _, err := remote.ReadRTP()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					_ = err
				}
				return
			}
			if !forwarded.first(pkt.SequenceNumber) {
				continue
			}
			stripForeignRTPExtensions(pkt)
			relayPacket(m.relayTargets(roomID, pub), pkt, true, pub)
		}

	case strings.Contains(mime, "opus"):
		var audio audioRTPReader
		for {
			pkt, err := audio.read(remote.Read)
			if err != nil {
				return
			}
			stripForeignRTPExtensions(pkt)
			relayPacket(m.relayTargets(roomID, pub), pkt, false, pub)
		}
	}
}

// ClearScreenPublisher detaches any browser getDisplayMedia publisher across
// rooms so native OS capture frames flow immediately to all connected viewers.
func (m *Manager) ClearScreenPublisher() {
	m.ClearScreenPublisherForRoom("")
}

func (m *Manager) ClearScreenPublisherForRoom(owner string) {
	m.mu.Lock()
	stale := make(map[string]*PionPeerSession)
	for roomID, rs := range m.rooms {
		if rs.screenPub != nil && (owner == "" || roomID == owner) {
			stale[roomID] = rs.screenPub
			rs.setScreenPublisher(nil)
		}
	}
	m.rebuildNativeTargetsLocked()
	m.mu.Unlock()
	for roomID, s := range stale {
		m.syncRoomSource(roomID)
		_ = s.Close()
	}
}

// BroadcastVideoSample pushes an encoded VP8 video frame to every connected
// peer's outbound screen track.
func (m *Manager) BroadcastVideoSample(data []byte, duration time.Duration) {
	m.BroadcastVideoFrame("vp8", data, duration, len(data) > 0 && data[0]&1 == 0)
}

// BroadcastVideoFrame packetizes once and hands immutable batches to independent
// viewer queues. The capturer knows whether an access unit can restart decoding.
func (m *Manager) BroadcastVideoFrame(codec string, data []byte, duration time.Duration, keyFrame bool) {
	m.BroadcastVideoFrameForRoom("", codec, data, duration, keyFrame)
}

// BroadcastVideoFrameForRoom keeps a window's captured frames in its room. An
// empty room preserves the legacy, explicitly global capture API.
func (m *Manager) BroadcastVideoFrameForRoom(roomID, codec string, data []byte, duration time.Duration, keyFrame bool) {
	m.BroadcastCapturedFrameForRoom(roomID, codec, data, duration, keyFrame, FrameTiming{})
}

// BroadcastCapturedFrameForRoom is BroadcastVideoFrameForRoom for a frame
// whose capture timing is known. The timing only feeds the per-stage latency
// report a viewer can ask for; it never changes how the frame is sent.
func (m *Manager) BroadcastCapturedFrameForRoom(roomID, codec string, data []byte, duration time.Duration, keyFrame bool, timing FrameTiming) {
	if len(data) == 0 {
		return
	}
	m.videoMu.Lock()
	defer m.videoMu.Unlock()
	codec = normalizeVideoCodec(codec)
	var batch videoBatch
	targets := m.nativeSampleTargets()
	for _, p := range targets {
		if !p.receivesNativeShare(roomID) {
			continue
		}
		q := p.videoOut.Load()
		if q == nil || q.codec != codec || q.closed.Load() {
			continue
		}
		if batch.frame == nil {
			source := m.nativeVideo[codec]
			if source == nil {
				if m.nativeVideo == nil {
					m.nativeVideo = make(map[string]*videoSource)
				}
				source = newVideoSource(codec)
				m.nativeVideo[codec] = source
			}
			packets, workspace := source.packetize(data, duration)
			if len(packets) == 0 {
				return
			}
			batch = videoBatch{frame: packets, workspace: workspace, bytes: len(data), key: keyFrame,
				stamp: frameStamp{FrameTiming: timing, rtp: packets[0].Timestamp}}
			// Only large frames are paced. A viewer without a matching
			// live track consumes none of this codec's burst budget.
			if len(packets) > videoPaceThreshold && len(targets) > 1 {
				for _, target := range targets {
					if out := target.videoOut.Load(); target.receivesNativeShare(roomID) && out != nil && out.codec == codec && !out.closed.Load() {
						batch.minPace += videoPace
						if batch.minPace == 8*videoPace {
							break
						}
					}
				}
			}
		}
		q.push(batch)
	}
	batch.workspace.release()
}

// BroadcastAudioSample pushes an encoded Opus audio frame to every connected
// peer's outbound system audio track, skipping publisher-fed rooms for the same
// reason as BroadcastVideoSample.
func (m *Manager) BroadcastAudioSample(data []byte, duration time.Duration) {
	m.BroadcastAudioSampleForRoom("", data, duration)
}

func (p *PionPeerSession) receivesNativeShare(roomID string) bool {
	return roomID == "" || roomID == p.cfg.RoomID
}

func (m *Manager) BroadcastAudioSampleForRoom(roomID string, data []byte, duration time.Duration) {
	for _, p := range m.nativeSampleTargets() {
		if !p.receivesNativeShare(roomID) {
			continue
		}
		_ = p.WriteAudioSample(data, duration)
	}
}

// nativeSampleTargets returns the immutable copy-on-write slice of viewer
// sessions fed by native capture (lock-free, zero-allocation hot path once
// peers are registered through HandleOffer/RemovePeer).
func (m *Manager) nativeSampleTargets() []*PionPeerSession {
	if snap := m.nativeTargets.Load(); snap != nil {
		return *snap
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var peers []*PionPeerSession
	for _, rs := range m.rooms {
		if rs.screenPub != nil {
			continue
		}
		for _, p := range rs.peers {
			peers = append(peers, p)
		}
	}
	return peers
}

func (rs *roomRTCState) rebuildPeerSnapLocked() {
	// Publish one immutable backing array. Control broadcasts also reach
	// publisher-only sessions such as the host Meet peer, while RTP skips them.
	all := make([]*PionPeerSession, len(rs.peers))
	viewers, end := 0, len(all)
	for _, p := range rs.peers {
		if p.cfg.PublisherOnly {
			end--
			all[end] = p
		} else {
			all[viewers] = p
			viewers++
		}
	}
	rs.allPeers = all
	rs.peerSnap = all[:viewers:viewers]
}

func (m *Manager) rebuildNativeTargetsLocked() {
	var targets []*PionPeerSession
	for _, rs := range m.rooms {
		if rs.screenPub != nil {
			continue
		}
		targets = append(targets, rs.peerSnap...)
	}
	m.nativeTargets.Store(&targets)
}

// Drop the encoder's packetizers, cached parameters and reusable payload
// when the last native viewer leaves. Queued frames hold their own references.
// Never take videoMu while holding mu. A new viewer may have joined meanwhile.
func (m *Manager) releaseUnusedVideo() {
	snap := m.nativeTargets.Load()
	if snap == nil || len(*snap) != 0 {
		return
	}
	m.videoMu.Lock()
	if m.nativeTargets.Load() == snap {
		m.nativeVideo = nil
	}
	m.videoMu.Unlock()
}

// RoomHasScreenPublisher reports whether roomID is currently fed by the host
// browser screen publisher (p_host_share).
func (m *Manager) RoomHasScreenPublisher(roomID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rs, ok := m.rooms[roomID]
	return ok && rs.screenPub != nil
}

// ActiveRoomIDs lists rooms with at least one viewer PeerConnection.
func (m *Manager) ActiveRoomIDs() []string {
	m.mu.RLock()
	out := make([]string, 0, len(m.rooms))
	for roomID, rs := range m.rooms {
		if len(rs.peerSnap) > 0 {
			out = append(out, roomID)
		}
	}
	m.mu.RUnlock()
	sort.Strings(out)
	return out
}

// HasSimulcastCamera reports whether peerID is actively publishing a multi-RID
// Simulcast camera track in roomID's HostMiniSFU.
func (m *Manager) HasSimulcastCamera(roomID, peerID string) bool {
	if m == nil || roomID == "" || peerID == "" {
		return false
	}
	m.mu.RLock()
	rs := m.rooms[roomID]
	var sfu *HostMiniSFU
	if rs != nil {
		sfu = rs.sfu
	}
	m.mu.RUnlock()
	return sfu.HasSimulcastPublisher(peerID)
}

// ViewerStatsForRoom skips publisher-only sessions. The adaptive ladder
// consumes all viewers without requiring an ordered report.
func (m *Manager) ViewerStatsForRoom(roomID string) []QualityStats {
	m.mu.RLock()
	var viewers []*PionPeerSession
	if rs := m.rooms[roomID]; rs != nil {
		viewers = rs.peerSnap
	}
	m.mu.RUnlock()
	out := make([]QualityStats, 0, len(viewers))
	for _, p := range viewers {
		out = append(out, p.Stats())
	}
	return out
}

// SetLowLatencyPlayout asks one viewer's browser to show frames as soon as
// they are decoded. It reports whether the viewer was found.
func (m *Manager) SetLowLatencyPlayout(roomID, peerID string, on bool) bool {
	p := m.getPeer(roomID, peerID)
	if p == nil {
		return false
	}
	p.SetLowLatencyPlayout(on)
	return true
}

// LowestSendEstimateKbps returns the smallest send-side bandwidth estimate
// among a room's viewers, or 0 when none has one. It reads no Pion stats
// report, so it is cheap enough to poll several times a second.
func (m *Manager) LowestSendEstimateKbps(roomID string) int {
	m.mu.RLock()
	var viewers []*PionPeerSession
	if rs := m.rooms[roomID]; rs != nil {
		viewers = rs.peerSnap
	}
	m.mu.RUnlock()
	lowest := 0
	for _, p := range viewers {
		if kbps := p.SendEstimateKbps(); kbps > 0 && (lowest == 0 || kbps < lowest) {
			lowest = kbps
		}
	}
	return lowest
}

// StatsForPeer avoids collecting Pion reports for unrelated connections.
func (m *Manager) StatsForPeer(roomID, peerID string) (QualityStats, bool) {
	p := m.getPeer(roomID, peerID)
	if p == nil {
		return QualityStats{}, false
	}
	return p.Stats(), true
}

// StatsForRoom returns live QualityStats for all active WebRTC peers in roomID.
func (m *Manager) StatsForRoom(roomID string) []QualityStats {
	peers := m.roomPeers(roomID)
	out := make([]QualityStats, 0, len(peers))
	for _, p := range peers {
		out = append(out, p.Stats())
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].PeerID < out[j].PeerID
	})
	return out
}

// RoomTransportSummary reports whether any peer in roomID connected directly
// via P2P or required a relay (used to populate accurate proof-of-work telemetry).
func (m *Manager) RoomTransportSummary(roomID string) (connected bool, relayed bool) {
	m.mu.RLock()
	rs := m.rooms[roomID]
	if rs == nil {
		m.mu.RUnlock()
		return false, false
	}
	connected, relayed, peers := rs.anyConnected, rs.anyRelayed, rs.allPeers
	m.mu.RUnlock()
	for _, p := range peers {
		if relayed || p.WasRelayed() {
			return connected, true
		}
	}
	return connected, relayed
}

// UnpublishPeerKind tears down active Meet tracks of the given kind ("video" or
// "audio") published by peerID in roomID so subscribers immediately drop stale
// camera/mic tracks rather than displaying a frozen last frame.
func (m *Manager) UnpublishPeerKind(roomID, peerID, kind string) {
	m.mu.RLock()
	rs := m.rooms[roomID]
	var sfu *HostMiniSFU
	if rs != nil {
		sfu = rs.sfu
	}
	m.mu.RUnlock()
	if sfu != nil {
		sfu.UnpublishKind(peerID, kind)
	}
}

// MeetStats returns Host Mini-SFU forwarding statistics for roomID.
func (m *Manager) MeetStats(roomID string) MiniSFUStats {
	m.mu.RLock()
	rs := m.rooms[roomID]
	m.mu.RUnlock()
	if rs == nil || rs.sfu == nil {
		maxPeers := m.cfg.ICE.MaxMeetPeers
		if maxPeers <= 0 {
			maxPeers = DefaultMaxMeetPeers
		}
		return MiniSFUStats{MaxPeers: maxPeers, PeerIDs: []string{}}
	}
	return rs.sfu.Stats()
}

// RemovePeer closes and removes a single peer connection from roomID.
func (m *Manager) RemovePeer(roomID, peerID string) {
	m.removePeerIfCurrent(roomID, peerID, nil)
}

// An SDP failure can race a reconnect. Match the failed session under
// the same lock that protects the timer, source and viewer snapshots.
func (m *Manager) removePeerIfCurrent(roomID, peerID string, expected *PionPeerSession) {
	m.mu.Lock()
	var (
		sess *PionPeerSession
		sfu  *HostMiniSFU
	)
	if rs, ok := m.rooms[roomID]; ok {
		sess = rs.peers[peerID]
		if peerID == HostScreenPublisherID {
			sess = rs.screenPub
		}
		if expected != nil && sess != expected {
			m.mu.Unlock()
			return
		}
		if timer := rs.renegTimers[peerID]; timer != nil {
			timer.Stop()
			delete(rs.renegTimers, peerID)
		}
		if peerID == HostScreenPublisherID {
			rs.setScreenPublisher(nil)
		} else {
			sfu = rs.sfu
			delete(rs.peers, peerID)
			rs.rebuildPeerSnapLocked()
		}
		if len(rs.peers) == 0 && rs.screenPub == nil {
			delete(m.rooms, roomID)
		}
		m.rebuildNativeTargetsLocked()
	}
	m.mu.Unlock()
	m.releaseUnusedVideo()

	if sess != nil && peerID == HostScreenPublisherID {
		m.syncRoomSource(roomID)
	}
	if sfu != nil && sess != nil {
		sfu.removePeerIfCurrent(peerID, sess)
	}
	if sess != nil {
		_ = sess.Close()
	}
}

// CloseRoom closes all PeerConnections associated with roomID.
func (m *Manager) CloseRoom(roomID string) {
	m.mu.Lock()
	rs := m.rooms[roomID]
	delete(m.rooms, roomID)
	delete(m.tailnetOnly, roomID)
	m.rebuildNativeTargetsLocked()
	m.mu.Unlock()
	m.releaseUnusedVideo()

	if rs == nil {
		return
	}
	for _, t := range rs.renegTimers {
		t.Stop()
	}
	if rs.screenPub != nil {
		_ = rs.screenPub.Close()
	}
	if rs.sfu != nil {
		_ = rs.sfu.Close()
	}
	for _, p := range rs.peers {
		_ = p.Close()
	}
}

// Close shuts down every PeerConnection managed by Manager.
func (m *Manager) Close() error {
	m.mu.Lock()
	rooms := m.rooms
	m.rooms = make(map[string]*roomRTCState)
	m.tailnetOnly = make(map[string]bool)
	var empty []*PionPeerSession
	m.nativeTargets.Store(&empty)
	m.mu.Unlock()
	m.releaseUnusedVideo()

	var errs []error
	for _, rs := range rooms {
		for _, t := range rs.renegTimers {
			t.Stop()
		}
		if rs.screenPub != nil {
			if err := rs.screenPub.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		if rs.sfu != nil {
			_ = rs.sfu.Close()
		}
		for _, p := range rs.peers {
			if err := p.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) getPeer(roomID, peerID string) *PionPeerSession {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.getPeerLocked(roomID, peerID)
}

func (m *Manager) getPeerLocked(roomID, peerID string) *PionPeerSession {
	if rs, ok := m.rooms[roomID]; ok {
		if peerID == HostScreenPublisherID {
			return rs.screenPub
		}
		return rs.peers[peerID]
	}
	return nil
}

// OwnsLocalICEAddress reports whether the exact active peer gathered this UDP
// host candidate. Hold the membership lock through the lookup so reconnects
// revoke the old addresses on replacement, even before Close runs.
func (m *Manager) OwnsLocalICEAddress(roomID, peerID string, addr netip.AddrPort) bool {
	if roomID == "" || peerID == "" || !addr.IsValid() || addr.Port() == 0 {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	sess := m.getPeerLocked(roomID, peerID)
	if sess == nil {
		return false
	}
	sess.mu.RLock()
	defer sess.mu.RUnlock()
	_, ok := sess.localICEAddresses[netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())]
	if !ok || sess.closed {
		return false
	}
	// Pion releases candidate sockets on ICE failure, even if signaling
	// hasn't removed the peer yet. ICEConnectionState is an atomic read.
	state := sess.pc.ICEConnectionState()
	return state != webrtc.ICEConnectionStateFailed && state != webrtc.ICEConnectionStateClosed
}

// AllViewersSupportVideoCodec requires at least one native screen viewer and
// unanimous advertised decoder support before a global encoder can use HEVC.
func (m *Manager) AllViewersSupportVideoCodec(codec string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	found := false
	for _, rs := range m.rooms {
		if rs.screenPub != nil {
			continue
		}
		for _, sess := range rs.peers {
			if sess.cfg.PublisherOnly {
				continue
			}
			found = true
			if !sess.SupportsVideoCodec(codec) {
				return false
			}
		}
	}
	return found
}
