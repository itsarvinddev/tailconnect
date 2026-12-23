//go:build linux

package input

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const (
	uinputPath      = "/dev/uinput"
	evSyn           = 0x00
	evKey           = 0x01
	evRel           = 0x02
	evAbs           = 0x03
	synReport       = 0x00
	absX            = 0x00
	absY            = 0x01
	relHWheel       = 0x06
	relWheel        = 0x08
	relWheelHiRes   = 0x0b
	relHWheelHiRes  = 0x0c
	btnLeft         = 0x110
	btnRight        = 0x111
	btnMiddle       = 0x112
	btnSide         = 0x113
	btnExtra        = 0x114
	busVirtual      = 0x06
	absMaxCoord     = 65535
	inputPropDirect = 0x01
	uiDevCreate     = 0x5501
	uiDevDestroy    = 0x5502
	uiDevSetup      = 0x405c5503
	uiAbsSetup      = 0x401c5504
	uiSetEvBit      = 0x40045564
	uiSetKeyBit     = 0x40045565
	uiSetRelBit     = 0x40045566
	uiSetAbsBit     = 0x40045567
	uiSetPropBit    = 0x4004556e

	evKeyRelease int32 = 0
	evKeyPress   int32 = 1
	evKeyRepeat  int32 = 2

	linuxInputEventSize    = 24
	linuxInputEventTypeOff = 16
	linuxInputEventCodeOff = 18
	linuxInputEventValOff  = 20
	linuxStackBatchCap     = 6

	// UI_DEV_CREATE returns before
	// udev and libinput finish attaching the new evdev node, so an immediate
	// event write can be dropped without a short settle delay.
	uinputDeviceAttachDelay = 120 * time.Millisecond
)

type uinputID struct {
	BusType uint16
	Vendor  uint16
	Product uint16
	Version uint16
}

type uinputSetup struct {
	ID           uinputID
	Name         [80]byte
	FFEffectsMax uint32
}

type inputAbsInfo struct {
	Value      int32
	Minimum    int32
	Maximum    int32
	Fuzz       int32
	Flat       int32
	Resolution int32
}

type uinputAbsSetup struct {
	Code    uint16
	_       uint16
	AbsInfo inputAbsInfo
}

const (
	keyLeftCtrl   uint16 = 29
	keyLeftShift  uint16 = 42
	keyRightShift uint16 = 54
	keyLeftAlt    uint16 = 56
	keyRightCtrl  uint16 = 97
	keyRightAlt   uint16 = 100
	keyLeftMeta   uint16 = 125
	keyRightMeta  uint16 = 126
)

func isLinuxModifierCode(code uint16) bool {
	switch code {
	case keyLeftCtrl, keyRightCtrl, keyLeftShift, keyRightShift, keyLeftAlt, keyRightAlt, keyLeftMeta, keyRightMeta:
		return true
	}
	return false
}

// Linux uinput pointer (with INPUT_PROP_DIRECT) and keyboard must be separate virtual devices so libinput and Wayland compositors do not apply keyboard palm rejection to pointer clicks.
type LinuxInjector struct {
	mu             sync.Mutex
	pointerFd      *os.File
	keyboardFd     *os.File
	pressedKeys    map[uint16]struct{}
	syntheticMods  map[uint16]struct{}
	pressedButtons map[uint16]struct{}
	wheelAccumX    float64
	wheelAccumY    float64
	lastWheelAt    time.Time
}

func NewPlatformInjector() Injector {
	return &LinuxInjector{
		pressedKeys:    make(map[uint16]struct{}),
		syntheticMods:  make(map[uint16]struct{}),
		pressedButtons: make(map[uint16]struct{}),
	}
}

var _ ScopedInjector = (*LinuxInjector)(nil)

func (i *LinuxInjector) BackendName() string {
	i.mu.Lock()
	hasUinput := i.pointerFd != nil || i.keyboardFd != nil
	i.mu.Unlock()
	if hasUinput || UinputAccessible() {
		return "linux-uinput"
	}
	if activeWaylandPortalSession() != nil || PortalRemoteDesktopAvailable(context.Background()) {
		return "linux-wayland-portal"
	}
	return "linux-uinput"
}

func (i *LinuxInjector) Probe() (bool, string) {
	i.mu.Lock()
	alreadyOpen := i.pointerFd != nil || i.keyboardFd != nil
	i.mu.Unlock()
	uinputOK := alreadyOpen || UinputAccessible()
	if uinputOK {
		return true, ""
	}
	wayland := strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != ""
	portalActive := activeWaylandPortalSession() != nil
	portalAvail := wayland && !portalActive && PortalRemoteDesktopAvailable(context.Background())
	return linuxInputProbeStatus(false, wayland, portalActive, portalAvail)
}

func (i *LinuxInjector) InjectForAuthorizedPeer(
	ctx context.Context,
	_ *PermissionGuard,
	_ string,
	virtualDesktopEvent, displayEvent protocol.InputEvent,
) (bool, error) {
	if displayEvent.Kind == protocol.InputReleaseAll {
		return false, i.ReleaseAll(ctx)
	}
	if displayEvent.Kind == protocol.InputTypeText {
		for _, stroke := range TextToKeyEvents(displayEvent.Text) {
			if _, err := i.InjectForAuthorizedPeer(ctx, nil, "", stroke, stroke); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	i.mu.Lock()
	hasUinput := i.pointerFd != nil || i.keyboardFd != nil
	i.mu.Unlock()
	if !hasUinput && !UinputAccessible() {
		if target := activeWaylandPortalSession(); target != nil {
			i.mu.Lock()
			defer i.mu.Unlock()
			return false, i.injectViaPortalLocked(ctx, target, displayEvent)
		}
	}
	return false, i.Inject(ctx, virtualDesktopEvent)
}

func (i *LinuxInjector) Inject(ctx context.Context, ev protocol.InputEvent) error {
	if ev.Kind == protocol.InputReleaseAll {
		return i.ReleaseAll(ctx)
	}

	i.mu.Lock()
	defer i.mu.Unlock()

	if i.pointerFd == nil && i.keyboardFd == nil && !UinputAccessible() {
		if target := activeWaylandPortalSession(); target != nil {
			return i.injectViaPortalLocked(ctx, target, ev)
		}
	}

	switch ev.Kind {
	case protocol.InputMouseMove:
		if err := i.ensurePointerLocked(); err != nil {
			return err
		}
		x := clampCoord(ev.X)
		y := clampCoord(ev.Y)
		return writeEvents(i.pointerFd,
			rawInputEvent{evAbs, absX, x},
			rawInputEvent{evAbs, absY, y},
			rawInputEvent{evSyn, synReport, 0},
		)

	case protocol.InputMouseButton:
		if err := i.ensurePointerLocked(); err != nil {
			return err
		}
		btn := linuxButtonCode(ev.Button)
		val := evKeyRelease
		if ev.Pressed {
			val = evKeyPress
			i.pressedButtons[btn] = struct{}{}
		} else {
			delete(i.pressedButtons, btn)
		}
		if ev.X > 0 || ev.Y > 0 {
			return writeEvents(i.pointerFd,
				rawInputEvent{evAbs, absX, clampCoord(ev.X)},
				rawInputEvent{evAbs, absY, clampCoord(ev.Y)},
				rawInputEvent{evKey, btn, val},
				rawInputEvent{evSyn, synReport, 0},
			)
		}
		return writeEvents(i.pointerFd,
			rawInputEvent{evKey, btn, val},
			rawInputEvent{evSyn, synReport, 0},
		)

	case protocol.InputMouseWheel:
		if err := i.ensurePointerLocked(); err != nil {
			return err
		}
		batch := i.buildWheelEventsLocked(ev.DeltaX, ev.DeltaY, time.Now())
		if len(batch) == 0 {
			return nil
		}
		return writeEvents(i.pointerFd, batch...)

	case protocol.InputKeyDown, protocol.InputKeyUp:
		code, ok := HIDToLinuxEvdev(ev.HIDCode)
		if !ok {
			return nil
		}
		if err := i.ensureKeyboardLocked(); err != nil {
			return err
		}
		isMod := isLinuxModifierCode(code)
		if ev.Kind == protocol.InputKeyDown {
			var batch []rawInputEvent
			if !isMod && len(ev.Modifiers) > 0 {
				batch = append(batch, i.ensureSyntheticModifiersLocked(ev.Modifiers)...)
			}
			// The kernel drops duplicate key-press (value=1)
			// events for an already-held key, so held non-modifier keys must emit
			// autorepeat (value=2).
			val := evKeyPress
			if _, alreadyDown := i.pressedKeys[code]; alreadyDown && !isMod {
				val = evKeyRepeat
			} else {
				i.pressedKeys[code] = struct{}{}
				delete(i.syntheticMods, code)
			}
			batch = append(batch,
				rawInputEvent{evKey, code, val},
				rawInputEvent{evSyn, synReport, 0},
			)
			return writeEvents(i.keyboardFd, batch...)
		}

		delete(i.pressedKeys, code)
		delete(i.syntheticMods, code)
		batch := []rawInputEvent{
			{evKey, code, evKeyRelease},
		}
		if !isMod && len(i.syntheticMods) > 0 {
			batch = append(batch, i.releaseSyntheticModifiersLocked(ev.Modifiers)...)
		}
		batch = append(batch, rawInputEvent{evSyn, synReport, 0})
		return writeEvents(i.keyboardFd, batch...)
	}
	return nil
}

func parseWantedLinuxMods(modifiers []string) (ctrl, shift, alt, meta bool) {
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

func (i *LinuxInjector) ensureSyntheticModifiersLocked(modifiers []string) []rawInputEvent {
	wantCtrl, wantShift, wantAlt, wantMeta := parseWantedLinuxMods(modifiers)
	var out []rawInputEvent
	pressIfMissing := func(want bool, left, right uint16) {
		if !want {
			return
		}
		_, hasL := i.pressedKeys[left]
		_, hasR := i.pressedKeys[right]
		if !hasL && !hasR {
			i.pressedKeys[left] = struct{}{}
			i.syntheticMods[left] = struct{}{}
			out = append(out, rawInputEvent{evKey, left, evKeyPress})
		}
	}
	pressIfMissing(wantCtrl, keyLeftCtrl, keyRightCtrl)
	pressIfMissing(wantShift, keyLeftShift, keyRightShift)
	pressIfMissing(wantAlt, keyLeftAlt, keyRightAlt)
	pressIfMissing(wantMeta, keyLeftMeta, keyRightMeta)
	return out
}

func (i *LinuxInjector) releaseSyntheticModifiersLocked(stillWanted []string) []rawInputEvent {
	wantCtrl, wantShift, wantAlt, wantMeta := parseWantedLinuxMods(stillWanted)
	var out []rawInputEvent
	for modCode := range i.syntheticMods {
		keep := (modCode == keyLeftCtrl && wantCtrl) ||
			(modCode == keyLeftShift && wantShift) ||
			(modCode == keyLeftAlt && wantAlt) ||
			(modCode == keyLeftMeta && wantMeta)
		if !keep {
			delete(i.syntheticMods, modCode)
			delete(i.pressedKeys, modCode)
			out = append(out, rawInputEvent{evKey, modCode, evKeyRelease})
		}
	}
	return out
}

func (i *LinuxInjector) ReleaseAll(_ context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.releaseAllLocked()
	return nil
}

func (i *LinuxInjector) releaseAllLocked() {
	if i.keyboardFd != nil {
		batch := make([]rawInputEvent, 0, len(i.pressedKeys)+1)
		for code := range i.pressedKeys {
			batch = append(batch, rawInputEvent{evKey, code, evKeyRelease})
		}
		batch = append(batch, rawInputEvent{evSyn, synReport, 0})
		_ = writeEvents(i.keyboardFd, batch...)
	}
	if i.pointerFd != nil {
		_ = writeEvents(i.pointerFd,
			rawInputEvent{evKey, btnLeft, evKeyRelease},
			rawInputEvent{evKey, btnRight, evKeyRelease},
			rawInputEvent{evKey, btnMiddle, evKeyRelease},
			rawInputEvent{evKey, btnSide, evKeyRelease},
			rawInputEvent{evKey, btnExtra, evKeyRelease},
			rawInputEvent{evSyn, synReport, 0},
		)
	}
	if target := activeWaylandPortalSession(); target != nil {
		i.releasePortalLocked(target)
	}
	clear(i.pressedKeys)
	clear(i.syntheticMods)
	clear(i.pressedButtons)
	i.wheelAccumX = 0
	i.wheelAccumY = 0
}

func (i *LinuxInjector) Close() error {
	i.mu.Lock()
	defer i.mu.Unlock()

	i.releaseAllLocked()
	var errs []error
	if i.pointerFd != nil {
		_, _, _ = unix.Syscall(unix.SYS_IOCTL, i.pointerFd.Fd(), uiDevDestroy, 0)
		if err := i.pointerFd.Close(); err != nil {
			errs = append(errs, err)
		}
		i.pointerFd = nil
	}
	if i.keyboardFd != nil {
		_, _, _ = unix.Syscall(unix.SYS_IOCTL, i.keyboardFd.Fd(), uiDevDestroy, 0)
		if err := i.keyboardFd.Close(); err != nil {
			errs = append(errs, err)
		}
		i.keyboardFd = nil
	}
	return errors.Join(errs...)
}

func (i *LinuxInjector) ensurePointerLocked() error {
	if i.pointerFd != nil {
		return nil
	}
	f, err := os.OpenFile(uinputPath, os.O_WRONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("%w: open %s (add user to 'input' group or udev rule): %v", ErrNotImplemented, uinputPath, err)
	}

	fd := f.Fd()
	for _, evBit := range []uintptr{evKey, evRel, evAbs} {
		if err := ioctlInt(fd, uiSetEvBit, evBit); err != nil {
			_ = f.Close()
			return fmt.Errorf("uinput pointer UI_SET_EVBIT: %w", err)
		}
	}
	if err := ioctlInt(fd, uiSetPropBit, inputPropDirect); err != nil {
		_ = f.Close()
		return fmt.Errorf("uinput pointer UI_SET_PROPBIT: %w", err)
	}
	for _, btn := range []uintptr{btnLeft, btnRight, btnMiddle, btnSide, btnExtra} {
		if err := ioctlInt(fd, uiSetKeyBit, btn); err != nil {
			_ = f.Close()
			return fmt.Errorf("uinput pointer UI_SET_KEYBIT: %w", err)
		}
	}
	for _, rel := range []uintptr{relWheel, relHWheel, relWheelHiRes, relHWheelHiRes} {
		if err := ioctlInt(fd, uiSetRelBit, rel); err != nil {
			_ = f.Close()
			return fmt.Errorf("uinput pointer UI_SET_RELBIT: %w", err)
		}
	}
	for _, axis := range []uint16{absX, absY} {
		if err := ioctlInt(fd, uiSetAbsBit, uintptr(axis)); err != nil {
			_ = f.Close()
			return fmt.Errorf("uinput pointer UI_SET_ABSBIT: %w", err)
		}
		absSetup := uinputAbsSetup{
			Code: axis,
			AbsInfo: inputAbsInfo{
				Minimum: 0,
				Maximum: absMaxCoord,
			},
		}
		if err := ioctlPtr(fd, uiAbsSetup, unsafe.Pointer(&absSetup)); err != nil {
			_ = f.Close()
			return fmt.Errorf("uinput pointer UI_ABS_SETUP: %w", err)
		}
	}

	var setup uinputSetup
	setup.ID = uinputID{BusType: busVirtual, Vendor: 0x1d6b, Product: 0x5441, Version: 1}
	copy(setup.Name[:], "TailConnect Virtual Pointer")
	if err := ioctlPtr(fd, uiDevSetup, unsafe.Pointer(&setup)); err != nil {
		_ = f.Close()
		return fmt.Errorf("uinput pointer UI_DEV_SETUP: %w", err)
	}
	if err := ioctlInt(fd, uiDevCreate, 0); err != nil {
		_ = f.Close()
		return fmt.Errorf("uinput pointer UI_DEV_CREATE: %w", err)
	}
	time.Sleep(uinputDeviceAttachDelay)

	i.pointerFd = f
	// Create the Linux uinput virtual keyboard alongside the pointer so udev/libinput binds it before the first keystroke arrives.
	_ = i.ensureKeyboardLocked()
	return nil
}

func (i *LinuxInjector) ensureKeyboardLocked() error {
	if i.keyboardFd != nil {
		return nil
	}
	f, err := os.OpenFile(uinputPath, os.O_WRONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("%w: open %s (add user to 'input' group or udev rule): %v", ErrNotImplemented, uinputPath, err)
	}

	fd := f.Fd()
	if err := ioctlInt(fd, uiSetEvBit, evKey); err != nil {
		_ = f.Close()
		return fmt.Errorf("uinput keyboard UI_SET_EVBIT: %w", err)
	}
	for _, keyCode := range hidToLinuxEvdev {
		if err := ioctlInt(fd, uiSetKeyBit, uintptr(keyCode)); err != nil {
			_ = f.Close()
			return fmt.Errorf("uinput keyboard UI_SET_KEYBIT(%d): %w", keyCode, err)
		}
	}

	var setup uinputSetup
	setup.ID = uinputID{BusType: busVirtual, Vendor: 0x1d6b, Product: 0x5442, Version: 1}
	copy(setup.Name[:], "TailConnect Virtual Keyboard")
	if err := ioctlPtr(fd, uiDevSetup, unsafe.Pointer(&setup)); err != nil {
		_ = f.Close()
		return fmt.Errorf("uinput keyboard UI_DEV_SETUP: %w", err)
	}
	if err := ioctlInt(fd, uiDevCreate, 0); err != nil {
		_ = f.Close()
		return fmt.Errorf("uinput keyboard UI_DEV_CREATE: %w", err)
	}
	time.Sleep(uinputDeviceAttachDelay)

	i.keyboardFd = f
	return nil
}

type rawInputEvent struct {
	evType uint16
	code   uint16
	value  int32
}

func writeEvents(f *os.File, events ...rawInputEvent) error {
	if len(events) == 0 {
		return nil
	}
	var stackBuf [linuxStackBatchCap * linuxInputEventSize]byte
	var buf []byte
	if len(events) <= linuxStackBatchCap {
		buf = stackBuf[:len(events)*linuxInputEventSize]
	} else {
		buf = make([]byte, len(events)*linuxInputEventSize)
	}
	for idx, ev := range events {
		off := idx * linuxInputEventSize
		binary.LittleEndian.PutUint16(buf[off+linuxInputEventTypeOff:off+linuxInputEventCodeOff], ev.evType)
		binary.LittleEndian.PutUint16(buf[off+linuxInputEventCodeOff:off+linuxInputEventValOff], ev.code)
		binary.LittleEndian.PutUint32(buf[off+linuxInputEventValOff:off+linuxInputEventSize], uint32(ev.value))
	}
	_, err := f.Write(buf)
	return err
}

func writeEvent(f *os.File, evType, code uint16, value int32) error {
	return writeEvents(f, rawInputEvent{evType: evType, code: code, value: value})
}

func clampCoord(v float64) int32 {
	if math.IsNaN(v) || math.IsInf(v, -1) || v < 0 {
		return 0
	}
	if math.IsInf(v, 1) || v > 1 {
		return absMaxCoord
	}
	return int32(v * absMaxCoord)
}

func ioctlInt(fd, req, val uintptr) error {
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, fd, req, val)
	if errno != 0 {
		return errno
	}
	return nil
}

func ioctlPtr(fd, req uintptr, ptr unsafe.Pointer) error {
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, fd, req, uintptr(ptr))
	if errno != 0 {
		return errno
	}
	return nil
}

func linuxButtonCode(btn protocol.MouseButton) uint16 {
	switch btn {
	case protocol.MouseRight:
		return btnRight
	case protocol.MouseMiddle:
		return btnMiddle
	case protocol.MouseBack:
		return btnSide
	case protocol.MouseForward:
		return btnExtra
	default:
		return btnLeft
	}
}

const (
	linuxWheelNotchUnits = 120.0
	linuxWheelIdleReset  = 350 * time.Millisecond
)

func (i *LinuxInjector) buildWheelEventsLocked(deltaX, deltaY float64, now time.Time) []rawInputEvent {
	if !i.lastWheelAt.IsZero() && now.Sub(i.lastWheelAt) > linuxWheelIdleReset {
		i.wheelAccumX = 0
		i.wheelAccumY = 0
	}
	i.lastWheelAt = now

	var batch [5]rawInputEvent
	n := 0

	if deltaY != 0 {
		// Linux evdev REL_WHEEL(+) scrolls up whereas browser WheelEvent deltaY(+) scrolls down.
		hiResY := int32(math.Round(-deltaY))
		if hiResY == 0 {
			if deltaY > 0 {
				hiResY = -1
			} else {
				hiResY = 1
			}
		}
		batch[n] = rawInputEvent{evRel, relWheelHiRes, hiResY}
		n++

		i.wheelAccumY += -deltaY
		if coarseY := int32(math.Trunc(i.wheelAccumY / linuxWheelNotchUnits)); coarseY != 0 {
			i.wheelAccumY -= float64(coarseY) * linuxWheelNotchUnits
			batch[n] = rawInputEvent{evRel, relWheel, coarseY}
			n++
		}
	}

	if deltaX != 0 {
		hiResX := int32(math.Round(deltaX))
		if hiResX == 0 {
			if deltaX > 0 {
				hiResX = 1
			} else {
				hiResX = -1
			}
		}
		batch[n] = rawInputEvent{evRel, relHWheelHiRes, hiResX}
		n++

		i.wheelAccumX += deltaX
		if coarseX := int32(math.Trunc(i.wheelAccumX / linuxWheelNotchUnits)); coarseX != 0 {
			i.wheelAccumX -= float64(coarseX) * linuxWheelNotchUnits
			batch[n] = rawInputEvent{evRel, relHWheel, coarseX}
			n++
		}
	}

	if n == 0 {
		return nil
	}
	batch[n] = rawInputEvent{evSyn, synReport, 0}
	n++
	out := make([]rawInputEvent, n)
	copy(out, batch[:n])
	return out
}
