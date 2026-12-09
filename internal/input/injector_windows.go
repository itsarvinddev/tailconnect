//go:build windows

package input

import (
	"context"
	"sync"
	"syscall"
	"unsafe"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

var (
	user32DLL     = syscall.NewLazyDLL("user32.dll")
	procSendInput = user32DLL.NewProc("SendInput")
)

const (
	inputTypeMouse    = 0
	inputTypeKeyboard = 1

	mouseEventFMove        = 0x0001
	mouseEventFLeftDown    = 0x0002
	mouseEventFLeftUp      = 0x0004
	mouseEventFRightDown   = 0x0008
	mouseEventFRightUp     = 0x0010
	mouseEventFMiddleDown  = 0x0020
	mouseEventFMiddleUp    = 0x0040
	mouseEventFWheel       = 0x0800
	mouseEventFHWheel      = 0x1000
	mouseEventFVirtualDesk = 0x4000
	mouseEventFAbsolute    = 0x8000

	keyEventFKeyUp = 0x0002
)

type winMouseInput struct {
	DX        int32
	DY        int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type winKeybdInput struct {
	VK        uint16
	Scan      uint16
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

// winInput mirrors the 40-byte 64-bit Win32 INPUT union struct.
type winInput struct {
	Type uint32
	_    uint32
	Data [32]byte
}

// WindowsInjector injects validated HID pointer and keyboard events directly
// via Win32 user32.dll SendInput (pure Go, zero CGo).
type WindowsInjector struct {
	mu             sync.Mutex
	pressedKeys    map[uint16]struct{}
	pressedButtons map[protocol.MouseButton]struct{}
}

// NewPlatformInjector returns the Windows Win32 SendInput HID injector.
func NewPlatformInjector() Injector {
	return &WindowsInjector{
		pressedKeys:    make(map[uint16]struct{}),
		pressedButtons: make(map[protocol.MouseButton]struct{}),
	}
}

func (i *WindowsInjector) BackendName() string { return "windows-sendinput" }

func (i *WindowsInjector) Inject(ctx context.Context, ev protocol.InputEvent) error {
	if ev.Kind == protocol.InputReleaseAll {
		return i.ReleaseAll(ctx)
	}

	i.mu.Lock()
	defer i.mu.Unlock()

	switch ev.Kind {
	case protocol.InputMouseMove:
		mi := winMouseInput{
			DX:    int32(ev.X * 65535),
			DY:    int32(ev.Y * 65535),
			Flags: mouseEventFMove | mouseEventFAbsolute | mouseEventFVirtualDesk,
		}
		return sendMouse(mi)

	case protocol.InputMouseButton:
		flags := winButtonFlags(ev.Button, ev.Pressed)
		if ev.Pressed {
			i.pressedButtons[ev.Button] = struct{}{}
		} else {
			delete(i.pressedButtons, ev.Button)
		}
		return sendMouse(winMouseInput{Flags: flags})

	case protocol.InputMouseWheel:
		if ev.DeltaY != 0 {
			_ = sendMouse(winMouseInput{
				MouseData: uint32(int32(-ev.DeltaY)),
				Flags:     mouseEventFWheel,
			})
		}
		if ev.DeltaX != 0 {
			_ = sendMouse(winMouseInput{
				MouseData: uint32(int32(ev.DeltaX)),
				Flags:     mouseEventFHWheel,
			})
		}
		return nil

	case protocol.InputKeyDown, protocol.InputKeyUp:
		vk, ok := HIDToWindowsVK(ev.HIDCode)
		if !ok {
			return nil
		}
		var flags uint32
		if ev.Kind == protocol.InputKeyUp {
			flags = keyEventFKeyUp
			delete(i.pressedKeys, vk)
		} else {
			i.pressedKeys[vk] = struct{}{}
		}
		return sendKey(winKeybdInput{VK: vk, Flags: flags})
	}
	return nil
}

func (i *WindowsInjector) ReleaseAll(_ context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()

	for vk := range i.pressedKeys {
		_ = sendKey(winKeybdInput{VK: vk, Flags: keyEventFKeyUp})
	}
	for btn := range i.pressedButtons {
		_ = sendMouse(winMouseInput{Flags: winButtonFlags(btn, false)})
	}
	clear(i.pressedKeys)
	clear(i.pressedButtons)
	return nil
}

func sendMouse(mi winMouseInput) error {
	var in winInput
	in.Type = inputTypeMouse
	*(*winMouseInput)(unsafe.Pointer(&in.Data[0])) = mi
	procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	return nil
}

func sendKey(ki winKeybdInput) error {
	var in winInput
	in.Type = inputTypeKeyboard
	*(*winKeybdInput)(unsafe.Pointer(&in.Data[0])) = ki
	procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	return nil
}

func winButtonFlags(btn protocol.MouseButton, pressed bool) uint32 {
	switch btn {
	case protocol.MouseRight:
		if pressed {
			return mouseEventFRightDown
		}
		return mouseEventFRightUp
	case protocol.MouseMiddle:
		if pressed {
			return mouseEventFMiddleDown
		}
		return mouseEventFMiddleUp
	default:
		if pressed {
			return mouseEventFLeftDown
		}
		return mouseEventFLeftUp
	}
}
