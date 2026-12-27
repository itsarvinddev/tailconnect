package capture

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWinSupervisorHelperProcess(t *testing.T) {
	mode := os.Getenv("TAILCONNECT_WIN_SUPERVISOR_HELPER")
	if mode == "" {
		return
	}
	send := func() {
		_ = encodeWinNativeFrame(os.Stdout, VideoFrame{Codec: "h264", Data: []byte{0, 0, 0, 1, 0x65, 0x88}, KeyFrame: true})
	}
	switch mode {
	case "fail":
		fmt.Fprintln(os.Stderr, "no encoder available")
		os.Exit(24)
	case "hang":
		time.Sleep(time.Minute)
	case "freeze":
		send()
		time.Sleep(time.Minute)
	case "one":
		send()
	case "stream":
		for range 1000 {
			send()
			time.Sleep(10 * time.Millisecond)
		}
	}
	os.Exit(0)
}

func startSupervisorHelper(ctx context.Context, mode string) (*winNativeBridgeSession, error) {
	return startWinNativeBridgeSession(ctx, os.Args[0], []string{"-test.run=^TestWinSupervisorHelperProcess$"}, "display-0", func(cmd *exec.Cmd) {
		cmd.Env = append(os.Environ(), "TAILCONNECT_WIN_SUPERVISOR_HELPER="+mode)
	})
}

func TestWinNativeSupervisorMovesPastBrokenEncoders(t *testing.T) {
	for _, mode := range []string{"fail", "hang", "freeze"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			var tried []winNativeRung
			var fallbacks winNativeFallbacks
			good := 0
			s := winNativeSupervisor{
				rungs:     winNativeRungs("h265", false, true),
				fallbacks: &fallbacks,
				start: func(r winNativeRung) (*winNativeBridgeSession, error) {
					if len(tried) == 0 || tried[len(tried)-1] != r {
						tried = append(tried, r)
					}
					if r.Codec == "h265" {
						return startSupervisorHelper(ctx, mode)
					}
					return startSupervisorHelper(ctx, "stream")
				},
				paused:    func() bool { return false },
				onSession: func(*winNativeBridgeSession) {},
				onFrame: func(VideoFrame) {
					if tried[len(tried)-1].Codec == "h264" {
						if good++; good == 5 {
							cancel()
						}
					}
				},
				firstFrame: 3 * time.Second, stall: time.Second, healthy: time.Minute,
			}
			s.run(ctx)
			if good < 5 {
				t.Fatalf("never reached a working encoder, tried %v, last failure %q", tried, fallbacks.lastReason())
			}
			if want := []winNativeRung{{Codec: "h265"}, {Codec: "h264"}}; !reflect.DeepEqual(tried, want) {
				t.Fatalf("tried %v, want %v", tried, want)
			}
			if fallbacks.usable(winNativeRung{Codec: "h265"}, time.Now()) {
				t.Fatal("the broken HEVC encoder is still offered")
			}
			if mode == "fail" && !strings.Contains(fallbacks.lastReason(), "no encoder available") {
				t.Fatalf("the helper's own message was lost: %q", fallbacks.lastReason())
			}
		})
	}
}

func TestWinNativeSupervisorReturnsWhenEveryRungFails(t *testing.T) {
	var fallbacks winNativeFallbacks
	starts := 0
	s := winNativeSupervisor{
		rungs:     winNativeRungs("h264", false, true),
		fallbacks: &fallbacks,
		start: func(winNativeRung) (*winNativeBridgeSession, error) {
			starts++
			return nil, exec.ErrNotFound
		},
		paused: func() bool { return false },
	}
	s.run(t.Context())
	if starts != 3 || len(fallbacks.filter(s.rungs, time.Now())) != 0 {
		t.Fatalf("starts = %d, still usable = %v", starts, fallbacks.filter(s.rungs, time.Now()))
	}
}

func TestWinNativeSupervisorSecureDesktopDoesNotCondemnEncoder(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var fallbacks winNativeFallbacks
	var secure atomic.Bool
	secure.Store(true)
	starts, frames := 0, 0
	s := winNativeSupervisor{
		rungs:     winNativeRungs("h264", false, true),
		fallbacks: &fallbacks,
		start: func(r winNativeRung) (*winNativeBridgeSession, error) {
			if starts++; starts == 1 {
				time.AfterFunc(500*time.Millisecond, func() { secure.Store(false) })
				return startSupervisorHelper(ctx, "fail")
			}
			if r != (winNativeRung{Codec: "h264"}) {
				t.Errorf("moved to %v after a lock screen", r)
			}
			return startSupervisorHelper(ctx, "stream")
		},
		paused:    secure.Load,
		onSession: func(*winNativeBridgeSession) {},
		onFrame: func(VideoFrame) {
			if frames++; frames == 3 {
				cancel()
			}
		},
		firstFrame: 10 * time.Second, stall: 5 * time.Second, healthy: time.Minute,
	}
	s.run(ctx)
	if starts != 2 || frames != 3 {
		t.Fatalf("starts = %d, frames = %d", starts, frames)
	}
}

func TestWinNativeSupervisorLimitsQuickRestarts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	starts := 0
	s := winNativeSupervisor{
		rungs:     []winNativeRung{{Codec: "h264"}},
		fallbacks: &winNativeFallbacks{},
		start: func(winNativeRung) (*winNativeBridgeSession, error) {
			starts++
			return startSupervisorHelper(ctx, "one")
		},
		paused:     func() bool { return false },
		onSession:  func(*winNativeBridgeSession) {},
		onFrame:    func(VideoFrame) {},
		firstFrame: 10 * time.Second, stall: 5 * time.Second, healthy: time.Minute,
	}
	s.run(ctx)
	if ctx.Err() != nil || starts != winNativeQuickExitLimit {
		t.Fatalf("starts = %d, want %d (%v)", starts, winNativeQuickExitLimit, ctx.Err())
	}
}

func TestWinNativeFallbackMemory(t *testing.T) {
	now := time.Now()
	var f winNativeFallbacks
	hevc, h264 := winNativeRung{Codec: "h265"}, winNativeRung{Codec: "h264"}
	f.markFailed(hevc, "x", now)
	f.markFailed(h264, "y", now)
	if f.usable(hevc, now) || f.usable(h264, now) || !f.usable(winNativeRung{Codec: "h264", Software: true}, now) {
		t.Fatal("failed rungs must be skipped and untried rungs kept")
	}
	later := now.Add(winNativeFallbackMemory + time.Second)
	if f.usable(hevc, later) || !f.usable(h264, later) {
		t.Fatal("only H.264 failures expire")
	}
	f.forgetH264()
	if !f.usable(h264, now) || f.usable(hevc, now) {
		t.Fatal("forgetH264 must keep the HEVC failure")
	}
}

func TestWinNativeRungFlags(t *testing.T) {
	rungs := winNativeRungs("h264", true, true)
	if len(rungs) != 4 || rungs[0] != (winNativeRung{Codec: "h265", HDR: true}) {
		t.Fatalf("HDR rungs = %v", rungs)
	}
	args := buildWinNativeCaptureArgs(winNativeCaptureSpec{DisplayID: `\\.\DISPLAY2`, Codec: "h264", Software: true, GDI: true})
	for _, want := range []string{`\\.\DISPLAY2`, "--software-encoder", "--force-gdi"} {
		if !slices.Contains(args, want) {
			t.Fatalf("missing %q in %v", want, args)
		}
	}
	plain := buildWinNativeCaptureArgs(winNativeCaptureSpec{Codec: "h264"})
	if slices.Contains(plain, "--software-encoder") || slices.Contains(plain, "--force-gdi") {
		t.Fatalf("fallback flags in the default arguments %v", plain)
	}
}

func TestAnnexBParameterSetsRepeatOnKeyframes(t *testing.T) {
	sc := []byte{0, 0, 0, 1}
	join := func(nals ...[]byte) (out []byte) {
		for _, n := range nals {
			out = append(append(out, sc...), n...)
		}
		return out
	}
	for name, tc := range map[string]struct {
		codec      string
		sets       [][]byte
		idr, delta []byte
	}{
		"h264": {"h264", [][]byte{{0x67, 1, 2}, {0x68, 3}}, []byte{0x65, 9}, []byte{0x41, 9}},
		"h265": {"h265", [][]byte{{0x40, 1, 7}, {0x42, 1, 8}, {0x44, 1, 9}}, []byte{0x26, 1, 5}, []byte{0x02, 1, 5}},
	} {
		t.Run(name, func(t *testing.T) {
			var p annexBParameterSets
			full := join(append(slices.Clone(tc.sets), tc.idr)...)
			run := func(data []byte, key bool, want []byte) {
				t.Helper()
				f := VideoFrame{Codec: tc.codec, Data: slices.Clone(data), KeyFrame: key}
				p.ensure(&f)
				if !bytes.Equal(f.Data, want) {
					t.Fatalf("got % x, want % x", f.Data, want)
				}
			}
			run(full, true, full)
			run(join(tc.delta), false, join(tc.delta))
			run(join(tc.idr), true, full)
		})
	}
}
