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
	// adaptiveTick is how often the ladder is re-evaluated.
	adaptiveTick = 3 * time.Second
	// adaptiveCaptureTuneInterval rate-limits native encoder restarts, which
	// briefly interrupt the stream.
	adaptiveCaptureTuneInterval = 10 * time.Second
	// publisherRungRepeat is how often the rung in force is repeated to a
	// browser publisher, so one that (re)started after the last change, or
	// missed a message, does not stay on its starting rung.
	publisherRungRepeat = 15 * time.Second
	// hostRefreshCacheTTL bounds how often the display backend is queried for
	// the shared display's refresh rate.
	hostRefreshCacheTTL = 30 * time.Second
)

// adaptiveRoomState holds one room's ladder hysteresis plus its last applied
// rung and the display refresh bucket each viewer reported.
type adaptiveRoomState struct {
	state           rtc.AdaptiveState
	viewerRefresh   map[string]int
	publisherSentAt time.Time
	// publisherID is the publisher the rung was last sent to. A new sharer
	// is told the rung at once instead of at the next repeat.
	publisherID string
}

// publisherRungPayload is the rung message for a screen publisher. A browser
// applies the protocol fields. A member's publisher can also be their desktop
// app, which captures faster than a browser: it reads NativeProfile, the rung
// before the browser frame rate limit, as the ceiling for its own ladder.
type publisherRungPayload struct {
	protocol.QualityOverridePayload
	NativeProfile string `json:"native_profile,omitempty"`
}

// roomScreenPublisher returns the signaling ID of the remote publisher that
// feeds roomID's screen, or "" when the host's own capture (or nothing) does.
// The room's share state names who is sharing: a joined member publishes as
// p_share_<member>, from a browser or from their desktop app, and the host's
// browser as p_host_share.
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

// startAdaptiveLoop begins periodic evaluation of the bandwidth ladder. It is a
// no-op when WebRTC is disabled or the loop is already running.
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

// evaluateAdaptive walks every room with viewers, folds the worst viewer into a
// ladder decision, and actuates the encoder that feeds that room.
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
		// The host's browser publisher captures at most 60 fps, so a higher
		// rung would only raise its bitrate ceiling.
		refresh := rtc.RefreshHz60
		switch {
		case rtc.IsPeerScreenPublisher(publisherID):
			// A member may be sharing from the desktop app at up to 120 fps.
			// Only the viewers' displays bound the rung: this computer's
			// display is not the one being shared.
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

		// A steady slow room still constrains the shared encoder. Recomputing
		// every tick also retries a rate-limited tune and handles departures.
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
	// Bulk file transfers share the uplink with the screen stream, so hand the
	// congestion signal to the transfer pacer.
	if s.transferPacer != nil {
		if congested {
			s.transferPacer.NoteCongestion()
		} else {
			s.transferPacer.NoteClear()
		}
	}
	s.pruneAdaptiveState(active)
}

// mediaPathCongested reports whether an active screen-share transport is
// experiencing real congestion (packet loss or high RTT) such that bulk file
// transfers should yield bandwidth. Idle/low-motion bitrate and healthy relayed
// paths must NOT throttle file transfers down to a crawl.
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

// noteViewerRefresh records the display refresh bucket a viewer reported.
// Only exact 60, 90 or 120 values are accepted; anything else is ignored.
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

// roomRefreshCeiling is the lower of the host display refresh and the slowest
// connected viewer's reported refresh. Viewers that reported nothing count as
// 60 Hz, so rooms with older viewers keep the 60 fps top rung.
func (s *Server) roomRefreshCeiling(roomID string, stats []rtc.QualityStats, now time.Time) int {
	viewer := s.viewerRefreshCeiling(roomID, stats)
	if viewer <= rtc.RefreshHz60 {
		return rtc.RefreshHz60
	}
	return min(viewer, s.hostDisplayRefreshHz(now))
}

// viewerRefreshCeiling is the slowest connected viewer's reported refresh
// bucket. Viewers that reported nothing count as 60 Hz.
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

// hostDisplayRefreshHz returns the shared host display's refresh bucket,
// treating an unknown rate as 60 Hz.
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

// pruneAdaptiveState drops ladder state for rooms without a viewer connection.
// A manual preset survives while its room is still open, so a viewer that
// reconnects (network change, sleep, ICE restart) keeps the chosen quality.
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
			// Viewer display reports belong to connections that are gone.
			state.viewerRefresh = nil
			continue
		}
		delete(s.adaptive, roomID)
	}
}

// roomQualityState reports the rung in force for a room, its override mode
// ("auto" or a preset) and whether the path is holding a preset below its rung.
func (s *Server) roomQualityState(roomID string) (profile rtc.VideoProfile, override string, bounded, ok bool) {
	s.adaptiveMu.Lock()
	defer s.adaptiveMu.Unlock()
	state, found := s.adaptive[roomID]
	if !found {
		return rtc.VideoProfile{}, "auto", false, false
	}
	return state.state.Current(), state.state.OverrideName(), state.state.Bounded(), true
}

// viewerQualityStats turns a peer's transport stats into what the viewer is
// shown: the rung, frame rate and preset actually applied to the room's
// encoder, not a per-peer guess from the network alone.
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
	if publisherID == rtc.HostScreenPublisherID && ps.TargetFPS > rtc.RefreshHz60 {
		ps.TargetFPS = rtc.RefreshHz60
		ps.QualityBounded = true
	}
	// The native encoder is shared by every room, so its live request is the
	// frame rate on the wire when it differs from this room's rung.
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

// publisherRungDue reports whether the room's screen publisher has not been
// told its rung for publisherRungRepeat.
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
	// Another publisher took over since the last message (a member started
	// sharing, or the share returned to the host): it has never been told.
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

// sendPublisherQualityOverride asks the room's screen publisher to move to a
// different encoder rung. It is advisory: an older publisher simply ignores it.
func (s *Server) sendPublisherQualityOverride(roomID string, profile rtc.VideoProfile, now time.Time) {
	s.sendPublisherRung(roomID, s.roomScreenPublisherOrHost(roomID), profile, now)
}

// browserPublisherRung is the rung a member's browser can use: it captures at
// most 60 fps, so the 90 and 120 fps rungs would only raise its bitrate.
func browserPublisherRung(profile rtc.VideoProfile) rtc.VideoProfile {
	if profile.TargetFPS > rtc.RefreshHz60 {
		return rtc.Profile4K60
	}
	return profile
}

// sendPublisherRung sends the room's rung to the publisher that is actually
// sharing: the host's browser publisher or a member's p_share_ publisher.
func (s *Server) sendPublisherRung(roomID, publisherID string, profile rtc.VideoProfile, now time.Time) {
	if publisherID == "" {
		return
	}
	message := publisherRungPayload{}
	wire := profile
	if rtc.IsPeerScreenPublisher(publisherID) {
		// Whether a member publishes from a browser or the desktop app is
		// not known here, so the message serves both.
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

// tuneNativeCapture updates the native encoder rung. When the platform capturer
// implements capture.LiveTuner (macOS ScreenCaptureKit + VideoToolbox), bitrate
// and FPS update live in-place with zero restart. For subprocess capturers
// (Linux GStreamer / Windows ffmpeg), automatic background restarts are skipped
// during active remote control to prevent 1-2s video/input freezes; explicit
// manual quality overrides still apply immediately.
func (s *Server) tuneNativeCapture(profile rtc.VideoProfile, now time.Time, manual bool) {
	s.tuneNativeCaptureForRoom(s.hostCaptureRoom(), profile, now, manual)
}

func (s *Server) tuneNativeCaptureForRoom(roomID string, profile rtc.VideoProfile, now time.Time, manual bool) {

	s.localShareOpMu.Lock()
	defer s.localShareOpMu.Unlock()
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
	// Keep an explicitly requested calibration stream at the requested rate.
	// An automatic rung change would restart ffmpeg and skew the sample.
	// Implicit headless fallback and manual overrides still use the ladder.
	if req.AllowTestPattern && !manual {
		return
	}
	if req.DisplayID == "" && req.TargetFPS == 0 && req.BitrateKbps == 0 {
		// Capture was never started through the API; nothing to replay.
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

	// A live encoder starts the new rung at what the link carries.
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
		// Avoid killing and restarting the PipeWire/ffmpeg pipeline mid-control
		// on brief Wi-Fi RTT jitter.
		return
	}

	next := req
	next.BitrateKbps = profile.BitrateKbps
	next.TargetFPS = profile.TargetFPS
	next.MaxWidth = targetMaxW
	next.MaxHeight = targetMaxH
	s.restartCaptureAtProfile(req, next, allowTest, profile.Name)
}

// adaptiveSnapshot reports the rung currently applied to a room (host-only
// diagnostics).
func (s *Server) adaptiveSnapshot(roomID string) (rtc.VideoProfile, bool) {
	s.adaptiveMu.Lock()
	defer s.adaptiveMu.Unlock()
	state, ok := s.adaptive[roomID]
	if !ok {
		return rtc.VideoProfile{}, false
	}
	return state.state.Current(), true
}

// applyManualQualityOverride applies a viewer's explicit quality preference
// ("auto", "ultra", "high", "fast", "balanced", "saver", "low", "clarity") to the room's adaptive state
// and immediately updates the active browser publisher or native capturer.
func (s *Server) applyManualQualityOverride(roomID, requested string, now time.Time) string {
	// Live path stats let a preset start at the rung a relay or congested
	// link can carry. Collect them before taking the ladder lock.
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
