//go:build windows

package signaling

import (
	"context"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/windowsservice"
)

type windowsSecureDesktop struct{ client *windowsservice.Client }

func newSecureDesktopController() secureDesktopController {
	return &windowsSecureDesktop{windowsservice.NewClient()}
}
func (*windowsSecureDesktop) acceptsSource(source capture.SignInSource) bool {
	return source == capture.WindowsSecureDesktop
}
func (*windowsSecureDesktop) requiresExplicitControl() {}
func (*windowsSecureDesktop) consoleState(context.Context, bool) string {
	if windowsservice.NeedsSecureDesktop() {
		return consoleLocked
	}
	return consoleDesktop
}
func (d *windowsSecureDesktop) fullLease() bool { return d.client.Mode() == lockModeFull }
func (d *windowsSecureDesktop) desktopCursorAllowed(ctx context.Context) bool {
	return d.consoleState(ctx, false) == consoleDesktop
}
func (d *windowsSecureDesktop) status(ctx context.Context) secureDesktopStatus {
	s, err := d.client.Status(ctx)
	if err != nil && s.Hint == "" {
		s.Hint = err.Error()
	}
	status := secureDesktopStatus{Platform: "windows", Supported: true, Installed: s.Installed, Ready: s.Ready, Active: s.Active, Hint: s.Hint}
	status.ConsoleSession = d.consoleState(ctx, true)
	if s.Active && status.ConsoleSession == consoleLocked {
		status.LockedControl = d.client.Mode()
		status.LockedPointerOnly = status.LockedControl == lockModePointer
	}
	return status
}
func (d *windowsSecureDesktop) configure(ctx context.Context, action string) error {
	switch action {
	case "install":
		return d.client.Install(ctx)
	case "remove":
		return d.client.Uninstall(ctx)
	}
	return errUnsupportedSecureAction
}

// The broker may capture a protected screen even under a pointer lease.
// Never open it unless the owner has opted in to a private sign-in.
func (d *windowsSecureDesktop) acquire(ctx context.Context, mode string) error {
	if mode != lockModeFull {
		return errUnsupportedSecureAction
	}
	return d.client.Grant(ctx, mode)
}

// sendSecureAttention sends Ctrl+Alt+Del through the service's full lease.
func (d *windowsSecureDesktop) sendSecureAttention(ctx context.Context) error {
	return d.client.SendSecureAttention(ctx)
}
func (d *windowsSecureDesktop) revoke(ctx context.Context) error {
	if !d.client.Active() {
		return nil
	}
	return d.client.Revoke(ctx)
}
func (d *windowsSecureDesktop) wrapInjector(i input.Injector) input.Injector     { return i }
func (d *windowsSecureDesktop) wrapCapturer(c capture.Capturer) capture.Capturer { return c }
func (d *windowsSecureDesktop) close() error                                     { return nil }
