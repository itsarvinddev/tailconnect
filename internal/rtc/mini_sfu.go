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
	SimulcastTracks  int      `json:"simulcast_tracks,omitempty"`
	ForwardedPackets uint64   `json:"forwarded_packets"`
	PeerIDs          []string `json:"peer_ids"`
}

// Simulcast RID identifiers ordered from lowest to highest spatial resolution.
const (
	SimulcastRIDLow  = "q" // quarter resolution (~300 kbps)
	SimulcastRIDMid  = "h" // half resolution (~1 Mbps)
	SimulcastRIDHigh = "f" // full resolution (2.5–4+ Mbps)

	simulcastDowngradeToMidBps float32 = 1_400_000
	simulcastUpgradeToHighBps  float32 = 1_850_000
	simulcastDowngradeToLowBps float32 = 500_000
	simulcastUpgradeToMidBps   float32 = 700_000
	simulcastInitialLowMaxBps  float32 = 600_000
	simulcastInitialMidMaxBps  float32 = 1_600_000
)

// simulcastWriter rewrites RTP sequence numbers and timestamps per subscriber
// when switching spatial layers so the viewer's decoder sees one continuous,
// monotonic RTP stream without sequence gaps or NACK storms.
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
			sw.tsOffset = int64(sw.lastOutTS+3000) - int64(pkt.Timestamp)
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
	// Shallow header copy shares the immutable payload backing slice (zero payload copy).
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
	if !force && time.Since(l.lastPLIAt) < 350*time.Millisecond {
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

// selectSimulcastRID chooses the optimal available spatial layer for a single
// subscriber based on its live bandwidth estimate, using hysteresis to avoid
// flapping near layer boundaries.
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
	// Fallback to deterministic first custom RID if non-standard RIDs are sent.
	keys := make([]string, 0, len(layers))
	for k := range layers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys[0]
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
	isSimulcast bool
	pubPeer     *PionPeerSession
	remoteSSRC  uint32
	remote      *webrtc.TrackRemote
	local       *webrtc.TrackLocalStaticRTP
	stopCh      chan struct{}
	stopOnce    sync.Once
	pliMu       sync.Mutex
	lastPLIAt   time.Time
	subscribers map[*sfuPeerEntry]sfuSubscription // protected by HostMiniSFU.mu
	writers     atomic.Pointer[[]*videoQueue]
	rembMu      sync.Mutex // leaf lock (always acquired after HostMiniSFU.mu when nested)
	remb        map[*webrtc.RTPSender]subscriberEstimate
	layers      map[string]*simulcastLayer
	simSubs     map[*webrtc.RTPSender]*simulcastSubState
}

// subscriberRembTTL is how long one subscriber's bandwidth estimate counts.
// Browsers repeat REMB about once a second while they receive video.
const subscriberRembTTL = 5 * time.Second

type subscriberEstimate struct {
	bitrate float32
	at      time.Time
}

// noteSubscriberEstimate records one subscriber's REMB and returns the target
// publisher bitrate. On single-layer tracks, the slowest subscriber sets the
// rate; on Simulcast tracks, each subscriber independently switches spatial
// layers ("q", "h", "f") and the publisher tracks the highest subscriber.
func (tr *publishedTrack) noteSubscriberEstimate(sender *webrtc.RTPSender, bitrate float32, now time.Time) float32 {
	target, _ := tr.noteSubscriberEstimateWithSwitch(sender, bitrate, now)
	return target
}

func (tr *publishedTrack) noteSubscriberEstimateWithSwitch(sender *webrtc.RTPSender, bitrate float32, now time.Time) (float32, *simulcastLayer) {
	tr.rembMu.Lock()
	defer tr.rembMu.Unlock()
	if tr.remb == nil {
		tr.remb = make(map[*webrtc.RTPSender]subscriberEstimate)
	}
	tr.remb[sender] = subscriberEstimate{bitrate, now}
	target := bitrate
	for other, est := range tr.remb {
		if now.Sub(est.at) >= subscriberRembTTL {
			delete(tr.remb, other)
			continue
		}
		if tr.isSimulcast {
			target = max(target, est.bitrate)
		} else {
			target = min(target, est.bitrate)
		}
	}
	var switchedLayer *simulcastLayer
	if tr.isSimulcast {
		if sub, ok := tr.simSubs[sender]; ok {
			sub.bitrate = bitrate
			nextRID := selectSimulcastRID(tr.layers, sub.activeRID, bitrate)
			if nextRID != "" && nextRID != sub.activeRID {
				sub.activeRID = nextRID
				tr.rebuildLayerWritersLocked()
				switchedLayer = tr.layers[nextRID]
			}
		}
	}
	return target, switchedLayer
}

// sfuReleaseREMBBps is sent when all subscriber BWE caps lift so WebKit/Chrome
// publishers immediately release any prior low REMB clamp.
const sfuReleaseREMBBps float32 = 12_000_000

func (tr *publishedTrack) dropSubscriberEstimate(sender *webrtc.RTPSender) {
	now := time.Now()
	tr.rembMu.Lock()
	_, hadEstimate := tr.remb[sender]
	delete(tr.remb, sender)
	if tr.simSubs != nil {
		delete(tr.simSubs, sender)
		if tr.isSimulcast {
			tr.rebuildLayerWritersLocked()
		}
	}
	target, hasTarget := tr.effectiveREMBTargetLocked(now)
	tr.rembMu.Unlock()
	if hadEstimate {
		if !hasTarget {
			target = sfuReleaseREMBBps
		}
		tr.writePublisherREMB(0, target)
	}
}

// releaseSubscriberEstimate clears a subscriber's BWE cap after its send-side
// estimator returns to "no limit" (0 kbps) and notifies the publisher so
// WebKit/Chrome un-clamps availableOutgoingBitrate immediately.
func (tr *publishedTrack) releaseSubscriberEstimate(sender *webrtc.RTPSender, now time.Time) {
	tr.rembMu.Lock()
	delete(tr.remb, sender)
	var switchedLayer *simulcastLayer
	if tr.isSimulcast {
		if sub, ok := tr.simSubs[sender]; ok {
			sub.bitrate = 0
			nextRID := selectSimulcastRID(tr.layers, sub.activeRID, 0)
			if nextRID != "" && nextRID != sub.activeRID {
				sub.activeRID = nextRID
				tr.rebuildLayerWritersLocked()
				switchedLayer = tr.layers[nextRID]
			}
		}
	}
	target, hasTarget := tr.effectiveREMBTargetLocked(now)
	tr.rembMu.Unlock()
	if switchedLayer != nil && tr.pubPeer != nil {
		switchedLayer.requestKeyframe(tr.pubPeer, true)
	}
	if !hasTarget {
		target = sfuReleaseREMBBps
	}
	tr.writePublisherREMB(0, target)
}

func (tr *publishedTrack) effectiveREMBTargetLocked(now time.Time) (float32, bool) {
	var target float32
	hasTarget := false
	for other, est := range tr.remb {
		if now.Sub(est.at) >= subscriberRembTTL {
			delete(tr.remb, other)
			continue
		}
		if !hasTarget {
			target = est.bitrate
			hasTarget = true
			continue
		}
		if tr.isSimulcast {
			target = max(target, est.bitrate)
		} else {
			target = min(target, est.bitrate)
		}
	}
	return target, hasTarget
}

func (tr *publishedTrack) writePublisherREMB(senderSSRC uint32, target float32) {
	if tr.pubPeer == nil || target <= 0 {
		return
	}
	if tr.isSimulcast {
		tr.rembMu.Lock()
		ssrcs := make([]uint32, 0, len(tr.layers))
		for _, l := range tr.layers {
			if l.remoteSSRC != 0 {
				ssrcs = append(ssrcs, l.remoteSSRC)
			}
		}
		tr.rembMu.Unlock()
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
	tr.rembMu.Lock()
	defer tr.rembMu.Unlock()
	if tr.simSubs == nil {
		tr.simSubs = make(map[*webrtc.RTPSender]*simulcastSubState)
	}
	rid := selectSimulcastRID(tr.layers, "", 0)
	tr.simSubs[sender] = &simulcastSubState{
		writer:    sw,
		activeRID: rid,
	}
	tr.rebuildLayerWritersLocked()
	return tr.layers[rid]
}

func (tr *publishedTrack) removeSimulcastSubscriber(sender *webrtc.RTPSender) {
	tr.rembMu.Lock()
	if tr.simSubs != nil {
		delete(tr.simSubs, sender)
		tr.rebuildLayerWritersLocked()
	}
	tr.rembMu.Unlock()
}

func (tr *publishedTrack) attachSimulcastLayer(layer *simulcastLayer) (replaced *simulcastLayer, activated bool) {
	tr.rembMu.Lock()
	defer tr.rembMu.Unlock()
	if tr.layers == nil {
		tr.layers = make(map[string]*simulcastLayer, 3)
	}
	replaced = tr.layers[layer.rid]
	tr.layers[layer.rid] = layer
	for _, sub := range tr.simSubs {
		nextRID := selectSimulcastRID(tr.layers, sub.activeRID, sub.bitrate)
		if nextRID != sub.activeRID {
			sub.activeRID = nextRID
			if nextRID == layer.rid {
				activated = true
			}
		}
	}
	tr.rebuildLayerWritersLocked()
	return replaced, activated
}

func (tr *publishedTrack) detachSimulcastLayer(layer *simulcastLayer) (remaining int, needKeyframe []*simulcastLayer) {
	tr.rembMu.Lock()
	defer tr.rembMu.Unlock()
	if tr.layers[layer.rid] != layer {
		return len(tr.layers), nil
	}
	delete(tr.layers, layer.rid)
	seen := make(map[*simulcastLayer]struct{})
	for _, sub := range tr.simSubs {
		if sub.activeRID == layer.rid {
			nextRID := selectSimulcastRID(tr.layers, "", sub.bitrate)
			sub.activeRID = nextRID
			if nl := tr.layers[nextRID]; nl != nil {
				if _, dup := seen[nl]; !dup {
					seen[nl] = struct{}{}
					needKeyframe = append(needKeyframe, nl)
				}
			}
		}
	}
	tr.rebuildLayerWritersLocked()
	return len(tr.layers), needKeyframe
}

func (tr *publishedTrack) rebuildLayerWritersLocked() {
	buckets := make(map[string][]*simulcastWriter, len(tr.layers))
	for _, sub := range tr.simSubs {
		if sub.activeRID != "" {
			buckets[sub.activeRID] = append(buckets[sub.activeRID], sub.writer)
		}
	}
	for rid, layer := range tr.layers {
		list := buckets[rid]
		layer.writers.Store(&list)
	}
}

// SubscriberLayer returns the currently assigned Simulcast RID for sender (or
// empty string on non-simulcast tracks). Useful for diagnostics and tests.
func (tr *publishedTrack) SubscriberLayer(sender *webrtc.RTPSender) string {
	tr.rembMu.Lock()
	defer tr.rembMu.Unlock()
	if sub, ok := tr.simSubs[sender]; ok {
		return sub.activeRID
	}
	return ""
}

type sfuSubscription struct {
	sender   *webrtc.RTPSender
	queue    *videoQueue      // video only
	rewriter *simulcastWriter // simulcast video only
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
	tr.stopOnce.Do(func() {
		close(tr.stopCh)
	})
	if tr.remote != nil {
		_ = tr.remote.SetReadDeadline(time.Now())
	}
	tr.rembMu.Lock()
	layers := make([]*simulcastLayer, 0, len(tr.layers))
	for _, l := range tr.layers {
		layers = append(layers, l)
	}
	clear(tr.layers)
	clear(tr.simSubs)
	tr.rembMu.Unlock()
	for _, l := range layers {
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
		tr.rembMu.Lock()
		layers := make([]*simulcastLayer, 0, len(tr.layers))
		for _, l := range tr.layers {
			layers = append(layers, l)
		}
		tr.rembMu.Unlock()
		for _, l := range layers {
			l.requestKeyframe(tr.pubPeer, force)
		}
		return
	}
	if tr.remoteSSRC == 0 {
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
	if tr == nil || tr.kind != webrtc.RTPCodecTypeVideo.String() || tr.pubPeer == nil || (!tr.isSimulcast && tr.remoteSSRC == 0) {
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
	var sw *simulcastWriter
	if tr.kind == webrtc.RTPCodecTypeVideo.String() {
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
	// Always allocate a dedicated sendonly transceiver per forwarded SFU track.
	// Using pc.AddTrack would reuse an existing recvonly transceiver belonging
	// to the subscriber's own outbound camera/mic (mid="2"), toggling it to
	// sendrecv where WebKit/Safari drops inbound camera frames or refuses to
	// receive on a sendonly uplink transceiver.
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

// HasSimulcastPublisher reports whether publisherID currently has an active
// multi-layer Simulcast video track in the Mini-SFU.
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

	// For video tracks, request an initial keyframe and keep a gentle fallback
	// PLI cadence (subscriber NACK/PLI handles instant loss recovery in 1 RTT).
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

// handleSimulcastLayer registers one spatial RID ("q", "h", "f") into a single
// logical publishedTrack so subscribers receive one video track whose spatial
// layer adapts independently to each subscriber's bandwidth.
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
			layers:      map[string]*simulcastLayer{rid: layer},
			simSubs:     make(map[*webrtc.RTPSender]*simulcastSubState),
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
		// A subscriber with transport-wide feedback sends no REMB. Its
		// send-side estimate stands in for it, at REMB's usual pace. When the
		// cap lifts back to 0 ("no limit"), send a release REMB once so WebKit
		// and Chrome do not stay pinned at the last low REMB value.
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

// forwardEstimate records one subscriber's bandwidth, updates its Simulcast
// layer assignment when applicable, and informs the publisher of the target
// ceiling bitrate.
func (tr *publishedTrack) forwardEstimate(sender *webrtc.RTPSender, senderSSRC uint32, bitrate float32, now time.Time) {
	target, switchedLayer := tr.noteSubscriberEstimateWithSwitch(sender, bitrate, now)
	if switchedLayer != nil && tr.pubPeer != nil {
		switchedLayer.requestKeyframe(tr.pubPeer, true)
	}
	tr.writePublisherREMB(senderSSRC, target)
}

func drainRTCP(sender *webrtc.RTPSender) {
	buf := make([]byte, 1500)
	for {
		if _, _, err := sender.Read(buf); err != nil {
			return
		}
	}
}
