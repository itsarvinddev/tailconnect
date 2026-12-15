package signaling

import (
	"context"
	"sync"

	"github.com/itsarvinddev/tailconnect/internal/power"
)

// powerMu guards the single idle inhibit held for the lifetime of an active
// session.
var powerMu sync.Mutex

// syncPowerInhibit holds the machine awake while at least one room is open.
//
// A host whose display sleeps mid-session streams a black screen, and a host
// that suspends drops every peer, so the inhibit is tied to room count rather
// than to any single connection. It is idempotent and safe to call on every
// tick: acquiring twice is a no-op and releasing with no rooms is a no-op.
func (s *Server) syncPowerInhibit() {
	powerMu.Lock()
	defer powerMu.Unlock()

	active := s.manager.ActiveRoomCount() > 0
	switch {
	case active && s.powerInhibitor == nil:
		s.powerInhibitor = power.Inhibit(context.Background(), "Active TailConnect remote desktop session")
	case !active && s.powerInhibitor != nil:
		_ = s.powerInhibitor.Release()
		s.powerInhibitor = nil
	}
}

// wakeHostDisplay turns the controlled display back on for a newly connected
// viewer. Failures are ignored: a still-sleeping display simply shows a black
// frame until the user moves the mouse.
func (s *Server) wakeHostDisplay(ctx context.Context) {
	if err := power.WakeDisplay(ctx); err != nil {
		return
	}
}

// releasePowerInhibit drops the idle inhibit during shutdown.
func (s *Server) releasePowerInhibit() {
	powerMu.Lock()
	defer powerMu.Unlock()
	if s.powerInhibitor != nil {
		_ = s.powerInhibitor.Release()
		s.powerInhibitor = nil
	}
}
