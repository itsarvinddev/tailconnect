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
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type fakeBridge struct {
	mu          sync.Mutex
	requests    []request
	status      Status
	ttl         int
	rejectRenew bool
	rejectInput bool
	handler     func(capture.VideoFrame)
	// inputErr, when set, is the helper's refusal text for input; onInput
	// runs with the lock held before the reply (e.g. to model an unlock).
	inputErr string
	onInput  func(*fakeBridge)
	mode     string
	// granted is the mode of the last lease; renewMode, when set, replaces
	// it in renew replies.
	granted   string
	renewMode *string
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
		out.Mode = r.Mode
		if b.mode != "" {
			out.Mode = b.mode
		}
		b.granted = out.Mode
	}
	if r.Operation == "renew" {
		out.TTLMS = b.ttl
		if out.TTLMS == 0 {
			out.TTLMS = 15000
		}
		out.Mode = b.granted
		if b.renewMode != nil {
			out.Mode = *b.renewMode
		}
	}
	if r.Operation == "input" && b.onInput != nil {
		b.onInput(b)
	}
	if r.Operation == "input" && b.inputErr != "" {
		return response{Error: b.inputErr}, nil
	}
	if r.Operation == "input" && b.rejectInput {
		return response{Error: "move rejected"}, nil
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
func lockedStatus() Status {
	return Status{Displays: []capture.DisplayInfo{{ID: "cg-1-0", Width: 1440, Height: 900}}, ConsoleSession: "locked", Locked: true, LockStateKnown: true, LeaseActive: true, InputReady: true, Signed: true, Connected: true}
}

func TestControlRequiresLeaseAndRevokeDropsAuthority(t *testing.T) {
	b := &fakeBridge{status: lockedStatus()}
	m := newTestManager(b)
	defer m.Close()
	ctx := context.Background()
	event := protocol.InputEvent{Kind: protocol.InputMouseMove, X: .2, Y: .4}
	if err := m.Inject(ctx, event); !errors.Is(err, ErrNoLease) {
		t.Fatalf("unleased event: %v", err)
	}
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	m.Status(ctx)
	if err := m.Inject(ctx, event); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	sent := b.requests[len(b.requests)-1]
	b.mu.Unlock()
	if sent.Event["x"] != event.X || sent.Event["y"] != event.Y || sent.Token == "" || len(sent.Event) != 3 {
		t.Fatal("wrong pointer event or missing authority")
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
	if got := b.ops(); !reflect.DeepEqual(got, []string{"acquire", "status", "input", "revoke"}) {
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
	for _, e := range []protocol.InputEvent{{Kind: protocol.InputMouseMove, X: 2}, {Kind: protocol.InputTypeText, Text: sampleLetters(4097)}, {Kind: protocol.InputKeyDown, HIDCode: ^sampleKey()}} {
		if err := m.Inject(context.Background(), e); err == nil {
			t.Fatal("accepted invalid event")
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
	b := &fakeBridge{status: Status{ConsoleSession: "desktop", LockStateKnown: true}}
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
	b.status = lockedStatus()
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	m.Status(ctx)
	guard := input.NewPermissionGuard()
	guard.Grant("owner")
	guarded := input.NewGuardedInjector(guard, wrapped)
	if err := guarded.InjectForPeer(ctx, "owner", ev); err != nil {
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
	if err := wrapped.Inject(ctx, ev); !errors.Is(err, ErrNoLease) || base.events != 1 {
		t.Fatal("revoked locked-session input was routed to the ordinary injector")
	}
}

func TestIdleReadinessAndOrdinaryEventsRefreshOnlyStaleStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		desktop := Status{ConsoleSession: "desktop", LockStateKnown: true, Registration: "not_registered"}
		b := &fakeBridge{status: desktop}
		m := newTestManager(b)
		defer m.Close()
		base := &fakeInjector{}
		wrapped := m.WrapInjector(base)
		m.Status(t.Context())
		time.Sleep(3500 * time.Millisecond)
		for range 25 {
			if backend, ready, _ := input.ProbeInjector(wrapped); backend != "base" || !ready {
				t.Fatalf("idle readiness dropped: %s %v", backend, ready)
			}
		}
		if !reflect.DeepEqual(b.ops(), []string{"status", "status"}) {
			t.Fatal("readiness did not share the refreshed status")
		}
		time.Sleep(3500 * time.Millisecond)
		move := protocol.InputEvent{Kind: protocol.InputMouseMove, X: .25, Y: .4}
		for range 100 {
			if err := wrapped.Inject(t.Context(), move); err != nil {
				t.Fatal(err)
			}
		}
		if base.events != 100 || !reflect.DeepEqual(b.ops(), []string{"status", "status", "status"}) {
			t.Fatal("local member input lost, polled per event or granted a lease")
		}
		b.status = lockedStatus()
		time.Sleep(3500 * time.Millisecond)
		if err := wrapped.Inject(t.Context(), move); !errors.Is(err, ErrNoLease) || base.events != 100 {
			t.Fatal("stale desktop input crossed into a locked session")
		}
		if _, ready, _ := input.ProbeInjector(wrapped); ready || m.Active() {
			t.Fatal("unapproved locked session reported ready")
		}
		b.status = desktop
		time.Sleep(3500 * time.Millisecond)
		if backend, ready, _ := input.ProbeInjector(wrapped); !ready || backend != "base" {
			t.Fatal("ordinary desktop did not recover")
		}
	})
}

type idleProbeBridge struct {
	*fakeBridge
	entered chan struct{}
	release chan struct{}
}

func (b *idleProbeBridge) Call(ctx context.Context, r request) (response, error) {
	out, err := b.fakeBridge.Call(ctx, r)
	if r.Operation == "status" {
		b.entered <- struct{}{}
		select {
		case <-ctx.Done():
			return response{}, ctx.Err()
		case <-b.release:
		}
	}
	return out, err
}

func TestConcurrentColdProbesBoundedAndFailClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &idleProbeBridge{fakeBridge: &fakeBridge{status: lockedStatus()}, entered: make(chan struct{}, 16)}
		m := &Manager{rpc: b}
		defer m.Close()
		wrapped := m.WrapInjector(&fakeInjector{})
		var wg sync.WaitGroup
		start := time.Now()
		for range 16 {
			wg.Go(func() {
				if _, ready, _ := input.ProbeInjector(wrapped); ready {
					t.Error("timed-out probe reported ready")
				}
			})
		}
		wg.Wait()
		if time.Since(start) > time.Second || !reflect.DeepEqual(b.ops(), []string{"status"}) {
			t.Fatal("idle probes were not bounded and coalesced")
		}
	})
}

func TestIdlePollCannotAuthorizeLaterGrant(t *testing.T) {
	b := &idleProbeBridge{fakeBridge: &fakeBridge{status: lockedStatus()}, entered: make(chan struct{}, 1), release: make(chan struct{})}
	m := &Manager{rpc: b}
	defer m.Close()
	base := &fakeInjector{}
	wrapped := m.WrapInjector(base)
	ready := make(chan bool, 1)
	go func() {
		_, ok, _ := input.ProbeInjector(wrapped)
		ready <- ok
	}()
	<-b.entered
	if err := m.Acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(b.release)
	if <-ready {
		t.Fatal("a stale idle poll claimed the new lease was ready")
	}
	g := input.NewPermissionGuard()
	g.Grant("peer")
	move := protocol.InputEvent{Kind: protocol.InputMouseMove, X: .25, Y: .4}
	if err := input.NewGuardedInjector(g, wrapped).InjectForPeer(t.Context(), "peer", move); !errors.Is(err, ErrNoLease) ||
		base.events != 0 || !reflect.DeepEqual(b.ops(), []string{"status", "acquire"}) {
		t.Fatal("a stale idle poll allowed an event under a new lease")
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
			_ = json.NewEncoder(os.Stdout).Encode(response{ID: r.ID, OK: true, Status: Status{Supported: true, ConsoleSession: "desktop", LockStateKnown: true, Signed: true, Connected: true, InputReady: true, LeaseActive: true, Hint: fmt.Sprintf("pid=%d", os.Getpid())}})
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}
func TestBridgeFramesAndCancellation(t *testing.T) {
	// The bridge refuses a helper that others could rewrite, which it reads
	// from Unix permission bits. Windows reports every file as writable by
	// all, and remote unlock is a macOS feature.
	if runtime.GOOS == "windows" {
		t.Skip("the unlock bridge relies on Unix file permissions")
	}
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
	// The bridge refuses a helper that others could rewrite, which it reads
	// from Unix permission bits. Windows reports every file as writable by
	// all, and remote unlock is a macOS feature.
	if runtime.GOOS == "windows" {
		t.Skip("the unlock bridge relies on Unix file permissions")
	}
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
	b := &fakeBridge{status: Status{ConsoleSession: "desktop", LockStateKnown: true, Signed: true, Connected: true, InputReady: true, LeaseActive: true}}
	m := newTestManager(b)
	defer m.Close()
	base := &fakeInjector{}
	guard := input.NewPermissionGuard()
	guard.Grant("owner")
	wrapped := input.NewGuardedInjector(guard, m.WrapInjector(base))
	ctx := t.Context()
	key := protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: sampleKey()}
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	m.Status(ctx)
	if err := wrapped.InjectForPeer(ctx, "owner", key); err != nil {
		t.Fatal(err)
	}
	b.status = lockedStatus()
	m.Status(ctx)
	if err := wrapped.InjectForPeer(ctx, "owner", key); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatalf("unexpected locked keyboard result: %v", err)
	}
	if err := wrapped.InjectForPeer(ctx, "owner", protocol.InputEvent{Kind: protocol.InputMouseMove}); err != nil {
		t.Fatal(err)
	}
	if base.events != 1 || base.releases != 1 {
		t.Fatal("ordinary injector did not clear its held state")
	}
	b.status = Status{ConsoleSession: "desktop", LockStateKnown: true, Signed: true, Connected: true, InputReady: true, LeaseActive: true}
	m.Status(ctx)
	if err := wrapped.InjectForPeer(ctx, "owner", key); err != nil {
		t.Fatal(err)
	}
	if base.events != 2 || !reflect.DeepEqual(b.ops(), []string{"acquire", "status", "status", "input", "status"}) {
		t.Fatal("lock transitions leaked events between dispatch paths")
	}
}

func TestLockedInputRequiresPeerApprovalAndFreshVerifiedConsole(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block func(*Manager, *fakeBridge, *input.PermissionGuard)
	}{
		{"denied", func(_ *Manager, _ *fakeBridge, g *input.PermissionGuard) { g.Revoke("peer") }},
		{"automatic", func(_ *Manager, _ *fakeBridge, g *input.PermissionGuard) { g.GrantDesktopOnly("peer") }},
		{"disconnected peer", func(_ *Manager, _ *fakeBridge, g *input.PermissionGuard) { g.DropLockedGrant("peer") }},
		{"revoked", func(m *Manager, _ *fakeBridge, _ *input.PermissionGuard) { _ = m.Revoke(t.Context()) }},
		{"expired", func(m *Manager, _ *fakeBridge, _ *input.PermissionGuard) {
			m.mu.Lock()
			m.expires = time.Now()
			m.mu.Unlock()
		}},
		{"disconnected helper", func(m *Manager, _ *fakeBridge, _ *input.PermissionGuard) { m.handleBridgeDisconnect() }},
		{"stale status", func(m *Manager, _ *fakeBridge, _ *input.PermissionGuard) {
			m.mu.Lock()
			m.statusAt = time.Now().Add(-5 * time.Second)
			m.mu.Unlock()
		}},
		{"loginwindow", func(m *Manager, b *fakeBridge, _ *input.PermissionGuard) {
			b.status.ConsoleSession = "login_window"
			m.Status(t.Context())
		}},
		{"no owner", func(m *Manager, b *fakeBridge, _ *input.PermissionGuard) {
			b.status.ConsoleSession = "no_console_user"
			m.Status(t.Context())
		}},
		{"unknown", func(m *Manager, b *fakeBridge, _ *input.PermissionGuard) {
			b.status.LockStateKnown = false
			m.Status(t.Context())
		}},
		{"switched user", func(m *Manager, b *fakeBridge, _ *input.PermissionGuard) {
			b.status.ConsoleSession = "other_user"
			m.Status(t.Context())
		}},
		{"unsigned", func(m *Manager, b *fakeBridge, _ *input.PermissionGuard) {
			b.status.Signed = false
			m.Status(t.Context())
		}},
		{"missing accessibility", func(m *Manager, b *fakeBridge, _ *input.PermissionGuard) {
			b.status.InputReady = false
			m.Status(t.Context())
		}},
		{"native expired", func(m *Manager, b *fakeBridge, _ *input.PermissionGuard) {
			b.status.LeaseActive = false
			m.Status(t.Context())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &fakeBridge{status: lockedStatus()}
			m := newTestManager(b)
			defer m.Close()
			ctx := t.Context()
			base := &fakeInjector{}
			guard := input.NewPermissionGuard()
			guard.Grant("peer")
			guard.Grant("other")
			wrapped := m.WrapInjector(base)
			guarded := input.NewGuardedInjector(guard, wrapped)
			if err := m.Acquire(ctx); err != nil {
				t.Fatal(err)
			}
			move := protocol.InputEvent{Kind: protocol.InputMouseMove, X: .4, Y: .6}
			if err := guarded.InjectForPeer(ctx, "peer", move); !errors.Is(err, ErrNoLease) {
				t.Fatal("input accepted before first verified status")
			}
			m.Status(ctx)
			if err := wrapped.Inject(ctx, move); err == nil {
				t.Fatal("unscoped call borrowed another peer's lease")
			}
			tc.block(m, b, guard)
			if err := guarded.InjectForPeer(ctx, "peer", move); err == nil {
				t.Fatal("blocked input accepted")
			}
			if base.events != 0 || strings.Contains(strings.Join(b.ops(), ","), "input") {
				t.Fatal("blocked event leaked to an injector")
			}
			if tc.name == "expired" || tc.name == "disconnected helper" {
				if err := m.Acquire(ctx); !errors.Is(err, ErrNoLease) {
					t.Fatal("periodic poll recreated lost authority")
				}
				if err := m.Revoke(ctx); err != nil {
					t.Fatal(err)
				}
				if err := m.Acquire(ctx); err != nil {
					t.Fatal("new approval failed", err)
				}
			}
		})
	}
}

func TestLockedPointerOnlyRejectsKeyboardClicksAndPaste(t *testing.T) {
	b := &fakeBridge{status: lockedStatus()}
	m := newTestManager(b)
	defer m.Close()
	ctx := t.Context()
	guard := input.NewPermissionGuard()
	guard.Grant("peer")
	base := &fakeInjector{}
	guarded := input.NewGuardedInjector(guard, m.WrapInjector(base))
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	m.Status(ctx)
	for _, ev := range []protocol.InputEvent{
		{Kind: protocol.InputTypeText, Text: sampleLetters(6)},
		{Kind: protocol.InputKeyDown, HIDCode: sampleKey()},
		{Kind: protocol.InputKeyUp, HIDCode: sampleKey()},
		{Kind: protocol.InputMouseButton, Button: protocol.MouseLeft, Pressed: true},
		{Kind: protocol.InputMouseWheel, DeltaY: 1},
		{Kind: protocol.InputMouseMove, Modifiers: protocol.DecodeModifiers(protocol.BinModShift)},
		{Kind: protocol.InputMouseMove, Text: sampleLetters(6)},
	} {
		if err := guarded.InjectForPeer(ctx, "peer", ev); err == nil {
			t.Fatal("locked pointer accepted a disallowed event")
		}
	}
	if base.events != 0 || !reflect.DeepEqual(b.ops(), []string{"acquire", "status"}) {
		t.Fatal("rejected event leaked into a dispatch path")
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

func TestLockedPointerBoundToLocalSelection(t *testing.T) {
	b := &fakeBridge{status: lockedStatus()}
	m := newTestManager(b)
	defer m.Close()
	ctx := t.Context()
	base := &fixtureMacCapture{primary: "cg-7-52"}
	gui := m.WrapCapturer(base)
	defer gui.Stop()
	g := input.NewPermissionGuard()
	g.Grant("owner")
	wrapped := m.WrapInjector(&fakeInjector{})
	guarded := input.NewGuardedInjector(g, wrapped)
	guarded.SetDisplayMapping(input.DisplayMapping{VirtualW: 3000, VirtualH: 1400, TargetX: 1440, TargetW: 1280, TargetH: 720})
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	move := protocol.InputEvent{Kind: protocol.InputMouseMove, X: .25, Y: .75, DisplayID: "cg-1-0"}
	b.status.Displays = append(b.status.Displays, capture.DisplayInfo{ID: "cg-7-52", Width: 1280, Height: 720})
	m.Status(ctx)
	if _, ready, _ := input.ProbeInjector(wrapped); ready {
		t.Fatal("ambiguous locked desktop reported ready")
	}
	if err := guarded.InjectForPeer(ctx, "owner", move); !errors.Is(err, input.ErrPermissionDenied) {
		t.Fatal("ambiguous target accepted", err)
	}
	if err := gui.Start(ctx, capture.CaptureOptions{DisplayID: "cg-7-52"}); err != nil {
		t.Fatal(err)
	}
	if err := guarded.InjectForPeer(ctx, "owner", move); err != nil {
		t.Fatal(err)
	}
	sent := b.requests[len(b.requests)-1]
	if sent.DisplayID != "cg-7-52" || sent.Event["x"] != move.X || sent.Event["y"] != move.Y || len(sent.Event) != 3 {
		t.Fatal("locked injection followed peer target or stale layout")
	}
	_ = base.Stop()
	for _, displays := range [][]capture.DisplayInfo{nil, {{ID: "cg-1-0", Width: 1440, Height: 900}}, {{ID: "cg-7-53", Width: 1280, Height: 720}}} {
		b.status.Displays = displays
		m.Status(ctx)
		before := len(b.ops())
		if err := guarded.InjectForPeer(ctx, "owner", move); !errors.Is(err, input.ErrPermissionDenied) || before != len(b.ops()) {
			t.Fatal("missing target rerouted")
		}
	}
}

func TestDesktopCursorRequiresKnownSessionAndAvailableDisplay(t *testing.T) {
	ctx := t.Context()
	desktop := Status{ConsoleSession: "desktop", LockStateKnown: true}
	b := &fakeBridge{status: desktop}
	m := newTestManager(b)
	defer m.Close()
	for range 100 {
		if !m.DesktopCursorAllowed(ctx) {
			t.Fatal("ordinary desktop without an installed helper lost its cursor")
		}
	}
	if ops := b.ops(); !reflect.DeepEqual(ops, []string{"status"}) {
		t.Fatalf("expected one shared read-only probe, got %v", ops)
	}
	m.gui = &guiCapturer{running: true, ctx: ctx, base: &fakeCapturer{}}
	if m.DesktopCursorAllowed(ctx) {
		t.Fatal("published cursor while waiting for the selected display")
	}
	m.gui = nil
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	if m.DesktopCursorAllowed(ctx) {
		t.Fatal("reused desktop evidence from before the grant")
	}
	for _, status := range []Status{
		lockedStatus(), {ConsoleSession: "desktop", Locked: true, LockStateKnown: true},
		{ConsoleSession: "desktop"}, {ConsoleSession: "other_user", LockStateKnown: true},
		{ConsoleSession: "login_window"}, {ConsoleSession: "no_console_user"}, {},
	} {
		b.status = status
		m.Status(ctx)
		if m.DesktopCursorAllowed(ctx) {
			t.Fatalf("allowed cursor in unavailable session %q", status.ConsoleSession)
		}
	}
	b.status = desktop
	m.Status(ctx)
	if !m.DesktopCursorAllowed(ctx) {
		t.Fatal("ordinary desktop did not recover")
	}
	m.mu.Lock()
	m.statusAt = time.Now().Add(-2 * consoleStatusTTL)
	m.mu.Unlock()
	if m.DesktopCursorAllowed(ctx) {
		t.Fatal("stale desktop evidence authorized cursor publication")
	}
}

func TestLockedMoveResultTracksActualDispatch(t *testing.T) {
	b := &fakeBridge{status: lockedStatus()}
	m := newTestManager(b)
	defer m.Close()
	guard := input.NewPermissionGuard()
	base := &fakeInjector{}
	gi := input.NewGuardedInjector(guard, m.WrapInjector(base))
	ctx := t.Context()
	if err := m.Acquire(ctx); err != nil {
		t.Fatal(err)
	}
	m.Status(ctx)
	move := protocol.InputEvent{Kind: protocol.InputMouseMove, X: 0.3, Y: 0.4}
	check := func(ev protocol.InputEvent, success, locked bool) {
		t.Helper()
		got, err := gi.InjectForPeerWithResult(ctx, "peer", ev)
		if got != locked || (err == nil) != success {
			t.Fatalf("locked move=%v error=%v", got, err)
		}
	}
	guard.GrantDesktopOnly("peer")
	check(move, false, false)
	guard.Grant("peer")
	check(move, true, true)
	check(protocol.InputEvent{Kind: protocol.InputReleaseAll}, true, false)
	b.mu.Lock()
	b.rejectInput = true
	b.mu.Unlock()
	check(move, false, false)
	guard.Revoke("peer")
	check(move, false, false)
	if base.events != 0 {
		t.Fatal("unexpected ordinary dispatch")
	}
	guard.Grant("peer")
	b.mu.Lock()
	b.status.ConsoleSession = "desktop"
	b.status.Locked = false
	b.mu.Unlock()
	m.Status(ctx)
	check(move, true, false)
	if base.events != 1 {
		t.Fatal("desktop dispatch missing")
	}
}
