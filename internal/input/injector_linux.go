//go:build linux

package input

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/itsarvinddev/tailassist/internal/protocol"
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

// LinuxInjector creates separate on-demand pure-Go /dev/uinput virtual HID
// devices for absolute pointer (INPUT_PROP_DIRECT) and keyboard so libinput
// and Wayland compositors (GNOME/KDE) never conflate mouse clicks with keyboard
// palm rejection, and tracks held keys/buttons for zero-stuck-input ReleaseAll
// and Close teardown.
type LinuxInjector struct {
	mu             sync.Mutex
	pointerFd      *os.File
	keyboardFd     *os.File
	pressedKeys    map[uint16]struct{}
	pressedButtons map[uint16]struct{}
}

// NewPlatformInjector returns the Linux /dev/uinput HID injector.
func NewPlatformInjector() Injector {
	return &LinuxInjector{
		pressedKeys:    make(map[uint16]struct{}),
		pressedButtons: make(map[uint16]struct{}),
	}
}

func (i *LinuxInjector) BackendName() string { return "linux-uinput" }

// Probe checks whether /dev/uinput is accessible for virtual HID injection.
func (i *LinuxInjector) Probe() (bool, string) {
	i.mu.Lock()
	alreadyOpen := i.pointerFd != nil || i.keyboardFd != nil
	i.mu.Unlock()
	if alreadyOpen {
		return true, ""
	}
	f, err := os.OpenFile(uinputPath, os.O_WRONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return false, "Grant write access to /dev/uinput (e.g. sudo usermod -aG input $USER and re-login)."
	}
	_ = f.Close()
	return true, ""
}

// Inject delivers a validated pointer or keyboard event through /dev/uinput.
func (i *LinuxInjector) Inject(ctx context.Context, ev protocol.InputEvent) error {
	if ev.Kind == protocol.InputReleaseAll {
		return i.ReleaseAll(ctx)
	}

	i.mu.Lock()
	defer i.mu.Unlock()

	switch ev.Kind {
	case protocol.InputMouseMove:
		if err := i.ensurePointerLocked(); err != nil {
			return err
		}
		x := clampCoord(ev.X)
		y := clampCoord(ev.Y)
		if err := writeEvent(i.pointerFd, evAbs, absX, x); err != nil {
			return err
		}
		if err := writeEvent(i.pointerFd, evAbs, absY, y); err != nil {
			return err
		}
		return writeEvent(i.pointerFd, evSyn, synReport, 0)

	case protocol.InputMouseButton:
		if err := i.ensurePointerLocked(); err != nil {
			return err
		}
		// Atomically position the cursor alongside the button event whenever
		// coordinates are included so clicks never land at a stale position.
		if ev.X > 0 || ev.Y > 0 {
			if err := writeEvent(i.pointerFd, evAbs, absX, clampCoord(ev.X)); err != nil {
				return err
			}
			if err := writeEvent(i.pointerFd, evAbs, absY, clampCoord(ev.Y)); err != nil {
				return err
			}
		}
		btn := linuxButtonCode(ev.Button)
		val := int32(0)
		if ev.Pressed {
			val = 1
			i.pressedButtons[btn] = struct{}{}
		} else {
			delete(i.pressedButtons, btn)
		}
		if err := writeEvent(i.pointerFd, evKey, btn, val); err != nil {
			return err
		}
		return writeEvent(i.pointerFd, evSyn, synReport, 0)

	case protocol.InputMouseWheel:
		if err := i.ensurePointerLocked(); err != nil {
			return err
		}
		if ev.DeltaY != 0 {
			steps := wheelSteps(ev.DeltaY)
			if err := writeEvent(i.pointerFd, evRel, relWheel, -steps); err != nil {
				return err
			}
		}
		if ev.DeltaX != 0 {
			steps := wheelSteps(ev.DeltaX)
			if err := writeEvent(i.pointerFd, evRel, relHWheel, steps); err != nil {
				return err
			}
		}
		return writeEvent(i.pointerFd, evSyn, synReport, 0)

	case protocol.InputKeyDown, protocol.InputKeyUp:
		code, ok := HIDToLinuxEvdev(ev.HIDCode)
		if !ok {
			return nil
		}
		if err := i.ensureKeyboardLocked(); err != nil {
			return err
		}
		val := int32(0)
		if ev.Kind == protocol.InputKeyDown {
			val = 1
			i.pressedKeys[code] = struct{}{}
		} else {
			delete(i.pressedKeys, code)
		}
		if err := writeEvent(i.keyboardFd, evKey, code, val); err != nil {
			return err
		}
		return writeEvent(i.keyboardFd, evSyn, synReport, 0)
	}
	return nil
}

// ReleaseAll synthesizes key-up and button-up events for every mouse button and
// held keyboard key so PanicRevoke or disconnect never leaves stuck inputs.
func (i *LinuxInjector) ReleaseAll(_ context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.releaseAllLocked()
	return nil
}

func (i *LinuxInjector) releaseAllLocked() {
	if i.keyboardFd != nil {
		for code := range i.pressedKeys {
			_ = writeEvent(i.keyboardFd, evKey, code, 0)
		}
		_ = writeEvent(i.keyboardFd, evSyn, synReport, 0)
	}
	if i.pointerFd != nil {
		// Unconditionally release all mouse buttons so a lost pointerup packet
		// can never leave a virtual mouse button latched in libinput/Wayland.
		for _, btn := range []uint16{btnLeft, btnRight, btnMiddle, btnSide, btnExtra} {
			_ = writeEvent(i.pointerFd, evKey, btn, 0)
		}
		_ = writeEvent(i.pointerFd, evSyn, synReport, 0)
	}
	clear(i.pressedKeys)
	clear(i.pressedButtons)
}

// Close releases all held inputs and destroys any open virtual uinput devices
// cleanly so zero virtual HID devices linger when remote control is inactive.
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
	for _, rel := range []uintptr{relWheel, relHWheel} {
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
	copy(setup.Name[:], "TailAssist Virtual Pointer")
	if err := ioctlPtr(fd, uiDevSetup, unsafe.Pointer(&setup)); err != nil {
		_ = f.Close()
		return fmt.Errorf("uinput pointer UI_DEV_SETUP: %w", err)
	}
	if err := ioctlInt(fd, uiDevCreate, 0); err != nil {
		_ = f.Close()
		return fmt.Errorf("uinput pointer UI_DEV_CREATE: %w", err)
	}
	// Give udev/libinput/Wayland compositor a brief moment to attach the new
	// virtual pointer device before the first click event is delivered.
	time.Sleep(120 * time.Millisecond)

	i.pointerFd = f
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
	copy(setup.Name[:], "TailAssist Virtual Keyboard")
	if err := ioctlPtr(fd, uiDevSetup, unsafe.Pointer(&setup)); err != nil {
		_ = f.Close()
		return fmt.Errorf("uinput keyboard UI_DEV_SETUP: %w", err)
	}
	if err := ioctlInt(fd, uiDevCreate, 0); err != nil {
		_ = f.Close()
		return fmt.Errorf("uinput keyboard UI_DEV_CREATE: %w", err)
	}
	time.Sleep(120 * time.Millisecond)

	i.keyboardFd = f
	return nil
}

func writeEvent(f *os.File, evType, code uint16, value int32) error {
	// struct input_event on 64-bit Linux: 16 bytes timeval + uint16 type + uint16 code + int32 value = 24 bytes
	var buf [24]byte
	binary.LittleEndian.PutUint16(buf[16:18], evType)
	binary.LittleEndian.PutUint16(buf[18:20], code)
	binary.LittleEndian.PutUint32(buf[20:24], uint32(value))
	_, err := f.Write(buf[:])
	return err
}

func clampCoord(v float64) int32 {
	if v < 0 {
		return 0
	}
	if v > 1 {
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

func wheelSteps(delta float64) int32 {
	if delta > 0 {
		if delta >= 120 {
			return int32(delta / 120)
		}
		return 1
	}
	if delta <= -120 {
		return int32(delta / 120)
	}
	return -1
}
