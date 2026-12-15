// Package remoteunlock controls TailConnect's optional, explicitly approved macOS
// lock-screen helper. It never installs a service or acquires control implicitly.
package remoteunlock

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

var ErrUnsupported = errors.New("remote unlock requires the signed macOS application")
var ErrNoLease = errors.New("remote unlock has no approved control lease")

const consoleStatusTTL = 3 * time.Second

// Lease modes. A pointer lease allows only pointer moves while locked; a full
// lease (Remote unlock) also allows clicks, wheel and key strokes.
const (
	ModeNone    = "none"
	ModePointer = "pointer"
	ModeFull    = "full"
)

// The helper's refusal of a full-lease event while the console is not locked.
// It is expected during the unlock transition and is never a lease failure.
const lockedControlUnavailable = "locked-session control unavailable"

// The GUI capture bridge permits capture of the owner's locked session until
// the deadline set by the last locked_capture command.
const lockedCaptureTTLMS = 12000

var lockedCaptureEvery = 5 * time.Second

// lockedCaptureReclear is long enough for a timed-out grant to have left the
// wire before the second clear.
var lockedCaptureReclear = 2 * time.Second

// lockedCaptureReclearMax caps the wait between repeats of an unacknowledged
// clear while the capture bridge stays unreachable.
const lockedCaptureReclearMax = 15 * time.Second

// CGEventFlags bits accepted by the helper in a full lease.
const (
	cgFlagShift   = 0x20000
	cgFlagControl = 0x40000
	cgFlagAlt     = 0x80000
	cgFlagCommand = 0x100000
)

// LockedCaptureSetter is implemented by the native GUI capturer. It sends the
// locked_capture command; ttlMS 0 clears the permission.
type LockedCaptureSetter interface {
	SetLockedCapture(ctx context.Context, ttlMS int) error
}

// Status distinguishes installation/approval from actual runtime capability.
type Status struct {
	ConsoleSession   string                `json:"console_session,omitempty"`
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
	LeaseMode        string                `json:"lease_mode,omitempty"`
	Hint             string                `json:"hint,omitempty"`
	Displays         []capture.DisplayInfo `json:"displays,omitempty"`
}

type request struct {
	withdrawn <-chan struct{} // local only, never sent to the helper
	ID        uint64          `json:"id"`
	Operation string          `json:"operation"`
	DisplayID string          `json:"display_id,omitempty"`
	Token     string          `json:"token,omitempty"`
	TTLMS     int             `json:"ttl_ms,omitempty"`
	Mode      string          `json:"mode,omitempty"`
	Event     map[string]any  `json:"event,omitempty"`
}
type response struct {
	ID     uint64 `json:"id"`
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
	Status Status `json:"status"`
	Token  string `json:"token,omitempty"`
	TTLMS  int    `json:"ttl_ms,omitempty"`
	Mode   string `json:"mode,omitempty"`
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
	gui           *guiCapturer
	rpc           bridge
	bindOnce      sync.Once
	token         string
	cancel        context.CancelFunc
	closed        bool
	expires       time.Time
	statusAt      time.Time
	idlePoll      chan struct{}
	leaseLost     bool
	guard         *input.PermissionGuard
	lastStatus    Status
	requested     bool
	requestEpoch  uint64
	requestCtx    context.Context
	requestCancel context.CancelFunc
	acquireOnce   sync.Once
	acquireGate   chan struct{}
	// reqMode is the mode of the current authorization decision; leaseMode
	// is the mode of the lease the helper granted for it.
	reqMode   string
	leaseMode string
	// Full-lease pointer position and modifier keys held through the helper.
	lastX, lastY float64
	heldMods     map[uint16]struct{}
	wokeAt       time.Time
	// locked_capture state. lcMu orders sends; lcGen identifies the latest
	// decision so an older clear can never overtake a newer grant.
	lcMu    sync.Mutex
	lcGen   uint64
	lcWant  bool
	lcSent  bool
	lcDoubt bool
	// lcBlocked withholds lock-screen capture while someone who may not
	// unlock is watching. Input under the lease is unaffected.
	lcBlocked bool
	lcSetter  LockedCaptureSetter
	// repaired records that RepairStaleHelper has re-registered the daemon.
	repaired atomic.Bool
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
	defer m.mu.Unlock()
	if m.token != "" || m.requested {
		m.loseLeaseLocked()
	}
	m.lastStatus = Status{ConsoleSession: "unknown"}
	m.statusAt = time.Now()
}

// BindGuard ties the lifetime of locked grants to this helper connection.
func (m *Manager) BindGuard(guard *input.PermissionGuard) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.guard = guard
}

// Initial setup may be retried, but the periodic poll cannot recreate a lost
// lease. Revoke must end this authorization before the next host decision.
func (m *Manager) loseLeaseLocked() {
	if !m.leaseLost && m.guard != nil {
		m.guard.DropLockedGrants()
	}
	m.leaseLost = true
	m.token = ""
	m.leaseMode = ""
	clear(m.heldMods)
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if m.lcWant || m.lcSent {
		gen := m.setLockedCaptureWantLocked(false)
		go m.sendLockedCapture(context.Background(), gen)
	}
}

func (m *Manager) activeLocked() bool {
	if m.token != "" && !time.Now().Before(m.expires) {
		m.loseLeaseLocked()
	}
	return m.token != "" && !m.closed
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
	m.mu.Lock()
	before, epoch := m.token, m.requestEpoch
	m.mu.Unlock()
	out, err := m.call(rpcCtx, request{Operation: "status"})
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || epoch != m.requestEpoch || before != m.token {
		// A reply from before an acquisition or revocation cannot describe
		// the authority of the current connection.
		return Status{ConsoleSession: "unknown"}
	}
	if err != nil {
		out.Status.Hint = err.Error()
		out.Status.Connected = false
		out.Status.InputReady = false
		out.Status.LockStateKnown = false
		switch out.Status.ConsoleSession {
		case "login_window", "no_console_user", "other_user":
			// Preserve the client's negative diagnosis when XPC is unavailable.
		default:
			out.Status.ConsoleSession = "unknown"
		}
	}
	if before != "" && (!out.Status.LeaseActive || !out.Status.Connected ||
		!out.Status.InputReady || !out.Status.Signed || !out.Status.LockStateKnown ||
		(out.Status.ConsoleSession != "locked" && out.Status.ConsoleSession != "desktop")) {
		// Stop renewing on native expiry, permission loss or an owner
		// change. An older status poll must not invalidate a later grant.
		m.loseLeaseLocked()
	}
	// A daemon status may describe a different connection's lease.
	out.Status.LeaseActive = m.activeLocked() && out.Status.LeaseActive
	out.Status.LeaseMode = ModeNone
	if out.Status.LeaseActive && m.leaseMode != "" {
		out.Status.LeaseMode = m.leaseMode
	}
	if !out.Status.Locked {
		// The helper released its keys when the console left the lock
		// screen. Do not carry their modifiers into the next lock.
		clear(m.heldMods)
	}
	m.lastStatus = out.Status
	m.statusAt = time.Now()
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

// staleHelperRecheck separates the two status reads RepairStaleHelper needs
// before it acts, so a daemon that is only slow to start is left alone.
var staleHelperRecheck = 2 * time.Second

func staleHelper(s Status) bool {
	return s.Registration == "enabled" && !s.Connected && strings.Contains(s.Hint, "identity verification")
}

// RepairStaleHelper re-registers the launch daemon when the service is enabled
// but the running helper fails identity verification. An app update leaves
// that behind: launchd keeps the daemon of the replaced bundle running, and
// the new app rightly refuses it. It acts at most once per process.
func (m *Manager) RepairStaleHelper(ctx context.Context) bool {
	if m.repaired.Load() || !staleHelper(m.Status(ctx)) {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(staleHelperRecheck):
	}
	if !staleHelper(m.Status(ctx)) || !m.repaired.CompareAndSwap(false, true) {
		return false
	}
	_ = m.Unregister(ctx)
	// macOS refuses a registration that follows the removal too closely.
	for range 4 {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(staleHelperRecheck):
		}
		if m.Register(ctx) != nil {
			continue
		}
		if s := m.Status(ctx); s.Registration == "enabled" && !staleHelper(s) {
			return true
		}
	}
	return false
}

func (m *Manager) OpenSettings(ctx context.Context) error {
	_, err := m.call(ctx, request{Operation: "open_settings"})
	return err
}

// Acquire records an authorization decision made by the host's permission guard.
// Capture startup may retry this decision while native readiness is pending, but
// it must never create a new decision after revocation.
func (m *Manager) Acquire(ctx context.Context) error {
	return m.AcquireMode(ctx, ModePointer)
}

// AcquireMode is Acquire for a lease of the given mode. A lease cannot change
// mode: a different mode revokes the current decision before acquiring again.
func (m *Manager) AcquireMode(ctx context.Context, mode string) error {
	if mode != ModePointer && mode != ModeFull {
		return errors.New("invalid remote unlock lease mode")
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("remote unlock manager closed")
	}
	if m.requested && m.reqMode != mode {
		m.mu.Unlock()
		if err := m.Revoke(ctx); err != nil {
			return err
		}
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return errors.New("remote unlock manager closed")
		}
	}
	if !m.requested {
		m.requested = true
		m.reqMode = mode
		m.requestEpoch++
		m.requestCtx, m.requestCancel = context.WithCancel(context.Background())
	}
	m.mu.Unlock()
	return m.acquireRequested(ctx)
}
func (m *Manager) requestedContext() (context.Context, uint64, string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requestCtx, m.requestEpoch, m.reqMode, m.requested && !m.closed
}
func (m *Manager) acquireRequested(ctx context.Context) error {
	intent, epoch, mode, allowed := m.requestedContext()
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
	if m.activeLocked() {
		m.mu.Unlock()
		return nil
	}
	if m.leaseLost {
		m.mu.Unlock()
		return ErrNoLease
	}
	m.mu.Unlock()
	rpcCtx, cancel := context.WithCancel(ctx)
	stopIntent := context.AfterFunc(intent, cancel)
	defer func() { stopIntent(); cancel() }()
	started := time.Now()
	acquire := request{Operation: "acquire", TTLMS: 15000}
	if mode == ModeFull {
		// "pointer" is the helper default when absent.
		acquire.Mode = ModeFull
	}
	out, err := m.call(rpcCtx, acquire)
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
	if len(out.Token) < 32 || out.TTLMS < 1000 || out.TTLMS > 15000 || !replyModeMatches(mode, out.Mode) {
		cleanup()
		return errors.New("helper returned an invalid control lease")
	}
	expires := started.Add(time.Duration(out.TTLMS) * time.Millisecond)
	m.mu.Lock()
	if !m.requested || m.closed || m.leaseLost || m.requestEpoch != epoch || intent.Err() != nil || ctx.Err() != nil || !time.Now().Before(expires) {
		m.mu.Unlock()
		cleanup()
		return ErrNoLease
	}
	m.token = out.Token
	m.leaseMode = mode
	clear(m.heldMods)
	// Never reuse the session status of a previous authority.
	m.lastStatus = Status{}
	m.statusAt = time.Time{}
	m.expires = expires
	renewCtx, renewCancel := context.WithCancel(intent)
	m.cancel = renewCancel
	var captureGen uint64
	capture := mode == ModeFull && !m.lcBlocked
	if capture {
		captureGen = m.setLockedCaptureWantLocked(true)
	}
	m.mu.Unlock()
	go m.renew(renewCtx, out.Token, time.Duration(out.TTLMS)*time.Millisecond/3)
	if capture {
		// Allow the owner's locked session to be captured before any
		// capture start that follows this grant.
		m.sendLockedCapture(ctx, captureGen)
	}
	if mode == ModeFull {
		go m.renewLockedCapture(renewCtx, lockedCaptureEvery)
	}
	return nil
}

// SetLockedCaptureBlocked withholds (or allows again) capture of the locked
// session under a full lease. The host blocks it whenever a participant who
// may not unlock could receive the picture.
func (m *Manager) SetLockedCaptureBlocked(ctx context.Context, blocked bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.lcBlocked = blocked
	want := !blocked && m.token != "" && m.leaseMode == ModeFull && !m.closed
	if want == m.lcWant {
		m.mu.Unlock()
		return
	}
	gen := m.setLockedCaptureWantLocked(want)
	m.mu.Unlock()
	m.sendLockedCapture(ctx, gen)
}

func replyModeMatches(requested, replied string) bool {
	if requested == ModeFull {
		return replied == ModeFull
	}
	return replied == ModePointer || replied == ""
}

// LeaseMode reports the mode of the active lease, or ModeNone.
func (m *Manager) LeaseMode() string {
	if m == nil {
		return ModeNone
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.activeLocked() || m.leaseMode == "" {
		return ModeNone
	}
	return m.leaseMode
}

func (m *Manager) setLockedCaptureWantLocked(want bool) uint64 {
	m.lcGen++
	m.lcWant = want
	return m.lcGen
}

func (m *Manager) lockedCaptureSetter() LockedCaptureSetter {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lcSetter != nil {
		return m.lcSetter
	}
	if m.gui != nil {
		if setter, ok := m.gui.base.(LockedCaptureSetter); ok {
			return setter
		}
	}
	return nil
}

// While the GUI may still hold a locked-capture window, forward frames
// only under the corresponding live authority. After an acknowledged
// clear the GUI enforces its ordinary desktop policy again.
func (m *Manager) allowVideoFrame() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.lcSent || (m.lcWant && !m.lcBlocked && m.activeLocked() && m.leaseMode == ModeFull)
}

// sendLockedCapture sends the state of decision gen to the GUI capture bridge
// unless a newer decision has been made since.
func (m *Manager) sendLockedCapture(ctx context.Context, gen uint64) {
	setter := m.lockedCaptureSetter()
	if setter == nil {
		return
	}
	m.lcMu.Lock()
	defer m.lcMu.Unlock()
	m.mu.Lock()
	if gen != m.lcGen || (!m.lcWant && !m.lcSent) {
		m.mu.Unlock()
		return
	}
	want := m.lcWant
	ttl := 0
	if want {
		if !m.activeLocked() || m.leaseMode != ModeFull {
			m.mu.Unlock()
			return
		}
		ttl = min(lockedCaptureTTLMS, int(time.Until(m.expires).Milliseconds()))
		if ttl <= 0 {
			m.mu.Unlock()
			return
		}
		// The bridge applies a grant before it replies, so a grant whose
		// reply is lost may still be in force. Owe it a clear from now on.
		m.lcSent = true
	}
	m.mu.Unlock()
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	err := setter.SetLockedCapture(callCtx, ttl)
	cancel()
	m.mu.Lock()
	again := false
	if want {
		m.lcDoubt = m.lcDoubt || err != nil
	} else if err == nil {
		// A delayed grant needs a second acknowledged clear before
		// ordinary frames can flow again.
		m.lcSent = m.lcDoubt
		again, m.lcDoubt = m.lcDoubt, false
	} else {
		// The clear was not acknowledged, so frames stay withheld. The
		// renew loop may already be gone (the lease just ended), and nothing
		// else would ever repeat the clear: without this, ordinary screen
		// sharing would stay black until the next locked lease.
		again = true
	}
	m.mu.Unlock()
	if again {
		// A grant that timed out here can still reach the bridge after this
		// clear. Clear once more when it can no longer be in flight.
		time.AfterFunc(lockedCaptureReclear, func() { m.reclearLockedCapture(setter, gen, lockedCaptureReclear) })
	}
}

// reclearLockedCapture repeats the clear of decision gen until the bridge
// acknowledges it or a newer decision replaces it. It first runs no sooner
// than lockedCaptureReclear after the failed or doubtful call, so a grant that
// was still in flight has landed and one acknowledged clear settles it.
func (m *Manager) reclearLockedCapture(setter LockedCaptureSetter, gen uint64, wait time.Duration) {
	m.lcMu.Lock()
	defer m.lcMu.Unlock()
	m.mu.Lock()
	stale := gen != m.lcGen || m.lcWant || m.closed
	m.mu.Unlock()
	if stale {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if setter.SetLockedCapture(ctx, 0) == nil {
		m.mu.Lock()
		if gen == m.lcGen && !m.lcWant {
			m.lcSent = false
			m.lcDoubt = false
		}
		m.mu.Unlock()
		return
	}
	next := min(2*wait, lockedCaptureReclearMax)
	time.AfterFunc(next, func() { m.reclearLockedCapture(setter, gen, next) })
}

func (m *Manager) renewLockedCapture(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.mu.Lock()
			gen, want, owed := m.lcGen, m.lcWant, m.lcSent
			m.mu.Unlock()
			if !want && !owed {
				// Blocked for now; the lease may allow it again later.
				continue
			}
			// Renews a grant, or repeats a clear the bridge has not
			// acknowledged yet.
			m.sendLockedCapture(ctx, gen)
		}
	}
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
			started := time.Now()
			out, err := m.call(callCtx, request{Operation: "renew", Token: token, TTLMS: 15000})
			cancel()
			m.mu.Lock()
			if m.token != token || ctx.Err() != nil {
				m.mu.Unlock()
				return
			}
			if err != nil || out.TTLMS < 1000 || out.TTLMS > 15000 || !m.activeLocked() ||
				!replyModeMatches(m.leaseMode, out.Mode) {
				m.loseLeaseLocked()
				m.mu.Unlock()
				return
			}
			m.expires = started.Add(time.Duration(out.TTLMS) * time.Millisecond)
			m.mu.Unlock()
		}
	}
}
func (m *Manager) Active() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeLocked()
}

// With no approved controller there is no periodic console poll. Refresh the
// ordinary route on demand, sharing a bounded, read-only check across callers.
// Never let an input event refresh a requested or expired helper lease.
func (m *Manager) refreshIdleConsole(ctx context.Context, probe bool) {
	m.mu.Lock()
	if m.closed || m.requested || m.rpc == nil || (m.statusAt.IsZero() && !probe) ||
		time.Since(m.statusAt) <= consoleStatusTTL {
		m.mu.Unlock()
		return
	}
	if done := m.idlePoll; done != nil {
		m.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return
	}
	done := make(chan struct{})
	m.idlePoll = done
	epoch, previous := m.requestEpoch, m.statusAt
	m.mu.Unlock()

	// A cancelled HTTP request must not tear down a shared native bridge.
	poll, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	out, err := m.call(poll, request{Operation: "status"})
	m.mu.Lock()
	defer m.mu.Unlock()
	m.idlePoll = nil
	close(done)
	if m.closed || m.requested || m.requestEpoch != epoch || m.statusAt != previous {
		return // Superseded by a grant, newer status, or bridge disconnect.
	}
	m.statusAt = time.Now()
	m.lastStatus = Status{ConsoleSession: "unknown"}
	if err == nil && poll.Err() == nil {
		// A different connection's native lease can never authorize input.
		out.Status.LeaseActive = false
		m.lastStatus = out.Status
	}
}

// DesktopCursorAllowed guards the virtual cursor and HUD. These paths can
// broadcast without ever reaching the native injector's final console check.
// Require positive desktop status even before the first control lease.
func (m *Manager) DesktopCursorAllowed(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	m.refreshIdleConsole(ctx, true)
	m.mu.Lock()
	allowed := !m.closed && m.desktopKnownLocked()
	m.mu.Unlock()
	return allowed && ctx.Err() == nil && !m.waitingForDisplay()
}

func (m *Manager) desktopKnownLocked() bool {
	s := m.lastStatus
	return s.ConsoleSession == "desktop" && s.LockStateKnown && !s.Locked && time.Since(m.statusAt) <= consoleStatusTTL
}

// The ordinary injector independently validates the current GUI console at
// dispatch. A locked or indeterminate state must never fall back to it.
func (m *Manager) inputRoute() (helper bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false, ErrNoLease
	}
	s := m.lastStatus
	if m.statusAt.IsZero() && !m.requested {
		// No helper has been requested. The ordinary native sink checks the
		// foreground GUI session independently before dispatching each event.
		return false, nil
	}
	if m.desktopKnownLocked() {
		return false, nil
	}
	if !m.activeLocked() || !s.allowsLockedPointer() || time.Since(m.statusAt) > consoleStatusTTL {
		return false, ErrNoLease
	}
	return true, nil
}

func (s Status) allowsLockedPointer() bool {
	return s.ConsoleSession == "locked" && s.LockStateKnown && s.Locked &&
		s.Signed && s.Connected && s.InputReady && s.LeaseActive
}

func (m *Manager) Revoke(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	m.activeLocked() // observe an expiry even if a mode change beats the next poll
	m.requested = false
	m.leaseLost = false
	if m.requestCancel != nil {
		m.requestCancel()
		m.requestCancel = nil
	}
	token := m.token
	m.token = ""
	m.leaseMode = ""
	clear(m.heldMods)
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	clearCapture := m.lcWant || m.lcSent
	var captureGen uint64
	if clearCapture {
		captureGen = m.setLockedCaptureWantLocked(false)
	}
	m.mu.Unlock()
	// Release the helper's keys and lease first, on a deadline of its own:
	// a slow capture bridge or an expired caller context must not leave the
	// helper holding input until its native expiry.
	var err error
	if token != "" {
		revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		_, err = m.call(revokeCtx, request{Operation: "revoke", Token: token})
		cancel()
	}
	if clearCapture {
		m.sendLockedCapture(ctx, captureGen)
	}
	return err
}

// Lost reports that the helper lease ended on its own (expiry, failed
// renewal, bridge loss) and that only a new authorization may replace it.
func (m *Manager) Lost() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activeLocked()
	return m.leaseLost
}

// Wake asks the helper to wake a sleeping display under a full lease. The
// wake releases held input, so it is sent only when the locked session has
// no awake display at all: nobody can be typing there.
func (m *Manager) Wake(ctx context.Context) {
	if m == nil || m.LeaseMode() != ModeFull {
		return
	}
	if s := m.Status(ctx); s.allowsLockedPointer() && len(s.Displays) == 0 {
		m.wakeLockedDisplay(ctx)
	}
}

func (m *Manager) clearHeldMods() {
	m.mu.Lock()
	clear(m.heldMods)
	m.mu.Unlock()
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

// A locked desktop has no live capture inventory. Bind to the current
// host selection, or require a single eligible output when no share exists.
// The native helper checks the same identity again immediately before posting.
func (m *Manager) lockedDisplay(status Status) string {
	selected := m.selectedDisplayID()
	if selected == "" && len(status.Displays) != 1 {
		return ""
	}
	for _, d := range status.Displays {
		if d.Width > 0 && d.Height > 0 && (selected == "" || d.ID == selected) {
			return d.ID
		}
	}
	return ""
}

// Inject forwards one event to the helper under the current lease. A pointer
// lease accepts only an unmodified pointer move in a locked, signed-in
// session; never forward text, keys, clicks or arbitrary event metadata. A
// full lease (Remote unlock) also maps clicks, wheel and key strokes to the
// helper's event shapes. Bulk text is split by the caller, which re-checks
// the peer between strokes.
func (m *Manager) Inject(ctx context.Context, ev protocol.InputEvent) error {
	return m.injectAs(ctx, ev, "", nil)
}

// injectAs is Inject for a caller that checked the peer against one lease
// mode. The event is refused if the lease has a different mode by now, so a
// pointer-only permission can never ride a full lease acquired in between.
func (m *Manager) injectAs(ctx context.Context, ev protocol.InputEvent, only string, withdrawn <-chan struct{}) error {
	if err := ev.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	if !m.activeLocked() {
		m.mu.Unlock()
		return ErrNoLease
	}
	if only != "" && m.leaseMode != only {
		m.mu.Unlock()
		return ErrNoLease
	}
	r := request{Operation: "input", Token: m.token, withdrawn: withdrawn}
	status, at, mode := m.lastStatus, m.statusAt, m.leaseMode
	m.mu.Unlock()
	if ev.Kind == protocol.InputReleaseAll {
		r.Event = map[string]any{"kind": string(ev.Kind)}
		if mode == ModeFull {
			m.mu.Lock()
			clear(m.heldMods)
			m.mu.Unlock()
		}
		_, err := m.call(ctx, r)
		return err
	}
	if !status.allowsLockedPointer() || time.Since(at) > consoleStatusTTL {
		return ErrNoLease
	}
	if mode != ModeFull {
		if ev.Kind != protocol.InputMouseMove {
			return input.ErrPermissionDenied
		}
		if ev.Text != "" || ev.HIDCode != 0 || len(ev.Modifiers) > 0 || ev.Button != "" || ev.Pressed || ev.DeltaX != 0 || ev.DeltaY != 0 {
			return input.ErrPermissionDenied
		}
		r.DisplayID = m.lockedDisplay(status)
		if r.DisplayID == "" {
			return input.ErrPermissionDenied
		}
		r.Event = map[string]any{"kind": string(ev.Kind), "x": ev.X, "y": ev.Y}
		_, err := m.call(ctx, r)
		return err
	}
	event, pointer, err := m.fullEvent(ev)
	if err != nil {
		return err
	}
	if pointer {
		r.DisplayID = m.lockedDisplay(status)
		if r.DisplayID == "" {
			// No display at all means it is asleep. Several awake displays
			// with none selected is a different refusal and wakes nothing.
			if len(status.Displays) == 0 {
				m.wakeLockedDisplay(ctx)
			}
			return input.ErrPermissionDenied
		}
	}
	r.Event = event
	if _, err = m.call(ctx, r); err != nil && !pointer {
		// The helper did not take the key, so do not carry its modifier.
		m.clearHeldMods()
	}
	return err
}

// A sleeping display is absent from the helper's inventory, so a pointer
// event has no target. The helper declares user activity for every valid
// full-lease event; send the one that needs no display and presses nothing.
// The refused pointer event itself is never forwarded.
func (m *Manager) wakeLockedDisplay(ctx context.Context) {
	m.mu.Lock()
	if time.Since(m.wokeAt) < time.Second {
		m.mu.Unlock()
		return
	}
	m.wokeAt = time.Now()
	m.mu.Unlock()
	_ = m.Inject(ctx, protocol.InputEvent{Kind: protocol.InputReleaseAll})
}

// fullEvent maps a validated protocol event to the helper's full-lease event
// shape. It never logs or returns key codes, text or flags in an error.
func (m *Manager) fullEvent(ev protocol.InputEvent) (event map[string]any, pointer bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch ev.Kind {
	case protocol.InputMouseMove:
		m.lastX, m.lastY = ev.X, ev.Y
		return map[string]any{"kind": string(ev.Kind), "x": ev.X, "y": ev.Y}, true, nil
	case protocol.InputMouseButton:
		switch ev.Button {
		case protocol.MouseLeft, protocol.MouseRight, protocol.MouseMiddle:
		default:
			// back and forward are not part of the locked-session protocol.
			return nil, false, input.ErrPermissionDenied
		}
		if ev.X > 0 || ev.Y > 0 {
			m.lastX, m.lastY = ev.X, ev.Y
		}
		return map[string]any{"kind": string(ev.Kind), "x": m.lastX, "y": m.lastY,
			"button": string(ev.Button), "pressed": ev.Pressed, "clicks": 1}, true, nil
	case protocol.InputMouseWheel:
		return map[string]any{"kind": string(ev.Kind), "x": m.lastX, "y": m.lastY,
			"delta_x": clampDelta(ev.DeltaX), "delta_y": clampDelta(ev.DeltaY)}, true, nil
	case protocol.InputKeyDown, protocol.InputKeyUp:
		code, ok := input.HIDToDarwinKeyCode(ev.HIDCode)
		if !ok || code > 127 {
			return nil, false, input.ErrPermissionDenied
		}
		if m.heldMods == nil {
			m.heldMods = make(map[uint16]struct{})
		}
		if modifierKeyFlag(code) != 0 {
			if ev.Kind == protocol.InputKeyDown {
				m.heldMods[code] = struct{}{}
			} else {
				delete(m.heldMods, code)
			}
		}
		return map[string]any{"kind": string(ev.Kind), "keycode": int(code), "flags": m.flagsLocked(ev.Modifiers)}, false, nil
	}
	return nil, false, input.ErrPermissionDenied
}

func clampDelta(v float64) float64 {
	return math.Max(-10000, math.Min(10000, v))
}

// Matches the ordinary darwin injector: held modifier keys plus the event's
// own modifier names.
func modifierKeyFlag(code uint16) int {
	switch code {
	case 0x38, 0x3C:
		return cgFlagShift
	case 0x3B, 0x3E:
		return cgFlagControl
	case 0x3A, 0x3D:
		return cgFlagAlt
	case 0x37, 0x36:
		return cgFlagCommand
	}
	return 0
}

func (m *Manager) flagsLocked(extra []string) int {
	flags := 0
	for code := range m.heldMods {
		flags |= modifierKeyFlag(code)
	}
	for _, name := range extra {
		switch name {
		case "shift":
			flags |= cgFlagShift
		case "ctrl":
			flags |= cgFlagControl
		case "alt":
			flags |= cgFlagAlt
		case "meta":
			flags |= cgFlagCommand
		}
	}
	return flags
}

func isLockedControlRefusal(err error) bool {
	return err != nil && err.Error() == lockedControlUnavailable
}

func (m *Manager) WrapInjector(base input.Injector) input.Injector {
	return &leasedInjector{m: m, base: base}
}

type leasedInjector struct {
	mu       sync.Mutex
	m        *Manager
	base     input.Injector
	usedBase bool
}

func (i *leasedInjector) BackendName() string {
	i.m.refreshIdleConsole(context.Background(), true)
	helper, err := i.m.inputRoute()
	if err != nil {
		return "darwin-control-unavailable"
	}
	if helper {
		if i.m.LeaseMode() == ModeFull {
			return "darwin-locked-full"
		}
		return "darwin-locked-pointer"
	}
	return i.base.BackendName()
}

func (i *leasedInjector) Inject(ctx context.Context, ev protocol.InputEvent) error {
	// Unscoped events (e.g. from a joined member) cannot borrow a host lease.
	_, err := i.InjectForAuthorizedPeer(ctx, nil, "", ev, ev)
	return err
}

func (i *leasedInjector) InjectForAuthorizedPeer(ctx context.Context, guard *input.PermissionGuard, peerID string, ev, original protocol.InputEvent) (lockedMove bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var withdrawn <-chan struct{}
	if guard != nil {
		withdrawn = guard.GrantDone(peerID)
		if withdrawn == nil {
			return false, input.ErrPermissionDenied
		}
	}
	i.m.refreshIdleConsole(ctx, false)
	i.mu.Lock()
	defer i.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	select {
	case <-withdrawn:
		return false, input.ErrPermissionDenied
	default:
	}
	return i.dispatchLocked(ctx, guard, peerID, ev, original, withdrawn)
}

func (i *leasedInjector) dispatchLocked(ctx context.Context, guard *input.PermissionGuard, peerID string, ev, original protocol.InputEvent, withdrawn <-chan struct{}) (lockedMove bool, err error) {
	helper, err := i.m.inputRoute()
	if err != nil {
		return false, err
	}
	if helper {
		// The guard is consulted for every event and every stroke, so the
		// Remote unlock switch and revocations take effect immediately.
		if guard == nil || !guard.CanInjectLocked(peerID) {
			return false, input.ErrPermissionDenied
		}
		if i.usedBase {
			i.usedBase = false
			_ = i.base.ReleaseAll(ctx)
			i.m.clearHeldMods()
		}
		mode := i.m.LeaseMode()
		full := mode == ModeFull
		// A full lease serves only peers allowed to unlock, and only while
		// the switch is on, even before a switch-off has replaced the lease.
		if full && !guard.CanUnlock(peerID) {
			return false, input.ErrPermissionDenied
		}
		if full && original.Kind == protocol.InputTypeText {
			// This text can be the account password. It goes to the lock
			// screen or nowhere: the first refused stroke ends it, and the
			// rest never continues on the unlocked desktop.
			for _, stroke := range input.TextToKeyEvents(original.Text) {
				err := ctx.Err()
				if err == nil && (!guard.CanUnlock(peerID) || !guard.CanInject(peerID)) {
					err = input.ErrPermissionDenied
				}
				if err == nil {
					err = i.m.injectAs(ctx, stroke, mode, withdrawn)
				}
				if err != nil {
					// The text may have left a shift key down.
					i.releaseHelper(ctx)
					if isLockedControlRefusal(err) {
						i.m.Status(ctx)
						err = input.ErrPermissionDenied
					}
					return false, err
				}
			}
			return false, nil
		}
		// Only the host chooses the display. Both the helper and GUI use
		// coordinates local to that display, even after a layout change.
		err := i.m.injectAs(ctx, original, mode, withdrawn)
		// A release that did not reach the helper (refused there, or
		// refused here because its display went away) must not leave the
		// key or button down. Other failed events hold nothing new, and a
		// blanket release would interrupt whoever else is typing.
		release := full && (original.Kind == protocol.InputKeyUp ||
			(original.Kind == protocol.InputMouseButton && !original.Pressed))
		if isLockedControlRefusal(err) {
			// Refresh the route for subsequent events only. Replaying a
			// refused command could send private input to an unlocked app.
			i.m.Status(ctx)
			if release {
				i.releaseHelper(ctx)
			}
			return false, input.ErrPermissionDenied
		}
		if err != nil && release {
			i.releaseHelper(ctx)
		}
		return err == nil && !full && original.Kind == protocol.InputMouseMove, err
	}
	return i.ordinaryLocked(ctx, guard, peerID, ev, original)
}

// releaseHelper releases whatever the helper still holds for this lease. It
// presses nothing, and it outlives a cancelled caller.
func (i *leasedInjector) releaseHelper(ctx context.Context) {
	if i.m.LeaseMode() != ModeFull {
		return
	}
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_ = i.m.Inject(bounded, protocol.InputEvent{Kind: protocol.InputReleaseAll})
}

func (i *leasedInjector) ordinaryLocked(ctx context.Context, guard *input.PermissionGuard, peerID string, ev, original protocol.InputEvent) (bool, error) {
	if guard != nil && !guard.CanInject(peerID) {
		return false, input.ErrPermissionDenied
	}
	if ev.Kind == protocol.InputReleaseAll {
		i.usedBase = false
		return false, i.base.ReleaseAll(ctx)
	}
	if i.m.waitingForDisplay() {
		return false, input.ErrPermissionDenied
	}
	i.usedBase = true
	if ev.Kind == protocol.InputTypeText {
		for _, stroke := range input.TextToKeyEvents(ev.Text) {
			if i.m.waitingForDisplay() || (guard != nil && !guard.CanInject(peerID)) {
				return false, input.ErrPermissionDenied
			}
			if err := i.base.Inject(ctx, stroke); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	if ev.Kind == protocol.InputMouseMove || ev.Kind == protocol.InputMouseButton || ev.Kind == protocol.InputMouseWheel {
		if ordinary, ok := i.base.(interface {
			InjectOnDisplay(context.Context, protocol.InputEvent, string) error
		}); ok {
			// Ignore the peer's display_id. The GUI resolves the host's pinned
			// number and serial to current bounds, even across layout changes.
			if id := i.m.selectedDisplayID(); id != "" {
				original.DisplayID = ""
				return false, ordinary.InjectOnDisplay(ctx, original, id)
			}
		}
	}
	return false, i.base.Inject(ctx, ev)
}

func (i *leasedInjector) ReleaseAll(ctx context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.usedBase = false
	if i.m.LeaseMode() == ModeFull {
		// The helper also releases on revoke and lease loss; this only
		// shortens the window. It never generates input in another session.
		_ = i.m.Inject(ctx, protocol.InputEvent{Kind: protocol.InputReleaseAll})
	}
	return i.base.ReleaseAll(ctx)
}

func (i *leasedInjector) Probe() (bool, string) {
	i.m.refreshIdleConsole(context.Background(), true)
	helper, err := i.m.inputRoute()
	if err != nil {
		return false, "The current console session is unavailable for control."
	}
	if helper {
		i.m.mu.Lock()
		status := i.m.lastStatus
		i.m.mu.Unlock()
		full := i.m.LeaseMode() == ModeFull
		if i.m.lockedDisplay(status) == "" {
			if full {
				// Keys need no display and wake it, so stay ready.
				return true, "Remote unlock is active. Press a key or move the pointer to wake the display."
			}
			return false, "No unambiguous, awake display is available for locked pointer control."
		}
		if full {
			return true, "Remote unlock is active. Type the account password to unlock this Mac."
		}
		return true, "Only approved pointer moves are allowed while locked. macOS may hide the pointer."
	}
	if i.m.waitingForDisplay() {
		return false, "Waiting for the selected display."
	}
	_, ready, hint := input.ProbeInjector(i.base)
	return ready, hint
}
