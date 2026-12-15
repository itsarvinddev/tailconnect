//go:build linux

package signaling

import (
	"context"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/sessionenv"
)

// Linux uses the signed-in user's existing display capture and input permissions.
// There is no privileged helper or login-session unlock operation.
type linuxSecureDesktop struct {
	probe    func(context.Context) (sessionenv.Console, error)
	reader   sessionenv.ConsoleReader
	closed   bool
	injector input.Injector
	mu       sync.Mutex
	at       time.Time
	session  string
	state    string
	kind     string
	until    time.Time
}

func newSecureDesktopController() secureDesktopController {
	d := &linuxSecureDesktop{}
	d.probe = d.reader.Read
	return d
}

func (*linuxSecureDesktop) requiresExplicitControl() {}

func (d *linuxSecureDesktop) consoleState(ctx context.Context, fresh bool) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return consoleUnknown
	}
	// Coalesce high-frequency cursor moves. Check frames, keys and button
	// presses against the current foreground session and lock state.
	if !fresh && time.Since(d.at) < 16*time.Millisecond {
		return d.state
	}
	ctx, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
	defer cancel()
	c, err := d.probe(ctx)
	d.at = time.Now()
	if err != nil || c.SessionID == "" || (d.session != "" && d.session != c.SessionID) {
		d.state, d.until = consoleUnknown, time.Time{}
		return d.state
	}
	d.session, d.kind, d.state = c.SessionID, c.Type, consoleDesktop
	if c.Locked {
		d.state = consoleLocked
	}
	return d.state
}

func (d *linuxSecureDesktop) desktopCursorAllowed(ctx context.Context) bool {
	return d.consoleState(ctx, false) == consoleDesktop
}

func (d *linuxSecureDesktop) status(ctx context.Context) secureDesktopStatus {
	state := d.consoleState(ctx, true)
	_, ready, hint := input.ProbeInjector(d.injector)
	d.mu.Lock()
	kind := d.kind
	d.mu.Unlock()
	switch {
	case state == consoleUnknown:
		ready = false
		hint = "No verified local desktop. Start TailConnect in the active user's graphical session with systemd-logind."
	case ready && kind == "wayland":
		hint = "Wayland may suspend screen sharing when locked. Sign-in requires a live view of the lock screen."
	}
	status := secureDesktopStatus{Platform: "linux", Supported: true, Ready: ready, ConsoleSession: state, Hint: hint, Active: d.fullLease()}
	if state == consoleLocked && status.Active && ready {
		status.LockedControl = lockModeFull
	}
	return status
}

func (d *linuxSecureDesktop) acceptsSource(source capture.SignInSource) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state == consoleLocked && ((d.kind == "wayland" && source == capture.WaylandLive) ||
		(d.kind == "x11" && source == capture.X11Console))
}

func (d *linuxSecureDesktop) fullLease() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return time.Now().Before(d.until)
}

func (d *linuxSecureDesktop) acquire(ctx context.Context, mode string) error {
	if mode != lockModeFull || d.consoleState(ctx, true) == consoleUnknown {
		_ = d.revoke(ctx)
		return errUnsupportedSecureAction
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state == consoleUnknown {
		return errUnsupportedSecureAction
	}
	d.until = time.Now().Add(3 * time.Second)
	return nil
}

func (d *linuxSecureDesktop) revoke(context.Context) error {
	d.mu.Lock()
	d.until = time.Time{}
	d.mu.Unlock()
	return nil
}
func (*linuxSecureDesktop) configure(context.Context, string) error {
	return errUnsupportedSecureAction
}
func (d *linuxSecureDesktop) wrapInjector(i input.Injector) input.Injector {
	d.injector = i
	return i
}
func (*linuxSecureDesktop) wrapCapturer(c capture.Capturer) capture.Capturer { return c }
func (d *linuxSecureDesktop) close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	d.until = time.Time{}
	d.state = consoleUnknown
	d.reader.Close()
	return nil
}
