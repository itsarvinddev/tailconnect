//go:build linux

package input

import (
	"context"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

// LinuxInjector is the Linux XDG RemoteDesktop Portal / uinput HID injector stub.
type LinuxInjector struct{}

// NewPlatformInjector returns the Linux HID injector stub.
func NewPlatformInjector() Injector { return &LinuxInjector{} }

func (i *LinuxInjector) BackendName() string { return "linux-portal-uinput" }

func (i *LinuxInjector) Inject(_ context.Context, _ protocol.InputEvent) error {
	return ErrNotImplemented
}

func (i *LinuxInjector) ReleaseAll(_ context.Context) error { return nil }
