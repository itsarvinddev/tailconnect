package rtc

import (
	"strings"
	"time"
)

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

const (
	relaySevereRTTMillis        = 180
	relaySevereLossRatio        = 0.05
	severeRTTMillis             = 250
	severeLossRatio             = 0.08
	constrainedRTTMillis        = 120
	constrainedLossRatio        = 0.03
	directFallbackRTTMillis     = 45
	directLossRatio             = 0.01
	relayHealthyRTTMillis       = 80
	relayHealthyLossRatio       = 0.01
	relayHealthyBitrateKbps     = 4000
	manualLowAvailableKbps      = 2500
	manualBalancedAvailableKbps = 8000

	RefreshHz60             = 60
	RefreshHz90             = 90
	RefreshHz120            = 120
	refreshBucket120MinHz   = 110
	refreshBucket90MinHz    = 82
	adaptiveMinInterval     = 2 * time.Second
	adaptiveUpgradeHold     = 10 * time.Second
	adaptiveUpgradeCooldown = 15 * time.Second
)

func SelectVideoProfile(stats QualityStats) VideoProfile {
	if stats.RelayedViaDERP && (stats.RTTMillis >= relaySevereRTTMillis || stats.PacketLossRatio >= relaySevereLossRatio) {
		return ProfileStaticClarity
	}
	if stats.PacketLossRatio >= severeLossRatio || stats.RTTMillis >= severeRTTMillis {
		return ProfileStaticClarity
	}
	if stats.RTTMillis >= constrainedRTTMillis || stats.PacketLossRatio >= constrainedLossRatio ||
		(stats.BitrateKbps > 0 && stats.BitrateKbps < manualLowAvailableKbps) {
		return Profile720p15
	}
	if stats.RelayedViaDERP {
		if relayHealthy(stats) {
			return Profile1080p30
		}
		return Profile720p15
	}
	if stats.VideoBackpressured || stats.PacketLossRatio >= directLossRatio ||
		(MeasuredAvailableKbps(stats) == 0 && stats.RTTMillis >= directFallbackRTTMillis) ||
		(stats.BitrateKbps > 0 && stats.BitrateKbps < manualBalancedAvailableKbps) {
		return Profile1080p30
	}
	return Profile4K60
}

func relayHealthy(stats QualityStats) bool {
	return stats.RTTMillis < relayHealthyRTTMillis &&
		stats.PacketLossRatio < relayHealthyLossRatio &&
		!stats.VideoBackpressured &&
		(stats.BitrateKbps <= 0 || stats.BitrateKbps >= relayHealthyBitrateKbps)
}

func ManualCeiling(stats QualityStats) (ceiling VideoProfile, ok bool) {
	return manualCeiling(stats, MeasuredAvailableKbps(stats))
}

func manualCeiling(stats QualityStats, availableKbps int) (ceiling VideoProfile, ok bool) {
	measured := availableKbps > 0
	switch {
	case stats.PacketLossRatio >= severeLossRatio || stats.RTTMillis >= severeRTTMillis,
		stats.RelayedViaDERP && (stats.RTTMillis >= relaySevereRTTMillis || stats.PacketLossRatio >= relaySevereLossRatio),
		measured && availableKbps < manualLowAvailableKbps:
		return Profile720p15, true
	case stats.RelayedViaDERP, stats.VideoBackpressured,
		stats.RTTMillis >= constrainedRTTMillis, stats.PacketLossRatio >= constrainedLossRatio,
		measured && availableKbps < manualBalancedAvailableKbps:
		return Profile1080p30, true
	case measured && availableKbps < Profile4K60.BitrateKbps:
		return Profile4K60, true
	default:
		return VideoProfile{}, false
	}
}

func MeasuredAvailableKbps(stats QualityStats) int {
	if stats.bitrateIsTarget {
		return 0
	}
	return max(0, stats.BitrateKbps)
}

func lowestAvailableKbps(stats []QualityStats) int {
	lowest := 0
	for _, st := range stats {
		if kbps := MeasuredAvailableKbps(st); kbps > 0 && (lowest == 0 || kbps < lowest) {
			lowest = kbps
		}
	}
	return lowest
}

func pathCeiling(stats []QualityStats) (VideoProfile, bool) {
	if len(stats) == 0 {
		return VideoProfile{}, false
	}
	return manualCeiling(worstStats(stats), lowestAvailableKbps(stats))
}

func LowerProfile(a, b VideoProfile) VideoProfile {
	ra, rb := ProfileRank(a), ProfileRank(b)
	if rb < ra || (rb == ra && b.BitrateKbps < a.BitrateKbps) {
		return b
	}
	return a
}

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

func BucketRefreshHz(hz float64) int {
	switch {
	case hz >= refreshBucket120MinHz:
		return RefreshHz120
	case hz >= refreshBucket90MinHz:
		return RefreshHz90
	default:
		return RefreshHz60
	}
}

func ValidViewerRefreshHz(hz int) bool {
	return hz == RefreshHz60 || hz == RefreshHz90 || hz == RefreshHz120
}

func SelectVideoProfileForRefresh(stats QualityStats, refreshHz int) VideoProfile {
	base := SelectVideoProfile(stats)
	if base.Name != Profile4K60.Name || stats.RelayedViaDERP {
		return base
	}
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

type AdaptiveDecision struct {
	Profile VideoProfile
	Changed bool
	Reason  string
}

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

type AdaptiveState struct {
	current        VideoProfile
	initialized    bool
	pending        VideoProfile
	pendingSince   time.Time
	lastChange     time.Time
	manualOverride *VideoProfile
	overrideName   string
}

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

func (a *AdaptiveState) OverrideName() string {
	if a.manualOverride == nil || a.overrideName == "" {
		return "auto"
	}
	return a.overrideName
}

func (a *AdaptiveState) Current() VideoProfile {
	if !a.initialized {
		return Profile1080p30
	}
	return a.current
}

func (a *AdaptiveState) Decide(stats []QualityStats, now time.Time) AdaptiveDecision {
	return a.DecideWithRefresh(stats, RefreshHz60, now)
}

func (a *AdaptiveState) DecideWithRefresh(stats []QualityStats, refreshHz int, now time.Time) AdaptiveDecision {
	if a.manualOverride != nil {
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

func (a *AdaptiveState) Bounded() bool {
	return a.manualOverride != nil && a.initialized && a.current.Name != a.manualOverride.Name
}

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
