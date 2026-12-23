package capture

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	winNativeFirstFrameTimeout = 8 * time.Second
	winNativeStallTimeout      = 4 * time.Second
	winNativeHealthyRun        = 5 * time.Second
	winNativeRestartDelay      = 150 * time.Millisecond
	winNativePausePoll         = 250 * time.Millisecond
	winNativeQuickExitLimit    = 3
	winNativeFallbackMemory    = 10 * time.Minute
	winNativeLogBytes          = 2048
)

type winNativeRung struct {
	Codec    string
	HDR      bool
	Software bool
	GDI      bool
}

func (r winNativeRung) String() string {
	parts := []string{r.Codec}
	if r.HDR {
		parts = append(parts, "HDR")
	}
	if r.Software {
		parts = append(parts, "software encoder")
	}
	if r.GDI {
		parts = append(parts, "GDI capture")
	}
	return strings.Join(parts, ", ")
}

func winNativeRungs(codec string, hdr, h264 bool) []winNativeRung {
	var rungs []winNativeRung
	if hdr {
		codec = "h265"
	}
	if codec == "h265" || codec == "av1" {
		rungs = append(rungs, winNativeRung{Codec: codec, HDR: hdr})
	}
	if h264 {
		rungs = append(rungs,
			winNativeRung{Codec: "h264"},
			winNativeRung{Codec: "h264", Software: true},
			winNativeRung{Codec: "h264", Software: true, GDI: true},
		)
	}
	return rungs
}

type winNativeFallbacks struct {
	mu     sync.Mutex
	failed map[winNativeRung]time.Time
	reason string
}

func (f *winNativeFallbacks) markFailed(r winNativeRung, reason string, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed == nil {
		f.failed = make(map[winNativeRung]time.Time)
	}
	f.failed[r] = now
	f.reason = reason
}

func (f *winNativeFallbacks) usableLocked(r winNativeRung, now time.Time) bool {
	at, failed := f.failed[r]
	return !failed || (r.Codec == "h264" && now.Sub(at) > winNativeFallbackMemory)
}

func (f *winNativeFallbacks) usable(r winNativeRung, now time.Time) bool {
	return len(f.filter([]winNativeRung{r}, now)) == 1
}

func (f *winNativeFallbacks) filter(rungs []winNativeRung, now time.Time) []winNativeRung {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []winNativeRung
	for _, r := range rungs {
		if f.usableLocked(r, now) {
			out = append(out, r)
		}
	}
	return out
}

func (f *winNativeFallbacks) forgetH264() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for r := range f.failed {
		if r.Codec == "h264" {
			delete(f.failed, r)
		}
	}
}

func (f *winNativeFallbacks) lastReason() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reason
}

type winNativeLog struct {
	mu  sync.Mutex
	buf []byte
}

func (l *winNativeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	if over := len(l.buf) - winNativeLogBytes; over > 0 {
		l.buf = append(l.buf[:0], l.buf[over:]...)
	}
	return len(p), nil
}

func (l *winNativeLog) tail() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(strings.FieldsFunc(string(l.buf), func(r rune) bool { return r == '\n' || r == '\r' }), "; ")
}

type winNativeSupervisor struct {
	rungs     []winNativeRung
	fallbacks *winNativeFallbacks
	start     func(winNativeRung) (*winNativeBridgeSession, error)
	paused    func() bool
	onSession func(*winNativeBridgeSession)
	onFrame   func(VideoFrame)

	firstFrame, stall, healthy time.Duration
}

func (s *winNativeSupervisor) run(ctx context.Context) {
	quickExits, stalls := 0, 0
	for i := 0; i < len(s.rungs) && ctx.Err() == nil; {
		rung := s.rungs[i]
		began := time.Now()
		frames, paused, err := s.stream(ctx, rung)
		if ctx.Err() != nil {
			return
		}
		if paused {
			s.waitUnpaused(ctx)
			continue
		}
		healthy := frames > 0 && time.Since(began) >= s.healthy+s.stall
		if healthy {
			quickExits = 0
		} else {
			quickExits++
		}
		retry := frames > 0 && quickExits < winNativeQuickExitLimit
		if errors.Is(err, errWinNativeStalled) {
			stalls++
			retry = healthy && stalls < 2
		}
		if retry {
			sleepContext(ctx, winNativeRestartDelay)
			continue
		}
		quickExits, stalls = 0, 0
		s.fallbacks.markFailed(rung, err.Error(), time.Now())
		i++
	}
}

var errWinNativeStalled = errors.New("the capture helper stopped sending frames")

func (s *winNativeSupervisor) stream(ctx context.Context, rung winNativeRung) (frames int, paused bool, err error) {
	sess, err := s.start(rung)
	if err != nil {
		return 0, false, fmt.Errorf("start capture helper: %w", err)
	}
	s.onSession(sess)
	defer s.onSession(nil)

	var stalled, pausedAtStall atomic.Bool
	watchdog := time.AfterFunc(s.firstFrame, func() {
		pausedAtStall.Store(s.paused())
		stalled.Store(true)
		sess.kill()
	})
	for ctx.Err() == nil {
		frame, readErr := sess.NextFrame()
		if readErr != nil {
			err = readErr
			break
		}
		if !watchdog.Reset(s.stall) {
			stalled.Store(true)
			break
		}
		frames++
		s.onFrame(frame)
	}
	watchdog.Stop()
	paused = pausedAtStall.Load() || s.paused()
	sess.kill()
	_ = sess.Close()
	if detail := sess.log.tail(); detail != "" {
		err = fmt.Errorf("the capture helper exited: %s", detail)
	} else {
		err = fmt.Errorf("the capture helper exited: %w", err)
	}
	if stalled.Load() {
		err = errWinNativeStalled
	}
	return frames, paused, err
}

func (s *winNativeSupervisor) waitUnpaused(ctx context.Context) {
	sleepContext(ctx, winNativePausePoll)
	for ctx.Err() == nil && s.paused() {
		sleepContext(ctx, winNativePausePoll)
	}
}

func sleepContext(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

type annexBParameterSets struct {
	sets [h265ParamSetCount][]byte
}

func (p *annexBParameterSets) ensure(frame *VideoFrame) {
	hevc := false
	switch frame.Codec {
	case "h264":
	case "h265", "h265_hdr":
		hevc = true
	default:
		return
	}
	data := frame.Data
	var inline [h265ParamSetCount]bool
	for {
		start, size := findAnnexBStartCode(data)
		if start < 0 || start+size >= len(data) {
			break
		}
		nal := data[start+size:]
		slot := -1
		typ := nal[0] & h264NALTypeMask
		if hevc {
			typ = (nal[0] >> 1) & h265NALTypeMask
			if typ <= h265NALVCLMax {
				break
			}
			if typ <= h265NALPPS {
				slot = int(typ - h265NALVPS)
			}
		} else {
			if typ == h264NALIDRSlice || typ == h264NALNonIDRSlice {
				break
			}
			if typ == h264NALSPS || typ == h264NALPPS {
				slot = int(typ - h264NALSPS)
			}
		}
		end, _ := findAnnexBStartCode(nal)
		if end < 0 {
			end = len(nal)
		}
		if slot >= 0 {
			p.sets[slot] = append(p.sets[slot][:0], nal[:end]...)
			inline[slot] = true
		}
		data = nal[end:]
	}
	if !frame.KeyFrame {
		return
	}
	var prefix []byte
	for i, set := range p.sets {
		if !inline[i] && len(set) > 0 {
			prefix = append(append(prefix, annexBStartCode4...), set...)
		}
	}
	if len(prefix) > 0 {
		frame.Data = append(prefix, frame.Data...)
	}
}

func (s *winNativeBridgeSession) kill() {
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
}
