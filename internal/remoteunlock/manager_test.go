package remoteunlock

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailassist/internal/capture"
	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/protocol"
)

type fakeBridge struct {
	mu          sync.Mutex
	requests    []request
	status      Status
	ttl         int
	rejectRenew bool
	handler     func(capture.VideoFrame)
}

func (b *fakeBridge) Call(ctx context.Context, r request) (response, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.requests = append(b.requests, r)
	out := response{OK: true, Status: b.status}
	if r.Operation == "acquire" {
		out.Token = strings.Repeat("t", 44)
		out.TTLMS = b.ttl
		if out.TTLMS == 0 {
			out.TTLMS = 15000
		}
	}
	if r.Operation == "renew" && b.rejectRenew {
		return response{}, errors.New("connection lost")
	}
	return out, nil
}
func (b *fakeBridge) SetFrameHandler(fn func(capture.VideoFrame)) {
	b.mu.Lock()
	b.handler = fn
	b.mu.Unlock()
}
func (b *fakeBridge) Close() error { return nil }
func (b *fakeBridge) ops() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, r := range b.requests {
		out = append(out, r.Operation)
	}
	return out
}
func newTestManager(b *fakeBridge) *Manager { return &Manager{rpc: b} }
func TestControlRequiresLeaseAndRevokeDropsAuthority(t *testing.T) {
	b := &fakeBridge{}
	m := newTestManager(b)
	defer m.Close()
	ctx := context.Background()
	event := protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: 0x04}
	if err := m.Inject(ctx, event); !errors.Is(err, ErrNoLease) {
		t.Fatalf("unleased event: %v", err)
	}
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Inject(ctx, event); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	sent := b.requests[len(b.requests)-1]
	b.mu.Unlock()
	if sent.Event["keycode"] != uint16(0) || sent.Token == "" {
		t.Fatalf("wrong key translation/authority: %#v", sent)
	}
	if err := m.Revoke(ctx); err != nil {
		t.Fatal(err)
	}
	if m.Active() {
		t.Fatal("lease stayed active")
	}
	if err := m.Inject(ctx, event); !errors.Is(err, ErrNoLease) {
		t.Fatalf("event after revoke: %v", err)
	}
	if got := b.ops(); !reflect.DeepEqual(got, []string{"acquire", "input", "revoke"}) {
		t.Fatalf("unexpected RPC: %v", got)
	}
}
func TestInvalidInputNeverReachesHelper(t *testing.T) {
	b := &fakeBridge{}
	m := newTestManager(b)
	defer m.Close()
	if err := m.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, e := range []protocol.InputEvent{{Kind: protocol.InputMouseMove, X: 2}, {Kind: protocol.InputTypeText, Text: strings.Repeat("x", 4097)}, {Kind: protocol.InputKeyDown, HIDCode: 0xffff}} {
		if err := m.Inject(context.Background(), e); err == nil {
			t.Fatalf("accepted invalid event: %#v", e)
		}
	}
	if got := b.ops(); !reflect.DeepEqual(got, []string{"acquire"}) {
		t.Fatalf("invalid event reached daemon: %v", got)
	}
}
func TestRenewFailureInvalidatesLocalLease(t *testing.T) {
	b := &fakeBridge{ttl: 1000, rejectRenew: true}
	m := newTestManager(b)
	defer m.Close()
	if err := m.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for m.Active() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if m.Active() {
		t.Fatal("failed renewal retained lease")
	}
	if got := b.ops(); !reflect.DeepEqual(got, []string{"acquire", "renew"}) {
		t.Fatalf("unexpected RPC: %v", got)
	}
}
func TestRejectInvalidLeaseDuration(t *testing.T) {
	b := &fakeBridge{ttl: 60000}
	m := newTestManager(b)
	defer m.Close()
	if err := m.Acquire(context.Background()); err == nil || m.Active() {
		t.Fatal("accepted helper lease above hard TTL bound")
	}
}

type fakeInjector struct {
	mu       sync.Mutex
	events   int
	releases int
}

func (i *fakeInjector) BackendName() string { return "base" }
func (i *fakeInjector) Inject(context.Context, protocol.InputEvent) error {
	i.mu.Lock()
	i.events++
	i.mu.Unlock()
	return nil
}
func (i *fakeInjector) ReleaseAll(context.Context) error {
	i.mu.Lock()
	i.releases++
	i.mu.Unlock()
	return nil
}
func TestInjectorPreservesOrdinaryPath(t *testing.T) {
	b := &fakeBridge{status: Status{LockStateKnown: true, InputReady: true, Locked: true}}
	m := newTestManager(b)
	defer m.Close()
	base := &fakeInjector{}
	wrapped := m.WrapInjector(base)
	ctx := context.Background()
	ev := protocol.InputEvent{Kind: protocol.InputMouseMove, X: .5, Y: .5}
	if err := wrapped.Inject(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if wrapped.BackendName() != "base" {
		t.Fatal("base backend changed")
	}
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	m.Status(ctx)
	if err := wrapped.Inject(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if err := wrapped.ReleaseAll(ctx); err != nil {
		t.Fatal(err)
	}
	// base.ReleaseAll runs once on the unlocked->locked transition and once on explicit ReleaseAll.
	if base.events != 1 || base.releases != 2 {
		t.Fatalf("ordinary injector incorrectly used: %#v", base)
	}
	if _, ready, _ := input.ProbeInjector(wrapped); !ready {
		t.Fatal("helper readiness lost")
	}
	if err := m.Revoke(ctx); err != nil {
		t.Fatal(err)
	}
	if err := wrapped.Inject(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if base.events != 2 {
		t.Fatal("normal path failed after revoke")
	}
}

// The test executable acts as a bounded standalone native bridge substitute.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "--bridge" {
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			var r request
			if json.Unmarshal(scanner.Bytes(), &r) != nil {
				os.Exit(1)
			}
			if r.Operation == "exit" {
				os.Exit(0)
			}
			if r.Operation == "stall" {
				time.Sleep(time.Hour)
			}
			if r.Operation == "slow_ping" {
				time.Sleep(120 * time.Millisecond)
			}
			if r.Operation == "acquire" {
				_ = json.NewEncoder(os.Stdout).Encode(response{ID: r.ID, OK: true, Token: strings.Repeat("t", 44), TTLMS: 15000})
				continue
			}
			if r.Operation == "emit_frame" {
				fmt.Println(`{"frame":"AAABZw==","keyframe":true,"duration_ns":33333333,"display_id":"1"}`)
			}
			if r.Operation == "bad_bool" {
				fmt.Printf(`{"id":%d,"ok":true,"status":{"lease_active":0}}`+"\n", r.ID)
				continue
			}
			_ = json.NewEncoder(os.Stdout).Encode(response{ID: r.ID, OK: true, Status: Status{Supported: true, Hint: fmt.Sprintf("pid=%d", os.Getpid())}})
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}
func TestBridgeFramesAndCancellation(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	testPath := filepath.Join(t.TempDir(), "bridge")
	target, err := os.OpenFile(testPath, os.O_CREATE|os.O_WRONLY, 0755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(target, source); err != nil {
		t.Fatal(err)
	}
	if err = target.Close(); err != nil {
		t.Fatal(err)
	}
	p := &processBridge{path: testPath}
	defer p.Close()
	frames := make(chan capture.VideoFrame, 1)
	p.SetFrameHandler(func(f capture.VideoFrame) { frames <- f })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := p.Call(ctx, request{Operation: "emit_frame"})
	if err != nil || !out.OK {
		t.Fatalf("RPC failed: %#v %v", out, err)
	}
	select {
	case f := <-frames:
		if f.Codec != "h264" || !f.KeyFrame || len(f.Data) != 4 {
			t.Fatalf("bad frame: %#v", f)
		}
	case <-ctx.Done():
		t.Fatal("frame not delivered")
	}
	short, end := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer end()
	_, err = p.Call(short, request{Operation: "stall"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hung helper wasn't bounded: %v", err)
	}
	malformed, err := p.Call(ctx, request{Operation: "bad_bool"})
	if err != nil || malformed.OK || !strings.Contains(malformed.Error, "invalid helper response") {
		t.Fatalf("malformed helper reply was not surfaced immediately: %#v %v", malformed, err)
	}
}
func TestBridgeRejectsUnsafeExecutable(t *testing.T) {
	p := &processBridge{path: t.TempDir()}
	defer p.Close()
	if _, err := p.Call(context.Background(), request{Operation: "status"}); err == nil {
		t.Fatal("accepted directory as helper")
	}
}

type delayedAcquireBridge struct {
	*fakeBridge
	entered chan struct{}
	release chan struct{}
}

func (b *delayedAcquireBridge) Call(ctx context.Context, r request) (response, error) {
	if r.Operation == "acquire" {
		close(b.entered)
		<-b.release
	}
	return b.fakeBridge.Call(ctx, r)
}
func TestRevocationCannotBeOvertakenByLateAcquisition(t *testing.T) {
	b := &delayedAcquireBridge{fakeBridge: &fakeBridge{}, entered: make(chan struct{}), release: make(chan struct{})}
	m := &Manager{rpc: b}
	defer m.Close()
	done := make(chan error, 1)
	go func() { done <- m.Acquire(context.Background()) }()
	<-b.entered
	before := time.Now()
	if err := m.Revoke(context.Background()); err != nil {
		t.Fatal(err)
	}
	if time.Since(before) > 100*time.Millisecond {
		t.Fatal("revocation waited for native acquisition")
	}
	close(b.release)
	select {
	case err := <-done:
		if !errors.Is(err, ErrNoLease) {
			t.Fatalf("late grant accepted: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("acquisition did not finish")
	}
	if m.Active() {
		t.Fatal("late grant restored revoked authority")
	}
	if got := b.ops(); !reflect.DeepEqual(got, []string{"acquire", "revoke"}) {
		t.Fatalf("late native token was not released: %v", got)
	}
}

func TestStatusReportsUnknownConsoleLockStateExplicitly(t *testing.T) {
	b := &fakeBridge{status: Status{Supported: true, Connected: true, Locked: true, LockStateKnown: false, CaptureReady: false, Hint: "console lock state is unknown"}}
	m := newTestManager(b)
	defer m.Close()
	status := m.Status(context.Background())
	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err = json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["lock_state_known"] != false || wire["locked"] != true || status.CaptureReady {
		t.Fatalf("unknown console state was hidden: %s", raw)
	}
	b.mu.Lock()
	b.status.LockStateKnown = true
	b.status.Locked = false
	b.mu.Unlock()
	if got := m.Status(context.Background()); !got.LockStateKnown || got.Locked {
		t.Fatalf("known unlocked status lost: %+v", got)
	}
}

func makeTestBridgeBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	testPath := filepath.Join(t.TempDir(), "bridge")
	target, err := os.OpenFile(testPath, os.O_CREATE|os.O_WRONLY, 0755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(target, source); err != nil {
		target.Close()
		t.Fatal(err)
	}
	if err = target.Close(); err != nil {
		t.Fatal(err)
	}
	return testPath
}

func TestLeasedInjectorReleasesHeldKeysOnLockTransitions(t *testing.T) {
	b := &fakeBridge{status: Status{LockStateKnown: true, InputReady: true, Locked: false}}
	m := newTestManager(b)
	defer m.Close()
	base := &fakeInjector{}
	wrapped := m.WrapInjector(base)
	ctx := context.Background()
	keyDown := protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: 0x04}

	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	m.Status(ctx)

	// Start unlocked -> base injector handles key_down.
	if err := wrapped.Inject(ctx, keyDown); err != nil {
		t.Fatal(err)
	}
	if base.events != 1 || base.releases != 0 {
		t.Fatalf("unexpected base counts before lock: %+v", base)
	}

	// Transition unlocked -> locked: outgoing base injector must release held keys.
	b.mu.Lock()
	b.status.Locked = true
	b.mu.Unlock()
	m.Status(ctx)
	if err := wrapped.Inject(ctx, keyDown); err != nil {
		t.Fatal(err)
	}
	if base.releases != 1 {
		t.Fatalf("base injector did not release keys on lock transition: releases=%d", base.releases)
	}

	// Transition locked -> unlocked (with lease still active): outgoing helper must receive release_all.
	b.mu.Lock()
	b.status.Locked = false
	b.mu.Unlock()
	m.Status(ctx)
	if err := wrapped.Inject(ctx, keyDown); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	var helperInputKinds []any
	for _, r := range b.requests {
		if r.Operation == "input" {
			helperInputKinds = append(helperInputKinds, r.Event["kind"])
		}
	}
	b.mu.Unlock()
	wantKinds := []any{string(protocol.InputKeyDown), string(protocol.InputReleaseAll)}
	if !reflect.DeepEqual(helperInputKinds, wantKinds) {
		t.Fatalf("helper did not receive release_all on unlock transition: got=%v want=%v", helperInputKinds, wantKinds)
	}
	if base.events != 2 {
		t.Fatalf("unlocked event did not route to base: events=%d", base.events)
	}
}

func TestQueuedAndInFlightCancellationPreservesLeaseOwningBridge(t *testing.T) {
	p := &processBridge{path: makeTestBridgeBinary(t)}
	m := &Manager{rpc: p}
	defer m.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	initial := m.Status(ctx)
	if !strings.HasPrefix(initial.Hint, "pid=") {
		t.Fatalf("expected bridge pid hint, got %+v", initial)
	}

	// Hold the gate with a slow_ping RPC while a queued caller cancels.
	slowErr := make(chan error, 1)
	slowResp := make(chan response, 1)
	go func() {
		out, err := p.Call(ctx, request{Operation: "slow_ping"})
		slowResp <- out
		slowErr <- err
	}()
	time.Sleep(20 * time.Millisecond)

	queuedCtx, queuedCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer queuedCancel()
	if _, err := p.Call(queuedCtx, request{Operation: "status"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued caller did not time out: %v", err)
	}
	if err := <-slowErr; err != nil {
		t.Fatalf("queued cancellation broke active RPC: %v", err)
	}
	if out := <-slowResp; out.Status.Hint != initial.Hint {
		t.Fatalf("queued cancellation restarted bridge: before=%s after=%s", initial.Hint, out.Status.Hint)
	}

	// In-flight fast RPC cancellation within drain grace must also preserve the bridge.
	inFlightCtx, inFlightCancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer inFlightCancel()
	if _, err := p.Call(inFlightCtx, request{Operation: "slow_ping"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("in-flight cancelled RPC did not return deadline error: %v", err)
	}

	after := m.Status(ctx)
	if after.Hint != initial.Hint {
		t.Fatalf("bridge process was killed across cancellations: before=%s after=%s", initial.Hint, after.Hint)
	}
	if !m.Active() {
		t.Fatal("lease was unexpectedly dropped while bridge remained alive")
	}
}

func TestBridgeDisconnectImmediatelyClearsManagerToken(t *testing.T) {
	p := &processBridge{path: makeTestBridgeBinary(t)}
	m := &Manager{rpc: p}
	defer m.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	if !m.Active() {
		t.Fatal("lease not active after acquire")
	}

	// Force the child bridge process to exit spontaneously (15s TTL would not renew for 5s).
	_, _ = p.Call(ctx, request{Operation: "exit"})

	deadline := time.Now().Add(time.Second)
	for m.Active() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if m.Active() {
		t.Fatal("stale lease token was not cleared promptly after bridge disconnect")
	}
}
