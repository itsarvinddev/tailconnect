package rtc

import (
	"strings"
	"time"
)

// VideoProfile defines an adaptive resolution, framerate, and bitrate rung on
// TailConnect's DERP/bandwidth ladder.
type VideoProfile struct {
	Name                    string `json:"name"`
	MaxWidth                int    `json:"max_width"`
	MaxHeight               int    `json:"max_height"`
	TargetFPS               int    `json:"target_fps"`
	BitrateKbps             int    `json:"bitrate_kbps"`
	PrioritizeAudioAndInput bool   `json:"prioritize_audio_and_input"`
}

var (
	ProfileUltra120 = VideoProfile{
		Name:                    "ultra_120",
		MaxWidth:                3840,
		MaxHeight:               2160,
		TargetFPS:               120,
		BitrateKbps:             28000,
		PrioritizeAudioAndInput: false,
	}
	// ProfileSmooth90 is the automatic top rung for 90 Hz host and viewer
	// displays; its ceiling sits between the 60 and 120 fps rungs.
	ProfileSmooth90 = VideoProfile{
		Name:                    "smooth_90",
		MaxWidth:                3840,
		MaxHeight:               2160,
		TargetFPS:               90,
		BitrateKbps:             24000,
		PrioritizeAudioAndInput: false,
	}
	Profile4K60 = VideoProfile{
		Name:                    "4k_60",
		MaxWidth:                3840,
		MaxHeight:               2160,
		TargetFPS:               60,
		BitrateKbps:             20000,
		PrioritizeAudioAndInput: false,
	}
	// Profile1440p60 is the manual "Fast" choice: 60 fps with the picture
	// bounded to 1440p. A hardware encoder in low-latency mode encodes one
	// frame at a time, and at a 4K-class size one frame can take longer than
	// the frame interval (about 26 ms at 3342x2160 on an M1 Pro). Under half
	// the pixels brings that well inside 16 ms, so frames stop waiting.
	Profile1440p60 = VideoProfile{
		Name:                    "1440p_60",
		MaxWidth:                2560,
		MaxHeight:               1440,
		TargetFPS:               60,
		BitrateKbps:             12000,
		PrioritizeAudioAndInput: false,
	}
	Profile1080p30 = VideoProfile{
		Name:                    "1080p_30",
		MaxWidth:                1920,
		MaxHeight:               1080,
		TargetFPS:               30,
		BitrateKbps:             6000,
		PrioritizeAudioAndInput: false,
	}
	// ProfileDataSaver is only reachable through the manual "Data saver" choice.
	// It keeps the top rung's size bound so backends that can only retune frame
	// rate and bitrate in place still switch to it without a capture restart.
	ProfileDataSaver = VideoProfile{
		Name:                    "data_saver",
		MaxWidth:                3840,
		MaxHeight:               2160,
		TargetFPS:               30,
		BitrateKbps:             3000,
		PrioritizeAudioAndInput: true,
	}
	Profile720p15 = VideoProfile{
		Name:                    "720p_15",
		MaxWidth:                1280,
		MaxHeight:               720,
		TargetFPS:               15,
		BitrateKbps:             1500,
		PrioritizeAudioAndInput: true,
	}
	ProfileStaticClarity = VideoProfile{
		Name:                    "static_clarity",
		MaxWidth:                1280,
		MaxHeight:               720,
		TargetFPS:               5,
		BitrateKbps:             600,
		PrioritizeAudioAndInput: true,
	}
)

// SelectVideoProfile picks the optimal video ladder rung based on live RTT,
// packet loss, available bitrate, and DERP/TURN relay status.
// When relayed or constrained, audio and input DataChannels are prioritized so
// voice and cursor responsiveness never stall.
func SelectVideoProfile(stats QualityStats) VideoProfile {
	if stats.RelayedViaDERP && (stats.RTTMillis >= 180 || stats.PacketLossRatio >= 0.05) {
		return ProfileStaticClarity
	}
	if stats.PacketLossRatio >= 0.08 || stats.RTTMillis >= 250 {
		return ProfileStaticClarity
	}
	if stats.RTTMillis >= 120 || stats.PacketLossRatio >= 0.03 ||
		(stats.BitrateKbps > 0 && stats.BitrateKbps < 2500) {
		return Profile720p15
	}
	if stats.RelayedViaDERP {
		// A relay adds a hop and usually a bandwidth cap, so it never climbs
		// past 1080p30, and only a measurably healthy one gets that far.
		if relayHealthy(stats) {
			return Profile1080p30
		}
		return Profile720p15
	}
	// A round trip says nothing about how much a link carries. It stands in
	// for a measurement only when there is none: with a send-side estimate,
	// a 60 ms link with room for 4K keeps it.
	if stats.VideoBackpressured || stats.PacketLossRatio >= 0.01 ||
		(MeasuredAvailableKbps(stats) == 0 && stats.RTTMillis >= 45) ||
		(stats.BitrateKbps > 0 && stats.BitrateKbps < 8000) {
		return Profile1080p30
	}
	return Profile4K60
}

// Relay health limits. A relayed path below all of them carries 1080p30.
const (
	relayHealthyRTTMillis   = 80
	relayHealthyLossRatio   = 0.01
	relayHealthyBitrateKbps = 4000
)

// relayHealthy reports whether a relayed path has the round trip, loss and
// measured headroom for the 1080p30 rung. An unmeasured bitrate (0) passes:
// RTT, loss and queue backpressure still gate it.
func relayHealthy(stats QualityStats) bool {
	return stats.RTTMillis < relayHealthyRTTMillis &&
		stats.PacketLossRatio < relayHealthyLossRatio &&
		!stats.VideoBackpressured &&
		(stats.BitrateKbps <= 0 || stats.BitrateKbps >= relayHealthyBitrateKbps)
}

// ManualCeiling is the highest rung a manual preset may hold on the given
// path. A preset is a request, not a licence to flood a relay or a congested
// link: the encoder is bounded here and returns to the preset once the path
// recovers. ok is false when the path places no bound on the preset.
func ManualCeiling(stats QualityStats) (ceiling VideoProfile, ok bool) {
	return manualCeiling(stats, MeasuredAvailableKbps(stats))
}

// manualCeiling bounds a preset by the path and by the bandwidth a receiver
// measured (availableKbps, 0 when nothing was measured). What the encoder
// happened to send is never a bound: a quiet desktop sends little on any link.
func manualCeiling(stats QualityStats, availableKbps int) (ceiling VideoProfile, ok bool) {
	measured := availableKbps > 0
	switch {
	case stats.PacketLossRatio >= 0.08 || stats.RTTMillis >= 250,
		stats.RelayedViaDERP && (stats.RTTMillis >= 180 || stats.PacketLossRatio >= 0.05),
		measured && availableKbps < manualLowAvailableKbps:
		return Profile720p15, true
	case stats.RelayedViaDERP, stats.VideoBackpressured,
		stats.RTTMillis >= 120, stats.PacketLossRatio >= 0.03,
		measured && availableKbps < manualBalancedAvailableKbps:
		return Profile1080p30, true
	case measured && availableKbps < Profile4K60.BitrateKbps:
		// Room for the 60 fps rung, not for the 90 and 120 fps bitrates.
		return Profile4K60, true
	default:
		return VideoProfile{}, false
	}
}

// Measured bandwidth below which a preset is held at 720p15 and at 1080p30.
// They match the automatic ladder's limits in SelectVideoProfile.
const (
	manualLowAvailableKbps      = 2500
	manualBalancedAvailableKbps = 8000
)

// MeasuredAvailableKbps returns the bandwidth a receiver measured for this
// path (its REMB estimate or the transport's available outgoing bitrate), or 0
// when there is no measurement.
//
// A peer that has neither an estimate nor any sent video reports the bitrate
// of the rung its round trip and loss select. That placeholder says nothing
// about the link, so it is not a measurement.
func MeasuredAvailableKbps(stats QualityStats) int {
	if stats.bitrateIsTarget {
		return 0
	}
	return max(0, stats.BitrateKbps)
}

// lowestAvailableKbps is the smallest measured estimate among a room's
// viewers, or 0 when none measured one. It is taken per viewer: the worst-case
// aggregate mixes fields of different viewers.
func lowestAvailableKbps(stats []QualityStats) int {
	lowest := 0
	for _, st := range stats {
		if kbps := MeasuredAvailableKbps(st); kbps > 0 && (lowest == 0 || kbps < lowest) {
			lowest = kbps
		}
	}
	return lowest
}

// pathCeiling is manualCeiling for a room's viewers.
func pathCeiling(stats []QualityStats) (VideoProfile, bool) {
	if len(stats) == 0 {
		return VideoProfile{}, false
	}
	return manualCeiling(worstStats(stats), lowestAvailableKbps(stats))
}

// LowerProfile returns the more constrained of two rungs. Between rungs of
// one rank (720p15 and data saver) the lower bitrate wins.
func LowerProfile(a, b VideoProfile) VideoProfile {
	ra, rb := ProfileRank(a), ProfileRank(b)
	if rb < ra || (rb == ra && b.BitrateKbps < a.BitrateKbps) {
		return b
	}
	return a
}

// ProfileByName resolves a canonical rung name ("4k_60", "smooth_90", ...).
func ProfileByName(name string) (VideoProfile, bool) {
	for _, p := range []VideoProfile{
		ProfileUltra120, ProfileSmooth90, Profile4K60, Profile1440p60, Profile1080p30,
		ProfileDataSaver, Profile720p15, ProfileStaticClarity,
	} {
		if p.Name == name {
			return p, true
		}
	}
	return VideoProfile{}, false
}

// Refresh buckets a host or viewer display can report. Anything else is
// treated as 60 Hz.
const (
	RefreshHz60  = 60
	RefreshHz90  = 90
	RefreshHz120 = 120
)

// BucketRefreshHz maps a measured refresh rate onto the 60/90/120 buckets the
// ladder understands. Unknown or non-positive rates count as 60 Hz.
func BucketRefreshHz(hz float64) int {
	switch {
	case hz >= 110:
		return RefreshHz120
	case hz >= 82:
		return RefreshHz90
	default:
		return RefreshHz60
	}
}

// ValidViewerRefreshHz reports whether a viewer-reported refresh bucket is one
// of the accepted values. Viewers must send a bucket, not a raw measurement.
func ValidViewerRefreshHz(hz int) bool {
	return hz == RefreshHz60 || hz == RefreshHz90 || hz == RefreshHz120
}

// SelectVideoProfileForRefresh is SelectVideoProfile with a refresh ceiling:
// when the network qualifies for the 60 fps top rung and the path is direct,
// a 90 or 120 Hz ceiling lifts the top rung to the matching frame rate.
func SelectVideoProfileForRefresh(stats QualityStats, refreshHz int) VideoProfile {
	base := SelectVideoProfile(stats)
	if base.Name != Profile4K60.Name || stats.RelayedViaDERP {
		return base
	}
	// A higher frame rate needs a higher bitrate for the same picture. When
	// the link was measured, climb only as far as it carries.
	available := MeasuredAvailableKbps(stats)
	fits := func(p VideoProfile) bool { return available == 0 || available >= p.BitrateKbps }
	switch {
	case refreshHz == RefreshHz120 && fits(ProfileUltra120):
		return ProfileUltra120
	case (refreshHz == RefreshHz90 || refreshHz == RefreshHz120) && fits(ProfileSmooth90):
		return ProfileSmooth90
	default:
		return base
	}
}

// ProfileRank orders the ladder from most constrained (0) to most demanding.
func ProfileRank(p VideoProfile) int {
	switch p.Name {
	case ProfileStaticClarity.Name:
		return 0
	case Profile720p15.Name, ProfileDataSaver.Name:
		return 1
	case Profile1080p30.Name:
		return 2
	case Profile1440p60.Name:
		return 3
	case Profile4K60.Name:
		return 4
	case ProfileSmooth90.Name:
		return 5
	case ProfileUltra120.Name:
		return 6
	default:
		return 1
	}
}

const (
	// adaptiveMinInterval stops a burst of evaluations from thrashing the encoder.
	adaptiveMinInterval = 2 * time.Second
	// adaptiveUpgradeHold requires the better rung to look stable before climbing.
	adaptiveUpgradeHold = 10 * time.Second
	// adaptiveUpgradeCooldown keeps a recent downgrade from being undone instantly.
	adaptiveUpgradeCooldown = 15 * time.Second
)

// AdaptiveDecision is the outcome of one ladder evaluation for a room.
type AdaptiveDecision struct {
	Profile VideoProfile
	Changed bool
	Reason  string
}

// LookupVideoProfile maps user-friendly quality override labels or canonical
// profile names to a concrete VideoProfile and canonical override token.
func LookupVideoProfile(override string) (VideoProfile, string, bool) {
	switch strings.ToLower(strings.TrimSpace(override)) {
	case "ultra", "120", "120fps", "ultra_120":
		return ProfileUltra120, "ultra", true
	case "high", "crisp", "4k_60":
		return Profile4K60, "high", true
	case "fast", "1440p_60":
		return Profile1440p60, "fast", true
	case "balanced", "medium", "1080p_30":
		return Profile1080p30, "balanced", true
	case "saver", "data_saver":
		return ProfileDataSaver, "saver", true
	case "low", "720p_15":
		return Profile720p15, "low", true
	case "clarity", "static_clarity":
		return ProfileStaticClarity, "clarity", true
	default:
		return VideoProfile{}, "auto", false
	}
}

// AdaptiveState holds the hysteresis state for one room's encoder rung.
//
// Downgrades apply immediately (interactivity beats sharpness), upgrades must
// hold for adaptiveUpgradeHold and respect adaptiveUpgradeCooldown, so a
// momentarily clean link cannot make the encoder oscillate.
type AdaptiveState struct {
	current        VideoProfile
	initialized    bool
	pending        VideoProfile
	pendingSince   time.Time
	lastChange     time.Time
	manualOverride *VideoProfile
	overrideName   string
}

// SetOverride pins the encoder ladder to a manual rung ("high", "balanced",
// "low", "clarity") or clears the pin when override is "" / "auto".
//
// Pass the room's current viewer stats so a preset the path cannot carry (a
// relay, heavy loss) starts at its bounded rung instead of flooding the link
// until the next evaluation.
func (a *AdaptiveState) SetOverride(override string, now time.Time, path ...QualityStats) (AdaptiveDecision, string) {
	norm := strings.ToLower(strings.TrimSpace(override))
	if norm == "" || norm == "auto" {
		a.manualOverride = nil
		a.overrideName = "auto"
		a.pending = VideoProfile{}
		return AdaptiveDecision{Profile: a.Current(), Changed: false, Reason: "auto_resumed"}, "auto"
	}
	prof, canonical, ok := LookupVideoProfile(norm)
	if !ok {
		return AdaptiveDecision{Profile: a.Current(), Changed: false, Reason: "invalid_override"}, a.OverrideName()
	}
	applied, reason := prof, "manual_override"
	if ceiling, bounded := pathCeiling(path); bounded && ProfileRank(ceiling) < ProfileRank(prof) {
		applied, reason = ceiling, "manual_bounded"
	}
	changed := !a.initialized || a.current.Name != applied.Name || a.overrideName != canonical
	pCopy := prof
	a.manualOverride = &pCopy
	a.overrideName = canonical
	a.current = applied
	a.initialized = true
	a.lastChange = now
	a.pending = VideoProfile{}
	return AdaptiveDecision{Profile: applied, Changed: changed, Reason: reason}, canonical
}

// OverrideName returns the active override mode ("auto" or a pinned preset).
func (a *AdaptiveState) OverrideName() string {
	if a.manualOverride == nil || a.overrideName == "" {
		return "auto"
	}
	return a.overrideName
}

// Current returns the rung currently in force.
func (a *AdaptiveState) Current() VideoProfile {
	if !a.initialized {
		return Profile1080p30
	}
	return a.current
}

// Decide evaluates the worst viewer in stats and returns the rung to apply,
// with a 60 Hz refresh ceiling.
func (a *AdaptiveState) Decide(stats []QualityStats, now time.Time) AdaptiveDecision {
	return a.DecideWithRefresh(stats, RefreshHz60, now)
}

// DecideWithRefresh is Decide with the room's refresh ceiling (the lower of
// the host display and the slowest viewer display, bucketed to 60/90/120).
func (a *AdaptiveState) DecideWithRefresh(stats []QualityStats, refreshHz int, now time.Time) AdaptiveDecision {
	if a.manualOverride != nil {
		// The preset holds unless the live path cannot carry it. Bounding
		// follows the same hysteresis as the automatic ladder: down at once,
		// back up to the preset only after the path has stayed clean.
		target := *a.manualOverride
		if ceiling, ok := pathCeiling(stats); ok && ProfileRank(ceiling) < ProfileRank(target) {
			target = ceiling
		}
		d := a.step(target, now)
		if d.Profile.Name == a.manualOverride.Name {
			d.Reason = "manual_override"
		} else {
			d.Reason = "manual_bounded"
		}
		return d
	}
	if len(stats) == 0 {
		return AdaptiveDecision{Profile: a.Current(), Reason: "no_peers"}
	}
	return a.step(SelectVideoProfileForRefresh(worstStats(stats), refreshHz), now)
}

// Bounded reports whether a manual preset is currently held below its rung by
// the path (relay or congestion).
func (a *AdaptiveState) Bounded() bool {
	return a.manualOverride != nil && a.initialized && a.current.Name != a.manualOverride.Name
}

// step moves the current rung toward target with the ladder's hysteresis.
func (a *AdaptiveState) step(target VideoProfile, now time.Time) AdaptiveDecision {
	if !a.initialized {
		a.initialized = true
		a.current = target
		a.lastChange = now
		a.pending = VideoProfile{}
		return AdaptiveDecision{Profile: target, Changed: true, Reason: "initial"}
	}

	if target.Name == a.current.Name {
		a.pending = VideoProfile{}
		return AdaptiveDecision{Profile: a.current, Reason: "steady"}
	}

	if now.Sub(a.lastChange) < adaptiveMinInterval {
		return AdaptiveDecision{Profile: a.current, Reason: "rate_limited"}
	}

	downgrade := ProfileRank(target) < ProfileRank(a.current)
	if downgrade {
		a.current = target
		a.lastChange = now
		a.pending = VideoProfile{}
		return AdaptiveDecision{Profile: target, Changed: true, Reason: "downgrade"}
	}

	// Upgrade: require stability and a cooldown since the last change.
	if a.pending.Name != target.Name {
		a.pending = target
		a.pendingSince = now
	}
	if now.Sub(a.pendingSince) < adaptiveUpgradeHold || now.Sub(a.lastChange) < adaptiveUpgradeCooldown {
		return AdaptiveDecision{Profile: a.current, Reason: "upgrade_hold"}
	}

	a.current = target
	a.lastChange = now
	a.pending = VideoProfile{}
	return AdaptiveDecision{Profile: target, Changed: true, Reason: "upgrade"}
}

// worstStats aggregates a room's viewers into the most constrained view: highest
// RTT, highest loss, any relay path, and the lowest measured send bitrate.
func worstStats(stats []QualityStats) QualityStats {
	worst := stats[0]
	for _, st := range stats[1:] {
		if st.RTTMillis > worst.RTTMillis {
			worst.RTTMillis = st.RTTMillis
		}
		if st.PacketLossRatio > worst.PacketLossRatio {
			worst.PacketLossRatio = st.PacketLossRatio
		}
		worst.VideoBackpressured = worst.VideoBackpressured || st.VideoBackpressured
		if st.RelayedViaDERP {
			worst.RelayedViaDERP = true
		}
		if st.BitrateKbps > 0 && (worst.BitrateKbps == 0 || st.BitrateKbps < worst.BitrateKbps) {
			worst.BitrateKbps = st.BitrateKbps
		}
	}
	return worst
}
