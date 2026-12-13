// Package protocol defines canonical JSON wire types shared between the Go
// runtime and the TypeScript @tailassist/protocol package.
package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Version is the current wire protocol schema version.
const Version = 1

// RoomMode determines how a room is exposed to remote participants.
type RoomMode string

const (
	RoomModePrivateTailnet RoomMode = "private_tailnet"
	RoomModeGuestFunnel    RoomMode = "guest_funnel"
	RoomModeDirectNetwork  RoomMode = "direct_network"
	RoomModeTailcat        RoomMode = "tailcat"
)

// ParticipantRole identifies a participant's trust tier inside a room.
type ParticipantRole string

const (
	RoleHost  ParticipantRole = "host"
	RolePeer  ParticipantRole = "peer"
	RoleGuest ParticipantRole = "guest"
)

// ApprovalState models the Host Approval Gate lifecycle for each participant.
type ApprovalState string

const (
	ApprovalPending  ApprovalState = "pending_approval"
	ApprovalApproved ApprovalState = "approved"
	ApprovalRevoked  ApprovalState = "revoked"
)

// Participant represents a host, tailnet peer, or guest browser member in a room.
type Participant struct {
	ID            string          `json:"id"`
	DisplayName   string          `json:"display_name"`
	Role          ParticipantRole `json:"role"`
	ApprovalState ApprovalState   `json:"approval_state"`
	TailnetLogin  string          `json:"tailnet_login,omitempty"`
	InputGranted  bool            `json:"input_granted"`
	JoinedAt      time.Time       `json:"joined_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

// Room represents an active remote desktop / Meet signaling room hosted on this node.
type Room struct {
	ID            string        `json:"id"`
	Title         string        `json:"title"`
	Mode          RoomMode      `json:"mode"`
	HostName      string        `json:"host_name"`
	Token         string        `json:"token,omitempty"`
	PIN           string        `json:"pin,omitempty"`
	RequirePIN    bool          `json:"require_pin"`
	DirectRemote  bool          `json:"direct_remote,omitempty"`
	SharePath     string        `json:"share_path"`
	CreatedAt     time.Time     `json:"created_at"`
	ExpiresAt     time.Time     `json:"expires_at"`
	Closed        bool          `json:"closed"`
	Participants  []Participant `json:"participants"`
	PendingCount  int           `json:"pending_count"`
	ApprovedCount int           `json:"approved_count"`
}

// HealthResponse is returned by GET /api/health.
type HealthResponse struct {
	Status               string   `json:"status"`
	Version              string   `json:"version"`
	Mode                 string   `json:"mode"`
	Hostname             string   `json:"hostname"`
	MachineName          string   `json:"machine_name,omitempty"`
	HostOS               string   `json:"host_os,omitempty"`
	InputBackend         string   `json:"input_backend,omitempty"`
	InputReady           bool     `json:"input_ready"`
	InputHint            string   `json:"input_hint,omitempty"`
	CaptureReady         *bool    `json:"capture_ready,omitempty"`
	AudioReady           *bool    `json:"audio_ready,omitempty"`
	ScreenRecordingReady *bool    `json:"screen_recording_ready,omitempty"`
	CaptureHint          string   `json:"capture_hint,omitempty"`
	BackendState         string   `json:"backend_state,omitempty"`
	TailnetReady         bool     `json:"tailnet_ready"`
	FunnelActive         bool     `json:"funnel_active"`
	FunnelURL            string   `json:"funnel_url,omitempty"`
	MagicDNSName         string   `json:"magic_dns_name,omitempty"`
	TailnetIPs           []string `json:"tailnet_ips,omitempty"`
	AuthURL              string   `json:"auth_url,omitempty"`
	EmbeddedUI           bool     `json:"embedded_ui"`
	ActiveRooms          int      `json:"active_rooms"`
	UptimeSec            int64    `json:"uptime_sec"`
	// LAN lists the physical IPv4 segments this host can broadcast a magic
	// packet on. Only ever populated on the host-authenticated response so a
	// public Funnel guest never learns the host's LAN topology.
	LAN       []LANInterface `json:"lan,omitempty"`
	Timestamp time.Time      `json:"timestamp"`
}

// LANInterface describes one local IPv4 segment that can carry a magic packet.
type LANInterface struct {
	Name      string `json:"interface"`
	IP        string `json:"ip"`
	Broadcast string `json:"broadcast"`
	Subnet    string `json:"subnet"`
	MAC       string `json:"mac,omitempty"`
}

// CreateRoomRequest is sent to POST /api/rooms.
type CreateRoomRequest struct {
	Title           string   `json:"title"`
	Mode            RoomMode `json:"mode,omitempty"`
	TTLMinutes      int      `json:"ttl_minutes,omitempty"`
	RequirePIN      *bool    `json:"require_pin,omitempty"`
	HostDisplayName string   `json:"host_display_name,omitempty"`
	DirectRemote    bool     `json:"direct_remote,omitempty"`
}

// UpdateRoomSettingsRequest is sent to PATCH /api/rooms/{id}/settings.
type UpdateRoomSettingsRequest struct {
	RequirePIN *bool `json:"require_pin,omitempty"`
}

// RoomInfoResponse is returned by GET /api/rooms/{id}/info?token=... so joining
// clients know whether a join code (PIN) is required and whether their Tailscale
// display name is already verified (skipping redundant name prompts).
type RoomInfoResponse struct {
	RoomID            string `json:"room_id"`
	Title             string `json:"title"`
	HostName          string `json:"host_name"`
	RequirePIN        bool   `json:"require_pin"`
	DirectRemote      bool   `json:"direct_remote,omitempty"`
	CallerKnown       bool   `json:"caller_known"`
	CallerDisplayName string `json:"caller_display_name,omitempty"`
	CallerLogin       string `json:"caller_login,omitempty"`
}

// Validate validates a CreateRoomRequest.
func (r CreateRoomRequest) Validate() error {
	if r.Mode != "" && r.Mode != RoomModePrivateTailnet && r.Mode != RoomModeGuestFunnel && r.Mode != RoomModeDirectNetwork && r.Mode != RoomModeTailcat {
		return fmt.Errorf("invalid room mode %q", r.Mode)
	}
	if r.TTLMinutes < 0 || r.TTLMinutes > 24*60 {
		return errors.New("ttl_minutes must be between 0 and 1440")
	}
	return nil
}

// CreateRoomResponse is returned by POST /api/rooms.
type CreateRoomResponse struct {
	Room Room `json:"room"`
}

// ListRoomsResponse is returned by GET /api/rooms.
type ListRoomsResponse struct {
	Rooms []Room `json:"rooms"`
}

// JoinRoomRequest is sent to POST /api/rooms/{id}/join.
type JoinRoomRequest struct {
	Token       string          `json:"token"`
	PIN         string          `json:"pin"`
	DisplayName string          `json:"display_name"`
	Role        ParticipantRole `json:"role,omitempty"`
}

// Validate checks required fields on a JoinRoomRequest.
// PIN presence is enforced by the room manager when Room.RequirePIN is true.
func (r JoinRoomRequest) Validate() error {
	if strings.TrimSpace(r.Token) == "" {
		return errors.New("token is required")
	}
	if pin := strings.TrimSpace(r.PIN); pin != "" && len(pin) != 6 {
		return errors.New("pin must be a 6-digit code")
	}
	if strings.TrimSpace(r.DisplayName) == "" {
		return errors.New("display_name is required")
	}
	if r.Role != "" && r.Role != RolePeer && r.Role != RoleGuest {
		return fmt.Errorf("invalid join role %q", r.Role)
	}
	return nil
}

// JoinRoomResponse is returned by POST /api/rooms/{id}/join.
type JoinRoomResponse struct {
	SessionToken string      `json:"session_token,omitempty"`
	RoomID       string      `json:"room_id"`
	Token        string      `json:"token,omitempty"`
	PIN          string      `json:"pin,omitempty"`
	DirectRemote bool        `json:"direct_remote,omitempty"`
	Participant  Participant `json:"participant"`
}

// JoinByPINRequest is sent to POST /api/rooms/join-by-pin (TeamViewer-style
// 6-digit PIN join without needing a full invite URL).
type JoinByPINRequest struct {
	PIN         string          `json:"pin"`
	DisplayName string          `json:"display_name"`
	Role        ParticipantRole `json:"role,omitempty"`
}

// DirectConnectRequest is sent to POST /api/connect-request by another verified
// Tailscale peer clicking "Connect" on this machine in the Desktop App.
type DirectConnectRequest struct {
	DisplayName  string `json:"display_name"`
	DirectRemote bool   `json:"direct_remote,omitempty"`
}

// ApproveParticipantRequest is sent to POST /api/rooms/{id}/approve.
type ApproveParticipantRequest struct {
	ParticipantID string `json:"participant_id"`
	GrantInput    bool   `json:"grant_input,omitempty"`
}

// Validate ensures participant_id is set.
func (r ApproveParticipantRequest) Validate() error {
	if strings.TrimSpace(r.ParticipantID) == "" {
		return errors.New("participant_id is required")
	}
	return nil
}

// RevokeParticipantRequest is sent to POST /api/rooms/{id}/revoke.
type RevokeParticipantRequest struct {
	ParticipantID string `json:"participant_id"`
	Reason        string `json:"reason,omitempty"`
}

// Validate ensures participant_id is set.
func (r RevokeParticipantRequest) Validate() error {
	if strings.TrimSpace(r.ParticipantID) == "" {
		return errors.New("participant_id is required")
	}
	return nil
}

// SignalType identifies signaling WebSocket envelope message kinds.
type SignalType string

const (
	SignalSDPOffer         SignalType = "sdp_offer"
	SignalSDPAnswer        SignalType = "sdp_answer"
	SignalICECandidate     SignalType = "ice_candidate"
	SignalPeerJoined       SignalType = "peer_joined"
	SignalPeerLeft         SignalType = "peer_left"
	SignalApprovalUpdate   SignalType = "approval_update"
	SignalPermissionUpdate SignalType = "permission_update"
	SignalChatMessage      SignalType = "chat_message"
	SignalTransferUpdate   SignalType = "transfer_update"
	SignalClipboardEvent   SignalType = "clipboard_event"
	SignalQualityOverride  SignalType = "quality_override"
	SignalAnnotation       SignalType = "annotation"
	SignalError            SignalType = "error"
)

// QualityOverridePayload tells a host screen publisher which encoder rung to
// use. It is sent host -> publisher only, as the result of adaptive ladder
// evaluation, and never grants any authority to the receiver.
type QualityOverridePayload struct {
	Profile     string `json:"profile"`
	BitrateKbps int    `json:"bitrate_kbps"`
	MaxWidth    int    `json:"max_width,omitempty"`
	MaxHeight   int    `json:"max_height,omitempty"`
	TargetFPS   int    `json:"target_fps,omitempty"`
}

// SignalEnvelope wraps WebRTC signaling and presence messages.
type SignalEnvelope struct {
	Version  int             `json:"version"`
	Type     SignalType      `json:"type"`
	RoomID   string          `json:"room_id"`
	SenderID string          `json:"sender_id"`
	TargetID string          `json:"target_id,omitempty"`
	SentAt   time.Time       `json:"sent_at"`
	Payload  json.RawMessage `json:"payload,omitempty"`
}

// Validate verifies required envelope fields.
func (e SignalEnvelope) Validate() error {
	if e.Version != Version {
		return fmt.Errorf("unsupported protocol version %d", e.Version)
	}
	if e.Type == "" {
		return errors.New("signal type is required")
	}
	if strings.TrimSpace(e.RoomID) == "" {
		return errors.New("room_id is required")
	}
	if strings.TrimSpace(e.SenderID) == "" {
		return errors.New("sender_id is required")
	}
	return nil
}

// ErrorResponse is the standard JSON error body returned by HTTP endpoints.
type ErrorResponse struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
}

// EncodeJSON marshals a protocol payload into compact JSON bytes.
func EncodeJSON(v any) ([]byte, error) {
	return json.Marshal(v)
}

// DecodeJSON accepts exactly one JSON value and rejects unknown fields.
func DecodeJSON(data []byte, target any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return err
	}
	if len(bytes.Trim(data[dec.InputOffset():], " \t\r\n")) != 0 {
		return errors.New("unexpected trailing data after JSON value")
	}
	return nil
}
