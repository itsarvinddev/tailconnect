package signaling

import (
	"context"
	"encoding/json"
	"time"

	"github.com/itsarvinddev/tailassist/internal/capture"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
)

const (
	// adaptiveTick is how often the ladder is re-evaluated.
	adaptiveTick = 3 * time.Second
	// adaptiveCaptureTuneInterval rate-limits native encoder restarts, which
	// briefly interrupt the stream.
	adaptiveCaptureTuneInterval = 10 * time.Second
	// hostRefreshCacheTTL bounds how often the display backend is queried for
	// the shared display's refresh rate.
	hostRefreshCacheTTL = 30 * time.Second
)

// adaptiveRoomState holds one room's ladder hysteresis plus its last applied
// rung and the display refresh bucket each viewer reported.
type adaptiveRoomState struct {
	state         rtc.AdaptiveState
	viewerRefresh map[string]int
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
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				s.expireRooms(context.Background())
				s.evaluateAdaptive()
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
	congested := false
	nativeCapturing := s.capturer != nil && s.capturer.IsRunning()

	for _, roomID := range s.rtc.ActiveRoomIDs() {
		active[roomID] = struct{}{}

		stats := s.rtc.ViewerStatsForRoom(roomID)
		if len(stats) == 0 {
			continue
		}
		publisher := s.rtc.RoomHasScreenPublisher(roomID)
		if (nativeCapturing || publisher) && mediaPathCongested(stats) {
			congested = true
		}
		// A browser publisher captures at most 30 fps, so a higher rung would
		// only raise its bitrate ceiling.
		refresh := rtc.RefreshHz60
		if !publisher {
			refresh = s.roomRefreshCeiling(roomID, stats, now)
		}
		decision := s.decideAdaptiveWithRefresh(roomID, stats, refresh, now)
		if publisher {
			if decision.Changed {
				s.sendPublisherQualityOverride(roomID, decision.Profile, now)
			}
			continue
		}

		// A steady slow room still constrains the shared encoder. Recomputing
		// every tick also retries a rate-limited tune and handles departures.
		if nativeTarget == nil || rtc.ProfileRank(decision.Profile) < rtc.ProfileRank(*nativeTarget) {
			profile := decision.Profile
			nativeTarget = &profile
		}
	}

	if nativeTarget != nil {
		s.tuneNativeCapture(*nativeTarget, now, false)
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
	if viewer <= rtc.RefreshHz60 {
		return rtc.RefreshHz60
	}
	return min(viewer, s.hostDisplayRefreshHz(now))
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

func (s *Server) pruneAdaptiveState(active map[string]struct{}) {
	s.adaptiveMu.Lock()
	defer s.adaptiveMu.Unlock()
	for roomID := range s.adaptive {
		if _, ok := active[roomID]; !ok {
			delete(s.adaptive, roomID)
		}
	}
}

// sendPublisherQualityOverride asks the host browser publisher to move to a
// different encoder rung. It is advisory: an older publisher simply ignores it.
func (s *Server) sendPublisherQualityOverride(roomID string, profile rtc.VideoProfile, now time.Time) {
	payload, err := json.Marshal(protocol.QualityOverridePayload{
		Profile:     profile.Name,
		BitrateKbps: profile.BitrateKbps,
		MaxWidth:    profile.MaxWidth,
		MaxHeight:   profile.MaxHeight,
		TargetFPS:   profile.TargetFPS,
	})
	if err != nil {
		return
	}
	s.hub.SendTo(roomID, rtc.HostScreenPublisherID, protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalQualityOverride,
		RoomID:   roomID,
		SenderID: "p_host",
		TargetID: rtc.HostScreenPublisherID,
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
	if s.capturer == nil || !s.capturer.IsRunning() {
		return
	}

	s.captureMu.RLock()
	req := s.captureReq
	allowTest := s.captureAllowTest
	s.captureMu.RUnlock()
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

	if rt, ok := s.capturer.(capture.ResolutionTuner); ok {
		if err := rt.TuneWithResolution(profile.TargetFPS, profile.BitrateKbps, targetMaxW, targetMaxH); err == nil {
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
		if err := tuner.Tune(profile.TargetFPS, profile.BitrateKbps); err == nil {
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

	req.BitrateKbps = profile.BitrateKbps
	req.TargetFPS = profile.TargetFPS
	req.MaxWidth = targetMaxW
	req.MaxHeight = targetMaxH
	_ = s.startCapture(req, allowTest)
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
// ("auto", "ultra", "high", "balanced", "saver", "low", "clarity") to the room's adaptive state
// and immediately updates the active browser publisher or native capturer.
func (s *Server) applyManualQualityOverride(roomID, requested string, now time.Time) string {
	s.adaptiveMu.Lock()
	decision, applied := s.adaptiveRoomLocked(roomID).state.SetOverride(requested, now)
	s.adaptiveMu.Unlock()

	if decision.Changed && s.rtc != nil {
		if s.rtc.RoomHasScreenPublisher(roomID) {
			s.sendPublisherQualityOverride(roomID, decision.Profile, now)
		} else {
			s.tuneNativeCapture(decision.Profile, now, true)
		}
	}
	return applied
}
