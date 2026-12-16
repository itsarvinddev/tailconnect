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
	// localShareLossTTL is how long an RTCP loss report stays authoritative. A
	// path that recovers keeps reporting zero, so a stale value must expire.
	localShareLossTTL = 5 * time.Second
	// localShareAvailableTTL is how long a forwarded bandwidth estimate counts.
	localShareAvailableTTL = 5 * time.Second
	// localShareDownstreamTTL is how long the room's rung stays a ceiling. The
	// host repeats it every publisherRungRepeat while anyone is watching.
	localShareDownstreamTTL = 3 * publisherRungRepeat
	// localShareKickInterval limits how often feedback forces an early step.
	localShareKickInterval = time.Second
	// localShareStepDownHold is how long every path sample must ask for less
	// than the encoder runs before a capture that cannot be tuned in place is
	// restarted lower. A path often starts relayed and turns direct within
	// seconds. The ladder's own rung cannot measure this: it holds a downgrade
	// for its upgrade cooldown, however short the bad spell was.
	localShareStepDownHold = 5 * time.Second
	// localShareStepDownInterval is the least time between two capture
	// restarts. Each one pauses the share, so a flapping link must not cause
	// one after another.
	localShareStepDownInterval = 30 * time.Second
)

// Live tuning support of the running capture, learned from the first attempt.
const (
	liveTuneUnknown = iota
	liveTuneWorks
	liveTuneRestartOnly
)

// localShareQuality runs the encoder ladder for a member's native screen
// publisher. The publisher sends one stream to the room host, which forwards it
// to the viewers. Three things bound the rung:
//
//   - the uplink: its round trip, its loss as the host reports it, and whether
//     it runs through a relay;
//   - the viewers: the room's own rung, which the host derives from every
//     viewer's path (a relayed viewer, a slow display) and sends here, and the
//     lowest bandwidth estimate among them;
//   - the sharer's preset, honored the same way a viewer's is on the host.
//
// The lowest of the three is what the encoder runs. Nothing raises the rung
// above a preset the sharer chose.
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
	// capped is true while the room's rung holds the last decision down.
	capped bool
	// pending marks a preset that still needs its one capture restart, which
	// waits for the first path sample.
	pending  bool
	liveTune int
	lastErr  string

	// slowSince is when path samples started asking, without a break, for
	// less bitrate than the encoder runs. Zero while they do not.
	slowSince time.Time
	// restartedAt is the last capture restart attempt, by the sharer or the
	// ladder.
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

// wakeLocked asks the quality loop for a step now instead of at the next tick.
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

// wake requests a step regardless of the feedback rate limit.
func (q *localShareQuality) wake() {
	select {
	case q.kick <- struct{}{}:
	default:
	}
}

// noteReceiverReport records the loss fraction (0-255) of one RTCP report.
func (q *localShareQuality) noteReceiverReport(fractionLost uint8, now time.Time) {
	q.mu.Lock()
	q.loss, q.lossAt = float64(fractionLost)/256, now
	if q.loss >= 0.03 {
		q.wakeLocked(now)
	}
	q.mu.Unlock()
}

// noteAvailableBitrate records the bandwidth the viewers measured, in bits per
// second. The host forwards the lowest REMB estimate among them.
func (q *localShareQuality) noteAvailableBitrate(bitsPerSecond float32, now time.Time) {
	if bitsPerSecond <= 0 || bitsPerSecond > 1e10 {
		return
	}
	q.mu.Lock()
	q.availableKbps, q.availableAt = max(1, int(bitsPerSecond/1000)), now
	// Less room than the encoder is using: do not wait for the next tick.
	if q.appliedOK && q.availableKbps < q.applied.BitrateKbps {
		q.wakeLocked(now)
	}
	q.mu.Unlock()
}

// noteDownstreamRung records the rung the host's ladder chose for the room's
// viewers. It is a ceiling only. Unknown names are ignored, so a newer host
// cannot break an older publisher.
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

// validLocalSharePreset reports whether name is "auto" (or empty) or a preset.
func validLocalSharePreset(name string) bool {
	norm := strings.ToLower(strings.TrimSpace(name))
	if norm == "" || norm == "auto" {
		return true
	}
	_, _, ok := rtc.LookupVideoProfile(norm)
	return ok
}

// setOverride pins the ladder to a preset ("ultra", "high", ...) or returns it
// to automatic. It reports the canonical preset in force.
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

// startProfile is the rung capture starts on, before the path is measured:
// the ladder's starting rung, or the sharer's preset when that is lower.
// Starting low costs a backend that tunes in place about a second; starting
// high on one that cannot would hold a rate nothing has shown the path carries.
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

// withFeedbackLocked adds what the far side reported to a path sample: the
// host's loss reports and the viewers' bandwidth estimate, while fresh.
func (q *localShareQuality) withFeedbackLocked(st rtc.QualityStats, now time.Time) rtc.QualityStats {
	if !q.lossAt.IsZero() && now.Sub(q.lossAt) < localShareLossTTL {
		st.PacketLossRatio = q.loss
	}
	if !q.availableAt.IsZero() && now.Sub(q.availableAt) < localShareAvailableTTL {
		st.BitrateKbps = q.availableKbps
	}
	return st
}

// notePath records a path sample without stepping the ladder, so a preset
// chosen now is bounded by the path as it is, not as it last was.
func (q *localShareQuality) notePath(st rtc.QualityStats, now time.Time) {
	q.mu.Lock()
	q.last = q.withFeedbackLocked(st, now)
	q.mu.Unlock()
}

// decide folds one path sample into the ladder and returns the rung the
// encoder should run. apply is true while that rung is not yet on the encoder.
func (q *localShareQuality) decide(st rtc.QualityStats, now time.Time) (profile rtc.VideoProfile, apply bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	st = q.withFeedbackLocked(st, now)
	first := q.last.ICEState == ""
	q.last = st
	if first && q.state.OverrideName() != "auto" {
		// A preset chosen before the path was known starts at the rung this
		// path can carry, without waiting out the ladder's change interval.
		q.state.SetOverride(q.state.OverrideName(), now, st)
	}
	return q.decideLocked([]rtc.QualityStats{st}, now)
}

// decideUnmeasured is decide before a path exists: a preset is taken as asked
// and the automatic ladder stays on its starting rung.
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
	// The sharer chose the capture rate; the ladder may only go below it.
	profile.TargetFPS = min(profile.TargetFPS, q.maxFPS)

	// Whether this sample, on its own, asks for less than the encoder runs.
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

// stepDownDue reports whether a capture that can only change settings by
// restarting should now be restarted on a lower rung: every path sample for
// localShareStepDownHold asked for less bitrate than the encoder runs, and no
// restart happened in the last localShareStepDownInterval. It never allows a
// step up.
func (q *localShareQuality) stepDownDue(now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.slowSince.IsZero() && now.Sub(q.slowSince) >= localShareStepDownHold &&
		(q.restartedAt.IsZero() || now.Sub(q.restartedAt) >= localShareStepDownInterval)
}

// noteRestart records a capture restart attempt, successful or not.
func (q *localShareQuality) noteRestart(now time.Time) {
	q.mu.Lock()
	q.restartedAt = now
	q.slowSince = time.Time{}
	q.mu.Unlock()
}

// markApplied records the rung now on the encoder.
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

// takePending reports whether a preset still awaits its restart, and clears
// the mark: the restart is attempted once, whatever its outcome.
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
	// What the encoder runs is the truth: a preset is bounded exactly while
	// the encoder is on another rung, whatever the ladder would like.
	if preset, _, ok := rtc.LookupVideoProfile(snap.override); ok && q.appliedOK {
		snap.bounded = q.applied.Name != preset.Name
	}
	return snap
}

// relayed reports whether the last sampled path ran through a relay.
func (q *localShareQuality) relayed() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.last.RelayedViaDERP
}

// publisherPathStats reads the publisher's active path from a Pion stats
// report. ok is false until a candidate pair has been nominated. The measured
// send rate is deliberately left out: a quiet desktop sends little, and that
// must not read as a congested link.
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

// tuneLiveCapture retunes a running capture in place. It never restarts one:
// a restart freezes the share, so only the sharer's choice or a step down may
// cost that (see applyLocalShareQuality).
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

// localShareQualityError is a preset that could not be put on the encoder.
type localShareQualityError struct {
	status int
	code   string
	msg    string
}

func (e *localShareQualityError) Error() string { return e.msg }

// applyLocalShareQuality runs one ladder step for the member publisher and
// puts the result on the encoder.
//
// A backend that tunes in place follows every step. One that can only change
// settings by restarting (X11 ffmpeg, the Windows ffmpeg fallback) is restarted
// for the sharer's own choice, once per choice, and otherwise only to go down:
// when the ladder has wanted less bitrate for localShareStepDownHold, and at
// most once every localShareStepDownInterval. Without that, a link slower than
// the starting rung would queue video until no frame arrived whole. Automatic
// steps never go back up, so a flapping link cannot freeze the share over and
// over; a preset raises it again.
//
// The caller holds localShareOpMu.
func (s *Server) applyLocalShareQuality(pub *localScreenPublisher, now time.Time, manual bool) error {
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
		// Restarting now could pin a rate the path turns out not to carry,
		// with no cheap way back. The first path sample applies the choice.
		q.setPending(true)
		return nil
	}
	q.setPending(false)
	q.noteRestart(now)
	return s.restartLocalShareCapture(pub, profile)
}

// captureRestartAsksForSource reports whether restarting capture may ask the
// sharer to pick the screen again, as the Wayland portal does.
func (s *Server) captureRestartAsksForSource() bool {
	caps, ok := s.cachedCaptureCapabilities(context.Background())
	return ok && caps.DisplayServer == "wayland"
}

// restartLocalShareCapture puts profile on a backend that cannot be retuned in
// place by restarting capture with the share's own options and callbacks, so
// frames keep flowing into the same tracks. A failed start falls back to the
// previous settings; if those fail too the share is over and is stopped.
//
// The caller holds localShareOpMu.
func (s *Server) restartLocalShareCapture(pub *localScreenPublisher, profile rtc.VideoProfile) error {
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
	// A stop that does not take localShareOpMu (shutdown, display recovery)
	// may have ended the share while capture was restarting.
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

// evaluateLocalShareQuality runs one automatic ladder step for the member
// publisher. The caller holds localShareOpMu.
func (s *Server) evaluateLocalShareQuality(pub *localScreenPublisher, now time.Time) {
	if pub.quality == nil {
		return
	}
	if err := s.applyLocalShareQuality(pub, now, false); err != nil {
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
			// Feedback that cannot wait for the tick: loss, a lower
			// bandwidth estimate, a lower room rung, a new connection.
			now = time.Now()
		}
		s.localShareOpMu.Lock()
		if pub.ctx.Err() == nil {
			s.evaluateLocalShareQuality(pub, now)
		}
		s.localShareOpMu.Unlock()
	}
}

type localShareQualityRequest struct {
	localShareOwner
	Quality string `json:"quality"`
}

// handleLocalShareQuality lets the person sharing pick the preset for their own
// share ("auto", "ultra", "high", "fast", "balanced", "saver", "low", "clarity").
//
// 200 means the choice is in force: on the encoder, or (quality_pending) kept
// for the moment the connection is measured. A choice that cannot be applied is
// refused with an error and the previous one stays, so the reported preset
// never differs from what the encoder was asked to run.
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
	s.localShareOpMu.Lock()
	defer s.localShareOpMu.Unlock()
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
	if err := s.applyLocalShareQuality(pub, now, true); err != nil {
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
}
