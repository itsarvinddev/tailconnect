//go:build windows

package input

import (
	"context"
	"errors"
	"fmt"
	"github.com/itsarvinddev/tailassist/internal/windowsservice"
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
	return &serviceInjector{native: NewNativeInjector(), client: windowsservice.NewClient()}
}

// NewNativeInjector is used only inside the trusted service worker to avoid recursion.
func NewNativeInjector() *WindowsInjector {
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
		if err := sendMouse(mi); err != nil {
			return err
		}
		if ev.Pressed {
			i.pressedButtons[ev.Button] = struct{}{}
		} else {
			delete(i.pressedButtons, ev.Button)
		}
		return nil

	case protocol.InputMouseWheel:
		now := time.Now()
		accumX, accumY := i.wheelAccumX, i.wheelAccumY
		if !i.lastWheelAt.IsZero() && now.Sub(i.lastWheelAt) > 350*time.Millisecond {
			accumX = 0
			accumY = 0
		}
		nextY := accumY
		var stepY int32
		if ev.DeltaY != 0 {
			nextY += -ev.DeltaY
			stepY = int32(math.Trunc(nextY))
			if stepY != 0 {
				if err := sendMouse(winMouseInput{
					MouseData: uint32(stepY),
					Flags:     mouseEventFWheel,
				}); err != nil {
					return err
				}
				nextY -= float64(stepY)
			}
		}
		nextX := accumX
		if ev.DeltaX != 0 {
			nextX += ev.DeltaX
			if stepX := int32(math.Trunc(nextX)); stepX != 0 {
				if err := sendMouse(winMouseInput{
					MouseData: uint32(stepX),
					Flags:     mouseEventFHWheel,
				}); err != nil {
					if stepY != 0 {
						i.wheelAccumY = nextY
						i.lastWheelAt = now
					}
					return err
				}
				nextX -= float64(stepX)
			}
		}
		i.wheelAccumX = nextX
		i.wheelAccumY = nextY
		i.lastWheelAt = now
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
				if err := i.ensureSyntheticWinModsLocked(ev.Modifiers); err != nil {
					return err
				}
			}
			scan, _, _ := procMapVirtualKey.Call(uintptr(vk), 0)
			if err := sendKey(winKeybdInput{VK: vk, Scan: uint16(scan), Flags: flags}); err != nil {
				return err
			}
			i.pressedKeys[vk] = struct{}{}
			delete(i.syntheticMods, vk)
			return nil
		}

		flags |= keyEventFKeyUp
		scan, _, _ := procMapVirtualKey.Call(uintptr(vk), 0)
		err := sendKey(winKeybdInput{VK: vk, Scan: uint16(scan), Flags: flags})
		if err == nil {
			delete(i.pressedKeys, vk)
			delete(i.syntheticMods, vk)
		}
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

func (i *WindowsInjector) ensureSyntheticWinModsLocked(modifiers []string) error {
	wantCtrl, wantShift, wantAlt, wantMeta := parseWantedWinMods(modifiers)
	pressIfMissing := func(want bool, left, right uint16) error {
		if !want {
			return nil
		}
		_, hasL := i.pressedKeys[left]
		_, hasR := i.pressedKeys[right]
		if !hasL && !hasR {
			var fl uint32
			if isExtendedWindowsVK(left) {
				fl |= keyEventFExtendedKey
			}
			scan, _, _ := procMapVirtualKey.Call(uintptr(left), 0)
			if err := sendKey(winKeybdInput{VK: left, Scan: uint16(scan), Flags: fl}); err != nil {
				return err
			}
			i.pressedKeys[left] = struct{}{}
			i.syntheticMods[left] = struct{}{}
		}
		return nil
	}
	if err := pressIfMissing(wantCtrl, vkLControl, vkRControl); err != nil {
		return err
	}
	if err := pressIfMissing(wantShift, vkLShift, vkRShift); err != nil {
		return err
	}
	if err := pressIfMissing(wantAlt, vkLMenu, vkRMenu); err != nil {
		return err
	}
	if err := pressIfMissing(wantMeta, vkLWin, vkRWin); err != nil {
		return err
	}
	return nil
}

func (i *WindowsInjector) releaseSyntheticWinModsLocked(stillWanted []string) {
	wantCtrl, wantShift, wantAlt, wantMeta := parseWantedWinMods(stillWanted)
	for modVK := range i.syntheticMods {
		keep := (modVK == vkLControl && wantCtrl) ||
			(modVK == vkLShift && wantShift) ||
			(modVK == vkLMenu && wantAlt) ||
			(modVK == vkLWin && wantMeta)
		if !keep {
			fl := uint32(keyEventFKeyUp)
			if isExtendedWindowsVK(modVK) {
				fl |= keyEventFExtendedKey
			}
			scan, _, _ := procMapVirtualKey.Call(uintptr(modVK), 0)
			if err := sendKey(winKeybdInput{VK: modVK, Scan: uint16(scan), Flags: fl}); err == nil {
				delete(i.syntheticMods, modVK)
				delete(i.pressedKeys, modVK)
			}
		}
	}
}

func (i *WindowsInjector) drainWheelAccum() (dx, dy float64) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.lastWheelAt.IsZero() && time.Since(i.lastWheelAt) <= 350*time.Millisecond {
		dx = i.wheelAccumX
		dy = -i.wheelAccumY
	}
	i.wheelAccumX = 0
	i.wheelAccumY = 0
	i.lastWheelAt = time.Time{}
	return dx, dy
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
	n, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	if n != 1 {
		if err == syscall.Errno(0) {
			return errors.New("Windows blocked input on this desktop")
		}
		return fmt.Errorf("SendInput: %w", err)
	}
	return nil
}

func sendKey(ki winKeybdInput) error {
	var in winInput
	in.Type = inputTypeKeyboard
	*(*winKeybdInput)(unsafe.Pointer(&in.Data[0])) = ki
	n, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	if n != 1 {
		if err == syscall.Errno(0) {
			return errors.New("Windows blocked input on this desktop")
		}
		return fmt.Errorf("SendInput: %w", err)
	}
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

type inputBackend uint8

const (
	inputBackendNone inputBackend = iota
	inputBackendNative
	inputBackendService
)

// serviceInjector routes only secure/elevated input through the explicitly installed broker.
// A rejected privileged command is never retried in a different authorization context.
type serviceInjector struct {
	native      *WindowsInjector
	client      *windowsservice.Client
	mu          sync.Mutex
	lastBackend inputBackend
}

func (i *serviceInjector) BackendName() string   { return i.native.BackendName() }
func (i *serviceInjector) Probe() (bool, string) { return i.native.Probe() }
func (i *serviceInjector) getLastBackend() inputBackend {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.lastBackend
}
func (i *serviceInjector) setLastBackend(b inputBackend) {
	i.mu.Lock()
	i.lastBackend = b
	i.mu.Unlock()
}
func (i *serviceInjector) Inject(ctx context.Context, e protocol.InputEvent) error {
	if e.Kind == protocol.InputReleaseAll {
		return i.ReleaseAll(ctx)
	}
	active := i.client.Active()
	prev := i.getLastBackend()

	// Route directly to the service on secure desktops, and keep fractional
	// wheel events on the service while it is the active backend so sub-unit
	// scroll deltas are not silently swallowed into the native accumulator.
	if active && (windowsservice.NeedsSecureDesktop() || (e.Kind == protocol.InputMouseWheel && prev == inputBackendService)) {
		forwarded := e
		if prev == inputBackendNative {
			if e.Kind == protocol.InputMouseWheel {
				dx, dy := i.native.drainWheelAccum()
				forwarded.DeltaX += dx
				forwarded.DeltaY += dy
			}
			_ = i.native.ReleaseAll(ctx)
		}
		i.setLastBackend(inputBackendService)
		return i.client.Inject(ctx, forwarded)
	}

	err := i.native.Inject(ctx, e)
	if err != nil && active {
		fallback := e
		if e.Kind == protocol.InputMouseWheel {
			dx, dy := i.native.drainWheelAccum()
			fallback.DeltaX += dx
			fallback.DeltaY += dy
		}
		_ = i.native.ReleaseAll(ctx)
		i.setLastBackend(inputBackendService)
		return i.client.Inject(ctx, fallback)
	}
	if err == nil {
		if prev == inputBackendService && active {
			_ = i.client.Inject(ctx, protocol.InputEvent{Kind: protocol.InputReleaseAll})
		}
		i.setLastBackend(inputBackendNative)
	}
	return err
}
func (i *serviceInjector) ReleaseAll(ctx context.Context) error {
	i.setLastBackend(inputBackendNone)
	nativeErr := i.native.ReleaseAll(ctx)
	if i.client.Active() {
		return errors.Join(nativeErr, i.client.Inject(ctx, protocol.InputEvent{Kind: protocol.InputReleaseAll}))
	}
	return nativeErr
}
