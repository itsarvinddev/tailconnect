//go:build windows

package signaling

import (
	"context"
	"github.com/itsarvinddev/tailassist/internal/capture"
	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/windowsservice"
)

type windowsSecureDesktop struct{ client *windowsservice.Client }

func newSecureDesktopController() secureDesktopController {
	return &windowsSecureDesktop{windowsservice.NewClient()}
}
func (d *windowsSecureDesktop) status(ctx context.Context) secureDesktopStatus {
	s, err := d.client.Status(ctx)
	if err != nil && s.Hint == "" {
		s.Hint = err.Error()
	}
	status := secureDesktopStatus{Platform: "windows", Supported: true, Installed: s.Installed, Ready: s.Ready, Active: s.Active, Hint: s.Hint}
	if s.Active && windowsservice.NeedsSecureDesktop() {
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

// acquire takes the mode refreshSecureDesktopLease chose: full only while a
// controller holds an unlock-capable grant, pointer otherwise.
func (d *windowsSecureDesktop) acquire(ctx context.Context, mode string) error {
	if mode != lockModeFull {
		mode = lockModePointer
	}
	return d.client.Grant(ctx, mode)
}

// sendSecureAttention sends Ctrl+Alt+Del through the service's full lease.
func (d *windowsSecureDesktop) sendSecureAttention(ctx context.Context) error {
	return d.client.SendSecureAttention(ctx)
}
func (d *windowsSecureDesktop) revoke(ctx context.Context) error                 { return d.client.Revoke(ctx) }
func (d *windowsSecureDesktop) wrapInjector(i input.Injector) input.Injector     { return i }
func (d *windowsSecureDesktop) wrapCapturer(c capture.Capturer) capture.Capturer { return c }
func (d *windowsSecureDesktop) close() error                                     { return nil }
