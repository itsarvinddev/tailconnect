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
	monitorPowerOn    = ^uintptr(0) // lParam -1
	smtoAbortIfHung   = 0x0002
	monitorWakeWaitMs = 500

	inputTypeMouse = 0
	mouseEventMove = 0x0001
)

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

// Execution-state requests belong to a Windows thread. Hold the same OS thread
// from acquisition through release so Go's scheduler cannot lose the assertion.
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
		// Only unlock if the thread's execution state was cleanly cleared;
		// otherwise leave it locked so Go discards the tainted OS thread on exit.
		if clearErr == nil {
			runtime.UnlockOSThread()
		}
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return e, nil
}

// platformWakeDisplay resets the idle timer, then actively powers a monitor
// that is already off: resetting the timer alone does not turn it back on.
// Every step runs even if an earlier one fails.
func platformWakeDisplay(ctx context.Context) error {
	return errors.Join(
		setThreadExecutionState(esDisplayRequired|esSystemRequired),
		requestMonitorPowerOn(ctx),
		nudgePointer(),
	)
}

// requestMonitorPowerOn waits for the broadcast no longer than ctx allows. The
// timeout applies to each top-level window in turn, so one broadcast can take
// far longer than monitorWakeWaitMs; it finishes in the background.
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

// broadcastMonitorPowerOn broadcasts SC_MONITORPOWER(on). SendMessageTimeoutW
// with SMTO_ABORTIFHUNG keeps a hung top-level window from blocking the wake.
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

// winInput mirrors the Win32 INPUT struct: the type tag, then the union,
// whose largest member is MOUSEINPUT. Go aligns it as C does, so the size is
// 40 bytes on 64-bit Windows and 28 on 32-bit, as SendInput requires.
type winInput struct {
	Type  uint32
	Mouse mouseInput
}

// Compile-time check that winInput is sizeof(INPUT): 16 bytes of fixed fields
// plus three pointer-sized slots (ULONG_PTR and the padding around it).
const winInputSize = 16 + 3*unsafe.Sizeof(uintptr(0))

var (
	_ [unsafe.Sizeof(winInput{}) - winInputSize]struct{}
	_ [winInputSize - unsafe.Sizeof(winInput{})]struct{}
)

// nudgePointer injects a zero-distance relative mouse move, which counts as
// user input and wakes displays that ignore SC_MONITORPOWER.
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
