//go:build darwin && cgo

package input

/*
#cgo LDFLAGS: -framework ApplicationServices -framework IOKit
#include <ApplicationServices/ApplicationServices.h>
#include <IOKit/IOKitLib.h>
#include <unistd.h>

// Match the standalone Swift HID shim. Check the foreground console and its
// lock state at dispatch, including release events on a user switch.
static int ta_ordinary_session(void) {
	CFDictionaryRef s = CGSessionCopyCurrentDictionary();
	if (!s) return 0;
	CFNumberRef owner = CFDictionaryGetValue(s, kCGSessionUserIDKey);
	int uid = 0;
	const void *locked = CFDictionaryGetValue(s, CFSTR("CGSSessionScreenIsLocked"));
	io_registry_entry_t root = IORegistryGetRootEntry(kIOMainPortDefault);
	CFTypeRef registry = NULL;
	if (root) {
		registry = IORegistryEntryCreateCFProperty(root, CFSTR("IOConsoleLocked"), kCFAllocatorDefault, 0);
		IOObjectRelease(root);
	}
	int ok = owner && CFGetTypeID(owner) == CFNumberGetTypeID() &&
		CFNumberGetValue(owner, kCFNumberIntType, &uid) && uid > 0 && (uid_t)uid == getuid() &&
		CFDictionaryGetValue(s, kCGSessionOnConsoleKey) == kCFBooleanTrue &&
		CFDictionaryGetValue(s, kCGSessionLoginDoneKey) == kCFBooleanTrue &&
		(locked || registry) && (!locked || locked == kCFBooleanFalse) &&
		(!registry || registry == kCFBooleanFalse);
	if (registry) CFRelease(registry);
	CFRelease(s);
	return ok;
}

static int ta_is_accessibility_trusted(void) {
	return AXIsProcessTrusted() ? 1 : 0;
}

static void ta_mouse_move(double nx, double ny, int dragBtn, uint64_t flags) {
	CGDirectDisplayID disp = CGMainDisplayID();
	size_t w = CGDisplayPixelsWide(disp);
	size_t h = CGDisplayPixelsHigh(disp);
	CGPoint pt = CGPointMake(nx * (double)w, ny * (double)h);
	CGEventType etype = kCGEventMouseMoved;
	CGMouseButton cbtn = kCGMouseButtonLeft;
	if (dragBtn == 1) {
		etype = kCGEventLeftMouseDragged;
		cbtn = kCGMouseButtonLeft;
	} else if (dragBtn == 2) {
		etype = kCGEventRightMouseDragged;
		cbtn = kCGMouseButtonRight;
	} else if (dragBtn == 3) {
		etype = kCGEventOtherMouseDragged;
		cbtn = kCGMouseButtonCenter;
	}
	CGEventRef ev = CGEventCreateMouseEvent(NULL, etype, pt, cbtn);
	if (ev != NULL) {
		if (flags != 0) {
			CGEventSetFlags(ev, (CGEventFlags)flags);
		}
		CGEventPost(kCGHIDEventTap, ev);
		CFRelease(ev);
	}
}

static void ta_mouse_button(double nx, double ny, int btn, int pressed, uint64_t flags) {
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
		if (flags != 0) {
			CGEventSetFlags(ev, (CGEventFlags)flags);
		}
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

static void ta_key_event(uint16_t keycode, int pressed, uint64_t flags) {
	CGEventRef ev = CGEventCreateKeyboardEvent(NULL, (CGKeyCode)keycode, pressed != 0);
	if (ev != NULL) {
		if (flags != 0) {
			CGEventSetFlags(ev, (CGEventFlags)flags);
		}
		CGEventPost(kCGHIDEventTap, ev);
		CFRelease(ev);
	}
}
*/
import "C"

import (
	"context"
	"sync"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const (
	cgFlagShift   uint64 = 0x00020000
	cgFlagControl uint64 = 0x00040000
	cgFlagAlt     uint64 = 0x00080000
	cgFlagCommand uint64 = 0x00100000
)

// DarwinInjector posts native macOS CGEvent mouse/keyboard HID events when built
// on macOS with Accessibility permission enabled, emitting proper *MouseDragged
// events while buttons are held and attaching active modifier flags.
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

// Probe checks macOS Accessibility trust via AXIsProcessTrusted().
func (i *DarwinInjector) Probe() (bool, string) {
	if C.ta_is_accessibility_trusted() != 0 {
		return true, ""
	}
	return false, "Enable Accessibility permission for TailConnect in System Settings -> Privacy & Security -> Accessibility."
}

func (i *DarwinInjector) activeDragButtonLocked() C.int {
	if _, ok := i.pressedButtons[protocol.MouseLeft]; ok {
		return 1
	}
	if _, ok := i.pressedButtons[protocol.MouseRight]; ok {
		return 2
	}
	if _, ok := i.pressedButtons[protocol.MouseMiddle]; ok {
		return 3
	}
	return 0
}

func (i *DarwinInjector) modifierFlagsLocked(extra []string) C.uint64_t {
	var flags uint64
	// Reflect pressed modifier keys (kVK_Shift/RightShift, Control, Option, Command).
	for code := range i.pressedKeys {
		switch code {
		case 0x38, 0x3C:
			flags |= cgFlagShift
		case 0x3B, 0x3E:
			flags |= cgFlagControl
		case 0x3A, 0x3D:
			flags |= cgFlagAlt
		case 0x37, 0x36:
			flags |= cgFlagCommand
		}
	}
	for _, m := range extra {
		switch m {
		case "shift":
			flags |= cgFlagShift
		case "ctrl":
			flags |= cgFlagControl
		case "alt":
			flags |= cgFlagAlt
		case "meta":
			flags |= cgFlagCommand
		}
	}
	return C.uint64_t(flags)
}

func (i *DarwinInjector) Inject(ctx context.Context, ev protocol.InputEvent) error {
	if ev.Kind == protocol.InputReleaseAll {
		return i.ReleaseAll(ctx)
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if C.ta_ordinary_session() == 0 {
		clear(i.pressedKeys)
		clear(i.pressedButtons)
		return ErrPermissionDenied
	}

	switch ev.Kind {
	case protocol.InputMouseMove:
		i.lastX = ev.X
		i.lastY = ev.Y
		C.ta_mouse_move(C.double(ev.X), C.double(ev.Y), i.activeDragButtonLocked(), i.modifierFlagsLocked(ev.Modifiers))
	case protocol.InputMouseButton:
		if ev.X > 0 || ev.Y > 0 {
			i.lastX = ev.X
			i.lastY = ev.Y
		}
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
		C.ta_mouse_button(C.double(i.lastX), C.double(i.lastY), btnCode, pressed, i.modifierFlagsLocked(ev.Modifiers))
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
			C.ta_key_event(C.uint16_t(code), pressed, i.modifierFlagsLocked(ev.Modifiers))
		}
	}
	return nil
}

func (i *DarwinInjector) ReleaseAll(_ context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if C.ta_ordinary_session() == 0 {
		clear(i.pressedKeys)
		clear(i.pressedButtons)
		return nil
	}
	for code := range i.pressedKeys {
		C.ta_key_event(C.uint16_t(code), 0, 0)
	}
	for btn := range i.pressedButtons {
		btnCode := C.int(0)
		if btn == protocol.MouseRight {
			btnCode = 1
		} else if btn == protocol.MouseMiddle {
			btnCode = 2
		}
		C.ta_mouse_button(C.double(i.lastX), C.double(i.lastY), btnCode, 0, 0)
	}
	clear(i.pressedKeys)
	clear(i.pressedButtons)
	return nil
}
