package signaling

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailassist/internal/capture"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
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
