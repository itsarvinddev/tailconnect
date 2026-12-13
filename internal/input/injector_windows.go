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
	keyEventFUnicode     = 0x0004
	keyEventFScanCode    = 0x0008

	hidLeftCtrl   uint16 = 224
	hidLeftAlt    uint16 = 226
	hidLeftMeta   uint16 = 227
	hidRightCtrl  uint16 = 228
	hidRightShift uint16 = 229
	hidRightAlt   uint16 = 230
	hidRightMeta  uint16 = 231
)

func isWindowsModifierHID(hidCode uint16) bool {
	return hidCode >= hidLeftCtrl && hidCode <= hidRightMeta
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

// buildWinKeyInput builds a Win32 KEYBDINPUT preferring layout-independent
// PS/2 Set-1 hardware scan codes (KEYEVENTF_SCANCODE), falling back to VK +
// MapVirtualKeyW for special keys such as Pause (E1 1D 45).
func buildWinKeyInput(hidCode uint16, keyUp bool) (winKeybdInput, bool) {
	if scan, extended, ok := HIDToWindowsSet1ScanCode(hidCode); ok {
		flags := uint32(keyEventFScanCode)
		if extended {
			flags |= keyEventFExtendedKey
		}
		if keyUp {
			flags |= keyEventFKeyUp
		}
		return winKeybdInput{VK: 0, Scan: scan, Flags: flags}, true
	}
	vk, ok := HIDToWindowsVK(hidCode)
	if !ok {
		return winKeybdInput{}, false
	}
	var flags uint32
	if isExtendedWindowsVK(vk) {
		flags |= keyEventFExtendedKey
	}
	if keyUp {
		flags |= keyEventFKeyUp
	}
	scan, _, _ := procMapVirtualKey.Call(uintptr(vk), 0)
	return winKeybdInput{VK: vk, Scan: uint16(scan), Flags: flags}, true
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
		ki, ok := buildWinKeyInput(ev.HIDCode, ev.Kind == protocol.InputKeyUp)
		if !ok {
			return nil
		}
		isMod := isWindowsModifierHID(ev.HIDCode)
		if ev.Kind == protocol.InputKeyDown {
			if !isMod && len(ev.Modifiers) > 0 {
				if err := i.ensureSyntheticWinModsLocked(ev.Modifiers); err != nil {
					return err
				}
			}
			if err := sendKey(ki); err != nil {
				return err
			}
			i.pressedKeys[ev.HIDCode] = struct{}{}
			delete(i.syntheticMods, ev.HIDCode)
			return nil
		}

		err := sendKey(ki)
		if err == nil {
			delete(i.pressedKeys, ev.HIDCode)
			delete(i.syntheticMods, ev.HIDCode)
		}
		if !isMod && len(i.syntheticMods) > 0 {
			i.releaseSyntheticWinModsLocked(ev.Modifiers)
		}
		return err

	case protocol.InputTypeText:
		return i.injectUnicodeTextLocked(ctx, ev.Text)
	}
	return nil
}

// InjectText implements UnicodeTextInjector for arbitrary UTF-8 / dead-key /
// IME input via Win32 SendInput KEYEVENTF_UNICODE.
func (i *WindowsInjector) InjectText(ctx context.Context, text string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.injectUnicodeTextLocked(ctx, text)
}

func (i *WindowsInjector) injectUnicodeTextLocked(ctx context.Context, text string) error {
	for _, step := range TextToWindowsUnicodeSteps(text) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if step.IsScanCode {
			if err := sendKey(winKeybdInput{VK: 0, Scan: step.Code, Flags: keyEventFScanCode}); err != nil {
				return err
			}
			if err := sendKey(winKeybdInput{VK: 0, Scan: step.Code, Flags: keyEventFScanCode | keyEventFKeyUp}); err != nil {
				return err
			}
			continue
		}
		if err := sendKey(winKeybdInput{VK: 0, Scan: step.Code, Flags: keyEventFUnicode}); err != nil {
			return err
		}
		if err := sendKey(winKeybdInput{VK: 0, Scan: step.Code, Flags: keyEventFUnicode | keyEventFKeyUp}); err != nil {
			return err
		}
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
	pressIfMissing := func(want bool, leftHID, rightHID uint16) error {
		if !want {
			return nil
		}
		_, hasL := i.pressedKeys[leftHID]
		_, hasR := i.pressedKeys[rightHID]
		if !hasL && !hasR {
			ki, ok := buildWinKeyInput(leftHID, false)
			if !ok {
				return nil
			}
			if err := sendKey(ki); err != nil {
				return err
			}
			i.pressedKeys[leftHID] = struct{}{}
			i.syntheticMods[leftHID] = struct{}{}
		}
		return nil
	}
	if err := pressIfMissing(wantCtrl, hidLeftCtrl, hidRightCtrl); err != nil {
		return err
	}
	if err := pressIfMissing(wantShift, hidLeftShift, hidRightShift); err != nil {
		return err
	}
	if err := pressIfMissing(wantAlt, hidLeftAlt, hidRightAlt); err != nil {
		return err
	}
	if err := pressIfMissing(wantMeta, hidLeftMeta, hidRightMeta); err != nil {
		return err
	}
	return nil
}

func (i *WindowsInjector) releaseSyntheticWinModsLocked(stillWanted []string) {
	wantCtrl, wantShift, wantAlt, wantMeta := parseWantedWinMods(stillWanted)
	for modHID := range i.syntheticMods {
		keep := (modHID == hidLeftCtrl && wantCtrl) ||
			(modHID == hidLeftShift && wantShift) ||
			(modHID == hidLeftAlt && wantAlt) ||
			(modHID == hidLeftMeta && wantMeta)
		if !keep {
			ki, ok := buildWinKeyInput(modHID, true)
			if !ok {
				delete(i.syntheticMods, modHID)
				delete(i.pressedKeys, modHID)
				continue
			}
			if err := sendKey(ki); err == nil {
				delete(i.syntheticMods, modHID)
				delete(i.pressedKeys, modHID)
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

	for hidCode := range i.pressedKeys {
		if ki, ok := buildWinKeyInput(hidCode, true); ok {
			_ = sendKey(ki)
		}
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

// AllowPeerEvent applies the secure-desktop rule to the peer that sent ev.
// The service lease is shared by everyone in control, so without this a
// viewer who may not unlock could type while another viewer's full lease is
// held.
func (i *serviceInjector) AllowPeerEvent(guard *PermissionGuard, peerID string, ev protocol.InputEvent) bool {
	if !i.client.Active() || !windowsservice.NeedsSecureDesktop() {
		return true
	}
	return SecureDesktopEventAllowed(guard != nil && guard.HoldsUnlockGrant(peerID), ev)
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
func (i *serviceInjector) InjectText(ctx context.Context, text string) error {
	active := i.client.Active()
	if active && windowsservice.NeedsSecureDesktop() {
		// The privileged secure-desktop broker intentionally accepts only HID
		// key strokes, not raw type_text payloads.
		for _, stroke := range TextToKeyEvents(text) {
			if err := i.Inject(ctx, stroke); err != nil {
				return err
			}
		}
		return nil
	}
	err := i.native.InjectText(ctx, text)
	if err != nil && active {
		for _, stroke := range TextToKeyEvents(text) {
			if sErr := i.Inject(ctx, stroke); sErr != nil {
				return sErr
			}
		}
		return nil
	}
	if err == nil {
		if i.getLastBackend() == inputBackendService && active {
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
