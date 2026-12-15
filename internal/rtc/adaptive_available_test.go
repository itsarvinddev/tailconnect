package rtc

import (
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

// measured is a direct, clean path whose receiver estimated availableKbps
// while the encoder was sending sendKbps.
func measured(availableKbps, sendKbps int) QualityStats {
	return QualityStats{PeerID: "p_viewer", RTTMillis: 8, BitrateKbps: availableKbps, SendBitrateKbps: sendKbps}
}

func TestManualPresetIsBoundedByMeasuredBandwidth(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	for _, tc := range []struct {
		name      string
		path      QualityStats
		want      VideoProfile
		wantBound bool
	}{
		{"plenty", measured(40000, 9000), ProfileUltra120, false},
		{"room for 60 fps only", measured(12000, 9000), Profile4K60, true},
		{"mid", measured(5000, 4000), Profile1080p30, true},
		{"starved", measured(1800, 1500), Profile720p15, true},
		// A quiet desktop sends little. That is not a congested link.
		{"idle screen, nothing measured", QualityStats{RTTMillis: 8, SendBitrateKbps: 300}, ProfileUltra120, false},
		{"idle screen, healthy estimate", measured(40000, 300), ProfileUltra120, false},
	} {
		var state AdaptiveState
		dec, _ := state.SetOverride("ultra", now, tc.path)
		if dec.Profile.Name != tc.want.Name || state.Bounded() != tc.wantBound {
			t.Errorf("%s: preset started on %s bounded=%v, want %s bounded=%v",
				tc.name, dec.Profile.Name, state.Bounded(), tc.want.Name, tc.wantBound)
		}
		if ceiling, ok := ManualCeiling(tc.path); ok != tc.wantBound || (ok && ceiling.Name != tc.want.Name) {
			t.Errorf("%s: ceiling %s ok=%v", tc.name, ceiling.Name, ok)
		}
	}
}

// A peer with no estimate and nothing sent reports its rung's own bitrate.
// That placeholder must not bound a preset.
func TestPlaceholderBitrateIsNotAMeasurement(t *testing.T) {
	for _, st := range []QualityStats{
		{RTTMillis: 8, bitrateIsTarget: true, BitrateKbps: Profile4K60.BitrateKbps},
		{RTTMillis: 60, bitrateIsTarget: true, BitrateKbps: Profile1080p30.BitrateKbps},
		{RTTMillis: 150, bitrateIsTarget: true, BitrateKbps: Profile720p15.BitrateKbps},
		{RTTMillis: 8},
	} {
		if got := MeasuredAvailableKbps(st); got != 0 {
			t.Errorf("placeholder %+v counted as %d kbps", st, got)
		}
	}
	if got := MeasuredAvailableKbps(QualityStats{RTTMillis: 60, BitrateKbps: 6000}); got != 6000 {
		t.Fatal("an idle viewer's real estimate matched the rung and was dropped")
	}
	if got := MeasuredAvailableKbps(measured(6000, 2000)); got != 6000 {
		t.Fatalf("a real estimate was dropped: %d", got)
	}
	// 60 ms on a direct path selects 1080p30 automatically, but it is not a
	// reason to hold a preset down.
	var state AdaptiveState
	now := time.Unix(1_700_000_000, 0)
	if dec, _ := state.SetOverride("high", now, QualityStats{RTTMillis: 60, bitrateIsTarget: true, BitrateKbps: 6000}); dec.Profile.Name != Profile4K60.Name {
		t.Fatalf("placeholder bitrate bounded the preset to %s", dec.Profile.Name)
	}
}

// The estimate is taken per viewer: the slowest viewer bounds the room even
// when another viewer's fields lead the worst-case aggregate.
func TestSlowestViewerEstimateBoundsThePreset(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var state AdaptiveState
	viewers := []QualityStats{measured(40000, 9000), {PeerID: "p_slow", RTTMillis: 8, BitrateKbps: 3000, SendBitrateKbps: 2500}}
	if dec, _ := state.SetOverride("ultra", now, viewers...); dec.Profile.Name != Profile1080p30.Name {
		t.Fatalf("slow viewer ignored: %+v", dec)
	}
}

// Congestion lowers a held preset at the next step. Recovery follows the
// ladder's hold, so a brief clean sample cannot bounce the encoder back up.
func TestManualPresetDropsAtOnceWhenBandwidthFalls(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var state AdaptiveState
	state.SetOverride("ultra", now, measured(40000, 9000))

	d := state.DecideWithRefresh([]QualityStats{measured(1800, 1700)}, RefreshHz120, now.Add(3*time.Second))
	if !d.Changed || d.Profile.Name != Profile720p15.Name || d.Reason != "manual_bounded" {
		t.Fatalf("falling estimate: %+v", d)
	}
	d = state.DecideWithRefresh([]QualityStats{measured(40000, 1500)}, RefreshHz120, now.Add(6*time.Second))
	if d.Changed || d.Profile.Name != Profile720p15.Name {
		t.Fatalf("recovery must wait for the hold: %+v", d)
	}
	d = state.DecideWithRefresh([]QualityStats{measured(40000, 1500)}, RefreshHz120, now.Add(40*time.Second))
	if !d.Changed || d.Profile.Name != ProfileUltra120.Name || state.Bounded() {
		t.Fatalf("recovered path must return to the preset: %+v", d)
	}
}

func TestLowerProfileAndProfileByName(t *testing.T) {
	if got := LowerProfile(ProfileUltra120, Profile1080p30); got.Name != Profile1080p30.Name {
		t.Fatalf("lower of ultra and 1080p30: %s", got.Name)
	}
	if got := LowerProfile(Profile720p15, Profile4K60); got.Name != Profile720p15.Name {
		t.Fatalf("a ceiling must never raise a rung: %s", got.Name)
	}
	// Same rank: the lower bitrate is the more constrained.
	if got := LowerProfile(ProfileDataSaver, Profile720p15); got.Name != Profile720p15.Name {
		t.Fatalf("data saver against 720p15: %s", got.Name)
	}
	for _, p := range []VideoProfile{ProfileUltra120, ProfileSmooth90, Profile4K60, Profile1080p30, ProfileDataSaver, Profile720p15, ProfileStaticClarity} {
		if got, ok := ProfileByName(p.Name); !ok || got != p {
			t.Errorf("ProfileByName(%q) = %+v ok=%v", p.Name, got, ok)
		}
	}
	if _, ok := ProfileByName("ultra"); ok {
		t.Fatal("a preset label is not a rung name")
	}
}

// The publisher sends one stream to every subscriber, so the slowest
// subscriber's estimate is the one it must be told.
func TestSFUForwardsTheLowestSubscriberEstimate(t *testing.T) {
	tr := &publishedTrack{}
	slow, fast := &webrtc.RTPSender{}, &webrtc.RTPSender{}
	now := time.Unix(1_700_000_000, 0)

	if got := tr.noteSubscriberEstimate(fast, 20e6, now); got != 20e6 {
		t.Fatalf("single subscriber: %v", got)
	}
	if got := tr.noteSubscriberEstimate(slow, 2e6, now.Add(time.Second)); got != 2e6 {
		t.Fatalf("slow subscriber: %v", got)
	}
	// The fast viewer's next report must not undo the slow viewer's.
	if got := tr.noteSubscriberEstimate(fast, 22e6, now.Add(2*time.Second)); got != 2e6 {
		t.Fatalf("fast subscriber raised the estimate to %v", got)
	}
	// A viewer that stopped reporting, or left, no longer limits the stream.
	if got := tr.noteSubscriberEstimate(fast, 22e6, now.Add(time.Second+subscriberRembTTL)); got != 22e6 {
		t.Fatalf("stale estimate still applied: %v", got)
	}
	tr.noteSubscriberEstimate(slow, 2e6, now.Add(10*time.Second))
	tr.dropSubscriberEstimate(slow)
	if got := tr.noteSubscriberEstimate(fast, 22e6, now.Add(11*time.Second)); got != 22e6 {
		t.Fatalf("departed subscriber still applied: %v", got)
	}
}
