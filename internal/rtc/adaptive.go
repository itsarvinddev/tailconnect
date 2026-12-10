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
		MaxWidth:                1920,
		MaxHeight:               1080,
		TargetFPS:               120,
		BitrateKbps:             18000,
		PrioritizeAudioAndInput: false,
	}
	Profile4K60 = VideoProfile{
		Name:                    "4k_60",
		MaxWidth:                3840,
		MaxHeight:               2160,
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
	if stats.RTTMillis >= 45 || stats.PacketLossRatio >= 0.01 ||
		(stats.BitrateKbps > 0 && stats.BitrateKbps < 8000) {
		return Profile1080p30
	}
	return Profile4K60
}

// ProfileRank orders the ladder from most constrained (0) to most demanding.
func ProfileRank(p VideoProfile) int {
	switch p.Name {
	case ProfileStaticClarity.Name:
		return 0
	case Profile720p15.Name:
		return 1
	case Profile1080p30.Name:
		return 2
	case Profile4K60.Name:
		return 3
	case ProfileUltra120.Name:
		return 4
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

// Decide evaluates the worst viewer in stats and returns the rung to apply.
func (a *AdaptiveState) Decide(stats []QualityStats, now time.Time) AdaptiveDecision {
	if a.manualOverride != nil {
		return AdaptiveDecision{Profile: *a.manualOverride, Changed: false, Reason: "manual_override"}
	}
	if len(stats) == 0 {
		return AdaptiveDecision{Profile: a.Current(), Reason: "no_peers"}
	}

	worst := worstStats(stats)
	target := SelectVideoProfile(worst)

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
		if st.RelayedViaDERP {
			worst.RelayedViaDERP = true
		}
		if st.BitrateKbps > 0 && (worst.BitrateKbps == 0 || st.BitrateKbps < worst.BitrateKbps) {
			worst.BitrateKbps = st.BitrateKbps
		}
	}
	return worst
}
