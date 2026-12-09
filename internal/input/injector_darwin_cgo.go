//go:build darwin && cgo

package input

/*
#cgo LDFLAGS: -framework ApplicationServices
#include <ApplicationServices/ApplicationServices.h>

static void ta_mouse_move(double nx, double ny) {
	CGDirectDisplayID disp = CGMainDisplayID();
	size_t w = CGDisplayPixelsWide(disp);
	size_t h = CGDisplayPixelsHigh(disp);
	CGPoint pt = CGPointMake(nx * (double)w, ny * (double)h);
	CGEventRef ev = CGEventCreateMouseEvent(NULL, kCGEventMouseMoved, pt, kCGMouseButtonLeft);
	if (ev != NULL) {
		CGEventPost(kCGHIDEventTap, ev);
		CFRelease(ev);
	}
}

static void ta_mouse_button(double nx, double ny, int btn, int pressed) {
	CGDirectDisplayID disp = CGMainDisplayID();
	size_t w = CGDisplayPixelsWide(disp);
	size_t h = CGDisplayPixelsHigh(disp);
	CGPoint pt = CGPointMake(nx * (double)w, ny * (double)h);
	CGEventType etype = pressed ? kCGEventLeftMouseDown : kCGEventLeftMouseUp;
	CGMouseButton cbtn = kCGMouseButtonLeft;
	if (btn == 1) {
		etype = pressed ? kCGEventRightMouseDown : kCGEventRightMouseUp;
		cbtn = kCGMouseButtonRight;
	} else if (btn == 2) {
		etype = pressed ? kCGEventOtherMouseDown : kCGEventOtherMouseUp;
		cbtn = kCGMouseButtonCenter;
	}
	CGEventRef ev = CGEventCreateMouseEvent(NULL, etype, pt, cbtn);
	if (ev != NULL) {
		CGEventPost(kCGHIDEventTap, ev);
		CFRelease(ev);
	}
}

static void ta_mouse_wheel(int dy, int dx) {
	CGEventRef ev = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitPixel, 2, -dy, dx);
	if (ev != NULL) {
		CGEventPost(kCGHIDEventTap, ev);
		CFRelease(ev);
	}
}

static void ta_key_event(uint16_t keycode, int pressed) {
	CGEventRef ev = CGEventCreateKeyboardEvent(NULL, (CGKeyCode)keycode, pressed != 0);
	if (ev != NULL) {
		CGEventPost(kCGHIDEventTap, ev);
		CFRelease(ev);
	}
}
*/
import "C"

import (
	"context"
	"sync"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

// DarwinInjector posts native macOS CGEvent mouse/keyboard HID events when built
// on macOS with Accessibility permission enabled.
type DarwinInjector struct {
	mu             sync.Mutex
	lastX          float64
	lastY          float64
	pressedKeys    map[uint16]struct{}
	pressedButtons map[protocol.MouseButton]struct{}
}

// NewPlatformInjector returns the native macOS CoreGraphics HID injector.
func NewPlatformInjector() Injector {
	return &DarwinInjector{
		pressedKeys:    make(map[uint16]struct{}),
		pressedButtons: make(map[protocol.MouseButton]struct{}),
	}
}

func (i *DarwinInjector) BackendName() string { return "darwin-cgevent" }

func (i *DarwinInjector) Inject(ctx context.Context, ev protocol.InputEvent) error {
	if ev.Kind == protocol.InputReleaseAll {
		return i.ReleaseAll(ctx)
	}
	i.mu.Lock()
	defer i.mu.Unlock()

	switch ev.Kind {
	case protocol.InputMouseMove:
		i.lastX = ev.X
		i.lastY = ev.Y
		C.ta_mouse_move(C.double(ev.X), C.double(ev.Y))
	case protocol.InputMouseButton:
		i.lastX = ev.X
		i.lastY = ev.Y
		btnCode := C.int(0)
		if ev.Button == protocol.MouseRight {
			btnCode = 1
		} else if ev.Button == protocol.MouseMiddle {
			btnCode = 2
		}
		pressed := C.int(0)
		if ev.Pressed {
			pressed = 1
			i.pressedButtons[ev.Button] = struct{}{}
		} else {
			delete(i.pressedButtons, ev.Button)
		}
		C.ta_mouse_button(C.double(ev.X), C.double(ev.Y), btnCode, pressed)
	case protocol.InputMouseWheel:
		C.ta_mouse_wheel(C.int(ev.DeltaY), C.int(ev.DeltaX))
	case protocol.InputKeyDown, protocol.InputKeyUp:
		if code, ok := HIDToDarwinKeyCode(ev.HIDCode); ok {
			pressed := C.int(0)
			if ev.Kind == protocol.InputKeyDown {
				pressed = 1
				i.pressedKeys[code] = struct{}{}
			} else {
				delete(i.pressedKeys, code)
			}
			C.ta_key_event(C.uint16_t(code), pressed)
		}
	}
	return nil
}

func (i *DarwinInjector) ReleaseAll(_ context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	for code := range i.pressedKeys {
		C.ta_key_event(C.uint16_t(code), 0)
	}
	for btn := range i.pressedButtons {
		btnCode := C.int(0)
		if btn == protocol.MouseRight {
			btnCode = 1
		} else if btn == protocol.MouseMiddle {
			btnCode = 2
		}
		C.ta_mouse_button(C.double(i.lastX), C.double(i.lastY), btnCode, 0)
	}
	clear(i.pressedKeys)
	clear(i.pressedButtons)
	return nil
}
