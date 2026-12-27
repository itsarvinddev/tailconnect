package signaling

import (
	"context"
	"log/slog"

	"github.com/pion/webrtc/v4"

	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

func (s *Server) logPeerConnection(roomID, peerID string, state webrtc.PeerConnectionState, stats rtc.QualityStats) {
	mode := ""
	if room, _, err := s.manager.lookupRoomMember(roomID, ""); err == nil {
		mode = string(room.Mode)
	}
	level := slog.LevelInfo
	if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateDisconnected {
		level = slog.LevelWarn
	}
	slog.Log(context.Background(), level, "peer connection",
		"room", roomID, "mode", mode, "peer", peerID, "state", state.String(),
		"route", stats.CandidateType, "candidates", stats.Candidates)
}
