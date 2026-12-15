package signaling

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

type fakeCapturer struct {
	mu      sync.Mutex
	running bool
	starts  []capture.CaptureOptions
}

func (f *fakeCapturer) BackendName() string { return "fake" }

func (f *fakeCapturer) Capabilities(context.Context) capture.CaptureCapabilities {
	return capture.CaptureCapabilities{Backend: "fake", DisplayServer: "test", CaptureReady: true}
}

func (f *fakeCapturer) ListDisplays(context.Context) ([]capture.DisplayInfo, error) {
	return []capture.DisplayInfo{{ID: "display-0", Name: "Fake", Width: 1920, Height: 1080, Primary: true}}, nil
}

func (f *fakeCapturer) BuildAudioExclusion(context.Context, capture.AudioCaptureConfig) capture.AudioExclusionPlan {
	return capture.AudioExclusionPlan{Mode: "none"}
}

func (f *fakeCapturer) Start(_ context.Context, opts capture.CaptureOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running = true
	f.starts = append(f.starts, opts)
	return nil
}

func (f *fakeCapturer) Stop() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running = false
	return nil
}

func (f *fakeCapturer) IsRunning() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running
}

func (f *fakeCapturer) lastStart() (capture.CaptureOptions, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.starts) == 0 {
		return capture.CaptureOptions{}, false
	}
	return f.starts[len(f.starts)-1], true
}

func newAdaptiveServer(t *testing.T) (*Server, *fakeCapturer) {
	t.Helper()
	capturer := &fakeCapturer{}
	srv := NewServer(ServerConfig{
		Version:   "0.1.0-test",
		Manager:   NewManager(ManagerConfig{HostName: "adaptive-host"}),
		Node:      nodeReturning(ownerLogin),
		Capturer:  capturer,
		EnableRTC: true,
	})
	t.Cleanup(func() { _ = srv.Close() })
	return srv, capturer
}

func TestAdaptiveDecideTracksPerRoomState(t *testing.T) {
	srv, _ := newAdaptiveServer(t)
	now := time.Now()

	first := srv.decideAdaptive("rm_a", []rtc.QualityStats{{RTTMillis: 300, PacketLossRatio: 0.1}}, now)
	if !first.Changed || first.Profile.Name != rtc.ProfileStaticClarity.Name {
		t.Fatalf("expected an initial constrained decision, got %+v", first)
	}

	if _, ok := srv.adaptiveSnapshot("rm_a"); !ok {
		t.Fatal("expected adaptive state for rm_a")
	}

	// A different room keeps its own ladder.
	other := srv.decideAdaptive("rm_b", []rtc.QualityStats{{RTTMillis: 10}}, now)
	if other.Profile.Name != rtc.Profile4K60.Name {
		t.Fatalf("rm_b should start on the top rung, got %s", other.Profile.Name)
	}

	srv.pruneAdaptiveState(map[string]struct{}{"rm_b": {}})
	if _, ok := srv.adaptiveSnapshot("rm_a"); ok {
		t.Fatal("rm_a state should have been pruned")
	}
	if _, ok := srv.adaptiveSnapshot("rm_b"); !ok {
		t.Fatal("rm_b state should have survived pruning")
	}
}

func TestTuneNativeCaptureRestartsEncoderAndRateLimits(t *testing.T) {
	srv, capturer := newAdaptiveServer(t)

	if err := srv.startCapture(protocol.StartCaptureRequest{
		DisplayID:   "display-0",
		TargetFPS:   30,
		BitrateKbps: 4500,
	}, false); err != nil {
		t.Fatalf("startCapture: %v", err)
	}
	if !capturer.IsRunning() {
		t.Fatal("capture should be running")
	}

	now := time.Now()
	srv.tuneNativeCapture(rtc.Profile720p15, now, false)

	opts, ok := capturer.lastStart()
	if !ok {
		t.Fatal("expected a capture restart")
	}
	if opts.BitrateKbps != rtc.Profile720p15.BitrateKbps || opts.TargetFPS != rtc.Profile720p15.TargetFPS {
		t.Fatalf("encoder was not retuned: %+v", opts)
	}

	before := len(capturer.starts)
	srv.tuneNativeCapture(rtc.ProfileStaticClarity, now.Add(time.Second), false)
	if len(capturer.starts) != before {
		t.Fatal("a second tune inside the interval must be skipped")
	}

	srv.tuneNativeCapture(rtc.ProfileStaticClarity, now.Add(adaptiveCaptureTuneInterval+time.Second), false)
	if len(capturer.starts) != before+1 {
		t.Fatal("a tune after the interval must restart the encoder")
	}
}

type fakeLiveTunerCapturer struct {
	fakeCapturer
	tuned [][2]int
}

func (f *fakeLiveTunerCapturer) Tune(fps, bitrateKbps int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tuned = append(f.tuned, [2]int{fps, bitrateKbps})
	return nil
}

func TestTuneNativeCapturePrefersLiveTunerWithoutRestart(t *testing.T) {
	capturer := &fakeLiveTunerCapturer{}
	srv := NewServer(ServerConfig{
		Version:   "0.1.0-test",
		Manager:   NewManager(ManagerConfig{HostName: "live-tune-host"}),
		Node:      nodeReturning(ownerLogin),
		Capturer:  capturer,
		EnableRTC: true,
	})
	t.Cleanup(func() { _ = srv.Close() })

	if err := srv.startCapture(protocol.StartCaptureRequest{
		DisplayID:   "display-0",
		TargetFPS:   30,
		BitrateKbps: 4500,
	}, false); err != nil {
		t.Fatalf("startCapture: %v", err)
	}
	startsBefore := len(capturer.starts)
	srv.tuneNativeCapture(rtc.Profile720p15, time.Now(), false)
	if len(capturer.starts) != startsBefore {
		t.Fatalf("expected live tuner to avoid capture restart, starts=%d want %d", len(capturer.starts), startsBefore)
	}
	if len(capturer.tuned) != 1 || capturer.tuned[0] != [2]int{rtc.Profile720p15.TargetFPS, rtc.Profile720p15.BitrateKbps} {
		t.Fatalf("unexpected live tune calls: %+v", capturer.tuned)
	}
}

func TestTuneNativeCaptureIgnoresIdleCapture(t *testing.T) {
	srv, capturer := newAdaptiveServer(t)

	srv.tuneNativeCapture(rtc.Profile720p15, time.Now(), false)
	if len(capturer.starts) != 0 {
		t.Fatal("nothing should start when capture was never running")
	}
}

func TestEvaluateAdaptiveIsSafeWithoutRooms(t *testing.T) {
	srv, _ := newAdaptiveServer(t)
	srv.evaluateAdaptive() // must not panic with no active rooms

	// A publisher override with no connected publisher is a no-op, not an error.
	srv.sendPublisherQualityOverride("rm_missing", rtc.Profile720p15, time.Now())
}

func TestAdaptiveLoopStartStop(t *testing.T) {
	srv, _ := newAdaptiveServer(t)

	srv.startAdaptiveLoop()
	srv.startAdaptiveLoop() // idempotent

	srv.adaptiveMu.Lock()
	running := srv.adaptiveStop != nil
	srv.adaptiveMu.Unlock()
	if !running {
		t.Fatal("adaptive loop should be running")
	}

	srv.stopAdaptiveLoop()
	srv.adaptiveMu.Lock()
	stopped := srv.adaptiveStop == nil
	srv.adaptiveMu.Unlock()
	if !stopped {
		t.Fatal("adaptive loop should be stopped")
	}
}

func TestMediaPathCongestedIgnoresIdleBitrateAndRelayedHealthyLinks(t *testing.T) {
	if mediaPathCongested([]rtc.QualityStats{{BitrateKbps: 400, RTTMillis: 15, RelayedViaDERP: false}}) {
		t.Fatal("idle/camera bitrate < 2500 kbps must not trigger file transfer throttling")
	}
	if mediaPathCongested([]rtc.QualityStats{{BitrateKbps: 1500, RTTMillis: 80, RelayedViaDERP: true}}) {
		t.Fatal("healthy relayed path without loss or high RTT must not throttle file transfers")
	}
	if !mediaPathCongested([]rtc.QualityStats{{RTTMillis: 240}}) {
		t.Fatal("high RTT >= 200ms should trigger screen-share congestion pacing")
	}
	if !mediaPathCongested([]rtc.QualityStats{{PacketLossRatio: 0.05}}) {
		t.Fatal("packet loss >= 4% should trigger screen-share congestion pacing")
	}
}

func TestExpiredRoomRejectsMessagesAndReleasesOnlyItsResources(t *testing.T) {
	now := time.Now().UTC()
	m := NewManager(ManagerConfig{Now: func() time.Time { return now }})
	capturer := &fakeCapturer{running: true}
	s := NewServer(ServerConfig{Manager: m, Capturer: capturer, EnableRTC: true, Injector: &recordingLocalInjector{}})
	t.Cleanup(func() { _ = s.Close() })
	s.stopAdaptiveLoop() // advance the manager clock deterministically
	a, err := m.CreateRoom(protocol.CreateRoomRequest{TTLMinutes: 5})
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.CreateRoom(protocol.CreateRoomRequest{TTLMinutes: 10})
	if err != nil {
		t.Fatal(err)
	}
	pa := approvedClipboardPeer(t, s, a, "A", true)
	pb := approvedClipboardPeer(t, s, b, "B", true)
	client := captureClipboardClient(t, s, a.ID, pa.ID)
	if _, err := s.issueParticipantSession(a.ID, pa.ID); err != nil {
		t.Fatal(err)
	}
	s.appendChatMessage(a.ID, protocol.ChatMessage{RoomID: a.ID, Body: "private"})
	s.clipboardHistory = []protocol.ClipboardEvent{{RoomID: a.ID}, {RoomID: b.ID}}
	now = a.ExpiresAt
	if m.ActiveRoomCount() != 1 || len(m.ListRooms()) != 1 || m.isApproved(a.ID, pa.ID) {
		t.Fatal("room was still active at its exact deadline")
	}
	if err := s.rtc.Router().Route(t.Context(), a.ID, pa.ID, rtc.ChannelChat, []byte(`{"body":"late"}`)); err == nil {
		t.Fatal("expired room accepted a message before periodic cleanup")
	}
	s.expireRooms(t.Context())
	s.expireRooms(t.Context())
	if s.inputGuard.CanInject(pa.ID) || !s.inputGuard.CanInject(pb.ID) || !capturer.IsRunning() {
		t.Fatal("expiry did not isolate the two rooms' live resources")
	}
	if len(client.send) != 1 || !(<-client.send).disconnect || len(s.participantSessions) != 0 || len(s.chatByRoom[a.ID]) != 0 {
		t.Fatal("expired socket, session or chat history retained")
	}
	if len(s.clipboardHistory) != 1 || s.clipboardHistory[0].RoomID != b.ID {
		t.Fatal("incorrect clipboard history after expiry")
	}
	now = b.ExpiresAt
	s.expireRooms(t.Context())
	if capturer.IsRunning() || s.inputGuard.CanInject(pb.ID) || len(m.expiredRoomIDs()) != 0 {
		t.Fatal("last room did not release resources")
	}
}

func TestAdaptiveSharedCaptureIncludesSteadyRoomAndRecoversOnLeave(t *testing.T) {
	s, capturer := newAdaptiveServer(t)
	s.stopAdaptiveLoop()
	for _, roomID := range []string{"constrained", "fast"} {
		peer, err := rtc.NewPionPeerSession(rtc.PionPeerConfig{PeerID: roomID})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = peer.Close() })
		offer, err := peer.CreateOffer(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.rtc.HandleOffer(t.Context(), roomID, roomID, offer); err != nil {
			t.Fatal(err)
		}
	}
	s.applyManualQualityOverride("constrained", "low", time.Now())
	if err := s.startCapture(protocol.StartCaptureRequest{DisplayID: "display-0", TargetFPS: 30}, true); err != nil {
		t.Fatal(err)
	}
	s.evaluateAdaptive()
	if got, _ := capturer.lastStart(); got.TargetFPS != rtc.Profile720p15.TargetFPS {
		t.Fatalf("steady low profile was ignored: %+v", got)
	}
	s.rtc.RemovePeer("constrained", "constrained")
	s.evaluateAdaptive()
	if got, _ := capturer.lastStart(); got.TargetFPS != rtc.Profile720p15.TargetFPS {
		t.Fatal("cooldown bypassed")
	}
	elapse := func() {
		s.adaptiveMu.Lock()
		s.lastCaptureTune = time.Now().Add(-2 * adaptiveCaptureTuneInterval)
		s.adaptiveMu.Unlock()
	}
	elapse()
	s.evaluateAdaptive()
	if got, _ := capturer.lastStart(); got.TargetFPS != rtc.Profile4K60.TargetFPS {
		t.Fatalf("remaining room did not recover after cooldown: %+v", got)
	}
	starts := len(capturer.starts)
	elapse()
	s.evaluateAdaptive()
	if len(capturer.starts) != starts {
		t.Fatal("steady encoder restarted unnecessarily")
	}
}

func TestExplicitPatternMaintainsRequestedRate(t *testing.T) {
	s, capturer := newAdaptiveServer(t)
	s.stopAdaptiveLoop()
	req := protocol.StartCaptureRequest{AllowTestPattern: true, TargetFPS: 12, BitrateKbps: 1400}
	if err := s.startCapture(req, true); err != nil {
		t.Fatal(err)
	}
	s.tuneNativeCapture(rtc.Profile4K60, time.Now(), false)
	if got, ok := capturer.lastStart(); !ok || len(capturer.starts) != 1 || got.TargetFPS != 12 || got.BitrateKbps != 1400 {
		t.Fatal("automatic quality switch restarted the calibration stream")
	}
	s.tuneNativeCapture(rtc.Profile720p15, time.Now(), true)
	if got, ok := capturer.lastStart(); !ok || got.TargetFPS != rtc.Profile720p15.TargetFPS || !got.AllowTestPattern {
		t.Fatal("manual override must preserve synthetic input")
	}
}
