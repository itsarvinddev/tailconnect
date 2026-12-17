package signaling

import (
	"context"

	"github.com/itsarvinddev/tailconnect/internal/power"
)

func (s *Server) syncPowerInhibit() {
	s.powerMu.Lock()
	defer s.powerMu.Unlock()

	active := s.manager.ActiveRoomCount() > 0
	switch {
	case active && s.powerInhibitor == nil:
		s.powerInhibitor = power.Inhibit(context.Background(), "Active TailConnect remote desktop session")
	case !active && s.powerInhibitor != nil:
		_ = s.powerInhibitor.Release()
		s.powerInhibitor = nil
	}
}

func (s *Server) wakeHostDisplay(ctx context.Context) {
	if err := power.WakeDisplay(ctx); err != nil {
		return
	}
}

func (s *Server) releasePowerInhibit() {
	s.powerMu.Lock()
	defer s.powerMu.Unlock()
	if s.powerInhibitor != nil {
		_ = s.powerInhibitor.Release()
		s.powerInhibitor = nil
	}
}
