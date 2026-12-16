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
	"github.com/pion/rtp"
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
	remote      *webrtc.TrackRemote
	local       *webrtc.TrackLocalStaticRTP
	stopCh      chan struct{}
	pliMu       sync.Mutex
	lastPLIAt   time.Time
	subscribers map[*sfuPeerEntry]sfuSubscription // protected by HostMiniSFU.mu
	writers     atomic.Pointer[[]*videoQueue]
	rembMu      sync.Mutex
	remb        map[*webrtc.RTPSender]subscriberEstimate
}

// subscriberRembTTL is how long one subscriber's bandwidth estimate counts.
// Browsers repeat REMB about once a second while they receive video.
const subscriberRembTTL = 5 * time.Second

type subscriberEstimate struct {
	bitrate float32
	at      time.Time
}

// noteSubscriberEstimate records one subscriber's REMB and returns the lowest
// fresh estimate among all of them. The publisher sends one stream to every
// subscriber, so the slowest of them sets its rate: forwarding each estimate
// as it arrives would let a fast viewer undo a slow viewer's.
func (tr *publishedTrack) noteSubscriberEstimate(sender *webrtc.RTPSender, bitrate float32, now time.Time) float32 {
	tr.rembMu.Lock()
	defer tr.rembMu.Unlock()
	if tr.remb == nil {
		tr.remb = make(map[*webrtc.RTPSender]subscriberEstimate)
	}
	tr.remb[sender] = subscriberEstimate{bitrate, now}
	lowest := bitrate
	for other, est := range tr.remb {
		if now.Sub(est.at) >= subscriberRembTTL {
			delete(tr.remb, other)
			continue
		}
		lowest = min(lowest, est.bitrate)
	}
	return lowest
}

func (tr *publishedTrack) dropSubscriberEstimate(sender *webrtc.RTPSender) {
	tr.rembMu.Lock()
	delete(tr.remb, sender)
	tr.rembMu.Unlock()
}

type sfuSubscription struct {
	sender *webrtc.RTPSender
	queue  *videoQueue // video only
}

// Refresh the immutable fan-out snapshot only on membership changes.
func (tr *publishedTrack) refreshWritersLocked() {
	if tr.kind != webrtc.RTPCodecTypeVideo.String() {
		return
	}
	writers := make([]*videoQueue, 0, len(tr.subscribers))
	for _, sub := range tr.subscribers {
		writers = append(writers, sub.queue)
	}
	tr.writers.Store(&writers)
}

func (tr *publishedTrack) stopLocked() {
	close(tr.stopCh)
	if tr.remote != nil {
		_ = tr.remote.SetReadDeadline(time.Now())
	}
	tr.writers.Store(nil)
	for _, sub := range tr.subscribers {
		sub.queue.close()
	}
}

func (tr *publishedTrack) requestKeyframe(force bool) {
	if tr == nil || tr.pubPeer == nil || tr.remoteSSRC == 0 {
		return
	}
	tr.pliMu.Lock()
	if !force && time.Since(tr.lastPLIAt) < 350*time.Millisecond {
		tr.pliMu.Unlock()
		return
	}
	tr.lastPLIAt = time.Now()
	tr.pliMu.Unlock()
	_ = tr.pubPeer.SendPLI(tr.remoteSSRC)
}

func (tr *publishedTrack) scheduleSubscriberKeyframes() {
	if tr == nil || tr.kind != webrtc.RTPCodecTypeVideo.String() || tr.pubPeer == nil || tr.remoteSSRC == 0 {
		return
	}
	tr.requestKeyframe(true)
	go func() {
		for _, delay := range []time.Duration{220 * time.Millisecond, 750 * time.Millisecond} {
			timer := time.NewTimer(delay)
			select {
			case <-tr.stopCh:
				timer.Stop()
				return
			case <-timer.C:
				tr.requestKeyframe(true)
			}
		}
	}()
}

type sfuPeerEntry struct {
	session     *PionPeerSession
	isScreenPub bool
}

// HostMiniSFU implements zero-transcode RTP packet forwarding for 3–6 Meet
// participants directly inside the TailConnect host binary.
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
		cfg.PLIInterval = 10 * time.Second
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
	return s.addPeerIfCurrent(pionPeer, nil)
}

func (s *HostMiniSFU) addPeerIfCurrent(pionPeer *PionPeerSession, current func() bool) error {
	peerID := pionPeer.PeerID()
	isScreenPub := IsPeerScreenPublisher(peerID)

	s.mu.Lock()
	// Check ownership inside the SFU critical section. Otherwise an old
	// offer can resume after its replacement has already joined the SFU.
	if current != nil && !current() {
		s.mu.Unlock()
		return ErrPeerNotFound
	}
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

	var removed []detachedSender
	entry := &sfuPeerEntry{
		session:     pionPeer,
		isScreenPub: isScreenPub,
	}
	if prev := s.peers[peerID]; prev != nil {
		if prev.session == pionPeer {
			s.mu.Unlock()
			return nil
		}
		// A reconnect may race the old session's final OnTrack callback.
		s.removePeerLocked(peerID, prev, &removed)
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

	s.detach(removed)
	attachedAny := false
	for _, tr := range existing {
		if s.subscribe(entry, tr) {
			attachedAny = true
		}
	}
	if attachedAny && s.cfg.OnPeerNeedsOffer != nil && (current == nil || current()) {
		s.cfg.OnPeerNeedsOffer(peerID)
	}

	// Hook OnTrack on the peer's PC so any published mic/cam/screen track forwards to all other peers.
	pionPeer.pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		s.handlePublishedTrack(peerID, pionPeer, remote)
	})

	return nil
}

// Video needs a distinct track per viewer. A shared Pion track writes its
// bindings serially, so one blocked binding would stall every other viewer.
func (s *HostMiniSFU) subscribe(entry *sfuPeerEntry, tr *publishedTrack) bool {
	local := tr.local
	var q *videoQueue
	if tr.kind == webrtc.RTPCodecTypeVideo.String() {
		var err error
		local, err = webrtc.NewTrackLocalStaticRTP(tr.local.Codec(), tr.trackID, tr.local.StreamID())
		if err != nil {
			return false
		}
		q = newVideoQueue(local, local.Codec().MimeType, func() { tr.requestKeyframe(false) })
	}
	sender, err := entry.session.pc.AddTrack(local)
	if err != nil {
		return false
	}
	s.mu.Lock()
	_, duplicate := tr.subscribers[entry]
	if s.closed || duplicate || s.peers[entry.session.PeerID()] != entry || s.tracks[tr.publisherID+":"+tr.trackID] != tr {
		s.mu.Unlock()
		_ = entry.session.pc.RemoveTrack(sender)
		return false
	}
	tr.subscribers[entry] = sfuSubscription{sender, q}
	tr.refreshWritersLocked()
	s.mu.Unlock()
	if q != nil {
		go drainSFURTCP(sender, tr, entry.session)
		tr.scheduleSubscriberKeyframes()
	} else {
		go drainRTCP(sender)
	}
	return true
}

type detachedSender struct {
	peer   *sfuPeerEntry
	sender *webrtc.RTPSender
}

func (s *HostMiniSFU) detach(removed []detachedSender) {
	for _, sub := range removed {
		_ = sub.peer.session.pc.RemoveTrack(sub.sender)
		if s.cfg.OnPeerNeedsOffer != nil {
			id := sub.peer.session.PeerID()
			s.mu.RLock()
			active := s.peers[id] == sub.peer
			s.mu.RUnlock()
			if active {
				s.cfg.OnPeerNeedsOffer(id)
			}
		}
	}
}

func (s *HostMiniSFU) removePeerLocked(peerID string, entry *sfuPeerEntry, removed *[]detachedSender) {
	delete(s.peers, peerID)
	for _, tr := range s.tracks {
		if tr.publisherID == peerID {
			*removed = append(*removed, s.unpublishLocked(tr)...)
		} else if sub, ok := tr.subscribers[entry]; ok {
			sub.queue.close()
			*removed = append(*removed, detachedSender{entry, sub.sender})
			delete(tr.subscribers, entry)
			tr.refreshWritersLocked()
		}
	}
}

// RemovePeer unsubscribes peerID and removes all of its published tracks.
func (s *HostMiniSFU) RemovePeer(peerID string) error {
	s.removePeerIfCurrent(peerID, nil)
	return nil
}

func (s *HostMiniSFU) removePeerIfCurrent(peerID string, expected *PionPeerSession) {
	var removed []detachedSender
	s.mu.Lock()
	if entry := s.peers[peerID]; expected == nil || (entry != nil && entry.session == expected) {
		s.removePeerLocked(peerID, entry, &removed)
	}
	s.mu.Unlock()
	s.detach(removed)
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
	var removed []detachedSender
	for _, tr := range s.tracks {
		removed = append(removed, s.unpublishLocked(tr)...)
	}
	clear(s.peers)
	s.mu.Unlock()
	s.detach(removed)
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
		remote:      remote,
		local:       local,
		stopCh:      make(chan struct{}),
		subscribers: make(map[*sfuPeerEntry]sfuSubscription),
	}

	s.mu.Lock()
	entry := s.peers[publisherID]
	if s.closed || entry == nil || entry.session != pubPeer {
		s.mu.Unlock()
		return
	}
	key := publisherID + ":" + trackID
	var removed []detachedSender
	if old := s.tracks[key]; old != nil {
		removed = s.unpublishLocked(old)
	}
	s.tracks[key] = pub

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

	s.detach(removed)
	for _, other := range others {
		if s.subscribe(other, pub) && s.cfg.OnPeerNeedsOffer != nil {
			s.cfg.OnPeerNeedsOffer(other.session.PeerID())
		}
	}

	if s.cfg.OnTrackPublished != nil {
		s.cfg.OnTrackPublished(publisherID, trackID, pub.kind)
	}

	// For video tracks, request an initial keyframe and keep a gentle fallback
	// PLI cadence (subscriber NACK/PLI handles instant loss recovery in 1 RTT).
	video := remote.Kind() == webrtc.RTPCodecTypeVideo
	if video {
		pub.requestKeyframe(true)
		go func() {
			ticker := time.NewTicker(s.cfg.PLIInterval)
			defer ticker.Stop()
			for {
				select {
				case <-pub.stopCh:
					return
				case <-ticker.C:
					pub.requestKeyframe(false)
				}
			}
		}()
	}

	// Zero-transcode RTP packet forwarding loop. Strip publisher-specific RTP
	// header extensions so Chrome vs Safari/WKWebView extension IDs never
	// corrupt the subscriber's mid, playout-delay, abs-send-time, or TWCC slots.
	defer s.removePublishedTrack(pub)
	var audio *audioRTPReader
	if !video {
		audio = &audioRTPReader{}
	}
	var forwarded rtpSeqWindow
	for {
		select {
		case <-pub.stopCh:
			return
		default:
		}
		var pkt *rtp.Packet
		if video {
			// Asynchronous writers need to own their packet after the next read.
			pkt, _, err = remote.ReadRTP()
		} else {
			pkt, err = audio.read(remote.Read)
		}
		if err != nil {
			return
		}
		select {
		case <-pub.stopCh:
			return
		default:
		}
		stripForeignRTPExtensions(pkt)
		if video {
			if !forwarded.first(pkt.SequenceNumber) {
				continue
			}
			if writers := pub.writers.Load(); writers != nil {
				for _, q := range *writers {
					q.push(videoBatch{packet: pkt, bytes: len(pkt.Payload)})
				}
			}
		} else if writeErr := local.WriteRTP(pkt); writeErr != nil && !errors.Is(writeErr, io.ErrClosedPipe) {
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
	var matching []*publishedTrack
	for _, tr := range s.tracks {
		if tr.publisherID == peerID && !tr.isScreen && tr.kind == kind {
			matching = append(matching, tr)
		}
	}
	s.mu.RUnlock()

	for _, tr := range matching {
		s.removePublishedTrack(tr)
	}
}

func (s *HostMiniSFU) unpublishLocked(tr *publishedTrack) []detachedSender {
	key := tr.publisherID + ":" + tr.trackID
	if s.tracks[key] != tr {
		return nil
	}
	delete(s.tracks, key)
	tr.stopLocked()
	removed := make([]detachedSender, 0, len(tr.subscribers))
	for peer, sub := range tr.subscribers {
		removed = append(removed, detachedSender{peer, sub.sender})
	}
	clear(tr.subscribers)
	return removed
}

func (s *HostMiniSFU) removePublishedTrack(tr *publishedTrack) {
	s.mu.Lock()
	removed := s.unpublishLocked(tr)
	s.mu.Unlock()
	s.detach(removed)
}

func stripForeignRTPExtensions(pkt *rtp.Packet) {
	if pkt == nil {
		return
	}
	pkt.Header.Extension = false
	pkt.Header.Extensions = nil
	pkt.Header.ExtensionProfile = 0
}

// subscriberEstimateInterval is how often a subscriber's send-side estimate
// is passed to the publisher.
const subscriberEstimateInterval = 250 * time.Millisecond

func drainSFURTCP(sender *webrtc.RTPSender, tr *publishedTrack, subscriber *PionPeerSession) {
	// A viewer that left no longer limits the publisher.
	defer tr.dropSubscriberEstimate(sender)
	var forwardedAt time.Time
	for {
		pkts, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		for _, p := range pkts {
			switch pkt := p.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				tr.requestKeyframe(false)
			case *rtcp.ReceiverEstimatedMaximumBitrate:
				if pkt.Bitrate > 0 {
					tr.forwardEstimate(sender, pkt.SenderSSRC, pkt.Bitrate, time.Now())
				}
			}
		}
		// A subscriber with transport-wide feedback sends no REMB. Its
		// send-side estimate stands in for it, at REMB's usual pace.
		if now := time.Now(); now.Sub(forwardedAt) >= subscriberEstimateInterval {
			if kbps := subscriber.SendEstimateKbps(); kbps > 0 {
				forwardedAt = now
				tr.forwardEstimate(sender, 0, float32(kbps)*1000, now)
			}
		}
	}
}

// forwardEstimate records one subscriber's bandwidth and tells the publisher
// the lowest among its subscribers.
func (tr *publishedTrack) forwardEstimate(sender *webrtc.RTPSender, senderSSRC uint32, bitrate float32, now time.Time) {
	lowest := tr.noteSubscriberEstimate(sender, bitrate, now)
	if tr.pubPeer != nil && tr.remoteSSRC != 0 {
		_ = tr.pubPeer.pc.WriteRTCP([]rtcp.Packet{
			&rtcp.ReceiverEstimatedMaximumBitrate{
				SenderSSRC: senderSSRC,
				Bitrate:    lowest,
				SSRCs:      []uint32{tr.remoteSSRC},
			},
		})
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
