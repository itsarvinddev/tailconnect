package privacy

import (
	"errors"
	"sync"
)

var (
	ErrUnsupported = errors.New("privacy screen is not supported on this host")
	ErrClosed      = errors.New("privacy screen manager is closed")
)

type Status struct {
	Supported bool   `json:"supported"`
	Enabled   bool   `json:"enabled"`
	Backend   string `json:"backend"`
	Hint      string `json:"hint,omitempty"`
}

type Driver interface {
	Status() Status
	SetEnabled(enabled bool) error
	Close() error
}

type Manager struct {
	mu     sync.Mutex
	driver Driver
	closed bool
}

func NewManager() *Manager {
	return NewManagerWithDriver(newPlatformDriver())
}

func NewManagerWithDriver(driver Driver) *Manager {
	if driver == nil {
		driver = newPlatformDriver()
	}
	return &Manager{driver: driver}
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.driver.Status()
	if m.closed {
		st.Enabled = false
	}
	return st
}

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

func (m *Manager) Disable() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	return m.driver.SetEnabled(false)
}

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
