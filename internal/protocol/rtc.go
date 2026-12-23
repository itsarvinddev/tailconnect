package protocol

import (
	"errors"
	"math"
	"strings"
	"time"
)

type PeerQualityStats struct {
	CameraAudience  string  `json:"camera_audience,omitempty"`
	PeerID          string  `json:"peer_id"`
	ICEState        string  `json:"ice_state,omitempty"`
	CandidateType   string  `json:"candidate_type,omitempty"`
	RTTMillis       float64 `json:"rtt_ms"`
	PacketLossRatio float64 `json:"packet_loss_ratio"`
	BitrateKbps     int     `json:"bitrate_kbps"`
	RelayedViaDERP  bool    `json:"relayed_via_derp"`
	QualityProfile  string  `json:"quality_profile,omitempty"`
	TargetFPS       int     `json:"target_fps,omitempty"`
	ActiveCodec     string  `json:"active_codec,omitempty"`
	ActiveHDR       bool    `json:"active_hdr,omitempty"`
	OpenChannels    int     `json:"open_channels,omitempty"`

	QualityOverride string `json:"quality_override,omitempty"`
	QualityBounded  bool   `json:"quality_bounded,omitempty"`
}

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

type UpdatePermissionRequest struct {
	ParticipantID string `json:"participant_id"`
	GrantInput    bool   `json:"grant_input"`
}

func (r UpdatePermissionRequest) Validate() error {
	if strings.TrimSpace(r.ParticipantID) == "" {
		return errors.New("participant_id is required")
	}
	return nil
}

type PanicRevokeResponse struct {
	PanicCount   uint64 `json:"panic_count"`
	RevokedPeers int    `json:"revoked_peers"`
}

type AnnotationKind string

const (
	AnnotationLaser       AnnotationKind = "laser"
	AnnotationStrokeStart AnnotationKind = "stroke_start"
	AnnotationStrokePoint AnnotationKind = "stroke_point"
	AnnotationStrokeEnd   AnnotationKind = "stroke_end"
	AnnotationUndo        AnnotationKind = "undo"
	AnnotationClear       AnnotationKind = "clear"
)

type AnnotationEvent struct {
	Kind      AnnotationKind `json:"kind"`
	StrokeID  string         `json:"stroke_id,omitempty"`
	ActorID   string         `json:"actor_id,omitempty"`
	ActorName string         `json:"actor_name,omitempty"`
	Color     string         `json:"color,omitempty"`
	X         float64        `json:"x,omitempty"`
	Y         float64        `json:"y,omitempty"`
	SentAt    time.Time      `json:"sent_at,omitempty"`
}

func (a AnnotationEvent) Validate() error {
	switch a.Kind {
	case AnnotationLaser, AnnotationStrokeStart, AnnotationStrokePoint, AnnotationStrokeEnd:
		if math.IsNaN(a.X) || math.IsInf(a.X, 0) || math.IsNaN(a.Y) || math.IsInf(a.Y, 0) {
			return errors.New("annotation coordinates must be finite")
		}
		if a.X < 0 || a.X > 1 || a.Y < 0 || a.Y > 1 {
			return errors.New("annotation coordinates must be normalized in [0, 1]")
		}
		if (a.Kind == AnnotationStrokeStart || a.Kind == AnnotationStrokePoint || a.Kind == AnnotationStrokeEnd) &&
			strings.TrimSpace(a.StrokeID) == "" {
			return errors.New("stroke_id is required for stroke annotations")
		}
	case AnnotationUndo, AnnotationClear:

	default:
		return errors.New("unsupported annotation kind")
	}
	if len(a.StrokeID) > 64 {
		return errors.New("stroke_id exceeds 64 bytes")
	}
	if a.Color != "" && !isValidHexColor(a.Color) {
		return errors.New("color must be a 6-digit hex code (#RRGGBB)")
	}
	return nil
}

func isValidHexColor(c string) bool {
	if len(c) != 7 || c[0] != '#' {
		return false
	}
	for i := 1; i < 7; i++ {
		ch := c[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
			return false
		}
	}
	return true
}

type RemoteCursorEvent struct {
	ActorID   string    `json:"actor_id"`
	ActorName string    `json:"actor_name,omitempty"`
	Color     string    `json:"color,omitempty"`
	X         float64   `json:"x"`
	Y         float64   `json:"y"`
	Clicking  bool      `json:"clicking,omitempty"`
	DualMode  bool      `json:"dual_mode,omitempty"`
	Visible   bool      `json:"visible"`
	SentAt    time.Time `json:"sent_at,omitempty"`
}

var CursorShapeNames = []string{
	"default", "text", "pointer", "grab", "grabbing", "crosshair", "not-allowed",
	"ew-resize", "ns-resize", "nesw-resize", "nwse-resize", "col-resize", "row-resize",
	"move", "wait", "progress", "help", "context-menu", "copy", "alias", "zoom-in", "zoom-out",
}

var cursorShapeNameSet = func() map[string]struct{} {
	set := make(map[string]struct{}, len(CursorShapeNames))
	for _, name := range CursorShapeNames {
		set[name] = struct{}{}
	}
	return set
}()

func NormalizeCursorShape(name string) string {
	if _, ok := cursorShapeNameSet[name]; ok {
		return name
	}
	return "default"
}

type CursorShapeEvent struct {
	Shape    string `json:"shape"`
	ImagePNG string `json:"image_png,omitempty"`
	HotspotX int    `json:"hotspot_x,omitempty"`
	HotspotY int    `json:"hotspot_y,omitempty"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
}

type RoomShareControlState struct {
	ActiveSharerID         string              `json:"active_sharer_id,omitempty"`
	ActiveSharerName       string              `json:"active_sharer_name,omitempty"`
	ActiveSharerCanControl bool                `json:"active_sharer_can_control,omitempty"`
	RequirePIN             bool                `json:"require_pin"`
	DirectRemote           bool                `json:"direct_remote,omitempty"`
	ControlGrants          map[string][]string `json:"control_grants,omitempty"`
	Members                []MeetParticipant   `json:"members,omitempty"`

	SecureAttention bool `json:"secure_attention,omitempty"`
}

type FastPathOffer struct {
	Enabled      bool   `json:"enabled"`
	Transport    string `json:"transport,omitempty"`
	UDPPort      int    `json:"udp_port,omitempty"`
	SessionToken uint64 `json:"session_token,omitempty"`
	FECEnabled   bool   `json:"fec_enabled,omitempty"`
}

type FastStreamSessionResponse struct {
	Enabled        bool   `json:"enabled"`
	Transport      string `json:"transport"`
	UDPPort        int    `json:"udp_port,omitempty"`
	TailcatUDPPort int    `json:"tailcat_udp_port,omitempty"`
	SessionToken   uint64 `json:"session_token"`
	AEADKey        string `json:"aead_key,omitempty"`
	FECEnabled     bool   `json:"fec_enabled"`
}

type StreamPreferences struct {
	NativeResolution        *bool          `json:"native_resolution,omitempty"`
	PreferredCodec          string         `json:"preferred_codec,omitempty"`
	HDR                     *bool          `json:"hdr,omitempty"`
	Chroma444               *bool          `json:"chroma_444,omitempty"`
	ViewerSupportsHEVC      *bool          `json:"viewer_supports_hevc,omitempty"`
	ViewerSupportsHDR       *bool          `json:"viewer_supports_hdr,omitempty"`
	ViewerSupportsAV1       *bool          `json:"viewer_supports_av1,omitempty"`
	ViewerSupportsChroma444 *bool          `json:"viewer_supports_chroma_444,omitempty"`
	ActiveCodec             string         `json:"active_codec,omitempty"`
	ActiveHDR               *bool          `json:"active_hdr,omitempty"`
	HostSupportsHEVC        *bool          `json:"host_supports_hevc,omitempty"`
	HostSupportsHDR         *bool          `json:"host_supports_hdr,omitempty"`
	HostSupportsAV1         *bool          `json:"host_supports_av1,omitempty"`
	HostSupportsChroma444   *bool          `json:"host_supports_chroma_444,omitempty"`
	FastPath                *FastPathOffer `json:"fast_path,omitempty"`

	ViewerRefreshHz int `json:"viewer_refresh_hz,omitempty"`

	LowLatencyPlayout *bool `json:"low_latency_playout,omitempty"`
}

type DisplayMatchRequest struct {
	Width  int     `json:"width"`
	Height int     `json:"height"`
	Scale  float64 `json:"scale"`
}

type DisplayMatchResult struct {
	Status           string  `json:"status"`
	Width            int     `json:"width,omitempty"`
	Height           int     `json:"height,omitempty"`
	Scale            float64 `json:"scale,omitempty"`
	RefreshHz        float64 `json:"refresh_hz,omitempty"`
	CanCreateVirtual bool    `json:"can_create_virtual,omitempty"`
	Restorable       bool    `json:"restorable,omitempty"`
	Message          string  `json:"message,omitempty"`
}

type LatencyProbe struct {
	ClientSentMs float64 `json:"client_sent_ms"`

	After uint64 `json:"after,omitempty"`

	HostMs float64 `json:"host_ms,omitempty"`

	Native bool `json:"native,omitempty"`

	Next uint64 `json:"next,omitempty"`

	RTP      []uint32 `json:"rtp,omitempty"`
	AgeUs    []int64  `json:"age_us,omitempty"`
	SendUs   []int64  `json:"send_us,omitempty"`
	EncodeUs []int64  `json:"encode_us,omitempty"`
	Bytes    []int    `json:"bytes,omitempty"`
	Key      []bool   `json:"key,omitempty"`
}

const ControlKeyframeRequest = "keyframe_request"

type ControlMessage struct {
	Kind             string                 `json:"kind"`
	InputGranted     *bool                  `json:"input_granted,omitempty"`
	Reason           string                 `json:"reason,omitempty"`
	QualityOverride  string                 `json:"quality_override,omitempty"`
	DisplayID        string                 `json:"display_id,omitempty"`
	TargetID         string                 `json:"target_id,omitempty"`
	SenderID         string                 `json:"sender_id,omitempty"`
	SenderName       string                 `json:"sender_name,omitempty"`
	ControllerID     string                 `json:"controller_id,omitempty"`
	Sharing          *bool                  `json:"sharing,omitempty"`
	CanRemoteControl *bool                  `json:"can_remote_control,omitempty"`
	MicOn            *bool                  `json:"mic_on,omitempty"`
	CamOn            *bool                  `json:"cam_on,omitempty"`
	ShowCursor       *bool                  `json:"show_cursor,omitempty"`
	StreamPrefs      *StreamPreferences     `json:"stream_prefs,omitempty"`
	RoomState        *RoomShareControlState `json:"room_state,omitempty"`
	Input            *InputEvent            `json:"input,omitempty"`
	Stats            *PeerQualityStats      `json:"stats,omitempty"`
	Annotation       *AnnotationEvent       `json:"annotation,omitempty"`
	Cursor           *RemoteCursorEvent     `json:"cursor,omitempty"`
	CursorShape      *CursorShapeEvent      `json:"cursor_shape,omitempty"`
	DisplayMatch     *DisplayMatchRequest   `json:"display_match,omitempty"`
	DisplayResult    *DisplayMatchResult    `json:"display_match_result,omitempty"`
	Latency          *LatencyProbe          `json:"latency,omitempty"`
	SentAt           time.Time              `json:"sent_at,omitempty"`
}

type ICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

type ICEServersResponse struct {
	ICEServers []ICEServer `json:"ice_servers"`
}
