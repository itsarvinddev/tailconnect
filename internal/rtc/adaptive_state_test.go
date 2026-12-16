package rtc

import (
	"testing"
	"time"
)

func stats(rtt float64, loss float64, relayed bool, kbps int) QualityStats {
	return QualityStats{
		PeerID:          "p_viewer",
		RTTMillis:       rtt,
		PacketLossRatio: loss,
		RelayedViaDERP:  relayed,
		BitrateKbps:     kbps,
	}
}

func TestAdaptiveStateInitializesFromWorstViewer(t *testing.T) {
	var state AdaptiveState
	now := time.Now()

	decision := state.Decide([]QualityStats{
		stats(20, 0, false, 9000),
		stats(260, 0.09, false, 9000),
	}, now)

	if !decision.Changed || decision.Reason != "initial" {
		t.Fatalf("expected an initial decision, got %+v", decision)
	}
	if decision.Profile.Name != ProfileStaticClarity.Name {
		t.Fatalf("worst viewer should force the lowest rung, got %s", decision.Profile.Name)
	}
	if state.Current().Name != ProfileStaticClarity.Name {
		t.Fatalf("Current() = %s, want %s", state.Current().Name, ProfileStaticClarity.Name)
	}
}

func TestAdaptiveStateHoldsUpgradesUntilStable(t *testing.T) {
	var state AdaptiveState
	now := time.Now()

	// Start constrained, then let the link recover.
	state.Decide([]QualityStats{stats(300, 0.1, false, 500)}, now)
	if state.Current().Name != ProfileStaticClarity.Name {
		t.Fatalf("expected to start at the lowest rung, got %s", state.Current().Name)
	}

	clean := []QualityStats{stats(10, 0, false, 12000)}

	// Immediately after a change the ladder is rate limited.
	if d := state.Decide(clean, now.Add(time.Second)); d.Changed {
		t.Fatalf("expected rate limiting right after a change, got %+v", d)
	}

	// A clean link must hold before climbing.
	holdStart := now.Add(3 * time.Second)
	if d := state.Decide(clean, holdStart); d.Changed {
		t.Fatalf("upgrade must not apply immediately, got %+v", d)
	}
	if d := state.Decide(clean, holdStart.Add(adaptiveUpgradeHold-time.Second)); d.Changed {
		t.Fatalf("upgrade must wait for the hold window, got %+v", d)
	}

	d := state.Decide(clean, holdStart.Add(adaptiveUpgradeCooldown+time.Second))
	if !d.Changed || d.Reason != "upgrade" {
		t.Fatalf("expected an upgrade after the hold window, got %+v", d)
	}
	if d.Profile.Name != Profile4K60.Name {
		t.Fatalf("clean link should reach the top rung, got %s", d.Profile.Name)
	}
}

func TestAdaptiveStateDowngradesImmediately(t *testing.T) {
	var state AdaptiveState
	now := time.Now()

	state.Decide([]QualityStats{stats(10, 0, false, 12000)}, now)
	if state.Current().Name != Profile4K60.Name {
		t.Fatalf("expected the top rung on a clean link, got %s", state.Current().Name)
	}

	d := state.Decide([]QualityStats{stats(300, 0.09, false, 2000)}, now.Add(adaptiveMinInterval+time.Millisecond))
	if !d.Changed || d.Reason != "downgrade" {
		t.Fatalf("expected an immediate downgrade, got %+v", d)
	}
	if d.Profile.Name != ProfileStaticClarity.Name {
		t.Fatalf("heavy loss should drop to the lowest rung, got %s", d.Profile.Name)
	}
}

func TestAdaptiveStateIgnoresEmptyAndSteadyInput(t *testing.T) {
	var state AdaptiveState
	now := time.Now()

	if d := state.Decide(nil, now); d.Changed || d.Reason != "no_peers" {
		t.Fatalf("empty stats must not change anything, got %+v", d)
	}

	state.Decide([]QualityStats{stats(10, 0, false, 12000)}, now)
	if d := state.Decide([]QualityStats{stats(12, 0, false, 12000)}, now.Add(time.Minute)); d.Changed {
		t.Fatalf("steady input must not change the rung, got %+v", d)
	}
}

func TestWorstStatsAggregatesRoom(t *testing.T) {
	worst := worstStats([]QualityStats{
		stats(20, 0.001, false, 9000),
		stats(140, 0.02, false, 3000),
		stats(30, 0.002, true, 8000),
	})

	if worst.RTTMillis != 140 {
		t.Fatalf("RTT = %v, want 140", worst.RTTMillis)
	}
	if worst.PacketLossRatio != 0.02 {
		t.Fatalf("loss = %v, want 0.02", worst.PacketLossRatio)
	}
	if !worst.RelayedViaDERP {
		t.Fatal("any relayed viewer must mark the room relayed")
	}
	if worst.BitrateKbps != 3000 {
		t.Fatalf("bitrate = %d, want the lowest measured 3000", worst.BitrateKbps)
	}
}

func TestProfileRankOrdersLadder(t *testing.T) {
	if ProfileRank(ProfileStaticClarity) >= ProfileRank(Profile720p15) ||
		ProfileRank(Profile720p15) >= ProfileRank(Profile1080p30) ||
		ProfileRank(Profile1080p30) >= ProfileRank(Profile1440p60) ||
		ProfileRank(Profile1440p60) >= ProfileRank(Profile4K60) {
		t.Fatal("ladder ranks must increase with quality")
	}
}

func TestAdaptiveStateManualOverrideAndResumeAuto(t *testing.T) {
	var state AdaptiveState
	now := time.Now()

	// Pin to low bandwidth even on a clean direct link.
	dec, name := state.SetOverride("low", now)
	if !dec.Changed || name != "low" || dec.Profile.Name != Profile720p15.Name {
		t.Fatalf("expected manual override to 720p_15, got dec=%+v name=%q", dec, name)
	}
	if d := state.Decide([]QualityStats{stats(8, 0, false, 15000)}, now.Add(time.Minute)); d.Changed || d.Profile.Name != Profile720p15.Name {
		t.Fatalf("expected manual override to hold steady, got %+v", d)
	}

	// Pin to Ultra 120fps profile.
	dec, name = state.SetOverride("ultra", now.Add(90*time.Second))
	if !dec.Changed || name != "ultra" || dec.Profile.Name != ProfileUltra120.Name || dec.Profile.TargetFPS != 120 {
		t.Fatalf("expected manual override to ultra_120 (120fps), got dec=%+v name=%q", dec, name)
	}

	// Pin to high crisp profile.
	dec, name = state.SetOverride("high", now.Add(2*time.Minute))
	if !dec.Changed || name != "high" || dec.Profile.Name != Profile4K60.Name {
		t.Fatalf("expected manual override to 4k_60, got dec=%+v name=%q", dec, name)
	}

	// Resume auto -> poor link immediately downgrades via normal ladder.
	_, name = state.SetOverride("auto", now.Add(3*time.Minute))
	if name != "auto" {
		t.Fatalf("expected auto override cleared, got %q", name)
	}
	if d := state.Decide([]QualityStats{stats(280, 0.1, true, 500)}, now.Add(3*time.Minute+5*time.Second)); !d.Changed || d.Profile.Name != ProfileStaticClarity.Name {
		t.Fatalf("expected auto mode to downgrade on degraded link, got %+v", d)
	}
}

func TestIdleStaticScreenDoesNotFalseDowngradeLAN(t *testing.T) {
	var state AdaptiveState
	now := time.Now()

	// Clean LAN link with low actual SendBitrateKbps (static desktop) and
	// BitrateKbps == 0 (no BWE cap) must hold the top 60fps rung instead of
	// falsely downgrading to 720p15 every time the screen pauses.
	idleLAN := QualityStats{
		PeerID:          "p_viewer",
		RTTMillis:       3,
		PacketLossRatio: 0,
		BitrateKbps:     0,
		SendBitrateKbps: 120,
	}
	d := state.Decide([]QualityStats{idleLAN}, now)
	if d.Profile.Name != Profile4K60.Name {
		t.Fatalf("idle static LAN screen falsely downgraded to %s, want %s", d.Profile.Name, Profile4K60.Name)
	}
}
