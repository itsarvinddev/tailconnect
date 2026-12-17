package rtc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

const DefaultMaxMeetPeers = 6

var (
	ErrMeetRoomFull       = errors.New("meet mini-sfu room has reached maximum participant capacity")
	ErrInvalidPeerSession = errors.New("mini-sfu requires a PionPeerSession")

	sfuSubscriberKeyframeDelays = []time.Duration{220 * time.Millisecond, 750 * time.Millisecond}
)

type MiniSFUStats struct {
	PeerCount        int      `json:"peer_count"`
	MaxPeers         int      `json:"max_peers"`
	ActiveTrackCount int      `json:"active_track_count"`
	SimulcastTracks  int      `json:"simulcast_tracks,omitempty"`
	ForwardedPackets uint64   `json:"forwarded_packets"`
	PeerIDs          []string `json:"peer_ids"`
}

const (
	SimulcastRIDLow  = "q"
	SimulcastRIDMid  = "h"
	SimulcastRIDHigh = "f"

	simulcastDowngradeToMidBps float32 = 1_400_000
	simulcastUpgradeToHighBps  float32 = 1_850_000
	simulcastDowngradeToLowBps float32 = 500_000
	simulcastUpgradeToMidBps   float32 = 700_000
	simulcastInitialLowMaxBps  float32 = 600_000
	simulcastInitialMidMaxBps  float32 = 1_600_000

	simulcastTimestampStep     = 3000
	sfuPLIMinInterval          = 350 * time.Millisecond
	subscriberRembTTL          = 5 * time.Second
	subscriberEstimateInterval = 250 * time.Millisecond

	// Publishers stay clamped to the last low REMB until a higher REMB is sent when subscriber caps lift.
	sfuReleaseREMBBps float32 = 12_000_000
)

type simulcastWriter struct {
	queue      *videoQueue
	mu         sync.Mutex
	activeSSRC uint32
	hasLast    bool
	lastOutSeq uint16
	lastOutTS  uint32
	seqOffset  int32
	tsOffset   int64
}

func (sw *simulcastWriter) push(layerSSRC uint32, pkt *rtp.Packet) {
	if sw == nil || sw.queue == nil || pkt == nil {
		return
	}
	sw.mu.Lock()
	if sw.activeSSRC != layerSSRC {
		if sw.hasLast {
			sw.seqOffset = int32(sw.lastOutSeq+1) - int32(pkt.SequenceNumber)
			sw.tsOffset = int64(sw.lastOutTS+simulcastTimestampStep) - int64(pkt.Timestamp)
		}
		sw.activeSSRC = layerSSRC
	}
	seqOff := sw.seqOffset
	tsOff := sw.tsOffset
	outSeq := uint16(int32(pkt.SequenceNumber) + seqOff)
	outTS := uint32(int64(pkt.Timestamp) + tsOff)
	sw.lastOutSeq = outSeq
	sw.lastOutTS = outTS
	sw.hasLast = true
	sw.mu.Unlock()

	if seqOff == 0 && tsOff == 0 {
		sw.queue.push(videoBatch{packet: pkt, bytes: len(pkt.Payload)})
		return
	}
	rewritten := *pkt
	rewritten.Header.SequenceNumber = outSeq
	rewritten.Header.Timestamp = outTS
	sw.queue.push(videoBatch{packet: &rewritten, bytes: len(rewritten.Payload)})
}

type simulcastLayer struct {
	rid        string
	remoteSSRC uint32
	remote     *webrtc.TrackRemote
	stopCh     chan struct{}
	stopOnce   sync.Once
	pliMu      sync.Mutex
	lastPLIAt  time.Time
	writers    atomic.Pointer[[]*simulcastWriter]
}

func (l *simulcastLayer) stop() {
	if l == nil {
		return
	}
	l.stopOnce.Do(func() {
		close(l.stopCh)
		if l.remote != nil {
			_ = l.remote.SetReadDeadline(time.Now())
		}
		l.writers.Store(nil)
	})
}

func (l *simulcastLayer) requestKeyframe(pubPeer *PionPeerSession, force bool) {
	if l == nil || pubPeer == nil || l.remoteSSRC == 0 {
		return
	}
	l.pliMu.Lock()
	if !force && time.Since(l.lastPLIAt) < sfuPLIMinInterval {
		l.pliMu.Unlock()
		return
	}
	l.lastPLIAt = time.Now()
	l.pliMu.Unlock()
	_ = pubPeer.SendPLI(l.remoteSSRC)
}

type simulcastSubState struct {
	writer    *simulcastWriter
	activeRID string
	bitrate   float32
}

func selectSimulcastRID(layers map[string]*simulcastLayer, currentRID string, bitrateBps float32) string {
	if len(layers) == 0 {
		return ""
	}
	desired := SimulcastRIDHigh
	if bitrateBps > 0 {
		switch currentRID {
		case SimulcastRIDLow:
			if bitrateBps >= simulcastUpgradeToHighBps {
				desired = SimulcastRIDHigh
			} else if bitrateBps >= simulcastUpgradeToMidBps {
				desired = SimulcastRIDMid
			} else {
				desired = SimulcastRIDLow
			}
		case SimulcastRIDMid:
			if bitrateBps >= simulcastUpgradeToHighBps {
				desired = SimulcastRIDHigh
			} else if bitrateBps < simulcastDowngradeToLowBps {
				desired = SimulcastRIDLow
			} else {
				desired = SimulcastRIDMid
			}
		case SimulcastRIDHigh:
			if bitrateBps < simulcastDowngradeToLowBps {
				desired = SimulcastRIDLow
			} else if bitrateBps < simulcastDowngradeToMidBps {
				desired = SimulcastRIDMid
			} else {
				desired = SimulcastRIDHigh
			}
		default:
			if bitrateBps < simulcastInitialLowMaxBps {
				desired = SimulcastRIDLow
			} else if bitrateBps < simulcastInitialMidMaxBps {
				desired = SimulcastRIDMid
			} else {
				desired = SimulcastRIDHigh
			}
		}
	}

	var prefs []string
	switch desired {
	case SimulcastRIDLow:
		prefs = []string{SimulcastRIDLow, SimulcastRIDMid, SimulcastRIDHigh}
	case SimulcastRIDMid:
		prefs = []string{SimulcastRIDMid, SimulcastRIDLow, SimulcastRIDHigh}
	default:
		prefs = []string{SimulcastRIDHigh, SimulcastRIDMid, SimulcastRIDLow}
	}
	for _, rid := range prefs {
		if _, ok := layers[rid]; ok {
			return rid
		}
	}
	keys := make([]string, 0, len(layers))
	for k := range layers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys[0]
}

type MiniSFUConfig struct {
	MaxPeers         int
	PLIInterval      time.Duration
	OnTrackPublished func(publisherID string, trackID string, kind string)
	OnPeerNeedsOffer func(peerID string)
}

type subscriberEstimate struct {
	bitrate float32
	at      time.Time
}

type trackBWEState struct {
	mu          sync.Mutex
	isSimulcast bool
	remb        map[*webrtc.RTPSender]subscriberEstimate
	layers      map[string]*simulcastLayer
	simSubs     map[*webrtc.RTPSender]*simulcastSubState
}

func (b *trackBWEState) noteEstimate(sender *webrtc.RTPSender, bitrate float32, now time.Time) (float32, *simulcastLayer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.remb == nil {
		b.remb = make(map[*webrtc.RTPSender]subscriberEstimate)
	}
	b.remb[sender] = subscriberEstimate{bitrate, now}
	target := bitrate
	for other, est := range b.remb {
		if now.Sub(est.at) >= subscriberRembTTL {
			delete(b.remb, other)
			continue
		}
		if b.isSimulcast {
			target = max(target, est.bitrate)
		} else {
			target = min(target, est.bitrate)
		}
	}
	var switchedLayer *simulcastLayer
	if b.isSimulcast {
		if sub, ok := b.simSubs[sender]; ok {
			sub.bitrate = bitrate
			nextRID := selectSimulcastRID(b.layers, sub.activeRID, bitrate)
			if nextRID != "" && nextRID != sub.activeRID {
				sub.activeRID = nextRID
				b.rebuildLayerWritersLocked()
				switchedLayer = b.layers[nextRID]
			}
		}
	}
	return target, switchedLayer
}

func (b *trackBWEState) dropEstimate(sender *webrtc.RTPSender, now time.Time) (hadEstimate bool, target float32, hasTarget bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, hadEstimate = b.remb[sender]
	delete(b.remb, sender)
	if b.simSubs != nil {
		delete(b.simSubs, sender)
		if b.isSimulcast {
			b.rebuildLayerWritersLocked()
		}
	}
	target, hasTarget = b.effectiveTargetLocked(now)
	return hadEstimate, target, hasTarget
}

func (b *trackBWEState) releaseEstimate(sender *webrtc.RTPSender, now time.Time) (target float32, hasTarget bool, switchedLayer *simulcastLayer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.remb, sender)
	if b.isSimulcast {
		if sub, ok := b.simSubs[sender]; ok {
			sub.bitrate = 0
			nextRID := selectSimulcastRID(b.layers, sub.activeRID, 0)
			if nextRID != "" && nextRID != sub.activeRID {
				sub.activeRID = nextRID
				b.rebuildLayerWritersLocked()
				switchedLayer = b.layers[nextRID]
			}
		}
	}
	target, hasTarget = b.effectiveTargetLocked(now)
	return target, hasTarget, switchedLayer
}

func (b *trackBWEState) effectiveTarget(now time.Time) (float32, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.effectiveTargetLocked(now)
}

func (b *trackBWEState) effectiveTargetLocked(now time.Time) (float32, bool) {
	var target float32
	hasTarget := false
	for other, est := range b.remb {
		if now.Sub(est.at) >= subscriberRembTTL {
			delete(b.remb, other)
			continue
		}
		if !hasTarget {
			target = est.bitrate
			hasTarget = true
			continue
		}
		if b.isSimulcast {
			target = max(target, est.bitrate)
		} else {
			target = min(target, est.bitrate)
		}
	}
	return target, hasTarget
}

func (b *trackBWEState) layerSSRCs() []uint32 {
	b.mu.Lock()
	defer b.mu.Unlock()
	ssrcs := make([]uint32, 0, len(b.layers))
	for _, l := range b.layers {
		if l.remoteSSRC != 0 {
			ssrcs = append(ssrcs, l.remoteSSRC)
		}
	}
	return ssrcs
}

func (b *trackBWEState) snapshotLayers() []*simulcastLayer {
	b.mu.Lock()
	defer b.mu.Unlock()
	layers := make([]*simulcastLayer, 0, len(b.layers))
	for _, l := range b.layers {
		layers = append(layers, l)
	}
	return layers
}

func (b *trackBWEState) layerCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.layers)
}

func (b *trackBWEState) stopAndClear() []*simulcastLayer {
	b.mu.Lock()
	defer b.mu.Unlock()
	layers := make([]*simulcastLayer, 0, len(b.layers))
	for _, l := range b.layers {
		layers = append(layers, l)
	}
	clear(b.layers)
	clear(b.simSubs)
	return layers
}

func (b *trackBWEState) addSubscriber(sender *webrtc.RTPSender, sw *simulcastWriter) *simulcastLayer {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.simSubs == nil {
		b.simSubs = make(map[*webrtc.RTPSender]*simulcastSubState)
	}
	rid := selectSimulcastRID(b.layers, "", 0)
	b.simSubs[sender] = &simulcastSubState{
		writer:    sw,
		activeRID: rid,
	}
	b.rebuildLayerWritersLocked()
	return b.layers[rid]
}

func (b *trackBWEState) removeSubscriber(sender *webrtc.RTPSender) {
	b.mu.Lock()
	if b.simSubs != nil {
		delete(b.simSubs, sender)
		b.rebuildLayerWritersLocked()
	}
	b.mu.Unlock()
}

func (b *trackBWEState) attachLayer(layer *simulcastLayer) (replaced *simulcastLayer, activated bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.layers == nil {
		b.layers = make(map[string]*simulcastLayer, 3)
	}
	replaced = b.layers[layer.rid]
	b.layers[layer.rid] = layer
	for _, sub := range b.simSubs {
		nextRID := selectSimulcastRID(b.layers, sub.activeRID, sub.bitrate)
		if nextRID != sub.activeRID {
			sub.activeRID = nextRID
			if nextRID == layer.rid {
				activated = true
			}
		}
	}
	b.rebuildLayerWritersLocked()
	return replaced, activated
}

func (b *trackBWEState) detachLayer(layer *simulcastLayer) (remaining int, needKeyframe []*simulcastLayer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.layers[layer.rid] != layer {
		return len(b.layers), nil
	}
	delete(b.layers, layer.rid)
	seen := make(map[*simulcastLayer]struct{})
	for _, sub := range b.simSubs {
		if sub.activeRID == layer.rid {
			nextRID := selectSimulcastRID(b.layers, "", sub.bitrate)
			sub.activeRID = nextRID
			if nl := b.layers[nextRID]; nl != nil {
				if _, dup := seen[nl]; !dup {
					seen[nl] = struct{}{}
					needKeyframe = append(needKeyframe, nl)
				}
			}
		}
	}
	b.rebuildLayerWritersLocked()
	return len(b.layers), needKeyframe
}

func (b *trackBWEState) subscriberLayer(sender *webrtc.RTPSender) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if sub, ok := b.simSubs[sender]; ok {
		return sub.activeRID
	}
	return ""
}

func (b *trackBWEState) rebuildLayerWritersLocked() {
	buckets := make(map[string][]*simulcastWriter, len(b.layers))
	for _, sub := range b.simSubs {
		if sub.activeRID != "" {
			buckets[sub.activeRID] = append(buckets[sub.activeRID], sub.writer)
		}
	}
	for rid, layer := range b.layers {
		list := buckets[rid]
		layer.writers.Store(&list)
	}
}

type publishedTrack struct {
	publisherID string
	ownerID     string
	trackID     string
	kind        string
	isScreen    bool
	isSimulcast bool
	pubPeer     *PionPeerSession
	remoteSSRC  uint32
	remote      *webrtc.TrackRemote
	local       *webrtc.TrackLocalStaticRTP
	stopCh      chan struct{}
	stopOnce    sync.Once
	pliMu       sync.Mutex
	lastPLIAt   time.Time
	subscribers map[*sfuPeerEntry]sfuSubscription
	writers     atomic.Pointer[[]*videoQueue]
	bwe         trackBWEState
}

func (tr *publishedTrack) noteSubscriberEstimate(sender *webrtc.RTPSender, bitrate float32, now time.Time) float32 {
	target, _ := tr.noteSubscriberEstimateWithSwitch(sender, bitrate, now)
	return target
}

func (tr *publishedTrack) noteSubscriberEstimateWithSwitch(sender *webrtc.RTPSender, bitrate float32, now time.Time) (float32, *simulcastLayer) {
	return tr.bwe.noteEstimate(sender, bitrate, now)
}

func (tr *publishedTrack) dropSubscriberEstimate(sender *webrtc.RTPSender) {
	hadEstimate, target, hasTarget := tr.bwe.dropEstimate(sender, time.Now())
	if hadEstimate {
		if !hasTarget {
			target = sfuReleaseREMBBps
		}
		tr.writePublisherREMB(0, target)
	}
}

func (tr *publishedTrack) releaseSubscriberEstimate(sender *webrtc.RTPSender, now time.Time) {
	target, hasTarget, switchedLayer := tr.bwe.releaseEstimate(sender, now)
	if switchedLayer != nil && tr.pubPeer != nil {
		switchedLayer.requestKeyframe(tr.pubPeer, true)
	}
	if !hasTarget {
		target = sfuReleaseREMBBps
	}
	tr.writePublisherREMB(0, target)
}

func (tr *publishedTrack) writePublisherREMB(senderSSRC uint32, target float32) {
	if tr.pubPeer == nil || target <= 0 {
		return
	}
	if tr.isSimulcast {
		ssrcs := tr.bwe.layerSSRCs()
		if len(ssrcs) > 0 {
			_ = tr.pubPeer.pc.WriteRTCP([]rtcp.Packet{
				&rtcp.ReceiverEstimatedMaximumBitrate{
					SenderSSRC: senderSSRC,
					Bitrate:    target,
					SSRCs:      ssrcs,
				},
			})
		}
		return
	}
	if tr.remoteSSRC != 0 {
		_ = tr.pubPeer.pc.WriteRTCP([]rtcp.Packet{
			&rtcp.ReceiverEstimatedMaximumBitrate{
				SenderSSRC: senderSSRC,
				Bitrate:    target,
				SSRCs:      []uint32{tr.remoteSSRC},
			},
		})
	}
}

func (tr *publishedTrack) addSimulcastSubscriber(sender *webrtc.RTPSender, sw *simulcastWriter) *simulcastLayer {
	return tr.bwe.addSubscriber(sender, sw)
}

func (tr *publishedTrack) removeSimulcastSubscriber(sender *webrtc.RTPSender) {
	tr.bwe.removeSubscriber(sender)
}

func (tr *publishedTrack) attachSimulcastLayer(layer *simulcastLayer) (*simulcastLayer, bool) {
	return tr.bwe.attachLayer(layer)
}

func (tr *publishedTrack) detachSimulcastLayer(layer *simulcastLayer) (int, []*simulcastLayer) {
	return tr.bwe.detachLayer(layer)
}

func (tr *publishedTrack) SubscriberLayer(sender *webrtc.RTPSender) string {
	return tr.bwe.subscriberLayer(sender)
}

type sfuSubscription struct {
	sender   *webrtc.RTPSender
	queue    *videoQueue
	rewriter *simulcastWriter
}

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
	tr.stopOnce.Do(func() {
		close(tr.stopCh)
	})
	if tr.remote != nil {
		_ = tr.remote.SetReadDeadline(time.Now())
	}
	for _, l := range tr.bwe.stopAndClear() {
		l.stop()
	}
	tr.writers.Store(nil)
	for _, sub := range tr.subscribers {
		sub.queue.close()
	}
}

func (tr *publishedTrack) requestKeyframe(force bool) {
	if tr == nil || tr.pubPeer == nil {
		return
	}
	if tr.isSimulcast {
		for _, l := range tr.bwe.snapshotLayers() {
			l.requestKeyframe(tr.pubPeer, force)
		}
		return
	}
	if tr.remoteSSRC == 0 {
		return
	}
	tr.pliMu.Lock()
	if !force && time.Since(tr.lastPLIAt) < sfuPLIMinInterval {
		tr.pliMu.Unlock()
		return
	}
	tr.lastPLIAt = time.Now()
	tr.pliMu.Unlock()
	_ = tr.pubPeer.SendPLI(tr.remoteSSRC)
}

func (tr *publishedTrack) scheduleSubscriberKeyframes() {
	if tr == nil || tr.kind != webrtc.RTPCodecTypeVideo.String() || tr.pubPeer == nil || (!tr.isSimulcast && tr.remoteSSRC == 0) {
		return
	}
	tr.requestKeyframe(true)
	go func() {
		for _, delay := range sfuSubscriberKeyframeDelays {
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

type HostMiniSFU struct {
	cfg       MiniSFUConfig
	forwarded atomic.Uint64

	mu     sync.RWMutex
	peers  map[string]*sfuPeerEntry
	tracks map[string]*publishedTrack
	closed bool
}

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
		s.removePeerLocked(peerID, prev, &removed)
	}
	s.peers[peerID] = entry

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

	pionPeer.pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		s.handlePublishedTrack(peerID, pionPeer, remote)
	})

	return nil
}

func (s *HostMiniSFU) subscribe(entry *sfuPeerEntry, tr *publishedTrack) bool {
	local := tr.local
	var q *videoQueue
	var sw *simulcastWriter
	if tr.kind == webrtc.RTPCodecTypeVideo.String() {
		// Pion TrackLocalStaticRTP writes bound peers serially, so each video subscriber needs its own track and queue to prevent one slow viewer from stalling others.
		var err error
		local, err = webrtc.NewTrackLocalStaticRTP(tr.local.Codec(), tr.trackID, tr.local.StreamID())
		if err != nil {
			return false
		}
		q = newVideoQueue(local, local.Codec().MimeType, func() { tr.requestKeyframe(false) })
		if tr.isSimulcast {
			sw = &simulcastWriter{queue: q}
		}
	}
	// AddTrack reuses an existing recvonly transceiver and flips it to sendrecv, which causes Safari/WebKit to drop inbound frames; allocate a dedicated sendonly transceiver.
	transceiver, err := entry.session.pc.AddTransceiverFromTrack(
		local,
		webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly},
	)
	if err != nil {
		return false
	}
	sender := transceiver.Sender()
	if sender == nil {
		return false
	}
	s.mu.Lock()
	_, duplicate := tr.subscribers[entry]
	if s.closed || duplicate || s.peers[entry.session.PeerID()] != entry || s.tracks[tr.publisherID+":"+tr.trackID] != tr {
		s.mu.Unlock()
		_ = entry.session.pc.RemoveTrack(sender)
		return false
	}
	tr.subscribers[entry] = sfuSubscription{sender: sender, queue: q, rewriter: sw}
	tr.refreshWritersLocked()
	var initialLayer *simulcastLayer
	if tr.isSimulcast && sw != nil {
		initialLayer = tr.addSimulcastSubscriber(sender, sw)
	}
	s.mu.Unlock()
	if q != nil {
		go drainSFURTCP(sender, tr, entry.session)
		if initialLayer != nil {
			initialLayer.requestKeyframe(tr.pubPeer, true)
		}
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
			if tr.isSimulcast {
				tr.removeSimulcastSubscriber(sub.sender)
			}
			*removed = append(*removed, detachedSender{entry, sub.sender})
			delete(tr.subscribers, entry)
			tr.refreshWritersLocked()
		}
	}
}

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

func (s *HostMiniSFU) HasSimulcastPublisher(publisherID string) bool {
	if s == nil || publisherID == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, tr := range s.tracks {
		if tr.publisherID == publisherID && tr.isSimulcast {
			return true
		}
	}
	return false
}

func (s *HostMiniSFU) Stats() MiniSFUStats {
	s.mu.RLock()
	peerIDs := make([]string, 0, len(s.peers))
	for id, p := range s.peers {
		if !p.isScreenPub {
			peerIDs = append(peerIDs, id)
		}
	}
	trackCount := len(s.tracks)
	simCount := 0
	for _, tr := range s.tracks {
		if tr.isSimulcast {
			simCount++
		}
	}
	s.mu.RUnlock()

	return MiniSFUStats{
		PeerCount:        len(peerIDs),
		MaxPeers:         s.cfg.MaxPeers,
		ActiveTrackCount: trackCount,
		SimulcastTracks:  simCount,
		ForwardedPackets: s.forwarded.Load(),
		PeerIDs:          peerIDs,
	}
}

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

	video := remote.Kind() == webrtc.RTPCodecTypeVideo
	rid := strings.ToLower(strings.TrimSpace(remote.RID()))
	if video && !isScreen && rid != "" {
		s.handleSimulcastLayer(publisherID, ownerID, trackID, streamID, rid, pubPeer, remote)
		return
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

	defer s.removePublishedTrack(pub)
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
		s.forwardVideoTrack(pub, remote)
		return
	}
	s.forwardAudioTrack(pub, remote, local)
}

func (s *HostMiniSFU) forwardVideoTrack(pub *publishedTrack, remote *webrtc.TrackRemote) {
	var forwarded rtpSeqWindow
	for {
		select {
		case <-pub.stopCh:
			return
		default:
		}
		pkt, _, err := remote.ReadRTP()
		if err != nil {
			return
		}
		select {
		case <-pub.stopCh:
			return
		default:
		}
		stripForeignRTPExtensions(pkt)
		if !forwarded.first(pkt.SequenceNumber) {
			continue
		}
		if writers := pub.writers.Load(); writers != nil {
			for _, q := range *writers {
				q.push(videoBatch{packet: pkt, bytes: len(pkt.Payload)})
			}
		}
		s.forwarded.Add(1)
	}
}

func (s *HostMiniSFU) forwardAudioTrack(pub *publishedTrack, remote *webrtc.TrackRemote, local *webrtc.TrackLocalStaticRTP) {
	var audio syncAudioRTPReader
	for {
		select {
		case <-pub.stopCh:
			return
		default:
		}
		err := audio.read(remote.Read, func(pkt *rtp.Packet) error {
			select {
			case <-pub.stopCh:
				return io.EOF
			default:
			}
			stripForeignRTPExtensions(pkt)
			if writeErr := local.WriteRTP(pkt); writeErr != nil && !errors.Is(writeErr, io.ErrClosedPipe) {
				return writeErr
			}
			s.forwarded.Add(1)
			return nil
		})
		if err != nil {
			return
		}
	}
}

func (s *HostMiniSFU) handleSimulcastLayer(
	publisherID, ownerID, trackID, streamID, rid string,
	pubPeer *PionPeerSession,
	remote *webrtc.TrackRemote,
) {
	layer := &simulcastLayer{
		rid:        rid,
		remoteSSRC: uint32(remote.SSRC()),
		remote:     remote,
		stopCh:     make(chan struct{}),
	}
	key := publisherID + ":" + trackID

	s.mu.Lock()
	entry := s.peers[publisherID]
	if s.closed || entry == nil || entry.session != pubPeer {
		s.mu.Unlock()
		return
	}

	var (
		pub        *publishedTrack
		isNewTrack bool
		removed    []detachedSender
		others     []*sfuPeerEntry
		replaced   *simulcastLayer
		activated  bool
	)
	if existing := s.tracks[key]; existing != nil && existing.pubPeer == pubPeer && existing.isSimulcast {
		pub = existing
		replaced, activated = pub.attachSimulcastLayer(layer)
	} else {
		local, err := webrtc.NewTrackLocalStaticRTP(remote.Codec().RTPCodecCapability, trackID, streamID)
		if err != nil {
			s.mu.Unlock()
			return
		}
		if existing != nil {
			removed = s.unpublishLocked(existing)
		}
		pub = &publishedTrack{
			publisherID: publisherID,
			ownerID:     ownerID,
			trackID:     trackID,
			kind:        webrtc.RTPCodecTypeVideo.String(),
			isSimulcast: true,
			pubPeer:     pubPeer,
			remoteSSRC:  layer.remoteSSRC,
			local:       local,
			stopCh:      make(chan struct{}),
			subscribers: make(map[*sfuPeerEntry]sfuSubscription),
			bwe: trackBWEState{
				isSimulcast: true,
				layers:      map[string]*simulcastLayer{rid: layer},
				simSubs:     make(map[*webrtc.RTPSender]*simulcastSubState),
			},
		}
		s.tracks[key] = pub
		isNewTrack = true
		others = make([]*sfuPeerEntry, 0, len(s.peers))
		for id, peer := range s.peers {
			if id == publisherID || peer.isScreenPub {
				continue
			}
			others = append(others, peer)
		}
	}
	s.mu.Unlock()

	if replaced != nil {
		replaced.stop()
	}
	s.detach(removed)
	if isNewTrack {
		for _, other := range others {
			if s.subscribe(other, pub) && s.cfg.OnPeerNeedsOffer != nil {
				s.cfg.OnPeerNeedsOffer(other.session.PeerID())
			}
		}
		if s.cfg.OnTrackPublished != nil {
			s.cfg.OnTrackPublished(publisherID, trackID, pub.kind)
		}
	} else if activated {
		layer.requestKeyframe(pubPeer, true)
	}

	layer.requestKeyframe(pubPeer, true)
	go func() {
		ticker := time.NewTicker(s.cfg.PLIInterval)
		defer ticker.Stop()
		for {
			select {
			case <-pub.stopCh:
				return
			case <-layer.stopCh:
				return
			case <-ticker.C:
				layer.requestKeyframe(pubPeer, false)
			}
		}
	}()

	defer func() {
		layer.stop()
		remaining, needKey := pub.detachSimulcastLayer(layer)
		for _, nl := range needKey {
			nl.requestKeyframe(pubPeer, true)
		}
		if remaining == 0 {
			s.removePublishedTrack(pub)
		}
	}()

	var forwarded rtpSeqWindow
	for {
		select {
		case <-pub.stopCh:
			return
		case <-layer.stopCh:
			return
		default:
		}
		pkt, _, err := remote.ReadRTP()
		if err != nil {
			return
		}
		select {
		case <-pub.stopCh:
			return
		case <-layer.stopCh:
			return
		default:
		}
		stripForeignRTPExtensions(pkt)
		if !forwarded.first(pkt.SequenceNumber) {
			continue
		}
		if writers := layer.writers.Load(); writers != nil {
			for _, sw := range *writers {
				sw.push(layer.remoteSSRC, pkt)
			}
		}
		s.forwarded.Add(1)
	}
}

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

// RTP header extension IDs are negotiated per PeerConnection, so publisher IDs must be stripped before forwarding to avoid colliding with subscriber mid, playout-delay, or TWCC slots.
func stripForeignRTPExtensions(pkt *rtp.Packet) {
	if pkt == nil {
		return
	}
	pkt.Header.Extension = false
	pkt.Header.Extensions = nil
	pkt.Header.ExtensionProfile = 0
}

func drainSFURTCP(sender *webrtc.RTPSender, tr *publishedTrack, subscriber *PionPeerSession) {
	defer tr.dropSubscriberEstimate(sender)
	var (
		forwardedAt time.Time
		bweCapped   bool
	)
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
		// Viewers using transport-cc stop sending REMB, so forward the send-side estimate and send a release REMB once the cap lifts.
		if now := time.Now(); now.Sub(forwardedAt) >= subscriberEstimateInterval {
			if kbps := subscriber.SendEstimateKbps(); kbps > 0 {
				forwardedAt = now
				bweCapped = true
				tr.forwardEstimate(sender, 0, float32(kbps)*1000, now)
			} else if bweCapped {
				forwardedAt = now
				bweCapped = false
				tr.releaseSubscriberEstimate(sender, now)
			}
		}
	}
}

func (tr *publishedTrack) forwardEstimate(sender *webrtc.RTPSender, senderSSRC uint32, bitrate float32, now time.Time) {
	target, switchedLayer := tr.noteSubscriberEstimateWithSwitch(sender, bitrate, now)
	if switchedLayer != nil && tr.pubPeer != nil {
		switchedLayer.requestKeyframe(tr.pubPeer, true)
	}
	tr.writePublisherREMB(senderSSRC, target)
}

func drainRTCP(sender *webrtc.RTPSender) {
	buf := make([]byte, rtpReceiveMTU)
	for {
		if _, _, err := sender.Read(buf); err != nil {
			return
		}
	}
}
