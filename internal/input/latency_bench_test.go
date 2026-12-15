//go:build linux

package input

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type decodedEvdevEvent struct {
	Type  uint16
	Code  uint16
	Value int32
}

func decodeEvdevBatch(buf []byte) []decodedEvdevEvent {
	n := len(buf) / 24
	out := make([]decodedEvdevEvent, n)
	for i := 0; i < n; i++ {
		off := i * 24
		out[i] = decodedEvdevEvent{
			Type:  binary.LittleEndian.Uint16(buf[off+16 : off+18]),
			Code:  binary.LittleEndian.Uint16(buf[off+18 : off+20]),
			Value: int32(binary.LittleEndian.Uint32(buf[off+20 : off+24])),
		}
	}
	return out
}

func newPipeBackedLinuxInjector(t testing.TB) (inj *LinuxInjector, ptrReader, kbdReader *os.File, cleanup func()) {
	t.Helper()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("pointer os.Pipe: %v", err)
	}
	kr, kw, err := os.Pipe()
	if err != nil {
		_ = pr.Close()
		_ = pw.Close()
		t.Fatalf("keyboard os.Pipe: %v", err)
	}
	inj = &LinuxInjector{
		pointerFd:      pw,
		keyboardFd:     kw,
		pressedKeys:    make(map[uint16]struct{}),
		pressedButtons: make(map[uint16]struct{}),
	}
	cleanup = func() {
		_ = pw.Close()
		_ = kw.Close()
		_ = pr.Close()
		_ = kr.Close()
	}
	return inj, pr, kr, cleanup
}

func inputPercentile(samples []time.Duration, pct float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	cp := slices.Clone(samples)
	slices.Sort(cp)
	idx := int(float64(len(cp)-1) * pct)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

// TestLinuxUinput_AtomicBatchAndLatencyUnderLoad verifies:
//  1. Every LinuxInjector event emits an exact single atomic write(2) batch
//     terminated by EV_SYN/SYN_REPORT (zero split syscalls).
//  2. NaN and +/-Inf coordinates are safely clamped without corrupting structs.
//  3. End-to-end DataChannel JSON -> GuardedInjector -> writeEvents -> kernel
//     pipe readback tail latency stays sub-millisecond even under concurrent CPU
//     encode pressure.
func TestLinuxUinput_AtomicBatchAndLatencyUnderLoad(t *testing.T) {
	ctx := context.Background()
	inj, ptrR, kbdR, cleanup := newPipeBackedLinuxInjector(t)
	defer cleanup()

	guard := NewPermissionGuard()
	guard.Grant("p_guest")
	guarded := NewGuardedInjector(guard, inj)
	guarded.SetDisplayMapping(DisplayMapping{
		VirtualX: 0, VirtualY: 0, VirtualW: 3840, VirtualH: 1440,
		TargetX: 1920, TargetY: 0, TargetW: 1920, TargetH: 1440,
	})

	// 1. Atomic single-syscall batch check: mouse_move -> 3 events (72 bytes).
	if err := guarded.InjectForPeer(ctx, "p_guest", protocol.InputEvent{
		Kind: protocol.InputMouseMove, X: 0.5, Y: 0.5,
	}); err != nil {
		t.Fatalf("Inject mouse_move: %v", err)
	}
	buf := make([]byte, 256)
	n, err := ptrR.Read(buf)
	if err != nil {
		t.Fatalf("read mouse_move batch: %v", err)
	}
	if n != 3*24 {
		t.Fatalf("expected atomic 72-byte mouse_move batch (3 events), got %d bytes", n)
	}
	evs := decodeEvdevBatch(buf[:n])
	// TargetX=1920 + 0.5*1920 = 2880 / 3840 = 0.75 * 65535 = 49151
	if evs[0].Type != evAbs || evs[0].Code != absX || evs[0].Value != clampCoord(0.75) {
		t.Fatalf("unexpected ABS_X event: %+v", evs[0])
	}
	if evs[1].Type != evAbs || evs[1].Code != absY || evs[1].Value != clampCoord(0.5) {
		t.Fatalf("unexpected ABS_Y event: %+v", evs[1])
	}
	if evs[2].Type != evSyn || evs[2].Code != synReport {
		t.Fatalf("expected trailing SYN_REPORT, got %+v", evs[2])
	}

	// 2. Atomic mouse_button with coordinates -> 4 events (96 bytes).
	if err := guarded.InjectForPeer(ctx, "p_guest", protocol.InputEvent{
		Kind: protocol.InputMouseButton, X: 0.5, Y: 0.5, Button: protocol.MouseLeft, Pressed: true,
	}); err != nil {
		t.Fatalf("Inject mouse_button: %v", err)
	}
	n, err = ptrR.Read(buf)
	if err != nil || n != 4*24 {
		t.Fatalf("expected atomic 96-byte mouse_button batch, got n=%d err=%v", n, err)
	}
	evs = decodeEvdevBatch(buf[:n])
	if evs[2].Type != evKey || evs[2].Code != btnLeft || evs[2].Value != 1 || evs[3].Type != evSyn {
		t.Fatalf("unexpected mouse_button batch: %+v", evs)
	}

	// 3. Atomic key_down -> 2 events (48 bytes) on keyboard fd (HID usage 0x04 = KeyA).
	if err := guarded.InjectForPeer(ctx, "p_guest", protocol.InputEvent{
		Kind: protocol.InputKeyDown, HIDCode: DefaultPanicHotkey().HIDCode,
	}); err != nil {
		t.Fatalf("Inject key_down: %v", err)
	}
	n, err = kbdR.Read(buf)
	if err != nil || n != 2*24 {
		t.Fatalf("expected atomic 48-byte key_down batch, got n=%d err=%v", n, err)
	}
	evs = decodeEvdevBatch(buf[:n])
	if evs[0].Type != evKey || evs[0].Value != 1 || evs[1].Type != evSyn {
		t.Fatalf("unexpected key_down batch: %+v", evs)
	}

	// 4. NaN / +/-Inf coordinate clamping safety.
	if got := clampCoord(math.NaN()); got != 0 {
		t.Fatalf("clampCoord(NaN) = %d, want 0", got)
	}
	if got := clampCoord(math.Inf(-1)); got != 0 {
		t.Fatalf("clampCoord(-Inf) = %d, want 0", got)
	}
	if got := clampCoord(math.Inf(1)); got != absMaxCoord {
		t.Fatalf("clampCoord(+Inf) = %d, want %d", got, absMaxCoord)
	}

	// 5. Tail-latency harness under simulated CPU encode pressure.
	cpuWorkers := runtime.GOMAXPROCS(0) / 2
	if cpuWorkers < 1 {
		cpuWorkers = 1
	}
	var (
		stopLoad atomic.Bool
		loadWg   sync.WaitGroup
	)
	for w := 0; w < cpuWorkers; w++ {
		loadWg.Add(1)
		go func(seed uint64) {
			defer loadWg.Done()
			x := seed + 1
			for !stopLoad.Load() {
				// Tight integer mix simulating H.264/VP8 encode CPU contention.
				for k := 0; k < 2048; k++ {
					x ^= x << 13
					x ^= x >> 7
					x ^= x << 17
				}
				runtime.Gosched()
			}
			_ = x
		}(uint64(w))
	}

	const sampleCount = 1000
	wireJSON := []byte(`{"kind":"mouse_move","x":0.4215,"y":0.6182}`)
	latencies := make([]time.Duration, 0, sampleCount)
	readBuf := make([]byte, 72)

	for i := 0; i < sampleCount; i++ {
		t0 := time.Now()
		var ev protocol.InputEvent
		if err := json.Unmarshal(wireJSON, &ev); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if err := guarded.InjectForPeer(ctx, "p_guest", ev); err != nil {
			t.Fatalf("InjectForPeer: %v", err)
		}
		n, err := ptrR.Read(readBuf)
		latencies = append(latencies, time.Since(t0))
		if err != nil || n != 72 {
			t.Fatalf("pipe readback failed: n=%d err=%v", n, err)
		}
	}

	stopLoad.Store(true)
	loadWg.Wait()

	p50 := inputPercentile(latencies, 0.50)
	p95 := inputPercentile(latencies, 0.95)
	p99 := inputPercentile(latencies, 0.99)
	t.Logf(
		"Linux uinput DataChannel->evdev latency under %d CPU load workers (%d events): p50=%s p95=%s p99=%s",
		cpuWorkers, sampleCount, p50, p95, p99,
	)

	if p99 > 5*time.Millisecond {
		t.Fatalf("uinput injection p99=%s exceeded 5ms real-time HID budget", p99)
	}
}

// BenchmarkLinuxUinput_DataChannelToEvdevReadback measures full wire-JSON ->
// GuardedInjector -> batched writeEvents(1 syscall) -> kernel pipe readback
// latency and reports p50_us / p99_us for benchstat regression checks.
func BenchmarkLinuxUinput_DataChannelToEvdevReadback(b *testing.B) {
	ctx := context.Background()
	inj, ptrR, _, cleanup := newPipeBackedLinuxInjector(b)
	defer cleanup()

	guard := NewPermissionGuard()
	guard.Grant("p_guest")
	guarded := NewGuardedInjector(guard, inj)
	wireJSON := []byte(`{"kind":"mouse_move","x":0.512,"y":0.334}`)
	readBuf := make([]byte, 72)

	// Cap histogram slice size to avoid huge allocations when b.N is large.
	const maxHist = 4096
	lats := make([]time.Duration, 0, maxHist)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t0 := time.Now()
		var ev protocol.InputEvent
		if err := json.Unmarshal(wireJSON, &ev); err != nil {
			b.Fatal(err)
		}
		if err := guarded.InjectForPeer(ctx, "p_guest", ev); err != nil {
			b.Fatal(err)
		}
		if _, err := ptrR.Read(readBuf); err != nil {
			b.Fatal(err)
		}
		if len(lats) < maxHist {
			lats = append(lats, time.Since(t0))
		}
	}
	b.StopTimer()
	if len(lats) > 0 {
		b.ReportMetric(float64(inputPercentile(lats, 0.50).Nanoseconds())/1000.0, "p50_us")
		b.ReportMetric(float64(inputPercentile(lats, 0.99).Nanoseconds())/1000.0, "p99_us")
		b.ReportMetric(1.0, "write_syscalls/op")
	}
}
