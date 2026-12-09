//go:build darwin

package input

import (
	"context"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

// DarwinInjector is the macOS CGEventPost HID injector stub.
type DarwinInjector struct{}

// NewPlatformInjector returns the macOS HID injector stub.
func NewPlatformInjector() Injector { return &DarwinInjector{} }

func (i *DarwinInjector) BackendName() string { return "darwin-cgevent" }

func (i *DarwinInjector) Inject(_ context.Context, _ protocol.InputEvent) error {
	return ErrNotImplemented
}

func (i *DarwinInjector) ReleaseAll(_ context.Context) error { return nil }
