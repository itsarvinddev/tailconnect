// Package power keeps a machine awake while a remote desktop session is
// active and wakes a sleeping display when a viewer connects.
//
// Without it, a host whose display sleeps mid-session streams a black screen
// and a host that suspends drops the session entirely. Every implementation is
// pure Go: no cgo, so cross-compilation and the zero-CGO packaging story are
// unaffected.
package power

import (
	"context"
	"errors"
)

// ErrUnsupported is returned by platforms with no idle-inhibit primitive.
var ErrUnsupported = errors.New("power management is not supported on this platform")

// Inhibitor holds a machine awake for the lifetime of an active session.
//
// Callers must invoke Release exactly once; it is safe to call on a nil-safe
// zero value returned alongside an error.
type Inhibitor interface {
	// Release drops the inhibit and lets the OS resume normal idle behaviour.
	Release() error
	// Backend names the mechanism in use, for diagnostics.
	Backend() string
}

// NoopInhibitor is used when no platform primitive is available.
type NoopInhibitor struct{}

// Release satisfies Inhibitor.
func (NoopInhibitor) Release() error { return nil }

// Backend satisfies Inhibitor.
func (NoopInhibitor) Backend() string { return "none" }

// Inhibit prevents the display and system from idling.
//
// It returns a working Inhibitor on every supported platform and never fails
// the caller: a host that cannot inhibit simply keeps the historical
// behaviour instead of refusing to start a session.
func Inhibit(ctx context.Context, reason string) Inhibitor {
	inh, err := platformInhibit(ctx, reason)
	if err != nil || inh == nil {
		return NoopInhibitor{}
	}
	return inh
}

// WakeDisplay asks the OS to turn the display back on and reset its idle
// timer. Failures are non-fatal: a viewer that connects to a still-sleeping
// display simply sees a black frame until the user moves the mouse.
func WakeDisplay(ctx context.Context) error {
	return platformWakeDisplay(ctx)
}

// Supported reports whether this platform can hold an idle inhibit.
func Supported() bool { return platformSupported() }
