//go:build darwin && !cgo

package input

import (
	"context"
	"fmt"
	"sync"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

// DarwinInjector tracks active HID keys/buttons for zero-stuck-key panic
// releases and maps USB HID scancodes via HIDToDarwinKeyCode. Native CGEventPost
// binding activates in the macOS native desktop build with Accessibility permission.
type DarwinInjector struct {
	mu             sync.Mutex
	pressedKeys    map[uint16]struct{}
	pressedButtons map[protocol.MouseButton]struct{}
}

// NewPlatformInjector returns the macOS HID injector.
func NewPlatformInjector() Injector {
	return &DarwinInjector{
		pressedKeys:    make(map[uint16]struct{}),
		pressedButtons: make(map[protocol.MouseButton]struct{}),
	}
}

func (i *DarwinInjector) BackendName() string { return "darwin-cgevent" }

// Probe reports that CGO native builds are required on macOS for live CGEvent posting.
func (i *DarwinInjector) Probe() (bool, string) {
	return false, "Build TailAssist natively on macOS (CGO enabled) and grant Accessibility permission for live remote control."
}

func (i *DarwinInjector) Inject(ctx context.Context, ev protocol.InputEvent) error {
	if ev.Kind == protocol.InputReleaseAll {
		return i.ReleaseAll(ctx)
	}
	i.mu.Lock()
	defer i.mu.Unlock()

	switch ev.Kind {
	case protocol.InputKeyDown:
		if code, ok := HIDToDarwinKeyCode(ev.HIDCode); ok {
			i.pressedKeys[code] = struct{}{}
		}
	case protocol.InputKeyUp:
		if code, ok := HIDToDarwinKeyCode(ev.HIDCode); ok {
			delete(i.pressedKeys, code)
		}
	case protocol.InputMouseButton:
		if ev.Pressed {
			i.pressedButtons[ev.Button] = struct{}{}
		} else {
			delete(i.pressedButtons, ev.Button)
		}
	}
	return fmt.Errorf("%w: grant macOS Accessibility permission in native Wails build to post CGEvent", ErrNotImplemented)
}

func (i *DarwinInjector) ReleaseAll(_ context.Context) error {
	i.mu.Lock()
	clear(i.pressedKeys)
	clear(i.pressedButtons)
	i.mu.Unlock()
	return nil
}
