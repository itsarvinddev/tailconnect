package rtc

import (
	"testing"
	"time"
)

// A relay used to be pinned to 720p15 whatever its condition. Only a relay
// that measures healthy may carry 1080p30, and it never goes higher.
func TestRelayLadderFollowsMeasuredHealth(t *testing.T) {
	cases := []struct {
		name string
		st   QualityStats
		want VideoProfile
	}{
		{"healthy relay", stats(35, 0, true, 0), Profile1080p30},
		{"healthy relay with headroom", stats(35, 0.002, true, 9000), Profile1080p30},
		{"relay rtt at limit", stats(80, 0, true, 0), Profile720p15},
		{"relay with loss", stats(35, 0.01, true, 0), Profile720p15},
		{"relay with little headroom", stats(35, 0, true, 3000), Profile720p15},
		{"bad relay", stats(190, 0, true, 0), ProfileStaticClarity},
		{"direct stays top", stats(8, 0, false, 15000), Profile4K60},
	}
	for _, tc := range cases {
		if got := SelectVideoProfile(tc.st); got.Name != tc.want.Name {
			t.Errorf("%s: got %s, want %s", tc.name, got.Name, tc.want.Name)
		}
	}
	backpressured := stats(35, 0, true, 0)
	backpressured.VideoBackpressured = true
	if got := SelectVideoProfile(backpressured); got.Name != Profile720p15.Name {
		t.Errorf("backpressured relay: got %s, want %s", got.Name, Profile720p15.Name)
	}
	// A 120 Hz room on a healthy relay still stops at 1080p30.
	if got := SelectVideoProfileForRefresh(stats(35, 0, true, 0), RefreshHz120); got.Name != Profile1080p30.Name {
		t.Errorf("relay at 120 Hz: got %s, want %s", got.Name, Profile1080p30.Name)
	}
}

// A preset takes effect on a clean direct path, is bounded on a relay or under
// congestion, and returns once the path has stayed clean.
func TestManualPresetIsBoundedByPathAndRecovers(t *testing.T) {
	var state AdaptiveState
	now := time.Unix(1_700_000_000, 0)
	direct := []QualityStats{stats(8, 0, false, 0)}
	relay := []QualityStats{stats(40, 0, true, 0)}
	lossy := []QualityStats{stats(60, 0.09, false, 0)}

	dec, name := state.SetOverride("ultra", now)
	if name != "ultra" || dec.Profile.Name != ProfileUltra120.Name || !dec.Changed {
		t.Fatalf("ultra on an unknown path: %+v %q", dec, name)
	}
	if d := state.DecideWithRefresh(direct, RefreshHz60, now.Add(3*time.Second)); d.Profile.Name != ProfileUltra120.Name || d.Changed || d.Reason != "manual_override" {
		t.Fatalf("ultra must hold on a clean direct path, got %+v", d)
	}

	// The path moves to a relay: bounded at once, preset name unchanged.
	d := state.DecideWithRefresh(relay, RefreshHz60, now.Add(6*time.Second))
	if !d.Changed || d.Profile.Name != Profile1080p30.Name || d.Reason != "manual_bounded" {
		t.Fatalf("ultra on a relay must be bounded to 1080p30, got %+v", d)
	}
	if state.OverrideName() != "ultra" || !state.Bounded() || state.Current().Name != Profile1080p30.Name {
		t.Fatalf("bounded state: name=%q bounded=%v current=%s", state.OverrideName(), state.Bounded(), state.Current().Name)
	}

	// Heavy loss bounds further.
	if d := state.DecideWithRefresh(lossy, RefreshHz60, now.Add(9*time.Second)); !d.Changed || d.Profile.Name != Profile720p15.Name {
		t.Fatalf("ultra under 9%% loss must drop to 720p15, got %+v", d)
	}

	// Recovery needs the hold and the cooldown, then returns to the preset.
	if d := state.DecideWithRefresh(direct, RefreshHz60, now.Add(12*time.Second)); d.Changed {
		t.Fatalf("recovery must wait for a stable path, got %+v", d)
	}
	d = state.DecideWithRefresh(direct, RefreshHz60, now.Add(12*time.Second+adaptiveUpgradeCooldown+time.Second))
	if !d.Changed || d.Profile.Name != ProfileUltra120.Name || d.Reason != "manual_override" || state.Bounded() {
		t.Fatalf("ultra must return on a recovered path, got %+v", d)
	}
}

func TestManualPresetStartsBoundedOnKnownRelay(t *testing.T) {
	var state AdaptiveState
	now := time.Unix(1_700_000_000, 0)
	dec, name := state.SetOverride("high", now, stats(40, 0, true, 0))
	if name != "high" || !dec.Changed || dec.Profile.Name != Profile1080p30.Name || dec.Reason != "manual_bounded" {
		t.Fatalf("high on a relay must start at 1080p30, got %+v %q", dec, name)
	}
}

// The bound only ever lowers a preset. Lower presets pass through untouched.
func TestManualCeilingNeverRaisesAPreset(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	for _, preset := range []string{"low", "clarity", "saver", "balanced"} {
		var state AdaptiveState
		want, _, _ := LookupVideoProfile(preset)
		state.SetOverride(preset, now)
		d := state.DecideWithRefresh([]QualityStats{stats(40, 0, true, 0)}, RefreshHz60, now.Add(5*time.Second))
		if d.Profile != want || d.Changed || state.Bounded() {
			t.Errorf("%s on a relay: got %+v, want %s unchanged", preset, d, want.Name)
		}
	}
}

// Fast holds 60 fps at 1440p on a clean direct link, and a relay bounds it
// like any other preset.
func TestFastPresetHolds1440p60(t *testing.T) {
	for _, name := range []string{"fast", "1440p_60"} {
		p, canonical, ok := LookupVideoProfile(name)
		if !ok || canonical != "fast" || p != Profile1440p60 {
			t.Fatalf("LookupVideoProfile(%q) = %+v %q %v", name, p, canonical, ok)
		}
	}
	if p, ok := ProfileByName("1440p_60"); !ok || p != Profile1440p60 {
		t.Fatalf("ProfileByName(1440p_60) = %+v %v", p, ok)
	}
	now := time.Unix(1_700_000_000, 0)
	var state AdaptiveState
	if dec, name := state.SetOverride("fast", now, stats(8, 0, false, 0)); name != "fast" || dec.Profile != Profile1440p60 {
		t.Fatalf("fast on a direct link: got %+v %q", dec, name)
	}
	if d := state.DecideWithRefresh([]QualityStats{stats(8, 0, false, 0)}, RefreshHz120, now.Add(5*time.Second)); d.Profile != Profile1440p60 || state.Bounded() {
		t.Fatalf("fast must hold 1440p60 on a 120 Hz display, got %+v", d)
	}
	var relayed AdaptiveState
	if dec, _ := relayed.SetOverride("fast", now, stats(40, 0, true, 0)); dec.Profile.Name != Profile1080p30.Name {
		t.Fatalf("fast on a relay must start at 1080p30, got %+v", dec)
	}
}

func TestClearingPresetResumesAutomaticLadder(t *testing.T) {
	var state AdaptiveState
	now := time.Unix(1_700_000_000, 0)
	state.SetOverride("ultra", now)
	if _, name := state.SetOverride("auto", now.Add(time.Second)); name != "auto" || state.Bounded() {
		t.Fatalf("auto must clear the preset, got %q", name)
	}
	d := state.DecideWithRefresh([]QualityStats{stats(8, 0, false, 0)}, RefreshHz60, now.Add(5*time.Second))
	if d.Profile.Name != Profile4K60.Name {
		t.Fatalf("auto at 60 Hz must settle on 4k_60, got %+v", d)
	}
}
