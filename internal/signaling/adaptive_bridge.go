package signaling

import (
	"context"
	"encoding/json"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

const (
	adaptiveTick                = 3 * time.Second
	adaptiveCaptureTuneInterval = 10 * time.Second
	publisherRungRepeat         = 15 * time.Second
	hostRefreshCacheTTL         = 30 * time.Second
	maxBrowserPublisherFPS      = rtc.RefreshHz60
)

type adaptiveRoomState struct {
	state           rtc.AdaptiveState
	viewerRefresh   map[string]int
	publisherSentAt time.Time
	publisherID     string
}

type publisherRungPayload struct {
	protocol.QualityOverridePayload
	NativeProfile string `json:"native_profile,omitempty"`
}

func (s *Server) roomScreenPublisher(roomID string) string {
	s.roomCtrlMu.RLock()
	sharer := ""
	if st := s.roomCtrl[roomID]; st != nil {
		sharer = st.activeSharerID
	}
	s.roomCtrlMu.RUnlock()
	if sharer != "" && sharer != hostParticipantID && s.hub != nil {
		if id := rtc.PeerScreenPublisherPrefix + sharer; s.hub.HasParticipant(roomID, id) {
			return id
		}
	}
	if s.rtc != nil && s.rtc.RoomHasScreenPublisher(roomID) {
		return rtc.HostScreenPublisherID
	}
	return ""
}

func (s *Server) startAdaptiveLoop() {
	if s.rtc == nil {
		return
	}
	s.adaptiveMu.Lock()
	if s.adaptiveStop != nil {
		s.adaptiveMu.Unlock()
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	s.adaptiveStop = stop
	s.adaptiveDone = done
	if s.adaptive == nil {
		s.adaptive = make(map[string]*adaptiveRoomState)
	}
	s.adaptiveMu.Unlock()

	go func() {
		defer close(done)
		ticker := time.NewTicker(adaptiveTick)
		defer ticker.Stop()
		steer := time.NewTicker(steerTick)
		defer steer.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				s.expireRooms(context.Background())
				s.evaluateAdaptive()
			case now := <-steer.C:
				s.steerNativeBitrate(now)
			}
		}
	}()
}

func (s *Server) stopAdaptiveLoop() {
	s.adaptiveMu.Lock()
	if s.adaptiveStop != nil {
		close(s.adaptiveStop)
		s.adaptiveStop = nil
	}
	done := s.adaptiveDone
	s.adaptiveMu.Unlock()
	if done != nil {
		<-done
	}
	s.adaptiveMu.Lock()
	if s.adaptiveDone == done {
		s.adaptiveDone = nil
		s.adaptive = nil
	}
	s.adaptiveMu.Unlock()
}

func (s *Server) evaluateAdaptive() {
	if s.rtc == nil {
		return
	}
	now := time.Now()
	active := make(map[string]struct{})

	var nativeTarget *rtc.VideoProfile
	var nativeRoom string
	congested := false
	nativeCapturing := s.localShareCount.Load() == 0 && s.capturer != nil && s.capturer.IsRunning()

	for _, roomID := range s.rtc.ActiveRoomIDs() {
		active[roomID] = struct{}{}

		stats := s.rtc.ViewerStatsForRoom(roomID)
		if len(stats) == 0 {
			continue
		}
		publisherID := s.roomScreenPublisher(roomID)
		publisher := publisherID != ""
		if (nativeCapturing || publisher) && mediaPathCongested(stats) {
			congested = true
		}
		refresh := maxBrowserPublisherFPS
		switch {
		case rtc.IsPeerScreenPublisher(publisherID):
			refresh = s.viewerRefreshCeiling(roomID, stats)
		case !publisher:
			refresh = s.roomRefreshCeiling(roomID, stats, now)
		}
		decision := s.decideAdaptiveWithRefresh(roomID, stats, refresh, now)
		if publisher {
			if decision.Changed || s.publisherRungDueFor(roomID, publisherID, now) {
				s.sendPublisherRung(roomID, publisherID, decision.Profile, now)
			}
			continue
		}

		if !s.hostCaptureFor(roomID) {
			continue
		}
		if nativeTarget == nil || rtc.ProfileRank(decision.Profile) < rtc.ProfileRank(*nativeTarget) {
			profile := decision.Profile
			nativeTarget = &profile
			nativeRoom = roomID
		}
	}

	if nativeTarget != nil {
		s.tuneNativeCaptureForRoom(nativeRoom, *nativeTarget, now, false)
	}
	s.syncPowerInhibit()
	if s.transferPacer != nil {
		if congested {
			s.transferPacer.NoteCongestion()
		} else {
			s.transferPacer.NoteClear()
		}
	}
	s.pruneAdaptiveState(active)
}

func mediaPathCongested(stats []rtc.QualityStats) bool {
	for _, st := range stats {
		if st.VideoBackpressured || st.RTTMillis >= 200 || st.PacketLossRatio >= 0.04 {
			return true
		}
	}
	return false
}

func (s *Server) decideAdaptive(roomID string, stats []rtc.QualityStats, now time.Time) rtc.AdaptiveDecision {
	return s.decideAdaptiveWithRefresh(roomID, stats, rtc.RefreshHz60, now)
}

func (s *Server) decideAdaptiveWithRefresh(roomID string, stats []rtc.QualityStats, refreshHz int, now time.Time) rtc.AdaptiveDecision {
	s.adaptiveMu.Lock()
	defer s.adaptiveMu.Unlock()
	return s.adaptiveRoomLocked(roomID).state.DecideWithRefresh(stats, refreshHz, now)
}

func (s *Server) adaptiveRoomLocked(roomID string) *adaptiveRoomState {
	if s.adaptive == nil {
		s.adaptive = make(map[string]*adaptiveRoomState)
	}
	state, ok := s.adaptive[roomID]
	if !ok {
		state = &adaptiveRoomState{}
		s.adaptive[roomID] = state
	}
	return state
}

func (s *Server) noteViewerRefresh(roomID, peerID string, hz int) {
	if roomID == "" || peerID == "" || !rtc.ValidViewerRefreshHz(hz) {
		return
	}
	s.adaptiveMu.Lock()
	defer s.adaptiveMu.Unlock()
	state := s.adaptiveRoomLocked(roomID)
	if state.viewerRefresh == nil {
		state.viewerRefresh = make(map[string]int)
	}
	state.viewerRefresh[peerID] = hz
}

func (s *Server) roomRefreshCeiling(roomID string, stats []rtc.QualityStats, now time.Time) int {
	viewer := s.viewerRefreshCeiling(roomID, stats)
	if viewer <= rtc.RefreshHz60 {
		return rtc.RefreshHz60
	}
	return min(viewer, s.hostDisplayRefreshHz(now))
}

func (s *Server) viewerRefreshCeiling(roomID string, stats []rtc.QualityStats) int {
	if len(stats) == 0 {
		return rtc.RefreshHz60
	}
	viewer := rtc.RefreshHz120
	s.adaptiveMu.Lock()
	state := s.adaptive[roomID]
	for _, st := range stats {
		hz := 0
		if state != nil {
			hz = state.viewerRefresh[st.PeerID]
		}
		if hz == 0 {
			hz = rtc.RefreshHz60
		}
		viewer = min(viewer, hz)
	}
	s.adaptiveMu.Unlock()
	return viewer
}

func (s *Server) hostDisplayRefreshHz(now time.Time) int {
	s.hostRefreshMu.Lock()
	if !s.hostRefreshAt.IsZero() && now.Sub(s.hostRefreshAt) < hostRefreshCacheTTL {
		hz := s.hostRefreshHz
		s.hostRefreshMu.Unlock()
		return hz
	}
	s.hostRefreshMu.Unlock()

	hz := rtc.RefreshHz60
	if s.displayManager != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if d, err := s.sharedManagedDisplay(ctx); err == nil {
			hz = rtc.BucketRefreshHz(d.Current.RefreshHz)
		}
		cancel()
	}
	s.hostRefreshMu.Lock()
	s.hostRefreshHz = hz
	s.hostRefreshAt = now
	s.hostRefreshMu.Unlock()
	return hz
}

func (s *Server) invalidateHostRefresh() {
	s.hostRefreshMu.Lock()
	s.hostRefreshAt = time.Time{}
	s.hostRefreshMu.Unlock()
}

func (s *Server) pruneAdaptiveState(active map[string]struct{}) {
	var open map[string]struct{}
	if s.manager != nil {
		ids := s.manager.activeRoomIDs()
		open = make(map[string]struct{}, len(ids))
		for _, id := range ids {
			open[id] = struct{}{}
		}
	}
	s.adaptiveMu.Lock()
	defer s.adaptiveMu.Unlock()
	for roomID, state := range s.adaptive {
		if _, ok := active[roomID]; ok {
			continue
		}
		if _, stillOpen := open[roomID]; stillOpen && state.state.OverrideName() != "auto" {
			state.viewerRefresh = nil
			continue
		}
		delete(s.adaptive, roomID)
	}
}

func (s *Server) roomQualityState(roomID string) (profile rtc.VideoProfile, override string, bounded, ok bool) {
	s.adaptiveMu.Lock()
	defer s.adaptiveMu.Unlock()
	state, found := s.adaptive[roomID]
	if !found {
		return rtc.VideoProfile{}, "auto", false, false
	}
	return state.state.Current(), state.state.OverrideName(), state.state.Bounded(), true
}

func (s *Server) viewerQualityStats(roomID string, st rtc.QualityStats) protocol.PeerQualityStats {
	ps := toProtocolPeerStats(st)
	profile, override, bounded, ok := s.roomQualityState(roomID)
	ps.QualityOverride = override
	if !ok {
		return ps
	}
	ps.QualityProfile = profile.Name
	ps.TargetFPS = profile.TargetFPS
	ps.QualityBounded = bounded
	publisherID := s.roomScreenPublisher(roomID)
	if publisherID == rtc.HostScreenPublisherID && ps.TargetFPS > maxBrowserPublisherFPS {
		ps.TargetFPS = maxBrowserPublisherFPS
		ps.QualityBounded = true
	}
	if s.rtc != nil && publisherID == "" && s.hostCaptureFor(roomID) {
		s.captureMu.RLock()
		if fps := s.captureReq.TargetFPS; fps > 0 {
			if fps != ps.TargetFPS || s.rejectedCaptureProfile == profile.Name {
				ps.QualityBounded = true
			}
			ps.TargetFPS = fps
		}
		s.captureMu.RUnlock()
	}
	return ps
}

func (s *Server) publisherRungDue(roomID string, now time.Time) bool {
	return s.publisherRungDueFor(roomID, s.roomScreenPublisherOrHost(roomID), now)
}

func (s *Server) publisherRungDueFor(roomID, publisherID string, now time.Time) bool {
	s.adaptiveMu.Lock()
	defer s.adaptiveMu.Unlock()
	state, ok := s.adaptive[roomID]
	if !ok {
		return false
	}
	if state.publisherID != "" && state.publisherID != publisherID {
		return true
	}
	return now.Sub(state.publisherSentAt) >= publisherRungRepeat
}

func (s *Server) roomScreenPublisherOrHost(roomID string) string {
	if id := s.roomScreenPublisher(roomID); id != "" {
		return id
	}
	return rtc.HostScreenPublisherID
}

func (s *Server) sendPublisherQualityOverride(roomID string, profile rtc.VideoProfile, now time.Time) {
	s.sendPublisherRung(roomID, s.roomScreenPublisherOrHost(roomID), profile, now)
}

func browserPublisherRung(profile rtc.VideoProfile) rtc.VideoProfile {
	if profile.TargetFPS > maxBrowserPublisherFPS {
		return rtc.Profile4K60
	}
	return profile
}

func (s *Server) sendPublisherRung(roomID, publisherID string, profile rtc.VideoProfile, now time.Time) {
	if publisherID == "" {
		return
	}
	message := publisherRungPayload{}
	wire := profile
	if rtc.IsPeerScreenPublisher(publisherID) {
		message.NativeProfile = profile.Name
		wire = browserPublisherRung(profile)
	}
	message.QualityOverridePayload = protocol.QualityOverridePayload{
		Profile:     wire.Name,
		BitrateKbps: wire.BitrateKbps,
		MaxWidth:    wire.MaxWidth,
		MaxHeight:   wire.MaxHeight,
		TargetFPS:   wire.TargetFPS,
	}
	payload, err := json.Marshal(message)
	if err != nil {
		return
	}
	s.adaptiveMu.Lock()
	if state, ok := s.adaptive[roomID]; ok {
		state.publisherSentAt = now
		state.publisherID = publisherID
	}
	s.adaptiveMu.Unlock()
	s.hub.SendTo(roomID, publisherID, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalQualityOverride,
		RoomID:   roomID,
		SenderID: "p_host",
		TargetID: publisherID,
		SentAt:   now.UTC(),
		Payload:  payload,
	})
}

func (s *Server) hasAnyActiveRemoteControl() bool {
	if s.manager == nil {
		return false
	}
	for _, roomID := range s.manager.activeRoomIDs() {
		if s.hasActiveRemoteControl(roomID) {
			return true
		}
	}
	return false
}

func (s *Server) tuneNativeCapture(profile rtc.VideoProfile, now time.Time, manual bool) {
	s.tuneNativeCaptureForRoom(s.hostCaptureRoom(), profile, now, manual)
}

func (s *Server) tuneNativeCaptureForRoom(roomID string, profile rtc.VideoProfile, now time.Time, manual bool) {
	s.withLocalShareOp(func(op *localShareOp) {
		if !s.hostCaptureFor(roomID) {
			return
		}
		if s.capturer == nil || !s.capturer.IsRunning() {
			return
		}

		s.captureMu.RLock()
		req := s.captureReq
		allowTest := s.captureAllowTest
		rejected := s.rejectedCaptureProfile == profile.Name
		s.captureMu.RUnlock()
		if rejected && !manual {
			return
		}
		if req.AllowTestPattern && !manual {
			return
		}
		if req.DisplayID == "" && req.TargetFPS == 0 && req.BitrateKbps == 0 {
			return
		}

		targetMaxW, targetMaxH := profile.MaxWidth, profile.MaxHeight
		if !s.desiredNativeResolution() && (targetMaxW > 1920 || targetMaxH > 1080) {
			targetMaxW, targetMaxH = 1920, 1080
		}
		resUnchanged := (targetMaxW == req.MaxWidth && targetMaxH == req.MaxHeight) || (req.MaxWidth == 0 && targetMaxW == 3840)
		_, live := s.capturer.(capture.LiveTuner)
		_, resTuner := s.capturer.(capture.ResolutionTuner)
		if !manual && profile.TargetFPS == req.TargetFPS && profile.BitrateKbps == req.BitrateKbps &&
			(resUnchanged || (live && !resTuner)) {
			return
		}

		s.adaptiveMu.Lock()
		if !manual && !s.lastCaptureTune.IsZero() && now.Sub(s.lastCaptureTune) < adaptiveCaptureTuneInterval {
			s.adaptiveMu.Unlock()
			return
		}
		s.lastCaptureTune = now
		s.adaptiveMu.Unlock()

		encoderKbps := s.steeredBitrate(profile.BitrateKbps, now)
		if rt, ok := s.capturer.(capture.ResolutionTuner); ok {
			if err := rt.TuneWithResolution(profile.TargetFPS, encoderKbps, targetMaxW, targetMaxH); err == nil {
				s.captureMu.Lock()
				s.captureReq.BitrateKbps = profile.BitrateKbps
				s.captureReq.TargetFPS = profile.TargetFPS
				s.captureReq.MaxWidth = targetMaxW
				s.captureReq.MaxHeight = targetMaxH
				s.captureMu.Unlock()
				return
			}
		}

		if tuner, ok := s.capturer.(capture.LiveTuner); ok && (resUnchanged || !manual) {
			if err := tuner.Tune(profile.TargetFPS, encoderKbps); err == nil {
				s.captureMu.Lock()
				s.captureReq.BitrateKbps = profile.BitrateKbps
				s.captureReq.TargetFPS = profile.TargetFPS
				s.captureMu.Unlock()
				return
			}
		}

		if !manual && s.hasAnyActiveRemoteControl() {
			return
		}

		next := req
		next.BitrateKbps = profile.BitrateKbps
		next.TargetFPS = profile.TargetFPS
		next.MaxWidth = targetMaxW
		next.MaxHeight = targetMaxH
		op.restartCaptureAtProfile(req, next, allowTest, profile.Name)
	})
}

func (s *Server) adaptiveSnapshot(roomID string) (rtc.VideoProfile, bool) {
	s.adaptiveMu.Lock()
	defer s.adaptiveMu.Unlock()
	state, ok := s.adaptive[roomID]
	if !ok {
		return rtc.VideoProfile{}, false
	}
	return state.state.Current(), true
}

func (s *Server) applyManualQualityOverride(roomID, requested string, now time.Time) string {
	var path []rtc.QualityStats
	if s.rtc != nil {
		path = s.rtc.ViewerStatsForRoom(roomID)
	}
	s.adaptiveMu.Lock()
	decision, applied := s.adaptiveRoomLocked(roomID).state.SetOverride(requested, now, path...)
	s.adaptiveMu.Unlock()

	if decision.Changed && s.rtc != nil {
		if publisherID := s.roomScreenPublisher(roomID); publisherID != "" {
			s.sendPublisherRung(roomID, publisherID, decision.Profile, now)
		} else {
			s.tuneNativeCaptureForRoom(roomID, decision.Profile, now, true)
		}
	}
	return applied
}
