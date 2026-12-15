// Package overlay coordinates the native OS screen overlay on the controlled /
// sharing computer:
//   - Floating, draggable, hideable "Remote Control Active" HUD pill
//   - Click-through transparent laser pointer & freehand annotation canvas
//   - Named virtual remote cursor(s) for conflict-free simultaneous dual-cursor control
package overlay

import (
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const (
	// LocalMouseHoldWindow is how long the main user's physical mouse retains
	// exclusive ownership of the hardware OS cursor after physical movement,
	// while remote pointer movements drive the named virtual cursor overlay.
	LocalMouseHoldWindow = 1200 * time.Millisecond
)

var defaultPalette = []string{
	"#F43F5E", // Rose
	"#F59E0B", // Amber
	"#10B981", // Emerald
	"#38BDF8", // Cyan
	"#A855F7", // Violet
}

// ColorForActor returns a deterministic high-contrast hex color matching the web UI.
func ColorForActor(actorID string) string {
	var hash uint32
	for i := 0; i < len(actorID); i++ {
		hash = hash*31 + uint32(actorID[i])
	}
	return defaultPalette[int(hash)%len(defaultPalette)]
}

// DisplayRect describes the active captured display bounds in OS screen coordinates.
type DisplayRect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// HUDState describes the floating Remote Control indicator state.
type HUDState struct {
	Active       bool     `json:"active"`
	Paused       bool     `json:"paused,omitempty"`
	Controllers  []string `json:"controllers,omitempty"`
	DirectRemote bool     `json:"direct_remote,omitempty"`
}

// HUDRect stores normalized [0..1] display bounds of the native floating HUD
// so remote-injected clicks targeting that region can pass safely through to
// the underlying application instead of accidentally clicking HUD controls.
type HUDRect struct {
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Width   float64 `json:"w"`
	Height  float64 `json:"h"`
	Visible bool    `json:"visible"`
}

// Command is a JSON-serializable command delivered to the platform overlay driver.
type Command struct {
	Kind         string                      `json:"kind"`
	Active       bool                        `json:"active,omitempty"`
	Paused       bool                        `json:"paused,omitempty"`
	Controllers  []string                    `json:"controllers,omitempty"`
	DirectRemote bool                        `json:"direct_remote,omitempty"`
	DurationMs   int                         `json:"duration_ms,omitempty"`
	RemoteX      float64                     `json:"remote_x,omitempty"`
	RemoteY      float64                     `json:"remote_y,omitempty"`
	Annotation   *protocol.AnnotationEvent   `json:"annotation,omitempty"`
	Cursor       *protocol.RemoteCursorEvent `json:"cursor,omitempty"`
	Display      *DisplayRect                `json:"display,omitempty"`
}

// Driver renders native OS overlays (macOS NSPanel/NSWindow, Linux GTK3/Cairo, etc.).
type Driver interface {
	Send(cmd Command)
	SetCallbacks(onStopControl func(), onLocalMouseActive func())
	Close() error
}

// ActionDriver is optionally implemented by drivers that emit rich HUD actions
// ("pause_control", "clear_annotations", "focus_app").
type ActionDriver interface {
	SetActionCallback(onAction func(action string))
}

// CursorShapeDriver is optionally implemented by native OS drivers that observe
// the host OS cursor shape (arrow, I-beam, hand, resize, etc.) while controlled.
type CursorShapeDriver interface {
	SetCursorShapeCallback(onShape func(protocol.CursorShapeEvent))
}

// HUDBoundsDriver is optionally implemented by native OS drivers that report
// the floating HUD pill's normalized screen bounds for remote-click safety.
type HUDBoundsDriver interface {
	SetHUDBoundsCallback(onBounds func(HUDRect))
}

// NoopDriver is used in headless/test environments.
type NoopDriver struct{}

func (NoopDriver) Send(Command)                {}
func (NoopDriver) SetCallbacks(func(), func()) {}
func (NoopDriver) Close() error                { return nil }

// Manager coordinates HUD, annotations, virtual cursors, and local-mouse dual-cursor state.
type Manager struct {
	driver Driver

	mu                    sync.RWMutex
	hud                   HUDState
	hudRect               HUDRect
	activeCursors         map[string]bool
	localMouseActiveUntil time.Time
	lastRemotePtrSentAt   time.Time
	onStopControl         func()
	onAction              func(action string)
	onCursorShape         func(protocol.CursorShapeEvent)
	lastCursorShape       protocol.CursorShapeEvent
	now                   func() time.Time
}

// NewManager creates an overlay Manager backed by driver (defaults to NewPlatformDriver).
func NewManager(driver Driver) *Manager {
	if driver == nil {
		driver = NewPlatformDriver()
	}
	m := &Manager{
		driver:        driver,
		activeCursors: make(map[string]bool),
		now:           time.Now,
	}
	driver.SetCallbacks(
		func() {
			m.mu.RLock()
			cb := m.onStopControl
			m.mu.RUnlock()
			if cb != nil {
				go cb()
			}
		},
		func() {
			m.NotifyLocalMouseActivity()
		},
	)
	if ad, ok := driver.(ActionDriver); ok {
		ad.SetActionCallback(func(action string) {
			m.mu.RLock()
			cb := m.onAction
			m.mu.RUnlock()
			if cb != nil {
				go cb(action)
			}
		})
	}
	if cd, ok := driver.(CursorShapeDriver); ok {
		cd.SetCursorShapeCallback(func(ev protocol.CursorShapeEvent) {
			m.mu.Lock()
			m.lastCursorShape = ev
			cb := m.onCursorShape
			m.mu.Unlock()
			if cb != nil {
				go cb(ev)
			}
		})
	}
	if bd, ok := driver.(HUDBoundsDriver); ok {
		bd.SetHUDBoundsCallback(func(rect HUDRect) {
			m.UpdateHUDBounds(rect)
		})
	}
	return m
}

// SetCursorShapeHandler registers the callback invoked whenever the host OS's
// cursor shape changes while remote control is active.
func (m *Manager) SetCursorShapeHandler(fn func(protocol.CursorShapeEvent)) {
	m.mu.Lock()
	m.onCursorShape = fn
	m.mu.Unlock()
}

// LastCursorShape returns the most recently observed host OS cursor shape.
func (m *Manager) LastCursorShape() protocol.CursorShapeEvent {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.lastCursorShape
}

// UpdateHUDBounds records the floating HUD's normalized [0..1] display bounds.
func (m *Manager) UpdateHUDBounds(rect HUDRect) {
	m.mu.Lock()
	m.hudRect = rect
	m.mu.Unlock()
}

// IsPointInHUD reports whether normalized point (normX, normY) overlaps the
// visible native floating HUD (with a small safety margin).
func (m *Manager) IsPointInHUD(normX, normY float64) bool {
	m.mu.RLock()
	active := m.hud.Active
	rect := m.hudRect
	m.mu.RUnlock()
	if !active || !rect.Visible || rect.Width <= 0 || rect.Height <= 0 {
		return false
	}
	const margin = 0.008
	return normX >= rect.X-margin &&
		normX <= rect.X+rect.Width+margin &&
		normY >= rect.Y-margin &&
		normY <= rect.Y+rect.Height+margin
}

// PrepareRemoteClick temporarily enables click-through pass-through on the
// floating HUD whenever a remote-injected click targets its screen bounds, so
// remote users can never accidentally trigger Pause/Clear/Hide/Stop and their
// click lands cleanly on the application window underneath.
func (m *Manager) PrepareRemoteClick(normX, normY float64) bool {
	if !m.IsPointInHUD(normX, normY) {
		return false
	}
	m.driver.Send(Command{
		Kind:       "hud_passthrough",
		DurationMs: 240,
		RemoteX:    normX,
		RemoteY:    normY,
	})
	return true
}

// RecordRemotePointer informs the native overlay driver of the latest normalized
// remote-injected pointer coordinate for accurate physical-mouse dual-cursor
// tracking, rate-limited to <=12Hz so 60Hz mouse movement never saturates IPC.
func (m *Manager) RecordRemotePointer(normX, normY float64) {
	now := m.now()
	m.mu.Lock()
	if !m.lastRemotePtrSentAt.IsZero() && now.Sub(m.lastRemotePtrSentAt) < 80*time.Millisecond {
		m.mu.Unlock()
		return
	}
	m.lastRemotePtrSentAt = now
	m.mu.Unlock()
	m.driver.Send(Command{
		Kind:    "remote_pointer",
		RemoteX: normX,
		RemoteY: normY,
	})
}

// SetStopControlHandler registers the callback invoked when the user clicks
// "Stop" on the native floating Remote Control HUD pill.
func (m *Manager) SetStopControlHandler(fn func()) {
	m.mu.Lock()
	m.onStopControl = fn
	m.mu.Unlock()
}

// SetActionHandler registers the callback invoked for secondary floating HUD actions
// ("pause_control", "clear_annotations", "focus_app").
func (m *Manager) SetActionHandler(fn func(action string)) {
	m.mu.Lock()
	m.onAction = fn
	m.mu.Unlock()
}

// SetRemoteControl updates the floating Remote Control indicator pill state.
func (m *Manager) SetRemoteControl(active bool, controllers []string, directRemote bool) {
	cp := append([]string(nil), controllers...)
	m.mu.Lock()
	paused := m.hud.Paused
	if !active {
		paused = false
	}
	same := m.hud.Active == active &&
		m.hud.Paused == paused &&
		m.hud.DirectRemote == directRemote &&
		len(m.hud.Controllers) == len(cp)
	if same {
		for i := range cp {
			if m.hud.Controllers[i] != cp[i] {
				same = false
				break
			}
		}
	}
	m.hud = HUDState{
		Active:       active,
		Paused:       paused,
		Controllers:  cp,
		DirectRemote: directRemote,
	}
	m.mu.Unlock()

	if same {
		return
	}
	m.driver.Send(Command{
		Kind:         "hud",
		Active:       active,
		Paused:       paused,
		Controllers:  cp,
		DirectRemote: directRemote,
	})
	if !active {
		m.driver.Send(Command{Kind: "clear_cursors"})
	}
}

// SetPaused updates the remote-control paused indicator on the floating HUD.
func (m *Manager) SetPaused(paused bool) {
	m.mu.Lock()
	if !m.hud.Active {
		paused = false
	}
	if m.hud.Paused == paused {
		m.mu.Unlock()
		return
	}
	m.hud.Paused = paused
	hud := HUDState{
		Active:       m.hud.Active,
		Paused:       m.hud.Paused,
		Controllers:  append([]string(nil), m.hud.Controllers...),
		DirectRemote: m.hud.DirectRemote,
	}
	m.mu.Unlock()

	m.driver.Send(Command{
		Kind:         "hud",
		Active:       hud.Active,
		Paused:       hud.Paused,
		Controllers:  hud.Controllers,
		DirectRemote: hud.DirectRemote,
	})
}

// IsPaused reports whether remote input is temporarily paused via the HUD.
func (m *Manager) IsPaused() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.hud.Active && m.hud.Paused
}

// HUD returns the current floating Remote Control indicator state.
func (m *Manager) HUD() HUDState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return HUDState{
		Active:       m.hud.Active,
		Paused:       m.hud.Paused,
		Controllers:  append([]string(nil), m.hud.Controllers...),
		DirectRemote: m.hud.DirectRemote,
	}
}

// SetDisplayBounds tells the native overlay which display rectangle to cover.
func (m *Manager) SetDisplayBounds(rect DisplayRect) {
	if rect.Width <= 0 || rect.Height <= 0 {
		return
	}
	r := rect
	m.driver.Send(Command{
		Kind:    "display",
		Display: &r,
	})
}

// ApplyAnnotation forwards a laser pointer or drawing event to the native screen overlay.
func (m *Manager) ApplyAnnotation(ev protocol.AnnotationEvent) {
	copyEv := ev
	if copyEv.Color == "" && copyEv.ActorID != "" {
		copyEv.Color = ColorForActor(copyEv.ActorID)
	}
	m.driver.Send(Command{
		Kind:       "annotation",
		Annotation: &copyEv,
	})
}

// UpdateCursor updates a named virtual remote cursor on the controlled screen overlay.
func (m *Manager) UpdateCursor(ev protocol.RemoteCursorEvent) {
	copyEv := ev
	if copyEv.Color == "" && copyEv.ActorID != "" {
		copyEv.Color = ColorForActor(copyEv.ActorID)
	}
	m.mu.Lock()
	if copyEv.ActorID != "" {
		if copyEv.Visible && copyEv.DualMode {
			m.activeCursors[copyEv.ActorID] = true
		} else {
			delete(m.activeCursors, copyEv.ActorID)
		}
	}
	m.mu.Unlock()
	m.driver.Send(Command{
		Kind:   "cursor",
		Cursor: &copyEv,
	})
}

// HideCursorIfActive hides actorID's named virtual cursor ONLY if it was
// previously displayed (returning true on transition from visible -> hidden).
func (m *Manager) HideCursorIfActive(actorID string) bool {
	if actorID == "" {
		return false
	}
	m.mu.Lock()
	wasActive := m.activeCursors[actorID]
	if wasActive {
		delete(m.activeCursors, actorID)
	}
	m.mu.Unlock()
	if !wasActive {
		return false
	}
	m.driver.Send(Command{
		Kind: "cursor",
		Cursor: &protocol.RemoteCursorEvent{
			ActorID:  actorID,
			DualMode: false,
			Visible:  false,
			SentAt:   m.now().UTC(),
		},
	})
	return true
}

// ClearCursors hides all named virtual remote cursors.
func (m *Manager) ClearCursors() {
	m.mu.Lock()
	clear(m.activeCursors)
	m.mu.Unlock()
	m.driver.Send(Command{Kind: "clear_cursors"})
}

// ClearAll clears HUD, annotations, and virtual cursors.
func (m *Manager) ClearAll() {
	m.mu.Lock()
	m.hud = HUDState{}
	clear(m.activeCursors)
	m.mu.Unlock()
	m.driver.Send(Command{Kind: "clear_all"})
}

// NotifyLocalMouseActivity records physical local mouse movement by the main user.
func (m *Manager) NotifyLocalMouseActivity() {
	m.mu.Lock()
	m.localMouseActiveUntil = m.now().Add(LocalMouseHoldWindow)
	m.mu.Unlock()
}

// IsLocalMouseActive reports whether the main user has physically moved their
// mouse within LocalMouseHoldWindow, indicating simultaneous dual-cursor mode.
func (m *Manager) IsLocalMouseActive() bool {
	m.mu.RLock()
	until := m.localMouseActiveUntil
	now := m.now()
	m.mu.RUnlock()
	return !until.IsZero() && now.Before(until)
}

// Close stops the underlying platform overlay driver.
func (m *Manager) Close() error {
	m.ClearAll()
	return m.driver.Close()
}
