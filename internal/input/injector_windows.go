//go:build windows

package input

import (
	"context"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

// WindowsInjector is the Windows SendInput HID injector stub.
type WindowsInjector struct{}

// NewPlatformInjector returns the Windows HID injector stub.
func NewPlatformInjector() Injector { return &WindowsInjector{} }

func (i *WindowsInjector) BackendName() string { return "windows-sendinput" }

func (i *WindowsInjector) Inject(_ context.Context, _ protocol.InputEvent) error {
	return ErrNotImplemented
}

func (i *WindowsInjector) ReleaseAll(_ context.Context) error { return nil }
