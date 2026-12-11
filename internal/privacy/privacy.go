// Package privacy manages a cross-platform local Privacy Screen curtain that
// blacks out the host's physical display(s) during remote support while staying
// excluded from screen capture so remote controllers continue seeing the desktop.
package privacy

import (
	"errors"
	"sync"
)

var (
	// ErrUnsupported indicates the current host OS or runtime environment
	// cannot guarantee a capture-excluded local privacy curtain.
	ErrUnsupported = errors.New("privacy screen is not supported on this host")

	// ErrClosed indicates operations were attempted on a closed Manager.
	ErrClosed = errors.New("privacy screen manager is closed")
)

// Status describes the live availability and state of the host Privacy Screen.
type Status struct {
	Supported bool   `json:"supported"`
	Enabled   bool   `json:"enabled"`
	Backend   string `json:"backend"`
	Hint      string `json:"hint,omitempty"`
}

// Driver implements the platform-specific local display curtain.
type Driver interface {
	Status() Status
	SetEnabled(enabled bool) error
	Close() error
}

// Manager coordinates Privacy Screen lifecycle and guarantees idempotent
// disable/close cleanup.
type Manager struct {
	mu     sync.Mutex
	driver Driver
	closed bool
}

// NewManager creates a Privacy Screen Manager backed by the current platform's
// native driver.
func NewManager() *Manager {
	return NewManagerWithDriver(newPlatformDriver())
}

// NewManagerWithDriver creates a Privacy Screen Manager backed by driver
// (primarily for deterministic cross-platform testing).
func NewManagerWithDriver(driver Driver) *Manager {
	if driver == nil {
		driver = newPlatformDriver()
	}
	return &Manager{driver: driver}
}

// Status returns the current Privacy Screen availability and active state.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.driver.Status()
	if m.closed {
		st.Enabled = false
	}
	return st
}

// SetEnabled enables or disables the host Privacy Screen and returns the
// resulting live Status.
func (m *Manager) SetEnabled(enabled bool) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		st := m.driver.Status()
		st.Enabled = false
		if !enabled {
			return st, nil
		}
		return st, ErrClosed
	}
	err := m.driver.SetEnabled(enabled)
	st := m.driver.Status()
	if !enabled {
		st.Enabled = false
	}
	return st, err
}

// Disable turns off the Privacy Screen if active. It is safe and idempotent to
// call repeatedly or on unsupported hosts.
func (m *Manager) Disable() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	return m.driver.SetEnabled(false)
}

// Close ensures the Privacy Screen is turned off and releases platform
// resources. It is idempotent.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	disableErr := m.driver.SetEnabled(false)
	closeErr := m.driver.Close()
	return errors.Join(disableErr, closeErr)
}
