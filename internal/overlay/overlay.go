package overlay

import (
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const (
	LocalMouseHoldWindow = 1200 * time.Millisecond
	localMouseGuessGrace = 250 * time.Millisecond
	localMouseGuessSlack = 50 * time.Millisecond

	hudHitMargin             = 0.008
	defaultHUDPassThroughMs  = 240
	remotePointerMinInterval = 80 * time.Millisecond

	cmdHUD            = "hud"
	cmdHUDPassThrough = "hud_passthrough"
	cmdRemotePointer  = "remote_pointer"
	cmdDisplay        = "display"
	cmdAnnotation     = "annotation"
	cmdCursor         = "cursor"
	cmdClearCursors   = "clear_cursors"
	cmdClearAll       = "clear_all"

	paletteRose    = "#F43F5E"
	paletteAmber   = "#F59E0B"
	paletteEmerald = "#10B981"
	paletteCyan    = "#38BDF8"
	paletteViolet  = "#A855F7"
)

var defaultPalette = []string{
	paletteRose,
	paletteAmber,
	paletteEmerald,
	paletteCyan,
	paletteViolet,
}

func ColorForActor(actorID string) string {
	var hash uint32
	for i := 0; i < len(actorID); i++ {
		hash = hash*31 + uint32(actorID[i])
	}
	return defaultPalette[int(hash)%len(defaultPalette)]
}

type DisplayRect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

type HUDState struct {
	Active       bool     `json:"active"`
	Paused       bool     `json:"paused,omitempty"`
	Controllers  []string `json:"controllers,omitempty"`
	DirectRemote bool     `json:"direct_remote,omitempty"`
}

type HUDRect struct {
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Width   float64 `json:"w"`
	Height  float64 `json:"h"`
	Visible bool    `json:"visible"`
}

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

type Driver interface {
	Send(cmd Command)
	SetCallbacks(onStopControl func(), onLocalMouseActive func())
	Close() error
}

type ActionDriver interface {
	SetActionCallback(onAction func(action string))
}

type CursorShapeDriver interface {
	SetCursorShapeCallback(onShape func(protocol.CursorShapeEvent))
}

// Windows GetCursorPos and GDK pointer queries report where the pointer is, not which device moved it, so these drivers can only guess.
type LocalMouseGuessDriver interface {
	SetLocalMouseGuessCallback(onGuess func(since time.Time))
}

type HUDBoundsDriver interface {
	SetHUDBoundsCallback(onBounds func(HUDRect))
}

type NoopDriver struct{}

func (NoopDriver) Send(Command)                {}
func (NoopDriver) SetCallbacks(func(), func()) {}
func (NoopDriver) Close() error                { return nil }

type Manager struct {
	driver Driver

	mu                    sync.RWMutex
	hud                   HUDState
	hudRect               HUDRect
	activeCursors         map[string]bool
	localMouseActiveUntil time.Time
	lastRemotePtrSentAt   time.Time
	lastRemoteMoveAt      time.Time
	onStopControl         func()
	onAction              func(action string)
	onCursorShape         func(protocol.CursorShapeEvent)
	lastCursorShape       protocol.CursorShapeEvent
	now                   func() time.Time
}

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
	if gd, ok := driver.(LocalMouseGuessDriver); ok {
		gd.SetLocalMouseGuessCallback(m.NotifyLocalMouseGuess)
	}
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

func (m *Manager) SetCursorShapeHandler(fn func(protocol.CursorShapeEvent)) {
	m.mu.Lock()
	m.onCursorShape = fn
	m.mu.Unlock()
}

func (m *Manager) LastCursorShape() protocol.CursorShapeEvent {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.lastCursorShape
}

func (m *Manager) UpdateHUDBounds(rect HUDRect) {
	m.mu.Lock()
	m.hudRect = rect
	m.mu.Unlock()
}

func (m *Manager) IsPointInHUD(normX, normY float64) bool {
	m.mu.RLock()
	active := m.hud.Active
	rect := m.hudRect
	m.mu.RUnlock()
	if !active || !rect.Visible || rect.Width <= 0 || rect.Height <= 0 {
		return false
	}
	return normX >= rect.X-hudHitMargin &&
		normX <= rect.X+rect.Width+hudHitMargin &&
		normY >= rect.Y-hudHitMargin &&
		normY <= rect.Y+rect.Height+hudHitMargin
}

func (m *Manager) PrepareRemoteClick(normX, normY float64) bool {
	if !m.IsPointInHUD(normX, normY) {
		return false
	}
	m.driver.Send(Command{
		Kind:       cmdHUDPassThrough,
		DurationMs: defaultHUDPassThroughMs,
		RemoteX:    normX,
		RemoteY:    normY,
	})
	return true
}

func (m *Manager) RecordRemotePointer(normX, normY float64) {
	now := m.now()
	m.mu.Lock()
	m.lastRemoteMoveAt = now
	if !m.lastRemotePtrSentAt.IsZero() && now.Sub(m.lastRemotePtrSentAt) < remotePointerMinInterval {
		m.mu.Unlock()
		return
	}
	m.lastRemotePtrSentAt = now
	m.mu.Unlock()
	m.driver.Send(Command{
		Kind:    cmdRemotePointer,
		RemoteX: normX,
		RemoteY: normY,
	})
}

func (m *Manager) SetStopControlHandler(fn func()) {
	m.mu.Lock()
	m.onStopControl = fn
	m.mu.Unlock()
}

func (m *Manager) SetActionHandler(fn func(action string)) {
	m.mu.Lock()
	m.onAction = fn
	m.mu.Unlock()
}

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
		Kind:         cmdHUD,
		Active:       active,
		Paused:       paused,
		Controllers:  cp,
		DirectRemote: directRemote,
	})
	if !active {
		m.driver.Send(Command{Kind: cmdClearCursors})
	}
}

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
		Kind:         cmdHUD,
		Active:       hud.Active,
		Paused:       hud.Paused,
		Controllers:  hud.Controllers,
		DirectRemote: hud.DirectRemote,
	})
}

func (m *Manager) IsPaused() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.hud.Active && m.hud.Paused
}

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

func (m *Manager) SetDisplayBounds(rect DisplayRect) {
	if rect.Width <= 0 || rect.Height <= 0 {
		return
	}
	r := rect
	m.driver.Send(Command{
		Kind:    cmdDisplay,
		Display: &r,
	})
}

func (m *Manager) ApplyAnnotation(ev protocol.AnnotationEvent) {
	copyEv := ev
	if copyEv.Color == "" && copyEv.ActorID != "" {
		copyEv.Color = ColorForActor(copyEv.ActorID)
	}
	m.driver.Send(Command{
		Kind:       cmdAnnotation,
		Annotation: &copyEv,
	})
}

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
		Kind:   cmdCursor,
		Cursor: &copyEv,
	})
}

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
		Kind: cmdCursor,
		Cursor: &protocol.RemoteCursorEvent{
			ActorID:  actorID,
			DualMode: false,
			Visible:  false,
			SentAt:   m.now().UTC(),
		},
	})
	return true
}

func (m *Manager) ClearCursors() {
	m.mu.Lock()
	clear(m.activeCursors)
	m.mu.Unlock()
	m.driver.Send(Command{Kind: cmdClearCursors})
}

func (m *Manager) ClearAll() {
	m.mu.Lock()
	m.hud = HUDState{}
	clear(m.activeCursors)
	m.mu.Unlock()
	m.driver.Send(Command{Kind: cmdClearAll})
}

func (m *Manager) NotifyLocalMouseActivity() {
	m.mu.Lock()
	m.localMouseActiveUntil = m.now().Add(LocalMouseHoldWindow)
	m.mu.Unlock()
}

func (m *Manager) NotifyLocalMouseGuess(since time.Time) {
	now := m.now()
	windowStart := now.Add(-localMouseGuessGrace)
	if !since.IsZero() && since.Add(-localMouseGuessSlack).Before(windowStart) {
		windowStart = since.Add(-localMouseGuessSlack)
	}
	m.mu.Lock()
	if m.lastRemoteMoveAt.Before(windowStart) {
		m.localMouseActiveUntil = now.Add(LocalMouseHoldWindow)
	}
	m.mu.Unlock()
}

func (m *Manager) IsLocalMouseActive() bool {
	m.mu.RLock()
	until := m.localMouseActiveUntil
	now := m.now()
	m.mu.RUnlock()
	return !until.IsZero() && now.Before(until)
}

func (m *Manager) Close() error {
	m.ClearAll()
	return m.driver.Close()
}
