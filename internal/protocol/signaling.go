package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const Version = 1

type RoomMode string

const (
	RoomModePrivateTailnet RoomMode = "private_tailnet"
	RoomModeGuestFunnel    RoomMode = "guest_funnel"
	RoomModeDirectNetwork  RoomMode = "direct_network"
	RoomModeTailcat        RoomMode = "tailcat"
)

type ParticipantRole string

const (
	RoleHost  ParticipantRole = "host"
	RolePeer  ParticipantRole = "peer"
	RoleGuest ParticipantRole = "guest"
)

type ApprovalState string

const (
	ApprovalPending  ApprovalState = "pending_approval"
	ApprovalApproved ApprovalState = "approved"
	ApprovalRevoked  ApprovalState = "revoked"
)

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

	LAN       []LANInterface `json:"lan,omitempty"`
	Timestamp time.Time      `json:"timestamp"`
}

type LANInterface struct {
	Name      string `json:"interface"`
	IP        string `json:"ip"`
	Broadcast string `json:"broadcast"`
	Subnet    string `json:"subnet"`
	MAC       string `json:"mac,omitempty"`
}

type CreateRoomRequest struct {
	Title           string   `json:"title"`
	Mode            RoomMode `json:"mode,omitempty"`
	TTLMinutes      int      `json:"ttl_minutes,omitempty"`
	RequirePIN      *bool    `json:"require_pin,omitempty"`
	HostDisplayName string   `json:"host_display_name,omitempty"`
	DirectRemote    bool     `json:"direct_remote,omitempty"`
}

type UpdateRoomSettingsRequest struct {
	RequirePIN *bool `json:"require_pin,omitempty"`
}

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

func (r CreateRoomRequest) Validate() error {
	if r.Mode != "" && r.Mode != RoomModePrivateTailnet && r.Mode != RoomModeGuestFunnel && r.Mode != RoomModeDirectNetwork && r.Mode != RoomModeTailcat {
		return fmt.Errorf("invalid room mode %q", r.Mode)
	}
	if r.TTLMinutes < 0 || r.TTLMinutes > 24*60 {
		return errors.New("ttl_minutes must be between 0 and 1440")
	}
	return nil
}

type CreateRoomResponse struct {
	Room Room `json:"room"`
}

type ListRoomsResponse struct {
	Rooms []Room `json:"rooms"`
}

type JoinRoomRequest struct {
	Token       string          `json:"token"`
	PIN         string          `json:"pin"`
	DisplayName string          `json:"display_name"`
	Role        ParticipantRole `json:"role,omitempty"`
}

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

type JoinRoomResponse struct {
	SessionToken string      `json:"session_token,omitempty"`
	RoomID       string      `json:"room_id"`
	Token        string      `json:"token,omitempty"`
	PIN          string      `json:"pin,omitempty"`
	DirectRemote bool        `json:"direct_remote,omitempty"`
	Participant  Participant `json:"participant"`
}

type JoinByPINRequest struct {
	PIN         string          `json:"pin"`
	DisplayName string          `json:"display_name"`
	Role        ParticipantRole `json:"role,omitempty"`
}

type DirectConnectRequest struct {
	DisplayName  string `json:"display_name"`
	DirectRemote bool   `json:"direct_remote,omitempty"`
}

type ApproveParticipantRequest struct {
	ParticipantID string `json:"participant_id"`
	GrantInput    bool   `json:"grant_input,omitempty"`
}

func (r ApproveParticipantRequest) Validate() error {
	if strings.TrimSpace(r.ParticipantID) == "" {
		return errors.New("participant_id is required")
	}
	return nil
}

type RevokeParticipantRequest struct {
	ParticipantID string `json:"participant_id"`
	Reason        string `json:"reason,omitempty"`
}

func (r RevokeParticipantRequest) Validate() error {
	if strings.TrimSpace(r.ParticipantID) == "" {
		return errors.New("participant_id is required")
	}
	return nil
}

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

type QualityOverridePayload struct {
	Profile     string `json:"profile"`
	BitrateKbps int    `json:"bitrate_kbps"`
	MaxWidth    int    `json:"max_width,omitempty"`
	MaxHeight   int    `json:"max_height,omitempty"`
	TargetFPS   int    `json:"target_fps,omitempty"`
}

type SignalEnvelope struct {
	Version  int             `json:"version"`
	Type     SignalType      `json:"type"`
	RoomID   string          `json:"room_id"`
	SenderID string          `json:"sender_id"`
	TargetID string          `json:"target_id,omitempty"`
	SentAt   time.Time       `json:"sent_at"`
	Payload  json.RawMessage `json:"payload,omitempty"`
}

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

type ErrorResponse struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
}

func EncodeJSON(v any) ([]byte, error) {
	return json.Marshal(v)
}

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
