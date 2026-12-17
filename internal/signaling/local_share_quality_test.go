package signaling

import (
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

func pathReport(localType webrtc.ICECandidateType, rttSeconds float64) webrtc.StatsReport {
	return webrtc.StatsReport{
		"unused": webrtc.ICECandidatePairStats{
			ID: "unused", State: webrtc.StatsICECandidatePairStateSucceeded,
			LocalCandidateID: "relay", RemoteCandidateID: "remote", CurrentRoundTripTime: 0.9,
		},
		"pair": webrtc.ICECandidatePairStats{
			ID: "pair", Nominated: true, State: webrtc.StatsICECandidatePairStateSucceeded,
			LocalCandidateID: "local", RemoteCandidateID: "remote", CurrentRoundTripTime: rttSeconds,
		},
		"local":  webrtc.ICECandidateStats{ID: "local", CandidateType: localType},
		"relay":  webrtc.ICECandidateStats{ID: "relay", CandidateType: webrtc.ICECandidateTypeRelay},
		"remote": webrtc.ICECandidateStats{ID: "remote", CandidateType: webrtc.ICECandidateTypeHost},
	}
}

func TestPublisherPathStatsUsesOnlyTheNominatedPair(t *testing.T) {
	if _, ok := publisherPathStats(webrtc.StatsReport{}); ok {
		t.Fatal("an empty report has no path")
	}
	st, ok := publisherPathStats(pathReport(webrtc.ICECandidateTypeHost, 0.012))
	if !ok || st.RelayedViaDERP || st.RTTMillis != 12 || st.BitrateKbps != 0 {
		t.Fatalf("direct path: %+v ok=%v", st, ok)
	}
	st, ok = publisherPathStats(pathReport(webrtc.ICECandidateTypeRelay, 0.040))
	if !ok || !st.RelayedViaDERP || st.CandidateType != "relay" {
		t.Fatalf("relayed path: %+v ok=%v", st, ok)
	}
	report := pathReport(webrtc.ICECandidateTypeHost, 0.012)
	report["rr"] = webrtc.RemoteInboundRTPStreamStats{ID: "rr", Kind: "video", FractionLost: 0.05, RoundTripTime: 0.030}
	if st, _ = publisherPathStats(report); st.PacketLossRatio != 0.05 || st.RTTMillis != 30 {
		t.Fatalf("receiver report must refine loss and rtt: %+v", st)
	}
}

func TestLocalShareQualityFollowsUplinkAndSharerPreset(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	direct := rtc.QualityStats{ICEState: "connected", RTTMillis: 10}
	relay := rtc.QualityStats{ICEState: "connected", RTTMillis: 40, RelayedViaDERP: true}

	q := newLocalShareQuality(60)
	profile, apply := q.decide(direct, now)
	if !apply || profile.Name != rtc.Profile4K60.Name || profile.TargetFPS != 60 {
		t.Fatalf("clean direct uplink: %+v apply=%v", profile, apply)
	}
	if _, apply = q.decide(direct, now.Add(3*time.Second)); !apply {
		t.Fatal("an unapplied rung must be retried")
	}
	q.markApplied(profile)
	if _, apply = q.decide(direct, now.Add(6*time.Second)); apply {
		t.Fatal("a steady rung must not be re-applied")
	}

	const tenPercentFractionLost = 26
	q.noteReceiverReport(tenPercentFractionLost, now.Add(8*time.Second))
	profile, apply = q.decide(direct, now.Add(9*time.Second))
	if !apply || profile.Name != rtc.ProfileStaticClarity.Name {
		t.Fatalf("10%% loss: %+v apply=%v", profile, apply)
	}
	q.markApplied(profile)
	if profile, _ = q.decide(direct, now.Add(9*time.Second+localShareLossTTL)); profile.Name != rtc.ProfileStaticClarity.Name {
		t.Fatalf("recovery must wait for the upgrade hold, got %s", profile.Name)
	}
	profile, apply = q.decide(direct, now.Add(60*time.Second))
	if !apply || profile.Name != rtc.Profile4K60.Name {
		t.Fatalf("recovered uplink: %+v apply=%v", profile, apply)
	}

	q = newLocalShareQuality(120)
	q.decide(direct, now)
	if got := q.setOverride("ultra", now.Add(time.Second)); got != "ultra" {
		t.Fatalf("preset: %q", got)
	}
	if profile, _ = q.decide(direct, now.Add(4*time.Second)); profile.Name != rtc.ProfileUltra120.Name || profile.TargetFPS != 120 {
		t.Fatalf("ultra on direct: %+v", profile)
	}
	if profile, _ = q.decide(relay, now.Add(8*time.Second)); profile.Name != rtc.Profile1080p30.Name {
		t.Fatalf("ultra on relay: %+v", profile)
	}
	if snap := q.snapshot(); snap.override != "ultra" || !snap.bounded || !snap.path.RelayedViaDERP {
		t.Fatalf("snapshot: %+v", snap)
	}

	q = newLocalShareQuality(30)
	if profile, _ = q.decide(direct, now); profile.TargetFPS != 30 {
		t.Fatalf("fps must stay within the requested 30, got %d", profile.TargetFPS)
	}
}

func TestTuneLiveCaptureNeverRestartsACapture(t *testing.T) {
	plain := &fakeCapturer{}
	if tuneLiveCapture(plain, rtc.Profile1080p30) {
		t.Fatal("a backend without live tuning must be left alone")
	}
	if _, started := plain.lastStart(); started {
		t.Fatal("tuning must not restart capture")
	}
	live := &fakeLiveTunerCapturer{}
	if !tuneLiveCapture(live, rtc.Profile1080p30) || len(live.tuned) != 1 || live.tuned[0] != [2]int{30, 6000} {
		t.Fatalf("live tune: %+v", live.tuned)
	}
}

func TestRoomPresetIsReportedAndSurvivesReconnect(t *testing.T) {
	s, _ := newAdaptiveServer(t)
	s.stopAdaptiveLoop()
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	if got := s.viewerQualityStats(room.ID, rtc.QualityStats{QualityProfile: "1080p_30", TargetFPS: 30}); got.QualityOverride != "auto" || got.QualityProfile != "1080p_30" {
		t.Fatalf("no ladder state yet: %+v", got)
	}
	if applied := s.applyManualQualityOverride(room.ID, "ultra", now); applied != "ultra" {
		t.Fatalf("applied %q", applied)
	}
	got := s.viewerQualityStats(room.ID, rtc.QualityStats{QualityProfile: "1080p_30", TargetFPS: 30})
	if got.QualityOverride != "ultra" || got.QualityProfile != rtc.ProfileUltra120.Name || got.TargetFPS != 120 || got.QualityBounded {
		t.Fatalf("stats must report the applied preset: %+v", got)
	}

	relayed := []rtc.QualityStats{{PeerID: "p_viewer", RTTMillis: 40, RelayedViaDERP: true}}
	s.decideAdaptiveWithRefresh(room.ID, relayed, rtc.RefreshHz60, now.Add(5*time.Second))
	got = s.viewerQualityStats(room.ID, rtc.QualityStats{})
	if got.QualityOverride != "ultra" || !got.QualityBounded || got.QualityProfile != rtc.Profile1080p30.Name || got.TargetFPS != 30 {
		t.Fatalf("bounded preset: %+v", got)
	}

	s.noteViewerRefresh(room.ID, "p_viewer", rtc.RefreshHz120)
	s.pruneAdaptiveState(map[string]struct{}{})
	if _, override, _, ok := s.roomQualityState(room.ID); !ok || override != "ultra" {
		t.Fatalf("preset lost across reconnect: %q ok=%v", override, ok)
	}
	s.decideAdaptive("gone", relayed, now)
	s.applyManualQualityOverride("closed", "high", now)
	s.pruneAdaptiveState(map[string]struct{}{})
	if _, _, _, ok := s.roomQualityState("gone"); ok {
		t.Fatal("automatic state of an idle room must be pruned")
	}
	if _, _, _, ok := s.roomQualityState("closed"); ok {
		t.Fatal("a preset must not outlive its room")
	}
}

func TestPublisherRungIsRepeated(t *testing.T) {
	s, _ := newAdaptiveServer(t)
	s.stopAdaptiveLoop()
	now := time.Now()
	if s.publisherRungDue("room", now) {
		t.Fatal("a room without ladder state has no rung to repeat")
	}
	s.decideAdaptive("room", []rtc.QualityStats{{PeerID: "p_viewer", RTTMillis: 8}}, now)
	if !s.publisherRungDue("room", now) {
		t.Fatal("a rung that was never sent is due")
	}
	s.sendPublisherQualityOverride("room", rtc.Profile4K60, now)
	if s.publisherRungDue("room", now.Add(publisherRungRepeat-time.Second)) {
		t.Fatal("a freshly sent rung must not be repeated early")
	}
	if !s.publisherRungDue("room", now.Add(publisherRungRepeat)) {
		t.Fatal("the rung must be repeated after the interval")
	}
}

func TestLocalShareWindowOwnership(t *testing.T) {
	pub := &localScreenPublisher{roomID: "room-a", participantID: "person-a"}
	if !(localShareOwner{}).matches(pub) || !(localShareOwner{"room-a", "person-a"}).matches(pub) {
		t.Fatal("owner or legacy client refused")
	}
	for _, other := range []localShareOwner{{"room-b", "person-a"}, {"room-a", "person-b"}, {"room-a", ""}, {"", "person-a"}} {
		if other.matches(pub) || other.matches(nil) {
			t.Error("a different window can change the share")
		}
	}
}
