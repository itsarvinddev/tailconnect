package rtc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

// DefaultMaxMeetPeers caps the Host-embedded Mini-SFU to 6 simultaneous peers
// to keep laptop CPU and uplink utilization minimal without transcoding.
const DefaultMaxMeetPeers = 6

var (
	// ErrMeetRoomFull is returned when adding a peer would exceed MaxPeers.
	ErrMeetRoomFull = errors.New("meet mini-sfu room has reached maximum participant capacity")
	// ErrInvalidPeerSession indicates a PeerSession is not backed by Pion.
	ErrInvalidPeerSession = errors.New("mini-sfu requires a PionPeerSession")
)

// MiniSFUStats summarizes live forwarding activity in a Meet room.
type MiniSFUStats struct {
	PeerCount        int      `json:"peer_count"`
	MaxPeers         int      `json:"max_peers"`
	ActiveTrackCount int      `json:"active_track_count"`
	ForwardedPackets uint64   `json:"forwarded_packets"`
	PeerIDs          []string `json:"peer_ids"`
}

// MiniSFUConfig configures HostMiniSFU.
type MiniSFUConfig struct {
	MaxPeers         int
	PLIInterval      time.Duration
	OnTrackPublished func(publisherID string, trackID string, kind string)
	OnPeerNeedsOffer func(peerID string)
}

type publishedTrack struct {
	publisherID string
	ownerID     string
	trackID     string
	kind        string
	isScreen    bool
	pubPeer     *PionPeerSession
	remoteSSRC  uint32
	local       *webrtc.TrackLocalStaticRTP
	stopCh      chan struct{}
}

type sfuPeerEntry struct {
	session     *PionPeerSession
	isScreenPub bool
	senders     map[string]*webrtc.RTPSender // trackID -> sender on this peer's PC
}

// HostMiniSFU implements zero-transcode RTP packet forwarding for 3–6 Meet
// participants directly inside the TailAssist host binary.
type HostMiniSFU struct {
	cfg       MiniSFUConfig
	forwarded atomic.Uint64

	mu     sync.RWMutex
	peers  map[string]*sfuPeerEntry
	tracks map[string]*publishedTrack // key: publisherID + ":" + trackID
	closed bool
}

// NewHostMiniSFU creates a Pion-backed HostMiniSFU with a 6-peer default cap.
func NewHostMiniSFU(cfg MiniSFUConfig) *HostMiniSFU {
	if cfg.MaxPeers <= 0 {
		cfg.MaxPeers = DefaultMaxMeetPeers
	}
	if cfg.PLIInterval <= 0 {
		cfg.PLIInterval = 3 * time.Second
	}
	return &HostMiniSFU{
		cfg:    cfg,
		peers:  make(map[string]*sfuPeerEntry),
		tracks: make(map[string]*publishedTrack),
	}
}

// AddPeer registers a PionPeerSession in the Mini-SFU, attaches all already
// published tracks from other participants, and starts forwarding any remote
// audio/video tracks this peer publishes.
func (s *HostMiniSFU) AddPeer(_ context.Context, peer PeerSession) error {
	pionPeer, ok := peer.(*PionPeerSession)
	if !ok || pionPeer == nil {
		return ErrInvalidPeerSession
	}

	peerID := pionPeer.PeerID()
	isScreenPub := IsPeerScreenPublisher(peerID)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("mini-sfu is closed")
	}
	if !isScreenPub {
		if _, exists := s.peers[peerID]; !exists {
			meetPeerCount := 0
			for _, p := range s.peers {
				if !p.isScreenPub {
					meetPeerCount++
				}
			}
			if meetPeerCount >= s.cfg.MaxPeers {
				s.mu.Unlock()
				return fmt.Errorf("%w (%d)", ErrMeetRoomFull, s.cfg.MaxPeers)
			}
		}
	}

	entry := &sfuPeerEntry{
		session:     pionPeer,
		isScreenPub: isScreenPub,
		senders:     make(map[string]*webrtc.RTPSender),
	}
	s.peers[peerID] = entry

	// Snapshot existing tracks published by other peers so the new peer subscribes immediately.
	// Sendonly native screen publishers (p_share_*) never subscribe to other peers' tracks.
	var existing []*publishedTrack
	if !isScreenPub {
		existing = make([]*publishedTrack, 0, len(s.tracks))
		for _, tr := range s.tracks {
			if tr.publisherID != peerID && (!tr.isScreen || tr.ownerID != peerID) {
				existing = append(existing, tr)
			}
		}
	}
	s.mu.Unlock()

	attachedAny := false
	for _, tr := range existing {
		if sender, err := pionPeer.pc.AddTrack(tr.local); err == nil {
			s.mu.Lock()
			if cur, stillThere := s.peers[peerID]; stillThere && cur == entry {
				cur.senders[tr.trackID] = sender
			}
			s.mu.Unlock()
			if tr.kind == webrtc.RTPCodecTypeVideo.String() && tr.pubPeer != nil && tr.remoteSSRC != 0 {
				pubSession := tr.pubPeer
				ssrc := tr.remoteSSRC
				go drainRTCPWithPLI(sender, func() {
					_ = pubSession.SendPLI(ssrc)
				})
				_ = pubSession.SendPLI(ssrc)
			} else {
				go drainRTCP(sender)
			}
			attachedAny = true
		}
	}
	if attachedAny && s.cfg.OnPeerNeedsOffer != nil {
		s.cfg.OnPeerNeedsOffer(peerID)
	}

	// Hook OnTrack on the peer's PC so any published mic/cam/screen track forwards to all other peers.
	pionPeer.pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		s.handlePublishedTrack(peerID, pionPeer, remote)
	})

	return nil
}

// RemovePeer unsubscribes peerID, stops forwarding tracks published by peerID,
// and cleans up senders on remaining peers.
func (s *HostMiniSFU) RemovePeer(peerID string) error {
	s.mu.Lock()
	delete(s.peers, peerID)

	var removedTracks []*publishedTrack
	for key, tr := range s.tracks {
		if tr.publisherID == peerID {
			removedTracks = append(removedTracks, tr)
			delete(s.tracks, key)
		}
	}

	remaining := make([]*sfuPeerEntry, 0, len(s.peers))
	for _, p := range s.peers {
		remaining = append(remaining, p)
	}
	s.mu.Unlock()

	for _, tr := range removedTracks {
		select {
		case <-tr.stopCh:
		default:
			close(tr.stopCh)
		}
		for _, other := range remaining {
			s.mu.Lock()
			sender := other.senders[tr.trackID]
			delete(other.senders, tr.trackID)
			s.mu.Unlock()
			if sender != nil {
				_ = other.session.pc.RemoveTrack(sender)
				if s.cfg.OnPeerNeedsOffer != nil {
					s.cfg.OnPeerNeedsOffer(other.session.PeerID())
				}
			}
		}
	}
	return nil
}

// PeerCount returns the current number of participants attached to the Mini-SFU
// (excluding auxiliary sendonly screen-share publishers).
func (s *HostMiniSFU) PeerCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	count := 0
	for _, p := range s.peers {
		if !p.isScreenPub {
			count++
		}
	}
	return count
}

// Stats snapshots Mini-SFU participant count, active tracks, and forwarded RTP count.
func (s *HostMiniSFU) Stats() MiniSFUStats {
	s.mu.RLock()
	peerIDs := make([]string, 0, len(s.peers))
	for id, p := range s.peers {
		if !p.isScreenPub {
			peerIDs = append(peerIDs, id)
		}
	}
	trackCount := len(s.tracks)
	s.mu.RUnlock()

	return MiniSFUStats{
		PeerCount:        len(peerIDs),
		MaxPeers:         s.cfg.MaxPeers,
		ActiveTrackCount: trackCount,
		ForwardedPackets: s.forwarded.Load(),
		PeerIDs:          peerIDs,
	}
}

// Close stops all RTP forwarding loops and clears all attached peer references.
func (s *HostMiniSFU) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	tracks := s.tracks
	s.tracks = make(map[string]*publishedTrack)
	s.peers = make(map[string]*sfuPeerEntry)
	s.mu.Unlock()

	for _, tr := range tracks {
		select {
		case <-tr.stopCh:
		default:
			close(tr.stopCh)
		}
	}
	return nil
}

func (s *HostMiniSFU) handlePublishedTrack(publisherID string, pubPeer *PionPeerSession, remote *webrtc.TrackRemote) {
	isScreen := IsPeerScreenPublisher(publisherID) ||
		strings.HasPrefix(remote.StreamID(), "screen-") ||
		strings.HasPrefix(remote.ID(), "screen-")
	ownerID := PeerScreenPublisherOwner(publisherID)

	trackID := publisherID + "-" + remote.ID()
	streamID := "meet-" + publisherID
	if isScreen {
		streamID = "screen-" + ownerID
	}
	local, err := webrtc.NewTrackLocalStaticRTP(remote.Codec().RTPCodecCapability, trackID, streamID)
	if err != nil {
		return
	}

	remoteSSRC := uint32(remote.SSRC())
	pub := &publishedTrack{
		publisherID: publisherID,
		ownerID:     ownerID,
		trackID:     trackID,
		kind:        remote.Kind().String(),
		isScreen:    isScreen,
		pubPeer:     pubPeer,
		remoteSSRC:  remoteSSRC,
		local:       local,
		stopCh:      make(chan struct{}),
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.tracks[publisherID+":"+trackID] = pub

	others := make([]*sfuPeerEntry, 0, len(s.peers))
	for id, entry := range s.peers {
		if id == publisherID || entry.isScreenPub {
			continue
		}
		if isScreen && id == ownerID {
			continue
		}
		others = append(others, entry)
	}
	s.mu.Unlock()

	for _, other := range others {
		if sender, addErr := other.session.pc.AddTrack(local); addErr == nil {
			s.mu.Lock()
			other.senders[trackID] = sender
			s.mu.Unlock()
			if remote.Kind() == webrtc.RTPCodecTypeVideo && remoteSSRC != 0 {
				go drainRTCPWithPLI(sender, func() {
					_ = pubPeer.SendPLI(remoteSSRC)
				})
			} else {
				go drainRTCP(sender)
			}
			if s.cfg.OnPeerNeedsOffer != nil {
				s.cfg.OnPeerNeedsOffer(other.session.PeerID())
			}
		}
	}

	if s.cfg.OnTrackPublished != nil {
		s.cfg.OnTrackPublished(publisherID, trackID, pub.kind)
	}

	// For video tracks, request an immediate keyframe and send periodic PLI so
	// subscribers decode crisp screen/camera video immediately.
	if remote.Kind() == webrtc.RTPCodecTypeVideo {
		_ = pubPeer.SendPLI(remoteSSRC)
		go func() {
			ticker := time.NewTicker(s.cfg.PLIInterval)
			defer ticker.Stop()
			for {
				select {
				case <-pub.stopCh:
					return
				case <-ticker.C:
					_ = pubPeer.pc.WriteRTCP([]rtcp.Packet{
						&rtcp.PictureLossIndication{MediaSSRC: remoteSSRC},
					})
				}
			}
		}()
	}

	// Zero-transcode RTP packet forwarding loop. Clean up the published track
	// and remove its senders from subscribers when the publisher stops or ends.
	defer s.removePublishedTrack(publisherID, trackID)
	for {
		select {
		case <-pub.stopCh:
			return
		default:
		}
		pkt, _, readErr := remote.ReadRTP()
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				_ = readErr
			}
			return
		}
		if writeErr := local.WriteRTP(pkt); writeErr != nil && !errors.Is(writeErr, io.ErrClosedPipe) {
			return
		}
		s.forwarded.Add(1)
	}
}

// UnpublishKind immediately tears down any active non-screen Meet tracks of
// the specified kind ("video" or "audio") published by peerID and triggers
// clean SDP renegotiation on every subscriber so remote camera tiles drop
// immediately instead of freezing on the last decoded frame.
func (s *HostMiniSFU) UnpublishKind(peerID, kind string) {
	if peerID == "" || kind == "" {
		return
	}
	s.mu.RLock()
	var matching []string
	for _, tr := range s.tracks {
		if tr.publisherID == peerID && !tr.isScreen && tr.kind == kind {
			matching = append(matching, tr.trackID)
		}
	}
	s.mu.RUnlock()

	for _, tid := range matching {
		s.removePublishedTrack(peerID, tid)
	}
}

func (s *HostMiniSFU) removePublishedTrack(publisherID, trackID string) {
	key := publisherID + ":" + trackID
	s.mu.Lock()
	pub, exists := s.tracks[key]
	if !exists {
		s.mu.Unlock()
		return
	}
	delete(s.tracks, key)
	others := make([]*sfuPeerEntry, 0, len(s.peers))
	for id, entry := range s.peers {
		if id != publisherID {
			others = append(others, entry)
		}
	}
	s.mu.Unlock()

	select {
	case <-pub.stopCh:
	default:
		close(pub.stopCh)
	}

	for _, other := range others {
		s.mu.Lock()
		sender := other.senders[trackID]
		delete(other.senders, trackID)
		s.mu.Unlock()
		if sender != nil {
			_ = other.session.pc.RemoveTrack(sender)
			if s.cfg.OnPeerNeedsOffer != nil {
				s.cfg.OnPeerNeedsOffer(other.session.PeerID())
			}
		}
	}
}

func drainRTCP(sender *webrtc.RTPSender) {
	buf := make([]byte, 1500)
	for {
		if _, _, err := sender.Read(buf); err != nil {
			return
		}
	}
}
