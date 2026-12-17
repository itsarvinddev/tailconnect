package signaling

import "time"

const updateShutdownTimeout = 40 * time.Second

func (s *Server) hasUpdateSessions() bool {
	if s.manager != nil && len(s.manager.ListRooms()) > 0 {
		return true
	}
	if s.b2b != nil {
		s.b2b.mu.Lock()
		defer s.b2b.mu.Unlock()
		for _, room := range s.b2b.rooms {
			if time.Now().After(room.ExpiresAt) {
				continue
			}
			if room.HostConn != nil {
				return true
			}
			for _, guest := range room.Guests {
				if guest.Conn != nil {
					return true
				}
			}
		}
	}
	return false
}

func (s *Server) beginUpdateShutdown() (uint64, bool) {
	s.updateAdmissionMu.Lock()
	defer s.updateAdmissionMu.Unlock()
	if s.updateInstalling || s.macViewerBusy() || s.hasUpdateSessions() {
		return 0, false
	}
	s.updateShutdownSeq++
	seq := s.updateShutdownSeq
	s.updateInstalling = true
	if s.updateShutdownTimer != nil {
		s.updateShutdownTimer.Stop()
	}
	s.updateShutdownTimer = time.AfterFunc(updateShutdownTimeout, func() { _ = s.cancelPendingUpdateIfSeq(seq) })
	return seq, true
}

func (s *Server) claimUpdateShutdown(seq uint64) bool {
	s.updateAdmissionMu.Lock()
	defer s.updateAdmissionMu.Unlock()
	return s.updateInstalling && s.updateShutdownSeq == seq && !s.hasUpdateSessions()
}

func (s *Server) cancelPendingUpdateIfSeq(seq uint64) error {
	s.updateAdmissionMu.Lock()
	defer s.updateAdmissionMu.Unlock()
	if !s.updateInstalling || s.updateShutdownSeq != seq {
		return nil
	}
	return s.cancelPendingUpdateLocked()
}

func (s *Server) CancelPendingUpdate() error {
	s.updateAdmissionMu.Lock()
	defer s.updateAdmissionMu.Unlock()
	return s.cancelPendingUpdateLocked()
}

func (s *Server) cancelPendingUpdateLocked() error {
	s.updateShutdownSeq++
	var err error
	if s.updateApplier != nil {
		err = s.updateApplier.CancelScheduled()
	}
	s.updateInstalling = false
	if s.updateShutdownTimer != nil {
		s.updateShutdownTimer.Stop()
		s.updateShutdownTimer = nil
	}
	return err
}
