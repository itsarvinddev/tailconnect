package signaling

import (
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
)

const (
	steerTick         = 500 * time.Millisecond
	steerHeadroom     = 0.85
	steerMinKbps      = 500
	steerDropRatio    = 0.05
	steerRiseRatio    = 0.10
	steerRiseInterval = 2 * time.Second
)

type bitrateSteer struct {
	capKbps     int
	appliedKbps int
	at          time.Time
}

func steerTarget(rungKbps, capKbps int) int {
	if capKbps <= 0 || capKbps >= rungKbps {
		return rungKbps
	}
	return min(rungKbps, max(capKbps, steerMinKbps))
}

func steerDue(current, want int, last, now time.Time) bool {
	switch {
	case want == current || current <= 0:
		return want != current
	case want < current:
		return float64(current-want) >= steerDropRatio*float64(current)
	default:
		return float64(want-current) >= steerRiseRatio*float64(current) && now.Sub(last) >= steerRiseInterval
	}
}

func (s *Server) nativeSendEstimateKbps() int {
	if s.rtc == nil {
		return 0
	}
	lowest := 0
	for _, roomID := range s.rtc.ActiveRoomIDs() {
		if !s.hostCaptureFor(roomID) || s.roomScreenPublisher(roomID) != "" {
			continue
		}
		if kbps := s.rtc.LowestSendEstimateKbps(roomID); kbps > 0 && (lowest == 0 || kbps < lowest) {
			lowest = kbps
		}
	}
	return lowest
}

func (s *Server) steerNativeBitrate(now time.Time) {
	s.steerTo(int(steerHeadroom*float64(s.nativeSendEstimateKbps())), now)
}

func (s *Server) steerTo(capKbps int, now time.Time) {
	s.adaptiveMu.Lock()
	s.steer.capKbps = capKbps
	s.adaptiveMu.Unlock()

	tuner, ok := s.capturer.(capture.LiveTuner)
	if !ok || !s.capturer.IsRunning() {
		return
	}
	s.withLocalShareOp(func(_ *localShareOp) {
		s.captureMu.RLock()
		rung, fps, allowTest := s.captureReq.BitrateKbps, s.captureReq.TargetFPS, s.captureReq.AllowTestPattern
		s.captureMu.RUnlock()
		if rung <= 0 || fps <= 0 || allowTest {
			return
		}
		want := steerTarget(rung, capKbps)
		s.adaptiveMu.Lock()
		current := s.steer.appliedKbps
		if current == 0 {
			current = rung
		}
		due := steerDue(current, want, s.steer.at, now)
		s.adaptiveMu.Unlock()
		if !due || tuner.Tune(fps, want) != nil {
			return
		}
		s.adaptiveMu.Lock()
		s.steer.appliedKbps, s.steer.at = 0, now
		if want < rung {
			s.steer.appliedKbps = want
		}
		s.adaptiveMu.Unlock()
	})
}

func (s *Server) steeredBitrate(rungKbps int, now time.Time) int {
	s.adaptiveMu.Lock()
	defer s.adaptiveMu.Unlock()
	want := steerTarget(rungKbps, s.steer.capKbps)
	s.steer.appliedKbps, s.steer.at = 0, now
	if want < rungKbps {
		s.steer.appliedKbps = want
	}
	return want
}
