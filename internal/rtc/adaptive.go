package rtc

import (
	"strings"
	"time"
)

// VideoProfile defines an adaptive resolution, framerate, and bitrate rung on
// TailAssist's DERP/bandwidth ladder.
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
	if stats.RelayedViaDERP || stats.RTTMillis >= 120 || stats.PacketLossRatio >= 0.03 ||
		(stats.BitrateKbps > 0 && stats.BitrateKbps < 2500) {
		return Profile720p15
	}
	if stats.VideoBackpressured || stats.RTTMillis >= 45 || stats.PacketLossRatio >= 0.01 ||
		(stats.BitrateKbps > 0 && stats.BitrateKbps < 8000) {
		return Profile1080p30
	}
	return Profile4K60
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
	switch refreshHz {
	case RefreshHz120:
		return ProfileUltra120
	case RefreshHz90:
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
	case Profile4K60.Name:
		return 3
	case ProfileSmooth90.Name:
		return 4
	case ProfileUltra120.Name:
		return 5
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
func (a *AdaptiveState) SetOverride(override string, now time.Time) (AdaptiveDecision, string) {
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
	changed := !a.initialized || a.current.Name != prof.Name || a.overrideName != canonical
	pCopy := prof
	a.manualOverride = &pCopy
	a.overrideName = canonical
	a.current = prof
	a.initialized = true
	a.lastChange = now
	a.pending = VideoProfile{}
	return AdaptiveDecision{Profile: prof, Changed: changed, Reason: "manual_override"}, canonical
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
	if a.manualOverride != nil {
		return *a.manualOverride
	}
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
		return AdaptiveDecision{Profile: *a.manualOverride, Changed: false, Reason: "manual_override"}
	}
	if len(stats) == 0 {
		return AdaptiveDecision{Profile: a.Current(), Reason: "no_peers"}
	}

	worst := worstStats(stats)
	target := SelectVideoProfileForRefresh(worst, refreshHz)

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
