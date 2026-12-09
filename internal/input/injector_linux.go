//go:build linux

package input

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

const (
	uinputPath   = "/dev/uinput"
	evSyn        = 0x00
	evKey        = 0x01
	evRel        = 0x02
	evAbs        = 0x03
	synReport    = 0x00
	absX         = 0x00
	absY         = 0x01
	relHWheel    = 0x06
	relWheel     = 0x08
	btnLeft      = 0x110
	btnRight     = 0x111
	btnMiddle    = 0x112
	btnSide      = 0x113
	btnExtra     = 0x114
	busVirtual   = 0x06
	absMaxCoord  = 65535
	uiDevCreate  = 0x5501
	uiDevDestroy = 0x5502
	uiDevSetup   = 0x405c5503
	uiAbsSetup   = 0x401c5504
	uiSetEvBit   = 0x40045564
	uiSetKeyBit  = 0x40045565
	uiSetRelBit  = 0x40045566
	uiSetAbsBit  = 0x40045567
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

// LinuxInjector creates an on-demand pure-Go /dev/uinput virtual HID absolute
// mouse + keyboard device and tracks held keys/buttons for zero-stuck-key
// PanicRevoke flushes.
type LinuxInjector struct {
	mu             sync.Mutex
	fd             *os.File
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

// Inject delivers a validated pointer or keyboard event through /dev/uinput.
func (i *LinuxInjector) Inject(ctx context.Context, ev protocol.InputEvent) error {
	if ev.Kind == protocol.InputReleaseAll {
		return i.ReleaseAll(ctx)
	}

	i.mu.Lock()
	defer i.mu.Unlock()

	if err := i.ensureDeviceLocked(); err != nil {
		return err
	}

	switch ev.Kind {
	case protocol.InputMouseMove:
		x := int32(ev.X * absMaxCoord)
		y := int32(ev.Y * absMaxCoord)
		if err := i.writeEventLocked(evAbs, absX, x); err != nil {
			return err
		}
		if err := i.writeEventLocked(evAbs, absY, y); err != nil {
			return err
		}
		return i.writeEventLocked(evSyn, synReport, 0)

	case protocol.InputMouseButton:
		btn := linuxButtonCode(ev.Button)
		val := int32(0)
		if ev.Pressed {
			val = 1
			i.pressedButtons[btn] = struct{}{}
		} else {
			delete(i.pressedButtons, btn)
		}
		if err := i.writeEventLocked(evKey, btn, val); err != nil {
			return err
		}
		return i.writeEventLocked(evSyn, synReport, 0)

	case protocol.InputMouseWheel:
		if ev.DeltaY != 0 {
			steps := wheelSteps(ev.DeltaY)
			if err := i.writeEventLocked(evRel, relWheel, -steps); err != nil {
				return err
			}
		}
		if ev.DeltaX != 0 {
			steps := wheelSteps(ev.DeltaX)
			if err := i.writeEventLocked(evRel, relHWheel, steps); err != nil {
				return err
			}
		}
		return i.writeEventLocked(evSyn, synReport, 0)

	case protocol.InputKeyDown, protocol.InputKeyUp:
		code, ok := HIDToLinuxEvdev(ev.HIDCode)
		if !ok {
			return nil
		}
		val := int32(0)
		if ev.Kind == protocol.InputKeyDown {
			val = 1
			i.pressedKeys[code] = struct{}{}
		} else {
			delete(i.pressedKeys, code)
		}
		if err := i.writeEventLocked(evKey, code, val); err != nil {
			return err
		}
		return i.writeEventLocked(evSyn, synReport, 0)
	}
	return nil
}

// ReleaseAll synthesizes key-up and button-up events for every currently held
// input and clears tracking state so PanicRevoke never leaves stuck modifiers.
func (i *LinuxInjector) ReleaseAll(_ context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()

	if i.fd != nil {
		for code := range i.pressedKeys {
			_ = i.writeEventLocked(evKey, code, 0)
		}
		for btn := range i.pressedButtons {
			_ = i.writeEventLocked(evKey, btn, 0)
		}
		_ = i.writeEventLocked(evSyn, synReport, 0)
	}
	clear(i.pressedKeys)
	clear(i.pressedButtons)
	return nil
}

// Close destroys the virtual uinput device cleanly.
func (i *LinuxInjector) Close() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.fd == nil {
		return nil
	}
	_, _, _ = unix.Syscall(unix.SYS_IOCTL, i.fd.Fd(), uiDevDestroy, 0)
	err := i.fd.Close()
	i.fd = nil
	return err
}

func (i *LinuxInjector) ensureDeviceLocked() error {
	if i.fd != nil {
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
			return fmt.Errorf("uinput UI_SET_EVBIT: %w", err)
		}
	}
	for _, btn := range []uintptr{btnLeft, btnRight, btnMiddle, btnSide, btnExtra} {
		if err := ioctlInt(fd, uiSetKeyBit, btn); err != nil {
			_ = f.Close()
			return fmt.Errorf("uinput UI_SET_KEYBIT(btn): %w", err)
		}
	}
	for _, keyCode := range hidToLinuxEvdev {
		if err := ioctlInt(fd, uiSetKeyBit, uintptr(keyCode)); err != nil {
			_ = f.Close()
			return fmt.Errorf("uinput UI_SET_KEYBIT(%d): %w", keyCode, err)
		}
	}
	for _, rel := range []uintptr{relWheel, relHWheel} {
		if err := ioctlInt(fd, uiSetRelBit, rel); err != nil {
			_ = f.Close()
			return fmt.Errorf("uinput UI_SET_RELBIT: %w", err)
		}
	}
	for _, axis := range []uint16{absX, absY} {
		if err := ioctlInt(fd, uiSetAbsBit, uintptr(axis)); err != nil {
			_ = f.Close()
			return fmt.Errorf("uinput UI_SET_ABSBIT: %w", err)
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
			return fmt.Errorf("uinput UI_ABS_SETUP: %w", err)
		}
	}

	var setup uinputSetup
	setup.ID = uinputID{BusType: busVirtual, Vendor: 0x1d6b, Product: 0x5441, Version: 1}
	copy(setup.Name[:], "TailAssist Virtual HID")
	if err := ioctlPtr(fd, uiDevSetup, unsafe.Pointer(&setup)); err != nil {
		_ = f.Close()
		return fmt.Errorf("uinput UI_DEV_SETUP: %w", err)
	}
	if err := ioctlInt(fd, uiDevCreate, 0); err != nil {
		_ = f.Close()
		return fmt.Errorf("uinput UI_DEV_CREATE: %w", err)
	}

	i.fd = f
	return nil
}

func (i *LinuxInjector) writeEventLocked(evType, code uint16, value int32) error {
	// struct input_event on 64-bit Linux: 16 bytes timeval + uint16 type + uint16 code + int32 value = 24 bytes
	var buf [24]byte
	binary.LittleEndian.PutUint16(buf[16:18], evType)
	binary.LittleEndian.PutUint16(buf[18:20], code)
	binary.LittleEndian.PutUint32(buf[20:24], uint32(value))
	_, err := i.fd.Write(buf[:])
	return err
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
