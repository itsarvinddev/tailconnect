package protocol

import (
	"errors"
	"strings"
	"time"
)

// PeerQualityStats mirrors rtc.QualityStats for GET /api/rooms/{id}/stats.
type PeerQualityStats struct {
	PeerID          string  `json:"peer_id"`
	ICEState        string  `json:"ice_state,omitempty"`
	CandidateType   string  `json:"candidate_type,omitempty"`
	RTTMillis       float64 `json:"rtt_ms"`
	PacketLossRatio float64 `json:"packet_loss_ratio"`
	BitrateKbps     int     `json:"bitrate_kbps"`
	RelayedViaDERP  bool    `json:"relayed_via_derp"`
	QualityProfile  string  `json:"quality_profile,omitempty"`
	TargetFPS       int     `json:"target_fps,omitempty"`
	OpenChannels    int     `json:"open_channels,omitempty"`
}

// RoomStatsResponse is returned by GET /api/rooms/{id}/stats.
type RoomStatsResponse struct {
	RoomID         string             `json:"room_id"`
	Peers          []PeerQualityStats `json:"peers"`
	PanicCount     uint64             `json:"panic_count"`
	InputBackend   string             `json:"input_backend,omitempty"`
	InputReady     bool               `json:"input_ready"`
	InputHint      string             `json:"input_hint,omitempty"`
	InjectedEvents uint64             `json:"injected_events"`
	LastInputError string             `json:"last_input_error,omitempty"`
}

// UpdatePermissionRequest is sent to POST /api/rooms/{id}/permissions.
type UpdatePermissionRequest struct {
	ParticipantID string `json:"participant_id"`
	GrantInput    bool   `json:"grant_input"`
}

// Validate checks required fields on UpdatePermissionRequest.
func (r UpdatePermissionRequest) Validate() error {
	if strings.TrimSpace(r.ParticipantID) == "" {
		return errors.New("participant_id is required")
	}
	return nil
}

// PanicRevokeResponse is returned by POST /api/input/panic.
type PanicRevokeResponse struct {
	PanicCount   uint64 `json:"panic_count"`
	RevokedPeers int    `json:"revoked_peers"`
}

// ControlMessage is exchanged over the reliable "control" WebRTC DataChannel.
type ControlMessage struct {
	Kind            string            `json:"kind"`
	InputGranted    *bool             `json:"input_granted,omitempty"`
	Reason          string            `json:"reason,omitempty"`
	QualityOverride string            `json:"quality_override,omitempty"`
	DisplayID       string            `json:"display_id,omitempty"`
	Input           *InputEvent       `json:"input,omitempty"`
	Stats           *PeerQualityStats `json:"stats,omitempty"`
	SentAt          time.Time         `json:"sent_at,omitempty"`
}

// ICEServer describes one STUN/TURN server a browser PeerConnection should use.
type ICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

// ICEServersResponse is returned by GET /api/ice for browser PeerConnections.
type ICEServersResponse struct {
	ICEServers []ICEServer `json:"ice_servers"`
}
