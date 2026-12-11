// Package remoteunlock controls TailAssist's optional, explicitly approved macOS
// lock-screen helper. It never installs a service or acquires control implicitly.
package remoteunlock

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/itsarvinddev/tailassist/internal/capture"
	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/protocol"
)

var ErrUnsupported = errors.New("remote unlock requires the signed macOS application")
var ErrNoLease = errors.New("remote unlock has no approved control lease")

// Status distinguishes installation/approval from actual runtime capability.
type Status struct {
	BundlePath       string                `json:"bundle_path,omitempty"`
	BundleIdentifier string                `json:"bundle_identifier,omitempty"`
	Supported        bool                  `json:"supported"`
	Registration     string                `json:"registration"`
	Signed           bool                  `json:"signed"`
	Connected        bool                  `json:"connected"`
	Locked           bool                  `json:"locked"`
	LockStateKnown   bool                  `json:"lock_state_known"`
	InputReady       bool                  `json:"input_ready"`
	CaptureReady     bool                  `json:"capture_ready"`
	Streaming        bool                  `json:"streaming"`
	LeaseActive      bool                  `json:"lease_active"`
	Hint             string                `json:"hint,omitempty"`
	Displays         []capture.DisplayInfo `json:"displays,omitempty"`
}

type request struct {
	ID        uint64         `json:"id"`
	Operation string         `json:"operation"`
	Token     string         `json:"token,omitempty"`
	TTLMS     int            `json:"ttl_ms,omitempty"`
	Event     map[string]any `json:"event,omitempty"`
}
type response struct {
	ID     uint64 `json:"id"`
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
	Status Status `json:"status"`
	Token  string `json:"token,omitempty"`
	TTLMS  int    `json:"ttl_ms,omitempty"`
}
type bridge interface {
	Call(context.Context, request) (response, error)
	SetFrameHandler(func(capture.VideoFrame))
	Close() error
}

type disconnectNotifier interface {
	SetDisconnectHandler(func())
}

// Manager owns one daemon connection and one short, renewable input lease.
// The caller must acquire only after its normal host control grant succeeds and
// revoke on panic, control revocation, peer departure, and shutdown.
type Manager struct {
	mu            sync.Mutex
	rpc           bridge
	bindOnce      sync.Once
	token         string
	cancel        context.CancelFunc
	closed        bool
	locked        bool
	lastStatus    Status
	requested     bool
	requestEpoch  uint64
	requestCtx    context.Context
	requestCancel context.CancelFunc
	acquireOnce   sync.Once
	acquireGate   chan struct{}
}

func NewManager() *Manager {
	m := &Manager{rpc: newPlatformBridge()}
	m.bindDisconnectHandler()
	return m
}
func (m *Manager) bindDisconnectHandler() {
	m.bindOnce.Do(func() {
		if notifier, ok := m.rpc.(disconnectNotifier); ok {
			notifier.SetDisconnectHandler(m.handleBridgeDisconnect)
		}
	})
}
func (m *Manager) handleBridgeDisconnect() {
	m.mu.Lock()
	m.token = ""
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.mu.Unlock()
}
func (m *Manager) call(ctx context.Context, r request) (response, error) {
	if m == nil || m.rpc == nil {
		return response{}, ErrUnsupported
	}
	m.bindDisconnectHandler()
	timeout := 4 * time.Second
	switch r.Operation {
	case "register", "unregister", "open_settings":
		timeout = 2 * time.Minute
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := m.rpc.Call(bounded, r)
	if err != nil {
		return out, err
	}
	if !out.OK {
		if out.Error == "" {
			out.Error = "helper rejected request"
		}
		return out, errors.New(out.Error)
	}
	return out, nil
}
func (m *Manager) Status(ctx context.Context) Status {
	if err := ctx.Err(); err != nil {
		return Status{Hint: err.Error()}
	}
	// Decouple read-only status polls from caller cancellation (e.g. a closed
	// browser tab) so they cannot tear down the shared lease-owning XPC bridge.
	rpcCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	out, err := m.call(rpcCtx, request{Operation: "status"})
	if err != nil {
		out.Status.Hint = err.Error()
		m.mu.Lock()
		m.lastStatus = out.Status
		m.locked = out.Status.Locked
		m.mu.Unlock()
		return out.Status
	}
	m.mu.Lock()
	out.Status.LeaseActive = m.token != ""
	m.locked = out.Status.Locked
	m.lastStatus = out.Status
	m.mu.Unlock()
	return out.Status
}
func (m *Manager) Register(ctx context.Context) error {
	_, err := m.call(ctx, request{Operation: "register"})
	return err
}
func (m *Manager) Unregister(ctx context.Context) error {
	_ = m.Revoke(ctx)
	_, err := m.call(ctx, request{Operation: "unregister"})
	return err
}
func (m *Manager) OpenSettings(ctx context.Context) error {
	_, err := m.call(ctx, request{Operation: "open_settings"})
	return err
}

// Acquire records an authorization decision made by the host's permission guard.
// Capture startup may retry this decision while native readiness is pending, but
// it must never create a new decision after revocation.
func (m *Manager) Acquire(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("remote unlock manager closed")
	}
	if !m.requested {
		m.requested = true
		m.requestEpoch++
		m.requestCtx, m.requestCancel = context.WithCancel(context.Background())
	}
	m.mu.Unlock()
	return m.acquireRequested(ctx)
}
func (m *Manager) requestedContext() (context.Context, uint64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requestCtx, m.requestEpoch, m.requested && !m.closed
}
func (m *Manager) acquireRequested(ctx context.Context) error {
	intent, epoch, allowed := m.requestedContext()
	if !allowed {
		return ErrNoLease
	}
	m.acquireOnce.Do(func() { m.acquireGate = make(chan struct{}, 1); m.acquireGate <- struct{}{} })
	select {
	case <-intent.Done():
		return ErrNoLease
	case <-ctx.Done():
		return ctx.Err()
	case <-m.acquireGate:
		defer func() { m.acquireGate <- struct{}{} }()
	}
	m.mu.Lock()
	if !m.requested || m.closed || m.requestEpoch != epoch {
		m.mu.Unlock()
		return ErrNoLease
	}
	if m.token != "" {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()
	rpcCtx, cancel := context.WithCancel(ctx)
	stopIntent := context.AfterFunc(intent, cancel)
	defer func() { stopIntent(); cancel() }()
	out, err := m.call(rpcCtx, request{Operation: "acquire", TTLMS: 15000})
	if err != nil {
		return err
	}
	cleanup := func() {
		if len(out.Token) < 32 {
			return
		}
		revokeCtx, end := context.WithTimeout(context.Background(), time.Second)
		defer end()
		_, _ = m.call(revokeCtx, request{Operation: "revoke", Token: out.Token})
	}
	if len(out.Token) < 32 || out.TTLMS < 1000 || out.TTLMS > 15000 {
		cleanup()
		return errors.New("helper returned an invalid control lease")
	}
	m.mu.Lock()
	if !m.requested || m.closed || m.requestEpoch != epoch || intent.Err() != nil {
		m.mu.Unlock()
		cleanup()
		return ErrNoLease
	}
	m.token = out.Token
	renewCtx, renewCancel := context.WithCancel(intent)
	m.cancel = renewCancel
	m.mu.Unlock()
	go m.renew(renewCtx, out.Token, time.Duration(out.TTLMS)*time.Millisecond/3)
	return nil
}
func (m *Manager) renew(ctx context.Context, token string, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			_, err := m.call(callCtx, request{Operation: "renew", Token: token, TTLMS: 15000})
			cancel()
			if err != nil {
				m.mu.Lock()
				if m.token == token {
					m.token = ""
					m.cancel = nil
				}
				m.mu.Unlock()
				return
			}
		}
	}
}
func (m *Manager) Active() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.token != ""
}
func (m *Manager) useHelperInput() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.token != "" && m.locked && m.lastStatus.LockStateKnown
}
func (m *Manager) tokenRequest(op string) (request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.token == "" {
		return request{}, ErrNoLease
	}
	return request{Operation: op, Token: m.token}, nil
}
func (m *Manager) Revoke(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	m.requested = false
	if m.requestCancel != nil {
		m.requestCancel()
		m.requestCancel = nil
	}
	token := m.token
	m.token = ""
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.mu.Unlock()
	if token == "" {
		return nil
	}
	_, err := m.call(ctx, request{Operation: "revoke", Token: token})
	return err
}
func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = m.Revoke(ctx)
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	if m.rpc != nil {
		return m.rpc.Close()
	}
	return nil
}
func (m *Manager) Inject(ctx context.Context, ev protocol.InputEvent) error {
	if err := ev.Validate(); err != nil {
		return err
	}
	r, err := m.tokenRequest("input")
	if err != nil {
		return err
	}
	event := map[string]any{"kind": string(ev.Kind), "x": ev.X, "y": ev.Y, "button": string(ev.Button), "pressed": ev.Pressed, "delta_x": ev.DeltaX, "delta_y": ev.DeltaY, "modifiers": ev.Modifiers, "text": ev.Text}
	if ev.Kind == protocol.InputKeyDown || ev.Kind == protocol.InputKeyUp {
		code, ok := input.HIDToDarwinKeyCode(ev.HIDCode)
		if !ok {
			return fmt.Errorf("unsupported HID code %d", ev.HIDCode)
		}
		event["keycode"] = code
	}
	r.Event = event
	_, err = m.call(ctx, r)
	return err
}

// WrapInjector keeps the ordinary session injector intact unless a helper lease
// was explicitly granted. Expired leases fail closed at the daemon too.
func (m *Manager) WrapInjector(base input.Injector) input.Injector {
	return &leasedInjector{m: m, base: base}
}

type leasedInjector struct {
	mu             sync.Mutex
	m              *Manager
	base           input.Injector
	used           bool
	lastUsedHelper bool
}

func (i *leasedInjector) BackendName() string {
	if i.m.useHelperInput() {
		return "darwin-unlock-cgevent"
	}
	return i.base.BackendName()
}
func (i *leasedInjector) Inject(ctx context.Context, ev protocol.InputEvent) error {
	useHelper := i.m.useHelperInput()
	i.mu.Lock()
	prevUsed := i.used
	prevHelper := i.lastUsedHelper
	i.used = true
	i.lastUsedHelper = useHelper
	i.mu.Unlock()
	if prevUsed && prevHelper != useHelper {
		if prevHelper {
			if i.m.Active() {
				_ = i.m.Inject(ctx, protocol.InputEvent{Kind: protocol.InputReleaseAll})
			}
		} else {
			_ = i.base.ReleaseAll(ctx)
		}
	}
	if useHelper {
		return i.m.Inject(ctx, ev)
	}
	return i.base.Inject(ctx, ev)
}
func (i *leasedInjector) ReleaseAll(ctx context.Context) error {
	i.mu.Lock()
	i.used = false
	i.lastUsedHelper = false
	i.mu.Unlock()
	a := i.base.ReleaseAll(ctx)
	if i.m.Active() {
		return errors.Join(a, i.m.Inject(ctx, protocol.InputEvent{Kind: protocol.InputReleaseAll}))
	}
	return a
}
func (i *leasedInjector) Probe() (bool, string) {
	if i.m.useHelperInput() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		s := i.m.Status(ctx)
		return s.InputReady, s.Hint
	}
	_, ready, hint := input.ProbeInjector(i.base)
	return ready, hint
}
