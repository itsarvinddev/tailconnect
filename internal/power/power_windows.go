//go:build windows

package power

import (
	"context"
	"sync"
	"syscall"
)

const (
	esContinuous      = 0x80000000
	esDisplayRequired = 0x00000002
	esSystemRequired  = 0x00000001
)

// golang.org/x/sys/windows does not wrap SetThreadExecutionState, so resolve it
// from kernel32 directly. It is always present on Windows 10/11.
var (
	modKernel32              = syscall.NewLazyDLL("kernel32.dll")
	procSetThreadExecutionSt = modKernel32.NewProc("SetThreadExecutionState")
	errSetThreadExecutionSt  = syscall.Errno(0)
	_                        = errSetThreadExecutionSt
)

func setThreadExecutionState(flags uint32) error {
	ret, _, callErr := procSetThreadExecutionSt.Call(uintptr(flags))
	if ret == 0 {
		if callErr != nil {
			return callErr
		}
		return syscall.EINVAL
	}
	return nil
}

// executionStateInhibitor keeps the process's execution-state request alive and
// clears it on release.
type executionStateInhibitor struct {
	once sync.Once
}

func (e *executionStateInhibitor) Backend() string { return "SetThreadExecutionState" }

func (e *executionStateInhibitor) Release() error {
	var err error
	e.once.Do(func() {
		// ES_CONTINUOUS alone clears the previous request.
		err = setThreadExecutionState(esContinuous)
	})
	return err
}

func platformSupported() bool { return true }

func platformInhibit(_ context.Context, _ string) (Inhibitor, error) {
	if err := setThreadExecutionState(esContinuous | esDisplayRequired | esSystemRequired); err != nil {
		return nil, err
	}
	return &executionStateInhibitor{}, nil
}

func platformWakeDisplay(_ context.Context) error {
	return setThreadExecutionState(esDisplayRequired | esSystemRequired)
}
