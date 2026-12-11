package privacy

import (
	"errors"
	"runtime"
	"sync"
	"testing"
)

type fakeDriver struct {
	mu           sync.Mutex
	supported    bool
	enabled      bool
	backend      string
	hint         string
	enableErr    error
	disableCalls int
	closeCalls   int
}

func (f *fakeDriver) Status() Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return Status{
		Supported: f.supported,
		Enabled:   f.enabled,
		Backend:   f.backend,
		Hint:      f.hint,
	}
}

func (f *fakeDriver) SetEnabled(enabled bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !enabled {
		f.disableCalls++
		f.enabled = false
		return nil
	}
	if !f.supported {
		return ErrUnsupported
	}
	if f.enableErr != nil {
		f.enabled = false
		return f.enableErr
	}
	f.enabled = true
	return nil
}

func (f *fakeDriver) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closeCalls++
	f.enabled = false
	return nil
}

func TestManagerLifecycleAndIdempotentCleanup(t *testing.T) {
	drv := &fakeDriver{supported: true, backend: "test-curtain"}
	m := NewManagerWithDriver(drv)

	st := m.Status()
	if !st.Supported || st.Enabled || st.Backend != "test-curtain" {
		t.Fatalf("initial status = %+v", st)
	}

	st, err := m.SetEnabled(true)
	if err != nil {
		t.Fatalf("SetEnabled(true): %v", err)
	}
	if !st.Supported || !st.Enabled {
		t.Fatalf("after enable status = %+v", st)
	}

	// Idempotent disable.
	if err := m.Disable(); err != nil {
		t.Fatalf("Disable() #1: %v", err)
	}
	if err := m.Disable(); err != nil {
		t.Fatalf("Disable() #2: %v", err)
	}
	if st := m.Status(); st.Enabled {
		t.Fatalf("expected disabled after Disable(), got %+v", st)
	}

	// Re-enable, then Close() must disable and remain idempotent.
	if _, err := m.SetEnabled(true); err != nil {
		t.Fatalf("re-enable: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close() #1: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close() #2: %v", err)
	}
	if err := m.Disable(); err != nil {
		t.Fatalf("Disable() after Close(): %v", err)
	}
	if st := m.Status(); st.Enabled {
		t.Fatalf("expected disabled after Close(), got %+v", st)
	}

	// Enabling after Close must fail cleanly without flipping Enabled true.
	st, err = m.SetEnabled(true)
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("SetEnabled(true) after Close err = %v, want ErrClosed", err)
	}
	if st.Enabled {
		t.Fatalf("status unexpectedly enabled after Close: %+v", st)
	}

	// SetEnabled(false) after Close stays idempotent.
	st, err = m.SetEnabled(false)
	if err != nil || st.Enabled {
		t.Fatalf("SetEnabled(false) after Close = (%+v, %v), want disabled/nil", st, err)
	}

	if drv.closeCalls != 1 {
		t.Fatalf("driver Close() called %d times, want 1", drv.closeCalls)
	}
}

func TestManagerNeverFakesSuccessOnDriverError(t *testing.T) {
	boom := errors.New("WDA_EXCLUDEFROMCAPTURE unsupported")
	drv := &fakeDriver{
		supported: true,
		backend:   "windows-curtain",
		enableErr: boom,
	}
	m := NewManagerWithDriver(drv)

	st, err := m.SetEnabled(true)
	if !errors.Is(err, boom) {
		t.Fatalf("SetEnabled(true) err = %v, want %v", err, boom)
	}
	if st.Enabled {
		t.Fatalf("driver failure must never report Enabled=true: %+v", st)
	}
}

func TestPlatformDefaultManagerInvariants(t *testing.T) {
	m := NewManager()
	defer func() { _ = m.Close() }()

	st := m.Status()
	if st.Enabled {
		t.Fatalf("fresh manager must start disabled: %+v", st)
	}
	if st.Backend == "" {
		t.Fatalf("backend must be populated: %+v", st)
	}
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		if st.Supported || st.Backend != "unsupported" || st.Hint == "" {
			t.Fatalf("unexpected non-desktop status: %+v", st)
		}
		stEnable, err := m.SetEnabled(true)
		if !errors.Is(err, ErrUnsupported) || stEnable.Enabled || stEnable.Supported {
			t.Fatalf("SetEnabled(true) on unsupported OS = (%+v, %v)", stEnable, err)
		}
		if err := m.Disable(); err != nil {
			t.Fatalf("Disable() on unsupported OS failed: %v", err)
		}
		if err := m.Close(); err != nil {
			t.Fatalf("Close() on unsupported OS failed: %v", err)
		}
	}
}
