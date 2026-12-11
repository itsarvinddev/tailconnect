//go:build darwin

package signaling

import (
	"context"
	"encoding/json"
	"github.com/itsarvinddev/tailassist/internal/capture"
	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/remoteunlock"
)

type darwinSecureDesktop struct{ manager *remoteunlock.Manager }

func (d *darwinSecureDesktop) topology(ctx context.Context) string {
	s := d.manager.Status(ctx)
	data, _ := json.Marshal(struct {
		Locked   bool
		Displays []capture.DisplayInfo
	}{s.Locked, s.Displays})
	return string(data)
}

func newSecureDesktopController() secureDesktopController {
	return &darwinSecureDesktop{remoteunlock.NewManager()}
}
func (d *darwinSecureDesktop) status(ctx context.Context) secureDesktopStatus {
	s := d.manager.Status(ctx)
	installed := s.Registration == "enabled" || s.Registration == "requires_approval"
	return secureDesktopStatus{Platform: "darwin", Supported: s.Supported, Installed: installed, Ready: s.Signed && s.Connected && s.LockStateKnown && s.InputReady && s.CaptureReady, Active: s.LeaseActive, ApprovalRequired: s.Registration == "requires_approval", Hint: s.Hint}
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
func (d *darwinSecureDesktop) acquire(ctx context.Context) error { return d.manager.Acquire(ctx) }
func (d *darwinSecureDesktop) revoke(ctx context.Context) error  { return d.manager.Revoke(ctx) }
func (d *darwinSecureDesktop) wrapInjector(i input.Injector) input.Injector {
	return d.manager.WrapInjector(i)
}
func (d *darwinSecureDesktop) wrapCapturer(c capture.Capturer) capture.Capturer {
	return d.manager.WrapCapturer(c)
}
func (d *darwinSecureDesktop) close() error { return d.manager.Close() }
