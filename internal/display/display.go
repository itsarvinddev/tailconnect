// Package display manages real host display modes and process-owned virtual
// displays. Only modes advertised by the operating system may be selected.
package display

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
)

// StateActiveWhenShared marks a virtual display that the compositor creates
// only while a capture of it is running.
const StateActiveWhenShared = "active_when_shared"

const maxVirtualDisplays = 4

var (
	ErrUnsupported = errors.New("display operation is unavailable on this host")
	ErrInvalid     = errors.New("invalid display request")
	ErrNotFound    = errors.New("display or mode was not found")
)

type Mode struct {
	Width     int     `json:"width"`
	Height    int     `json:"height"`
	Scale     float64 `json:"scale"`
	RefreshHz float64 `json:"refresh_hz"`
}

func (m Mode) Validate() error {
	if m.Width < 320 || m.Height < 200 || m.Width > 8192 || m.Height > 8192 {
		return fmt.Errorf("%w: resolution must be between 320x200 and 8192x8192", ErrInvalid)
	}
	if m.Scale != 1 && m.Scale != 2 {
		return fmt.Errorf("%w: scale must be 1 or 2", ErrInvalid)
	}
	if math.IsNaN(m.RefreshHz) || math.IsInf(m.RefreshHz, 0) || m.RefreshHz < 24 || m.RefreshHz > 240 {
		return fmt.Errorf("%w: refresh rate must be between 24 and 240 Hz", ErrInvalid)
	}
	if float64(m.Width)*m.Scale > 8192 || float64(m.Height)*m.Scale > 8192 {
		return fmt.Errorf("%w: backing resolution is too large", ErrInvalid)
	}
	return nil
}

type Display struct {
	ID        string `json:"id"`
	CaptureID string `json:"capture_id,omitempty"` // Nonmirrored, process-owned macOS display identity.
	Name      string `json:"name"`
	Virtual   bool   `json:"virtual"`
	State     string `json:"state,omitempty"` // StateActiveWhenShared for GNOME virtual displays.
	Current   Mode   `json:"current"`
	Modes     []Mode `json:"modes"`
	stableKey string // OS-persistent output identity (e.g. Win32 DISPLAY_DEVICE.DeviceKey) across GDI renumbering
}

type Status struct {
	CanPrepare       bool      `json:"can_prepare,omitempty"`
	CanRecover       bool      `json:"can_recover,omitempty"`
	CaptureHint      string    `json:"capture_hint,omitempty"`
	CanInstallDriver bool      `json:"can_install_driver,omitempty"`
	DriverInstalled  bool      `json:"driver_installed,omitempty"`
	Backend          string    `json:"backend"`
	CanCreate        bool      `json:"can_create"`
	CanSetMode       bool      `json:"can_set_mode"`
	Hint             string    `json:"hint,omitempty"`
	Displays         []Display `json:"displays"`
}

type backend interface {
	status(context.Context) (Status, error)
	create(context.Context, Mode) (Display, error)
	remove(context.Context, string) error
	setMode(context.Context, string, Mode) error
	close() error
}

type Manager struct {
	mu      sync.Mutex
	backend backend
	specs   *virtualSpecStore // nil until RestoreVirtualDisplays enables persistence
	closed  bool
}

func NewManager() *Manager { return &Manager{backend: newBackend()} }
func (m *Manager) Status(ctx context.Context) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.backend.status(ctx)
}
func (m *Manager) Create(ctx context.Context, mode Mode) (Display, error) {
	if err := mode.Validate(); err != nil {
		return Display{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.backend.create(ctx, mode)
	if err == nil {
		m.rememberCreated(ctx, d, mode)
	}
	return d, err
}
func (m *Manager) Remove(ctx context.Context, id string) error {
	if id == "" || len(id) > 256 {
		return ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	err := m.backend.remove(ctx, id)
	if err == nil || errors.Is(err, ErrNotFound) {
		m.forgetRemoved(id)
	}
	return err
}
func (m *Manager) SetMode(ctx context.Context, id string, mode Mode) error {
	if id == "" || len(id) > 256 {
		return ErrInvalid
	}
	if err := mode.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	err := m.backend.setMode(ctx, id, mode)
	if err == nil {
		m.rememberMode(id, mode)
	}
	return err
}

// Close releases process-owned displays. Persisted specs are kept so the
// displays come back on the next start.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return m.backend.close()
}

func modeMatches(a, b Mode) bool {
	return a.Width == b.Width && a.Height == b.Height && a.Scale == b.Scale && math.Abs(a.RefreshHz-b.RefreshHz) < 0.1
}

type unsupportedBackend struct{ name, hint string }

func (b *unsupportedBackend) status(context.Context) (Status, error) {
	return Status{Backend: b.name, Hint: b.hint, Displays: []Display{}}, nil
}
func (*unsupportedBackend) create(context.Context, Mode) (Display, error) {
	return Display{}, ErrUnsupported
}
func (*unsupportedBackend) remove(context.Context, string) error        { return ErrUnsupported }
func (*unsupportedBackend) setMode(context.Context, string, Mode) error { return ErrUnsupported }
func (*unsupportedBackend) close() error                                { return nil }
