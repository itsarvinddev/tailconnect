//go:build windows

package power

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	esContinuous      = 0x80000000
	esDisplayRequired = 0x00000002
	esSystemRequired  = 0x00000001
)

const (
	hwndBroadcast     = 0xFFFF
	wmSysCommand      = 0x0112
	scMonitorPower    = 0xF170
	smtoAbortIfHung   = 0x0002
	monitorWakeWaitMs = 500

	inputTypeMouse = 0
	mouseEventMove = 0x0001
)

var monitorPowerOn = winSignedLParam(-1)

func winSignedLParam(v int) uintptr {
	return uintptr(v)
}

var (
	procSetThreadExecutionSt = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")
	user32                   = windows.NewLazySystemDLL("user32.dll")
	procSendMessageTimeoutW  = user32.NewProc("SendMessageTimeoutW")
	procSendInput            = user32.NewProc("SendInput")
)

func setThreadExecutionState(flags uint32) error {
	ret, _, e := procSetThreadExecutionSt.Call(uintptr(flags))
	if ret == 0 {
		if e != syscall.Errno(0) {
			return e
		}
		return syscall.EINVAL
	}
	return nil
}

type executionStateInhibitor struct {
	once sync.Once
	stop chan struct{}
	done chan error
	err  error
}

func (*executionStateInhibitor) Backend() string { return "SetThreadExecutionState" }
func (e *executionStateInhibitor) Release() error {
	if e == nil || e.stop == nil {
		return nil
	}
	e.once.Do(func() { close(e.stop); e.err = <-e.done })
	return e.err
}
func platformSupported() bool { return true }
func platformInhibit(_ context.Context, _ string) (Inhibitor, error) {
	e := &executionStateInhibitor{stop: make(chan struct{}), done: make(chan error, 1)}
	started := make(chan error, 1)
	go func() {
		// Win32 SetThreadExecutionState assertions are per-OS-thread, so pin one OS thread from acquisition through release.
		runtime.LockOSThread()
		err := setThreadExecutionState(esContinuous | esDisplayRequired | esSystemRequired)
		started <- err
		if err != nil {
			runtime.UnlockOSThread()
			return
		}
		<-e.stop
		clearErr := setThreadExecutionState(esContinuous)
		e.done <- clearErr
		// Leave the OS thread locked if clearing Win32 SetThreadExecutionState fails so the Go runtime terminates the tainted thread on exit.
		if clearErr == nil {
			runtime.UnlockOSThread()
		}
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return e, nil
}

// SetThreadExecutionState only resets the idle timer and some displays ignore SC_MONITORPOWER, so run all three wake steps.
func platformWakeDisplay(ctx context.Context) error {
	return errors.Join(
		setThreadExecutionState(esDisplayRequired|esSystemRequired),
		requestMonitorPowerOn(ctx),
		nudgePointer(),
	)
}

// Win32 SendMessageTimeoutW applies the timeout per top-level window under HWND_BROADCAST rather than total, so bound overall wait with ctx.
func requestMonitorPowerOn(ctx context.Context) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	done := make(chan error, 1)
	go func() { done <- broadcastMonitorPowerOn() }()
	select {
	case e := <-done:
		return e
	case <-ctx.Done():
		return ctx.Err()
	}
}

func broadcastMonitorPowerOn() error {
	var result uintptr
	ret, _, e := procSendMessageTimeoutW.Call(
		hwndBroadcast,
		wmSysCommand,
		scMonitorPower,
		monitorPowerOn,
		smtoAbortIfHung,
		monitorWakeWaitMs,
		uintptr(unsafe.Pointer(&result)),
	)
	if ret == 0 {
		if e != syscall.Errno(0) {
			return e
		}
		return syscall.ETIMEDOUT
	}
	return nil
}

type mouseInput struct {
	DX        int32
	DY        int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

// INPUT is a tagged union whose largest member is MOUSEINPUT (40 bytes on 64-bit, 28 on 32-bit); SendInput rejects wrong cbSize.
type winInput struct {
	Type  uint32
	Mouse mouseInput
}

const winInputSize = 16 + 3*unsafe.Sizeof(uintptr(0))

var (
	_ [unsafe.Sizeof(winInput{}) - winInputSize]struct{}
	_ [winInputSize - unsafe.Sizeof(winInput{})]struct{}
)

func nudgePointer() error {
	in := winInput{Type: inputTypeMouse, Mouse: mouseInput{Flags: mouseEventMove}}
	n, _, e := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	if n != 1 {
		if e != syscall.Errno(0) {
			return e
		}
		return syscall.EINVAL
	}
	return nil
}
