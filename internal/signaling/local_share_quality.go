package signaling

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

const (
	localShareLossTTL          = 5 * time.Second
	localShareAvailableTTL     = 5 * time.Second
	localShareDownstreamTTL    = 3 * publisherRungRepeat
	localShareKickInterval     = time.Second
	localShareStepDownHold     = 5 * time.Second
	localShareStepDownInterval = 30 * time.Second
)

const (
	liveTuneUnknown = iota
	liveTuneWorks
	liveTuneRestartOnly
)

type localShareQuality struct {
	mu        sync.Mutex
	state     rtc.AdaptiveState
	maxFPS    int
	applied   rtc.VideoProfile
	appliedOK bool
	loss      float64
	lossAt    time.Time
	last      rtc.QualityStats

	availableKbps int
	availableAt   time.Time
	downstream    rtc.VideoProfile
	downstreamAt  time.Time
	capped        bool
	pending       bool
	liveTune      int
	lastErr       string

	slowSince   time.Time
	restartedAt time.Time

	kick     chan struct{}
	lastKick time.Time
}

func newLocalShareQuality(maxFPS int) *localShareQuality {
	if maxFPS <= 0 {
		maxFPS = 30
	}
	return &localShareQuality{maxFPS: min(maxFPS, rtc.RefreshHz120), kick: make(chan struct{}, 1)}
}

func (q *localShareQuality) wakeLocked(now time.Time) {
	if now.Sub(q.lastKick) < localShareKickInterval {
		return
	}
	q.lastKick = now
	select {
	case q.kick <- struct{}{}:
	default:
	}
}

func (q *localShareQuality) wake() {
	select {
	case q.kick <- struct{}{}:
	default:
	}
}

func (q *localShareQuality) noteReceiverReport(fractionLost uint8, now time.Time) {
	q.mu.Lock()
	q.loss, q.lossAt = float64(fractionLost)/256, now
	if q.loss >= 0.03 {
		q.wakeLocked(now)
	}
	q.mu.Unlock()
}

func (q *localShareQuality) noteAvailableBitrate(bitsPerSecond float32, now time.Time) {
	if bitsPerSecond <= 0 || bitsPerSecond > 1e10 {
		return
	}
	q.mu.Lock()
	q.availableKbps, q.availableAt = max(1, int(bitsPerSecond/1000)), now
	if q.appliedOK && q.availableKbps < q.applied.BitrateKbps {
		q.wakeLocked(now)
	}
	q.mu.Unlock()
}

func (q *localShareQuality) noteDownstreamRung(names []string, now time.Time) bool {
	for _, name := range names {
		profile, ok := rtc.ProfileByName(strings.TrimSpace(name))
		if !ok {
			continue
		}
		q.mu.Lock()
		q.downstream, q.downstreamAt = profile, now
		if q.appliedOK && rtc.LowerProfile(q.applied, profile).Name != q.applied.Name {
			q.wakeLocked(now)
		}
		q.mu.Unlock()
		return true
	}
	return false
}

func validLocalSharePreset(name string) bool {
	norm := strings.ToLower(strings.TrimSpace(name))
	if norm == "" || norm == "auto" {
		return true
	}
	_, _, ok := rtc.LookupVideoProfile(norm)
	return ok
}

func (q *localShareQuality) setOverride(preset string, now time.Time) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.setOverrideLocked(preset, now)
}

func (q *localShareQuality) setOverrideLocked(preset string, now time.Time) string {
	var path []rtc.QualityStats
	if q.last.ICEState != "" {
		path = []rtc.QualityStats{q.last}
	}
	_, applied := q.state.SetOverride(preset, now, path...)
	q.pending = false
	return applied
}

func (q *localShareQuality) overrideName() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.state.OverrideName()
}

func (q *localShareQuality) startProfile() rtc.VideoProfile {
	q.mu.Lock()
	defer q.mu.Unlock()
	start := rtc.Profile1080p30
	if preset, _, ok := rtc.LookupVideoProfile(q.state.OverrideName()); ok {
		start = rtc.LowerProfile(start, preset)
	}
	start.TargetFPS = min(start.TargetFPS, q.maxFPS)
	return start
}

func (q *localShareQuality) withFeedbackLocked(st rtc.QualityStats, now time.Time) rtc.QualityStats {
	if !q.lossAt.IsZero() && now.Sub(q.lossAt) < localShareLossTTL {
		st.PacketLossRatio = q.loss
	}
	if !q.availableAt.IsZero() && now.Sub(q.availableAt) < localShareAvailableTTL {
		st.BitrateKbps = q.availableKbps
	}
	return st
}

func (q *localShareQuality) notePath(st rtc.QualityStats, now time.Time) {
	q.mu.Lock()
	q.last = q.withFeedbackLocked(st, now)
	q.mu.Unlock()
}

func (q *localShareQuality) decide(st rtc.QualityStats, now time.Time) (profile rtc.VideoProfile, apply bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	st = q.withFeedbackLocked(st, now)
	first := q.last.ICEState == ""
	q.last = st
	if first && q.state.OverrideName() != "auto" {
		q.state.SetOverride(q.state.OverrideName(), now, st)
	}
	return q.decideLocked([]rtc.QualityStats{st}, now)
}

func (q *localShareQuality) decideUnmeasured(now time.Time) (profile rtc.VideoProfile, apply bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.decideLocked(nil, now)
}

func (q *localShareQuality) decideLocked(stats []rtc.QualityStats, now time.Time) (profile rtc.VideoProfile, apply bool) {
	refreshHz := rtc.BucketRefreshHz(float64(q.maxFPS))
	profile = q.state.DecideWithRefresh(stats, refreshHz, now).Profile
	q.capped = false
	downstreamFresh := !q.downstreamAt.IsZero() && now.Sub(q.downstreamAt) < localShareDownstreamTTL
	if downstreamFresh {
		if lowered := rtc.LowerProfile(profile, q.downstream); lowered.Name != profile.Name {
			profile, q.capped = lowered, true
		}
	}
	profile.TargetFPS = min(profile.TargetFPS, q.maxFPS)

	slow := false
	if q.appliedOK && len(stats) > 0 && profile.BitrateKbps < q.applied.BitrateKbps {
		target := rtc.SelectVideoProfileForRefresh(stats[0], refreshHz)
		if downstreamFresh {
			target = rtc.LowerProfile(target, q.downstream)
		}
		slow = target.BitrateKbps < q.applied.BitrateKbps
	}
	if !slow {
		q.slowSince = time.Time{}
	} else if q.slowSince.IsZero() {
		q.slowSince = now
	}
	return profile, !q.appliedOK || q.applied != profile
}

func (q *localShareQuality) stepDownDue(now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.slowSince.IsZero() && now.Sub(q.slowSince) >= localShareStepDownHold &&
		(q.restartedAt.IsZero() || now.Sub(q.restartedAt) >= localShareStepDownInterval)
}

func (q *localShareQuality) noteRestart(now time.Time) {
	q.mu.Lock()
	q.restartedAt = now
	q.slowSince = time.Time{}
	q.mu.Unlock()
}

func (q *localShareQuality) markApplied(profile rtc.VideoProfile) {
	q.mu.Lock()
	q.applied, q.appliedOK = profile, true
	q.pending = false
	q.lastErr = ""
	q.mu.Unlock()
}

func (q *localShareQuality) setPending(pending bool) {
	q.mu.Lock()
	q.pending = pending
	q.mu.Unlock()
}

func (q *localShareQuality) takePending() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	pending := q.pending
	q.pending = false
	return pending
}

func (q *localShareQuality) noteLiveTune(worked bool) {
	q.mu.Lock()
	if worked {
		q.liveTune = liveTuneWorks
	} else {
		q.liveTune = liveTuneRestartOnly
	}
	q.mu.Unlock()
}

func (q *localShareQuality) noteError(msg string) {
	q.mu.Lock()
	q.lastErr = msg
	q.mu.Unlock()
}

type localShareQualitySnapshot struct {
	profile  rtc.VideoProfile
	live     bool
	override string
	bounded  bool
	pending  bool
	liveTune int
	err      string
	path     rtc.QualityStats
}

func (q *localShareQuality) snapshot() localShareQualitySnapshot {
	q.mu.Lock()
	defer q.mu.Unlock()
	snap := localShareQualitySnapshot{
		profile:  q.applied,
		live:     q.appliedOK,
		override: q.state.OverrideName(),
		bounded:  q.state.Bounded() || (q.capped && q.state.OverrideName() != "auto"),
		pending:  q.pending,
		liveTune: q.liveTune,
		err:      q.lastErr,
		path:     q.last,
	}
	if preset, _, ok := rtc.LookupVideoProfile(snap.override); ok && q.appliedOK {
		snap.bounded = q.applied.Name != preset.Name
	}
	return snap
}

func (q *localShareQuality) relayed() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.last.RelayedViaDERP
}

func publisherPathStats(report webrtc.StatsReport) (st rtc.QualityStats, ok bool) {
	for _, entry := range report {
		pair, isPair := entry.(webrtc.ICECandidatePairStats)
		if !isPair || !pair.Nominated || pair.State != webrtc.StatsICECandidatePairStateSucceeded {
			continue
		}
		ok = true
		st.ICEState = "connected"
		st.RTTMillis = pair.CurrentRoundTripTime * 1000
		local, _ := report[pair.LocalCandidateID].(webrtc.ICECandidateStats)
		remote, _ := report[pair.RemoteCandidateID].(webrtc.ICECandidateStats)
		st.RelayedViaDERP = local.CandidateType == webrtc.ICECandidateTypeRelay ||
			remote.CandidateType == webrtc.ICECandidateTypeRelay
		if local.CandidateType != webrtc.ICECandidateTypeUnknown {
			st.CandidateType = local.CandidateType.String()
		}
		break
	}
	if !ok {
		return st, false
	}
	for _, entry := range report {
		remote, isRemote := entry.(webrtc.RemoteInboundRTPStreamStats)
		if !isRemote || remote.Kind != "video" {
			continue
		}
		if remote.FractionLost > 0 {
			st.PacketLossRatio = remote.FractionLost
		}
		if remote.RoundTripTime > 0 {
			st.RTTMillis = remote.RoundTripTime * 1000
		}
	}
	return st, true
}

func tuneLiveCapture(capturer capture.Capturer, profile rtc.VideoProfile) bool {
	if rt, ok := capturer.(capture.ResolutionTuner); ok {
		if rt.TuneWithResolution(profile.TargetFPS, profile.BitrateKbps, profile.MaxWidth, profile.MaxHeight) == nil {
			return true
		}
	}
	if lt, ok := capturer.(capture.LiveTuner); ok {
		return lt.Tune(profile.TargetFPS, profile.BitrateKbps) == nil
	}
	return false
}

type localShareQualityError struct {
	status int
	code   string
	msg    string
}

func (e *localShareQualityError) Error() string { return e.msg }

func (op *localShareOp) applyLocalShareQuality(pub *localScreenPublisher, now time.Time, manual bool) error {
	s := op.s
	q := pub.quality
	if q == nil || s.capturer == nil {
		return nil
	}
	var (
		profile  rtc.VideoProfile
		apply    bool
		havePath bool
	)
	if pub.path != nil {
		var st rtc.QualityStats
		if st, havePath = pub.path(); havePath {
			profile, apply = q.decide(st, now)
		}
	}
	if !havePath {
		if !manual {
			return nil
		}
		profile, apply = q.decideUnmeasured(now)
	}
	if !apply {
		q.setPending(false)
		return nil
	}
	if tuneLiveCapture(s.capturer, profile) {
		q.noteLiveTune(true)
		q.markApplied(profile)
		return nil
	}
	q.noteLiveTune(false)
	if !manual && !q.takePending() {
		if !havePath || !q.stepDownDue(now) || s.captureRestartAsksForSource() {
			return nil
		}
	}
	if !havePath {
		q.setPending(true)
		return nil
	}
	q.setPending(false)
	q.noteRestart(now)
	return op.restartLocalShareCapture(pub, profile)
}

func (s *Server) captureRestartAsksForSource() bool {
	caps, ok := s.cachedCaptureCapabilities(context.Background())
	return ok && caps.DisplayServer == "wayland"
}

func (op *localShareOp) restartLocalShareCapture(pub *localScreenPublisher, profile rtc.VideoProfile) error {
	s := op.s
	prev := pub.captureOpts
	if prev.OnVideoFrame == nil {
		return &localShareQualityError{http.StatusConflict, "quality_not_applied",
			"this screen share cannot change quality while it is running"}
	}
	if s.captureRestartAsksForSource() {
		return &localShareQualityError{http.StatusConflict, "quality_not_applied",
			"this capture backend cannot change quality while sharing; stop and share again to change it"}
	}
	next := prev
	next.TargetFPS, next.BitrateKbps = profile.TargetFPS, profile.BitrateKbps
	next.MaxWidth, next.MaxHeight = profile.MaxWidth, profile.MaxHeight
	next.ResetPortalToken = false

	if capture.HasSession(s.capturer) {
		_ = s.capturer.Stop()
	}
	startErr := s.capturer.Start(context.Background(), next)
	if startErr != nil {
		if rollbackErr := s.capturer.Start(context.Background(), prev); rollbackErr != nil {
			pub.setError("screen capture stopped: " + rollbackErr.Error())
			if s.currentLocalShare(pub) {
				s.stopLocalScreenPublisher()
				if s.overlay != nil {
					s.overlay.ClearAll()
				}
			}
			return &localShareQualityError{http.StatusInternalServerError, "capture_restart_failed",
				fmt.Sprintf("screen capture could not be restarted and the share was stopped: %v", rollbackErr)}
		}
	}
	if !s.currentLocalShare(pub) || pub.ctx.Err() != nil {
		if capture.HasSession(s.capturer) {
			_ = s.capturer.Stop()
		}
		return &localShareQualityError{http.StatusConflict, "share_inactive", "no screen share is active"}
	}
	if startErr != nil {
		return &localShareQualityError{http.StatusConflict, "quality_not_applied",
			fmt.Sprintf("the capture backend could not switch to this quality, so the previous one was kept: %v", startErr)}
	}
	pub.captureOpts = next
	pub.quality.markApplied(profile)
	return nil
}

func (s *Server) currentLocalShare(pub *localScreenPublisher) bool {
	s.localShareMu.Lock()
	defer s.localShareMu.Unlock()
	return s.localShare == pub
}

func (op *localShareOp) evaluateLocalShareQuality(pub *localScreenPublisher, now time.Time) {
	if pub.quality == nil {
		return
	}
	if err := op.applyLocalShareQuality(pub, now, false); err != nil {
		pub.quality.noteError(err.Error())
	}
}

func (s *Server) runLocalShareQuality(pub *localScreenPublisher) {
	ticker := time.NewTicker(adaptiveTick)
	defer ticker.Stop()
	for {
		var now time.Time
		select {
		case <-pub.ctx.Done():
			return
		case now = <-ticker.C:
		case <-pub.quality.kick:
			now = time.Now()
		}
		s.withLocalShareOp(func(op *localShareOp) {
			if pub.ctx.Err() == nil {
				op.evaluateLocalShareQuality(pub, now)
			}
		})
	}
}

type localShareQualityRequest struct {
	localShareOwner
	Quality string `json:"quality"`
}

func (s *Server) handleLocalShareQuality(w http.ResponseWriter, r *http.Request) {
	if !requireLoopbackLocal(w, r) {
		return
	}
	var req localShareQualityRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if !validLocalSharePreset(req.Quality) {
		writeError(w, http.StatusBadRequest, "invalid_quality", "unknown quality preset")
		return
	}
	s.withLocalShareOp(func(op *localShareOp) {
		s.localShareMu.Lock()
		pub := s.localShare
		s.localShareMu.Unlock()
		if pub == nil || pub.quality == nil || !req.matches(pub) {
			writeError(w, http.StatusConflict, "share_inactive", "no screen share is active")
			return
		}
		now := time.Now()
		previous := pub.quality.overrideName()
		if pub.path != nil {
			if st, ok := pub.path(); ok {
				pub.quality.notePath(st, now)
			}
		}
		pub.quality.setOverride(req.Quality, now)
		if err := op.applyLocalShareQuality(pub, now, true); err != nil {
			pub.quality.setOverride(previous, now)
			pub.quality.noteError(err.Error())
			var qErr *localShareQualityError
			if errors.As(err, &qErr) {
				writeError(w, qErr.status, qErr.code, qErr.msg)
			} else {
				writeError(w, http.StatusInternalServerError, "quality_not_applied", err.Error())
			}
			return
		}
		writeJSON(w, http.StatusOK, s.buildLocalShareStatus(r.Context()))
	})
}
