//go:build darwin

package signaling

import (
	"context"
	"encoding/json"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/remoteunlock"
)

type darwinSecureDesktop struct{ manager *remoteunlock.Manager }

func (*darwinSecureDesktop) requiresExplicitControl() {}

func (d *darwinSecureDesktop) desktopCursorAllowed(ctx context.Context) bool {
	return d.manager.DesktopCursorAllowed(ctx)
}

func (d *darwinSecureDesktop) topology(ctx context.Context) string {
	s := d.manager.Status(ctx)
	data, _ := json.Marshal(struct {
		Session  string
		Displays []capture.DisplayInfo
	}{s.ConsoleSession, s.Displays})
	return string(data)
}

func newSecureDesktopController() secureDesktopController {
	d := &darwinSecureDesktop{remoteunlock.NewManager()}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		d.manager.RepairStaleHelper(ctx)
	}()
	return d
}
func (d *darwinSecureDesktop) status(ctx context.Context) secureDesktopStatus {
	return macHelperStatus(d.manager.Status(ctx))
}

func macHelperStatus(s remoteunlock.Status) secureDesktopStatus {
	installed := s.Registration == "enabled" || s.Registration == "requires_approval"
	owned := s.ConsoleSession == "locked" && s.Locked || s.ConsoleSession == "desktop" && !s.Locked
	ready := s.Registration == "enabled" && s.Signed && s.Connected && s.LockStateKnown && owned && s.InputReady
	// The lease outlives an unlock; it controls the lock screen only while
	// the console is locked.
	lockedControl := remoteunlock.ModeNone
	if ready && s.LeaseActive && s.Locked {
		lockedControl = remoteunlock.ModePointer
		if s.LeaseMode == remoteunlock.ModeFull {
			lockedControl = remoteunlock.ModeFull
		}
	}
	return secureDesktopStatus{
		Platform: "darwin", Supported: s.Supported, Installed: installed,
		ConsoleSession: s.ConsoleSession, Active: ready && s.LeaseActive,
		LockedControl:     lockedControl,
		LockedPointerOnly: ready && s.Locked && s.LeaseActive && lockedControl == remoteunlock.ModePointer,
		// This service is input-only. Screen recording is reported by the GUI.
		Ready: ready && !s.Locked, ApprovalRequired: s.Registration == "requires_approval", Hint: s.Hint,
	}
}
func (d *darwinSecureDesktop) configure(ctx context.Context, action string) error {
	switch action {
	case "install":
		return d.manager.Register(ctx)
	case "remove":
		return d.manager.Unregister(ctx)
	case "settings":
		return d.manager.OpenSettings(ctx)
	}
	return errUnsupportedSecureAction
}
func (d *darwinSecureDesktop) acquire(ctx context.Context, mode string) error {
	return d.manager.AcquireMode(ctx, mode)
}
func (d *darwinSecureDesktop) revoke(ctx context.Context) error { return d.manager.Revoke(ctx) }
func (d *darwinSecureDesktop) blockLockedCapture(ctx context.Context, blocked bool) {
	d.manager.SetLockedCaptureBlocked(ctx, blocked)
}
func (d *darwinSecureDesktop) bindGuard(g *input.PermissionGuard) { d.manager.BindGuard(g) }
func (d *darwinSecureDesktop) leaseLost() bool                    { return d.manager.Lost() }
func (d *darwinSecureDesktop) wake(ctx context.Context)           { d.manager.Wake(ctx) }
func (d *darwinSecureDesktop) wrapInjector(i input.Injector) input.Injector {
	return d.manager.WrapInjector(i)
}
func (d *darwinSecureDesktop) wrapCapturer(c capture.Capturer) capture.Capturer {
	return d.manager.WrapCapturer(c)
}
func (d *darwinSecureDesktop) close() error { return d.manager.Close() }
