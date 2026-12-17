package signaling

import (
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

func TestSteerTargetAndDue(t *testing.T) {
	for _, tc := range []struct {
		name                string
		rung, capKbps, want int
	}{
		{"unmeasured", 20000, 0, 20000},
		{"room to spare", 20000, 30000, 20000},
		{"link carries less", 20000, 9000, 9000},
		{"floor", 20000, 100, steerMinKbps},
		{"never above rung", 300, 100, 300},
	} {
		if got := steerTarget(tc.rung, tc.capKbps); got != tc.want {
			t.Errorf("%s: steerTarget(%d, %d) = %d, want %d", tc.name, tc.rung, tc.capKbps, got, tc.want)
		}
	}
	now := time.Now()
	for _, tc := range []struct {
		name          string
		current, want int
		since         time.Duration
		due           bool
	}{
		{"unchanged", 10000, 10000, time.Hour, false},
		{"small wobble", 10000, 9600, 0, false},
		{"immediate drop", 10000, 9000, 0, true},
		{"small rise noise", 10000, 10500, time.Hour, false},
		{"rise too soon", 10000, 12000, time.Second, false},
		{"rise after interval", 10000, 12000, steerRiseInterval, true},
	} {
		if got := steerDue(tc.current, tc.want, now.Add(-tc.since), now); got != tc.due {
			t.Errorf("%s: steerDue(%d -> %d after %s) = %v, want %v", tc.name, tc.current, tc.want, tc.since, got, tc.due)
		}
	}
}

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
	srv.steerTo(30000, now.Add(time.Second))
	if len(tuned()) != 1 {
		t.Fatalf("rose too soon: %v", tuned())
	}
	srv.steerTo(30000, now.Add(steerRiseInterval))
	if got := tuned(); len(got) != 2 || got[1] != [2]int{60, 20000} {
		t.Fatalf("recovery: %v", got)
	}
	srv.captureMu.RLock()
	rung := srv.captureReq.BitrateKbps
	srv.captureMu.RUnlock()
	if rung != 20000 {
		t.Fatalf("steering changed the rung to %d", rung)
	}

	srv.steerTo(5000, now.Add(10*time.Second))
	srv.tuneNativeCapture(rtc.Profile1080p30, now.Add(time.Minute), false)
	got := tuned()
	if last := got[len(got)-1]; last != [2]int{rtc.Profile1080p30.TargetFPS, 5000} {
		t.Fatalf("new rung tuned to %v, want 5000 kbps", last)
	}
}
