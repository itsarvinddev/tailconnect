package rtc

import (
	"context"
	"errors"
	"io"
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
	OnRenegotiateOffer      func(roomID, peerID, offerSDP string)
	OnNativeKeyframeRequest func()
	OnViewerCodecCaps       func(roomID, peerID string, caps PeerCodecCaps)
}

type roomRTCState struct {
	peers         map[string]*PionPeerSession
	peerSnap      []*PionPeerSession // copy-on-write immutable slice for zero-alloc RTP fan-out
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
		effective := effectivePeerCodec(target, ref.sess.RemoteCodecCaps())
		if changed, err := ref.sess.SetVideoCodec(effective); err == nil && changed {
			m.schedulePeerRenegotiation(ref.roomID, ref.peerID)
		}
	}
}

// CommonViewerCodecCaps returns the intersection of SDP video codec support
// across all connected non-publisher viewers across active rooms.
func (m *Manager) CommonViewerCodecCaps() (caps PeerCodecCaps, hasViewers bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, rs := range m.rooms {
		if rs.screenPub != nil {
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
			if !isHostMeet && !existing.cfg.PublisherOnly {
				effective := effectivePeerCodec(m.PreferredVideoCodec(), existing.RemoteCodecCaps())
				if changed, cErr := existing.SetVideoCodec(effective); cErr == nil && changed {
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

	videoCodec := pickNegotiableCodecForOffer(m.PreferredVideoCodec(), offerSDP)

	var sess *PionPeerSession
	var err error
	sess, err = NewPionPeerSession(PionPeerConfig{
		PeerID:        peerID,
		ICE:           m.cfg.ICE,
		Router:        m.cfg.Router,
		PublisherOnly: isHostPublisher || isHostMeet || isPeerScreenPub,
		VideoCodec:    videoCodec,
		TailnetOnly:   m.RoomTailnetOnly(roomID),
		OnICECandidate: func(pid, candidateJSON string) {
			if m.cfg.OnICECandidate != nil {
				m.cfg.OnICECandidate(roomID, pid, candidateJSON)
			}
		},
		OnStateChange: func(pid string, state webrtc.PeerConnectionState, stats QualityStats) {
			if state == webrtc.PeerConnectionStateConnected {
				m.mu.Lock()
				if rs, ok := m.rooms[roomID]; ok {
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
						m.RequestRoomKeyframe(roomID)
					}()
				}
			}
			if m.cfg.OnStateChange != nil {
				m.cfg.OnStateChange(roomID, pid, state, stats)
			}
		},
		OnDataChannelOpen: func(pid string, label DataChannelLabel) {
			if m.cfg.OnChannelOpen != nil {
				m.cfg.OnChannelOpen(roomID, pid, label)
			}
		},
		OnTrack: func(_ string, remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
			if isHostPublisher {
				go m.relayHostScreenTrack(roomID, sess, remote)
			}
		},
		OnKeyframeRequest: func(_ string) {
			if !isHostPublisher && !isHostMeet && !isPeerScreenPub {
				m.RequestRoomKeyframe(roomID)
			}
		},
	})
	if err != nil {
		return "", err
	}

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
		rs.screenPub = sess
		rs.screenPubSSRC = 0
	} else {
		prev = rs.peers[peerID]
		rs.peers[peerID] = sess
		rs.rebuildPeerSnapLocked()
	}
	m.rebuildNativeTargetsLocked()
	sfu := rs.sfu
	m.mu.Unlock()

	if prev != nil {
		if !isHostPublisher && sfu != nil {
			_ = sfu.RemovePeer(peerID)
		}
		_ = prev.Close()
	}

	// Complete initial SDP offer/answer FIRST before attaching already-published
	// Meet tracks in HostMiniSFU so the initial answer matches the browser's
	// offer m-lines cleanly; any existing Meet tracks then trigger a single
	// host-initiated renegotiation offer via OnPeerNeedsOffer.
	answerSDP, needsFollowUp, err := sess.ApplyRemoteOffer(ctx, offerSDP)
	if err != nil {
		m.RemovePeer(roomID, peerID)
		return "", err
	}
	if !isHostPublisher && sfu != nil {
		_ = sfu.AddPeer(ctx, sess)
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
	sess := m.getPeer(roomID, peerID)
	if sess == nil {
		return ErrPeerNotFound
	}
	return sess.SendBinary(ctx, label, payload)
}

// BroadcastRoom sends payload to every peer in roomID (optionally excluding excludePeerID).
func (m *Manager) BroadcastRoom(ctx context.Context, roomID, excludePeerID string, label DataChannelLabel, payload []byte) {
	m.mu.RLock()
	rs := m.rooms[roomID]
	var peers []*PionPeerSession
	if rs != nil {
		for pid, p := range rs.peers {
			if pid == excludePeerID {
				continue
			}
			peers = append(peers, p)
		}
	}
	m.mu.RUnlock()

	for _, p := range peers {
		_ = p.SendData(ctx, label, payload)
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

// BroadcastVideoRTPForRoom forwards a raw VP8 RTP packet directly to every
// connected viewer in roomID with zero per-packet slice allocation.
func (m *Manager) BroadcastVideoRTPForRoom(roomID string, pkt *rtp.Packet) {
	m.mu.RLock()
	var peers []*PionPeerSession
	if rs := m.rooms[roomID]; rs != nil {
		if rs.peerSnap != nil {
			peers = rs.peerSnap
		} else if len(rs.peers) > 0 {
			peers = make([]*PionPeerSession, 0, len(rs.peers))
			for _, p := range rs.peers {
				peers = append(peers, p)
			}
		}
	}
	m.mu.RUnlock()

	for _, p := range peers {
		_ = p.WriteVideoRTP(pkt)
	}
}

// BroadcastAudioRTPForRoom forwards a raw Opus RTP packet directly to every
// connected viewer in roomID with zero per-packet slice allocation.
func (m *Manager) BroadcastAudioRTPForRoom(roomID string, pkt *rtp.Packet) {
	m.mu.RLock()
	var peers []*PionPeerSession
	if rs := m.rooms[roomID]; rs != nil {
		if rs.peerSnap != nil {
			peers = rs.peerSnap
		} else if len(rs.peers) > 0 {
			peers = make([]*PionPeerSession, 0, len(rs.peers))
			for _, p := range rs.peers {
				peers = append(peers, p)
			}
		}
	}
	m.mu.RUnlock()

	for _, p := range peers {
		_ = p.WriteAudioRTP(pkt)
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
	if rs != nil && now.Sub(rs.lastPLIAt) >= 400*time.Millisecond {
		if rs.screenPub != nil && rs.screenPubSSRC != 0 {
			rs.lastPLIAt = now
			pub = rs.screenPub
			ssrc = rs.screenPubSSRC
		} else if rs.screenPub == nil && m.cfg.OnNativeKeyframeRequest != nil {
			rs.lastPLIAt = now
			triggerNative = true
		}
	}
	m.mu.Unlock()

	if pub != nil && ssrc != 0 {
		_ = pub.SendPLI(ssrc)
	} else if triggerNative {
		go m.cfg.OnNativeKeyframeRequest()
	}
}

// relayHostScreenTrack forwards RTP packets directly from p_host_share to all
// room viewers with zero depacketization, zero jitter-buffer delay, and no
// packet-count cap on high-resolution keyframes.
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

		for {
			pkt, _, err := remote.ReadRTP()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					_ = err
				}
				return
			}
			stripForeignRTPExtensions(pkt)
			m.BroadcastVideoRTPForRoom(roomID, pkt)
		}

	case strings.Contains(mime, "opus"):
		for {
			pkt, _, err := remote.ReadRTP()
			if err != nil {
				return
			}
			stripForeignRTPExtensions(pkt)
			m.BroadcastAudioRTPForRoom(roomID, pkt)
		}
	}
}

// ClearScreenPublisher detaches any browser getDisplayMedia publisher across
// rooms so native OS capture frames flow immediately to all connected viewers.
func (m *Manager) ClearScreenPublisher() {
	m.mu.Lock()
	var stale []*PionPeerSession
	for _, rs := range m.rooms {
		if rs.screenPub != nil {
			stale = append(stale, rs.screenPub)
			rs.screenPub = nil
			rs.screenPubSSRC = 0
		}
	}
	m.rebuildNativeTargetsLocked()
	m.mu.Unlock()
	for _, s := range stale {
		_ = s.Close()
	}
}

// BroadcastVideoSample pushes an encoded VP8 video frame to every connected
// peer's outbound screen track.
func (m *Manager) BroadcastVideoSample(data []byte, duration time.Duration) {
	m.BroadcastVideoFrame("vp8", data, duration)
}

// BroadcastVideoFrame pushes an encoded VP8 or H.264 Annex-B video frame to
// every connected peer's outbound screen track, skipping publisher-fed rooms.
func (m *Manager) BroadcastVideoFrame(codec string, data []byte, duration time.Duration) {
	for _, p := range m.nativeSampleTargets() {
		_ = p.WriteVideoSampleForCodec(codec, data, duration)
	}
}

// BroadcastAudioSample pushes an encoded Opus audio frame to every connected
// peer's outbound system audio track, skipping publisher-fed rooms for the same
// reason as BroadcastVideoSample.
func (m *Manager) BroadcastAudioSample(data []byte, duration time.Duration) {
	for _, p := range m.nativeSampleTargets() {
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
	if len(rs.peers) == 0 {
		rs.peerSnap = nil
		return
	}
	snap := make([]*PionPeerSession, 0, len(rs.peers))
	for _, p := range rs.peers {
		if p.cfg.PublisherOnly {
			continue
		}
		snap = append(snap, p)
	}
	rs.peerSnap = snap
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
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.rooms))
	for roomID, rs := range m.rooms {
		if len(rs.peers) > 0 {
			out = append(out, roomID)
		}
	}
	sort.Strings(out)
	return out
}

// StatsForRoom returns live QualityStats for all active WebRTC peers in roomID.
func (m *Manager) StatsForRoom(roomID string) []QualityStats {
	m.mu.RLock()
	rs := m.rooms[roomID]
	var peers []*PionPeerSession
	if rs != nil {
		for _, p := range rs.peers {
			peers = append(peers, p)
		}
	}
	m.mu.RUnlock()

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
	defer m.mu.RUnlock()
	rs, ok := m.rooms[roomID]
	if !ok {
		return false, false
	}
	connected = rs.anyConnected
	relayed = rs.anyRelayed
	for _, p := range rs.peers {
		if p.WasRelayed() {
			relayed = true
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
	m.mu.Lock()
	var (
		sess *PionPeerSession
		sfu  *HostMiniSFU
	)
	if rs, ok := m.rooms[roomID]; ok {
		if timer := rs.renegTimers[peerID]; timer != nil {
			timer.Stop()
			delete(rs.renegTimers, peerID)
		}
		if peerID == HostScreenPublisherID {
			sess = rs.screenPub
			rs.screenPub = nil
			rs.screenPubSSRC = 0
		} else {
			sess = rs.peers[peerID]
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

	if sfu != nil {
		_ = sfu.RemovePeer(peerID)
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
	if rs, ok := m.rooms[roomID]; ok {
		if peerID == HostScreenPublisherID {
			return rs.screenPub
		}
		return rs.peers[peerID]
	}
	return nil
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
