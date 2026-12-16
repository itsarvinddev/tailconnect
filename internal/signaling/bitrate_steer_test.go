package signaling

import (
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

func TestSteerTargetAndDue(t *testing.T) {
	for _, tc := range []struct{ rung, capKbps, want int }{
		{20000, 0, 20000},     // unmeasured: the rung's own
		{20000, 30000, 20000}, // room to spare
		{20000, 9000, 9000},   // the link carries less
		{20000, 100, steerMinKbps},
		{300, 100, 300}, // never above the rung
	} {
		if got := steerTarget(tc.rung, tc.capKbps); got != tc.want {
			t.Errorf("steerTarget(%d, %d) = %d, want %d", tc.rung, tc.capKbps, got, tc.want)
		}
	}
	now := time.Now()
	for _, tc := range []struct {
		current, want int
		since         time.Duration
		due           bool
	}{
		{10000, 10000, time.Hour, false},
		{10000, 9600, 0, false},          // a 4% wobble
		{10000, 9000, 0, true},           // drops apply at once
		{10000, 10500, time.Hour, false}, // a 5% rise is noise
		{10000, 12000, time.Second, false},
		{10000, 12000, steerRiseInterval, true},
	} {
		if got := steerDue(tc.current, tc.want, now.Add(-tc.since), now); got != tc.due {
			t.Errorf("steerDue(%d -> %d after %s) = %v, want %v", tc.current, tc.want, tc.since, got, tc.due)
		}
	}
}

// The live encoder follows the estimate below the rung and returns to the
// rung when the link recovers. A new rung starts at what the link carries.
func TestSteerFollowsEstimateWithinRung(t *testing.T) {
	capturer := &fakeLiveTunerCapturer{}
	srv := NewServer(ServerConfig{
		Version:   "0.1.0-test",
		Manager:   NewManager(ManagerConfig{HostName: "steer-host"}),
		Node:      nodeReturning(ownerLogin),
		Capturer:  capturer,
		EnableRTC: true,
	})
	t.Cleanup(func() { _ = srv.Close() })
	if err := srv.startCapture(protocol.StartCaptureRequest{DisplayID: "display-0", TargetFPS: 60, BitrateKbps: 20000}, false); err != nil {
		t.Fatalf("startCapture: %v", err)
	}
	tuned := func() [][2]int {
		capturer.mu.Lock()
		defer capturer.mu.Unlock()
		return append([][2]int(nil), capturer.tuned...)
	}
	now := time.Now()

	srv.steerTo(0, now)
	if len(tuned()) != 0 {
		t.Fatalf("retuned without an estimate: %v", tuned())
	}
	srv.steerTo(9000, now)
	if got := tuned(); len(got) != 1 || got[0] != [2]int{60, 9000} {
		t.Fatalf("drop: %v", got)
	}
	// Recovery waits out the rise interval, then returns to the rung.
	srv.steerTo(30000, now.Add(time.Second))
	if len(tuned()) != 1 {
		t.Fatalf("rose too soon: %v", tuned())
	}
	srv.steerTo(30000, now.Add(steerRiseInterval))
	if got := tuned(); len(got) != 2 || got[1] != [2]int{60, 20000} {
		t.Fatalf("recovery: %v", got)
	}
	// The rung is still the ladder's: the request keeps it.
	srv.captureMu.RLock()
	rung := srv.captureReq.BitrateKbps
	srv.captureMu.RUnlock()
	if rung != 20000 {
		t.Fatalf("steering changed the rung to %d", rung)
	}

	// A new rung under a low estimate starts at the estimate.
	srv.steerTo(5000, now.Add(10*time.Second))
	srv.tuneNativeCapture(rtc.Profile1080p30, now.Add(time.Minute), false)
	got := tuned()
	if last := got[len(got)-1]; last != [2]int{rtc.Profile1080p30.TargetFPS, 5000} {
		t.Fatalf("new rung tuned to %v, want 5000 kbps", last)
	}
}
