package rtc

import (
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// ManagerConfig configures the host-side WebRTC PeerConnection registry.
type ManagerConfig struct {
	ICE            ICEConfig
	Router         *DataChannelRouter
	OnICECandidate func(roomID, peerID, candidateJSON string)
	OnStateChange  func(roomID, peerID string, state webrtc.PeerConnectionState, stats QualityStats)
	OnChannelOpen  func(roomID, peerID string, label DataChannelLabel)
}

type roomRTCState struct {
	peers         map[string]*PionPeerSession
	screenPub     *PionPeerSession
	screenPubSSRC uint32
	lastPLIAt     time.Time
	sfu           *HostMiniSFU
	anyConnected  bool
	anyRelayed    bool
}

// Manager owns active PionPeerSession instances per signaling room.
type Manager struct {
	cfg ManagerConfig

	mu    sync.RWMutex
	rooms map[string]*roomRTCState
}

// NewManager constructs a host WebRTC Manager.
func NewManager(cfg ManagerConfig) *Manager {
	if cfg.Router == nil {
		cfg.Router = NewDataChannelRouter()
	}
	return &Manager{
		cfg:   cfg,
		rooms: make(map[string]*roomRTCState),
	}
}

// Router returns the shared DataChannelRouter for registering subsystem handlers.
func (m *Manager) Router() *DataChannelRouter {
	return m.cfg.Router
}

// HandleOffer creates (or replaces) a PionPeerSession for (roomID, peerID) and
// returns the host's SDP answer. When peerID is HostScreenPublisherID, the session
// acts as the room's native browser screen publisher and relays VP8/Opus frames
// directly to all viewers without requiring viewer renegotiation.
func (m *Manager) HandleOffer(ctx context.Context, roomID, peerID, offerSDP string) (string, error) {
	isHostPublisher := peerID == HostScreenPublisherID

	var sess *PionPeerSession
	var err error
	sess, err = NewPionPeerSession(PionPeerConfig{
		PeerID:        peerID,
		ICE:           m.cfg.ICE,
		Router:        m.cfg.Router,
		PublisherOnly: isHostPublisher,
		OnICECandidate: func(pid, candidateJSON string) {
			if m.cfg.OnICECandidate != nil {
				m.cfg.OnICECandidate(roomID, pid, candidateJSON)
			}
		},
		OnStateChange: func(pid string, state webrtc.PeerConnectionState, stats QualityStats) {
			if state == webrtc.PeerConnectionStateConnected {
				m.mu.Lock()
				if rs, ok := m.rooms[roomID]; ok {
					if !isHostPublisher {
						rs.anyConnected = true
						if stats.RelayedViaDERP {
							rs.anyRelayed = true
						}
					}
				}
				m.mu.Unlock()
				if !isHostPublisher {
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
			if !isHostPublisher {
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
			peers: make(map[string]*PionPeerSession),
			sfu:   NewHostMiniSFU(MiniSFUConfig{MaxPeers: m.cfg.ICE.MaxMeetPeers}),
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
	}
	sfu := rs.sfu
	m.mu.Unlock()

	if prev != nil {
		if !isHostPublisher && sfu != nil {
			_ = sfu.RemovePeer(peerID)
		}
		_ = prev.Close()
	}
	if !isHostPublisher && sfu != nil {
		_ = sfu.AddPeer(ctx, sess)
	}

	answerSDP, err := sess.SetRemoteOffer(ctx, offerSDP)
	if err != nil {
		m.RemovePeer(roomID, peerID)
		return "", err
	}
	return answerSDP, nil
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
// connected viewer in roomID with zero buffering or frame-size limits.
func (m *Manager) BroadcastVideoRTPForRoom(roomID string, pkt *rtp.Packet) {
	m.mu.RLock()
	rs := m.rooms[roomID]
	var peers []*PionPeerSession
	if rs != nil {
		for _, p := range rs.peers {
			peers = append(peers, p)
		}
	}
	m.mu.RUnlock()

	for _, p := range peers {
		_ = p.WriteVideoRTP(pkt)
	}
}

// BroadcastAudioRTPForRoom forwards a raw Opus RTP packet directly to every
// connected viewer in roomID.
func (m *Manager) BroadcastAudioRTPForRoom(roomID string, pkt *rtp.Packet) {
	m.mu.RLock()
	rs := m.rooms[roomID]
	var peers []*PionPeerSession
	if rs != nil {
		for _, p := range rs.peers {
			peers = append(peers, p)
		}
	}
	m.mu.RUnlock()

	for _, p := range peers {
		_ = p.WriteAudioRTP(pkt)
	}
}

// RequestRoomKeyframe sends a rate-limited PLI keyframe request to the room's
// host browser screen publisher if active (at most once per 400ms to prevent
// periodic keyframe stutter while ensuring instant recovery on packet loss).
func (m *Manager) RequestRoomKeyframe(roomID string) {
	now := time.Now()
	m.mu.Lock()
	rs := m.rooms[roomID]
	var pub *PionPeerSession
	var ssrc uint32
	if rs != nil && rs.screenPub != nil && rs.screenPubSSRC != 0 && now.Sub(rs.lastPLIAt) >= 400*time.Millisecond {
		rs.lastPLIAt = now
		pub = rs.screenPub
		ssrc = rs.screenPubSSRC
	}
	m.mu.Unlock()

	if pub != nil && ssrc != 0 {
		_ = pub.SendPLI(ssrc)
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
			m.BroadcastVideoRTPForRoom(roomID, pkt)
		}

	case strings.Contains(mime, "opus"):
		for {
			pkt, _, err := remote.ReadRTP()
			if err != nil {
				return
			}
			m.BroadcastAudioRTPForRoom(roomID, pkt)
		}
	}
}

// BroadcastVideoSample pushes an encoded VP8 video frame to every connected
// peer's outbound screen track.
//
// Rooms fed by the host browser publisher are skipped: both paths write the
// same outbound track, and interleaving two VP8 streams on it corrupts the
// picture. The publisher wins while it is connected; native capture resumes
// automatically once it disconnects.
func (m *Manager) BroadcastVideoSample(data []byte, duration time.Duration) {
	for _, p := range m.nativeSampleTargets() {
		_ = p.WriteVideoSample(data, duration)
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

// nativeSampleTargets returns the viewer sessions that native capture should
// feed: every viewer in rooms that are not currently fed by the host browser
// publisher.
func (m *Manager) nativeSampleTargets() []*PionPeerSession {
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
		if peerID == HostScreenPublisherID {
			sess = rs.screenPub
			rs.screenPub = nil
			rs.screenPubSSRC = 0
		} else {
			sess = rs.peers[peerID]
			sfu = rs.sfu
			delete(rs.peers, peerID)
		}
		if len(rs.peers) == 0 && rs.screenPub == nil {
			delete(m.rooms, roomID)
		}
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
	m.mu.Unlock()

	if rs == nil {
		return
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
	m.mu.Unlock()

	var errs []error
	for _, rs := range rooms {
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
