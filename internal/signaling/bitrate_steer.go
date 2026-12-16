package signaling

import (
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
)

// The ladder picks a rung (size, frame rate and a bitrate ceiling) every few
// seconds. Within a rung, the host's encoder follows the send-side bandwidth
// estimate continuously, so a link that carries less than the rung's bitrate
// never builds a queue: queued video is latency.
const (
	// steerTick is how often the estimate is compared with the encoder.
	steerTick = 500 * time.Millisecond
	// steerHeadroom is the share of the estimate the encoder may use. The
	// rest covers audio, retransmissions and the estimate's own error.
	steerHeadroom = 0.85
	// steerMinKbps keeps a usable picture on a starved link.
	steerMinKbps = 500
	// A drop of steerDropRatio applies at once; a rise needs steerRiseRatio
	// and steerRiseInterval since the last change, so the encoder does not
	// chase every wobble of the estimate.
	steerDropRatio    = 0.05
	steerRiseRatio    = 0.10
	steerRiseInterval = 2 * time.Second
)

// bitrateSteer is the encoder bitrate the steering loop applied below the
// rung. Protected by Server.adaptiveMu.
type bitrateSteer struct {
	capKbps int // headroom share of the lowest estimate, 0 when unmeasured
	applied int // bitrate below the rung now in the encoder, 0 for the rung's own
	at      time.Time
}

// steerTarget returns the encoder bitrate for a rung under an estimate cap.
func steerTarget(rungKbps, capKbps int) int {
	if capKbps <= 0 || capKbps >= rungKbps {
		return rungKbps
	}
	return min(rungKbps, max(capKbps, steerMinKbps))
}

// steerDue reports whether moving the encoder from current to want is worth a
// retune now.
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

// nativeSendEstimateKbps is the lowest send-side estimate among viewers of
// the rooms the host's own capture feeds, or 0 when none has one.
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

// steerNativeBitrate retunes a live-tunable encoder to the bandwidth estimate.
// Backends that restart to change bitrate keep the ladder's rung.
func (s *Server) steerNativeBitrate(now time.Time) {
	s.steerTo(int(steerHeadroom*float64(s.nativeSendEstimateKbps())), now)
}

// steerTo applies an estimate cap (0 when unmeasured) to the live encoder.
func (s *Server) steerTo(capKbps int, now time.Time) {
	s.adaptiveMu.Lock()
	s.steer.capKbps = capKbps
	s.adaptiveMu.Unlock()

	tuner, ok := s.capturer.(capture.LiveTuner)
	if !ok || !s.capturer.IsRunning() {
		return
	}
	s.localShareOpMu.Lock()
	defer s.localShareOpMu.Unlock()
	s.captureMu.RLock()
	rung, fps, allowTest := s.captureReq.BitrateKbps, s.captureReq.TargetFPS, s.captureReq.AllowTestPattern
	s.captureMu.RUnlock()
	// A calibration stream keeps the rate it asked for.
	if rung <= 0 || fps <= 0 || allowTest {
		return
	}
	want := steerTarget(rung, capKbps)
	s.adaptiveMu.Lock()
	current := s.steer.applied
	if current == 0 {
		current = rung
	}
	due := steerDue(current, want, s.steer.at, now)
	s.adaptiveMu.Unlock()
	if !due || tuner.Tune(fps, want) != nil {
		return
	}
	s.adaptiveMu.Lock()
	s.steer.applied, s.steer.at = 0, now
	if want < rung {
		s.steer.applied = want
	}
	s.adaptiveMu.Unlock()
}

// steeredBitrate is the bitrate to give the encoder for a new rung: the rung's
// own, or less when the estimate is lower. It records what it returns.
func (s *Server) steeredBitrate(rungKbps int, now time.Time) int {
	s.adaptiveMu.Lock()
	defer s.adaptiveMu.Unlock()
	want := steerTarget(rungKbps, s.steer.capKbps)
	s.steer.applied, s.steer.at = 0, now
	if want < rungKbps {
		s.steer.applied = want
	}
	return want
}
