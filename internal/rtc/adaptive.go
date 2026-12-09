package rtc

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
		BitrateKbps:             4500,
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
