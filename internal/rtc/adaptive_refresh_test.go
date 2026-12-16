package rtc

import (
	"testing"
	"time"
)

func TestBucketRefreshHz(t *testing.T) {
	for _, tc := range []struct {
		hz   float64
		want int
	}{
		{0, 60}, {-5, 60}, {59.94, 60}, {60, 60}, {75, 60}, {81.9, 60},
		{82, 90}, {90, 90}, {100, 90}, {109.9, 90},
		{110, 120}, {119.88, 120}, {120, 120}, {144, 120}, {240, 120},
	} {
		if got := BucketRefreshHz(tc.hz); got != tc.want {
			t.Errorf("BucketRefreshHz(%v) = %d, want %d", tc.hz, got, tc.want)
		}
	}
}

func TestValidViewerRefreshHzAcceptsOnlyBuckets(t *testing.T) {
	for _, hz := range []int{60, 90, 120} {
		if !ValidViewerRefreshHz(hz) {
			t.Errorf("%d should be accepted", hz)
		}
	}
	for _, hz := range []int{0, -60, 1, 59, 61, 75, 100, 119, 144, 240} {
		if ValidViewerRefreshHz(hz) {
			t.Errorf("%d should be rejected", hz)
		}
	}
}

func TestSelectVideoProfileForRefreshTopRung(t *testing.T) {
	good := stats(10, 0, false, 40000)
	for _, tc := range []struct {
		refresh int
		want    VideoProfile
	}{
		{120, ProfileUltra120},
		{90, ProfileSmooth90},
		{60, Profile4K60},
		{0, Profile4K60},
		{144, Profile4K60},
	} {
		got := SelectVideoProfileForRefresh(good, tc.refresh)
		if got.Name != tc.want.Name {
			t.Errorf("refresh %d: got %s, want %s", tc.refresh, got.Name, tc.want.Name)
		}
	}
	if ProfileSmooth90.TargetFPS != 90 || ProfileUltra120.TargetFPS != 120 {
		t.Fatalf("unexpected rung frame rates: 90=%d 120=%d", ProfileSmooth90.TargetFPS, ProfileUltra120.TargetFPS)
	}
	for _, p := range []VideoProfile{ProfileSmooth90, ProfileUltra120} {
		if p.BitrateKbps <= Profile4K60.BitrateKbps || p.BitrateKbps > 40000 {
			t.Errorf("%s bitrate %d must sit above the 60 fps rung and within 40 Mbps", p.Name, p.BitrateKbps)
		}
	}
}

func TestSelectVideoProfileForRefreshNeverExceeds60OnRelay(t *testing.T) {
	for _, refresh := range []int{60, 90, 120} {
		got := SelectVideoProfileForRefresh(stats(5, 0, true, 40000), refresh)
		if got.TargetFPS > 60 {
			t.Fatalf("relayed path at %d Hz chose %s (%d fps)", refresh, got.Name, got.TargetFPS)
		}
	}
}

func TestSelectVideoProfileForRefreshNeedsGoodNetwork(t *testing.T) {
	// Without a measurement, the 1080p30 conditions (RTT >= 45 ms) win over
	// any refresh ceiling.
	if got := SelectVideoProfileForRefresh(QualityStats{RTTMillis: 60}, 120); got.Name != Profile1080p30.Name {
		t.Fatalf("got %s, want %s", got.Name, Profile1080p30.Name)
	}
	// Loss still does.
	if got := SelectVideoProfileForRefresh(stats(10, 0.02, false, 40000), 120); got.Name != Profile1080p30.Name {
		t.Fatalf("lossy path: got %s, want %s", got.Name, Profile1080p30.Name)
	}
	// A measured estimate decides how far the frame rate climbs.
	for _, tc := range []struct {
		kbps int
		want string
	}{
		{40000, ProfileUltra120.Name},
		{ProfileUltra120.BitrateKbps - 1, ProfileSmooth90.Name},
		{ProfileSmooth90.BitrateKbps - 1, Profile4K60.Name},
	} {
		if got := SelectVideoProfileForRefresh(stats(60, 0, false, tc.kbps), 120); got.Name != tc.want {
			t.Errorf("60 ms with %d kbps measured: got %s, want %s", tc.kbps, got.Name, tc.want)
		}
	}
}

func TestAdaptiveStateRefreshCeilingAndStepDown(t *testing.T) {
	var state AdaptiveState
	now := time.Now()
	good := []QualityStats{stats(10, 0, false, 40000)}

	if d := state.DecideWithRefresh(good, 120, now); d.Profile.Name != ProfileUltra120.Name {
		t.Fatalf("120 Hz host and viewer on a good direct path: got %s", d.Profile.Name)
	}

	// A 60 Hz viewer joining lowers the ceiling immediately.
	now = now.Add(adaptiveMinInterval + time.Millisecond)
	if d := state.DecideWithRefresh(good, 60, now); !d.Changed || d.Profile.Name != Profile4K60.Name {
		t.Fatalf("expected an immediate step down to 4k_60, got %+v", d)
	}

	// Climbing back to 120 waits for the upgrade hold, as any upgrade does.
	now = now.Add(adaptiveMinInterval + time.Millisecond)
	if d := state.DecideWithRefresh(good, 120, now); d.Changed {
		t.Fatalf("upgrade to 120 must wait for the hold window, got %+v", d)
	}
	now = now.Add(adaptiveUpgradeCooldown + time.Second)
	if d := state.DecideWithRefresh(good, 120, now); !d.Changed || d.Profile.Name != ProfileUltra120.Name {
		t.Fatalf("expected the 120 rung after the hold, got %+v", d)
	}

	// Loss steps down exactly as the 60 Hz ladder does.
	now = now.Add(adaptiveMinInterval + time.Millisecond)
	lossy := []QualityStats{stats(10, 0.02, false, 40000)}
	want := SelectVideoProfile(lossy[0])
	if d := state.DecideWithRefresh(lossy, 120, now); !d.Changed || d.Reason != "downgrade" || d.Profile.Name != want.Name {
		t.Fatalf("expected an immediate downgrade to %s, got %+v", want.Name, d)
	}
}

func TestAdaptiveState90HzRung(t *testing.T) {
	var state AdaptiveState
	if d := state.DecideWithRefresh([]QualityStats{stats(10, 0, false, 40000)}, 90, time.Now()); d.Profile.Name != ProfileSmooth90.Name {
		t.Fatalf("90 Hz room should reach smooth_90, got %s", d.Profile.Name)
	}
}

func TestProfileRankOrdersRefreshRungs(t *testing.T) {
	if ProfileRank(Profile4K60) >= ProfileRank(ProfileSmooth90) || ProfileRank(ProfileSmooth90) >= ProfileRank(ProfileUltra120) {
		t.Fatal("60 < 90 < 120 fps rungs must rank in order")
	}
}

func TestDataSaverOverride(t *testing.T) {
	var state AdaptiveState
	d, name := state.SetOverride("saver", time.Now())
	if name != "saver" || d.Profile.Name != ProfileDataSaver.Name {
		t.Fatalf("got name=%q profile=%s", name, d.Profile.Name)
	}
	if d.Profile.TargetFPS != 30 || d.Profile.BitrateKbps != 3000 {
		t.Fatalf("data saver must be 30 fps / 3 Mbps, got %d fps / %d kbps", d.Profile.TargetFPS, d.Profile.BitrateKbps)
	}
}
