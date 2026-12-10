//go:build windows

package input

import (
	"context"
	"math"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

var (
	user32DLL         = syscall.NewLazyDLL("user32.dll")
	procSendInput     = user32DLL.NewProc("SendInput")
	procMapVirtualKey = user32DLL.NewProc("MapVirtualKeyW")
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
	mouseEventFXDown       = 0x0080
	mouseEventFXUp         = 0x0100
	mouseEventFWheel       = 0x0800
	mouseEventFHWheel      = 0x1000
	mouseEventFVirtualDesk = 0x4000
	mouseEventFAbsolute    = 0x8000

	xButton1 = 0x0001
	xButton2 = 0x0002

	keyEventFExtendedKey = 0x0001
	keyEventFKeyUp       = 0x0002

	vkLShift   uint16 = 0xA0
	vkRShift   uint16 = 0xA1
	vkLControl uint16 = 0xA2
	vkRControl uint16 = 0xA3
	vkLMenu    uint16 = 0xA4
	vkRMenu    uint16 = 0xA5
	vkLWin     uint16 = 0x5B
	vkRWin     uint16 = 0x5C
)

func isWindowsModifierVK(vk uint16) bool {
	switch vk {
	case vkLShift, vkRShift, vkLControl, vkRControl, vkLMenu, vkRMenu, vkLWin, vkRWin:
		return true
	}
	return false
}

func isExtendedWindowsVK(vk uint16) bool {
	switch vk {
	case 0x21, 0x22, 0x23, 0x24, // PageUp, PageDown, End, Home
		0x25, 0x26, 0x27, 0x28, // Arrow keys
		0x2C, 0x2D, 0x2E, // PrintScreen, Insert, Delete
		0x5B, 0x5C, 0x5D, // LWin, RWin, Apps/ContextMenu
		0x6F,       // Numpad Divide
		0xA3, 0xA5: // RControl, RMenu (Right Alt)
		return true
	}
	return false
}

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
	syntheticMods  map[uint16]struct{}
	pressedButtons map[protocol.MouseButton]struct{}
	wheelAccumX    float64
	wheelAccumY    float64
	lastWheelAt    time.Time
}

// NewPlatformInjector returns the Windows Win32 SendInput HID injector.
func NewPlatformInjector() Injector {
	return &WindowsInjector{
		pressedKeys:    make(map[uint16]struct{}),
		syntheticMods:  make(map[uint16]struct{}),
		pressedButtons: make(map[protocol.MouseButton]struct{}),
	}
}

func (i *WindowsInjector) BackendName() string { return "windows-sendinput" }

// Probe checks that user32.dll SendInput is resolvable on this Windows host.
func (i *WindowsInjector) Probe() (bool, string) {
	if err := procSendInput.Find(); err != nil {
		return false, "user32.dll SendInput unavailable: " + err.Error()
	}
	return true, ""
}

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
		flags, mouseData := winButtonFlags(ev.Button, ev.Pressed)
		mi := winMouseInput{
			MouseData: mouseData,
			Flags:     flags,
		}
		if ev.X > 0 || ev.Y > 0 {
			mi.DX = int32(ev.X * 65535)
			mi.DY = int32(ev.Y * 65535)
			mi.Flags |= mouseEventFMove | mouseEventFAbsolute | mouseEventFVirtualDesk
		}
		if ev.Pressed {
			i.pressedButtons[ev.Button] = struct{}{}
		} else {
			delete(i.pressedButtons, ev.Button)
		}
		return sendMouse(mi)

	case protocol.InputMouseWheel:
		now := time.Now()
		if !i.lastWheelAt.IsZero() && now.Sub(i.lastWheelAt) > 350*time.Millisecond {
			i.wheelAccumX = 0
			i.wheelAccumY = 0
		}
		i.lastWheelAt = now
		if ev.DeltaY != 0 {
			i.wheelAccumY += -ev.DeltaY
			if stepY := int32(math.Trunc(i.wheelAccumY)); stepY != 0 {
				i.wheelAccumY -= float64(stepY)
				_ = sendMouse(winMouseInput{
					MouseData: uint32(stepY),
					Flags:     mouseEventFWheel,
				})
			}
		}
		if ev.DeltaX != 0 {
			i.wheelAccumX += ev.DeltaX
			if stepX := int32(math.Trunc(i.wheelAccumX)); stepX != 0 {
				i.wheelAccumX -= float64(stepX)
				_ = sendMouse(winMouseInput{
					MouseData: uint32(stepX),
					Flags:     mouseEventFHWheel,
				})
			}
		}
		return nil

	case protocol.InputKeyDown, protocol.InputKeyUp:
		vk, ok := HIDToWindowsVK(ev.HIDCode)
		if !ok {
			return nil
		}
		isMod := isWindowsModifierVK(vk)
		var flags uint32
		if isExtendedWindowsVK(vk) {
			flags |= keyEventFExtendedKey
		}
		if ev.Kind == protocol.InputKeyDown {
			if !isMod && len(ev.Modifiers) > 0 {
				i.ensureSyntheticWinModsLocked(ev.Modifiers)
			}
			i.pressedKeys[vk] = struct{}{}
			delete(i.syntheticMods, vk)
			scan, _, _ := procMapVirtualKey.Call(uintptr(vk), 0)
			return sendKey(winKeybdInput{VK: vk, Scan: uint16(scan), Flags: flags})
		}

		flags |= keyEventFKeyUp
		delete(i.pressedKeys, vk)
		delete(i.syntheticMods, vk)
		scan, _, _ := procMapVirtualKey.Call(uintptr(vk), 0)
		err := sendKey(winKeybdInput{VK: vk, Scan: uint16(scan), Flags: flags})
		if !isMod && len(i.syntheticMods) > 0 {
			i.releaseSyntheticWinModsLocked(ev.Modifiers)
		}
		return err
	}
	return nil
}

func parseWantedWinMods(modifiers []string) (ctrl, shift, alt, meta bool) {
	for _, m := range modifiers {
		switch m {
		case "ctrl", "control", "Ctrl", "Control":
			ctrl = true
		case "shift", "Shift":
			shift = true
		case "alt", "option", "Alt", "Option":
			alt = true
		case "meta", "cmd", "command", "super", "Meta", "Cmd":
			meta = true
		}
	}
	return
}

func (i *WindowsInjector) ensureSyntheticWinModsLocked(modifiers []string) {
	wantCtrl, wantShift, wantAlt, wantMeta := parseWantedWinMods(modifiers)
	pressIfMissing := func(want bool, left, right uint16) {
		if !want {
			return
		}
		_, hasL := i.pressedKeys[left]
		_, hasR := i.pressedKeys[right]
		if !hasL && !hasR {
			i.pressedKeys[left] = struct{}{}
			i.syntheticMods[left] = struct{}{}
			var fl uint32
			if isExtendedWindowsVK(left) {
				fl |= keyEventFExtendedKey
			}
			scan, _, _ := procMapVirtualKey.Call(uintptr(left), 0)
			_ = sendKey(winKeybdInput{VK: left, Scan: uint16(scan), Flags: fl})
		}
	}
	pressIfMissing(wantCtrl, vkLControl, vkRControl)
	pressIfMissing(wantShift, vkLShift, vkRShift)
	pressIfMissing(wantAlt, vkLMenu, vkRMenu)
	pressIfMissing(wantMeta, vkLWin, vkRWin)
}

func (i *WindowsInjector) releaseSyntheticWinModsLocked(stillWanted []string) {
	wantCtrl, wantShift, wantAlt, wantMeta := parseWantedWinMods(stillWanted)
	for modVK := range i.syntheticMods {
		keep := (modVK == vkLControl && wantCtrl) ||
			(modVK == vkLShift && wantShift) ||
			(modVK == vkLMenu && wantAlt) ||
			(modVK == vkLWin && wantMeta)
		if !keep {
			delete(i.syntheticMods, modVK)
			delete(i.pressedKeys, modVK)
			fl := uint32(keyEventFKeyUp)
			if isExtendedWindowsVK(modVK) {
				fl |= keyEventFExtendedKey
			}
			scan, _, _ := procMapVirtualKey.Call(uintptr(modVK), 0)
			_ = sendKey(winKeybdInput{VK: modVK, Scan: uint16(scan), Flags: fl})
		}
	}
}

func (i *WindowsInjector) ReleaseAll(_ context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()

	for vk := range i.pressedKeys {
		flags := uint32(keyEventFKeyUp)
		if isExtendedWindowsVK(vk) {
			flags |= keyEventFExtendedKey
		}
		scan, _, _ := procMapVirtualKey.Call(uintptr(vk), 0)
		_ = sendKey(winKeybdInput{VK: vk, Scan: uint16(scan), Flags: flags})
	}
	for btn := range i.pressedButtons {
		flags, mouseData := winButtonFlags(btn, false)
		_ = sendMouse(winMouseInput{MouseData: mouseData, Flags: flags})
	}
	clear(i.pressedKeys)
	clear(i.syntheticMods)
	clear(i.pressedButtons)
	i.wheelAccumX = 0
	i.wheelAccumY = 0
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

func winButtonFlags(btn protocol.MouseButton, pressed bool) (uint32, uint32) {
	switch btn {
	case protocol.MouseRight:
		if pressed {
			return mouseEventFRightDown, 0
		}
		return mouseEventFRightUp, 0
	case protocol.MouseMiddle:
		if pressed {
			return mouseEventFMiddleDown, 0
		}
		return mouseEventFMiddleUp, 0
	case protocol.MouseBack:
		if pressed {
			return mouseEventFXDown, xButton1
		}
		return mouseEventFXUp, xButton1
	case protocol.MouseForward:
		if pressed {
			return mouseEventFXDown, xButton2
		}
		return mouseEventFXUp, xButton2
	default:
		if pressed {
			return mouseEventFLeftDown, 0
		}
		return mouseEventFLeftUp, 0
	}
}
