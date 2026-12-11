//go:build windows

package power

import (
	"context"
	"runtime"
	"sync"
	"syscall"

	"golang.org/x/sys/windows"
)

const (
	esContinuous      = 0x80000000
	esDisplayRequired = 0x00000002
	esSystemRequired  = 0x00000001
)

var procSetThreadExecutionSt = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")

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
func platformWakeDisplay(context.Context) error {
	return setThreadExecutionState(esDisplayRequired | esSystemRequired)
}
