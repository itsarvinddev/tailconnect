package protocol

// DisplayInfo describes a capturable host display.
type DisplayInfo struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	X       int     `json:"x"`
	Y       int     `json:"y"`
	Width   int     `json:"width"`
	Height  int     `json:"height"`
	Scale   float64 `json:"scale"`
	Primary bool    `json:"primary"`
}

// AudioExclusionPlan describes how TailConnect excludes its own Meet playback
// from desktop audio capture on the current OS.
type AudioExclusionPlan struct {
	Mode            string   `json:"mode"`
	ExcludedPIDs    []int    `json:"excluded_pids"`
	ExcludedNodeIDs []string `json:"excluded_node_ids,omitempty"`
	ExcludedBundles []string `json:"excluded_bundles,omitempty"`
}

// CaptureStatusResponse is returned by GET /api/capture/status and POST /api/capture/start|stop.
type CaptureStatusResponse struct {
	TargetFPS          int                `json:"target_fps,omitempty"`
	BitrateKbps        int                `json:"bitrate_kbps,omitempty"`
	RoomID             string             `json:"room_id,omitempty"`
	Backend            string             `json:"backend"`
	DisplayServer      string             `json:"display_server"`
	HardwareEncoders   []string           `json:"hardware_encoders"`
	AudioBackend       string             `json:"audio_backend,omitempty"`
	AudioReady         bool               `json:"audio_ready"`
	AudioExclusionMode string             `json:"audio_exclusion_mode"`
	ExcludedPID        int                `json:"excluded_pid"`
	CaptureReady       bool               `json:"capture_ready"`
	Recovering         bool               `json:"recovering,omitempty"`
	Streaming          bool               `json:"streaming"`
	ActiveDisplayID    string             `json:"active_display_id,omitempty"`
	ActiveCodec        string             `json:"active_codec,omitempty"`
	ActiveHDR          bool               `json:"active_hdr,omitempty"`
	HEVCSupported      bool               `json:"hevc_supported,omitempty"`
	HDRSupported       bool               `json:"hdr_supported,omitempty"`
	AV1Supported       bool               `json:"av1_supported,omitempty"`
	Chroma444Supported bool               `json:"chroma_444_supported,omitempty"`
	FramesSent         uint64             `json:"frames_sent"`
	PermissionsHint    string             `json:"permissions_hint,omitempty"`
	CursorShape        string             `json:"cursor_shape"`
	Displays           []DisplayInfo      `json:"displays"`
	AudioExclusion     AudioExclusionPlan `json:"audio_exclusion"`
}

// StartCaptureRequest is sent to POST /api/capture/start.
type StartCaptureRequest struct {
	RoomID           string `json:"room_id,omitempty"`
	DisplayID        string `json:"display_id,omitempty"`
	TargetFPS        int    `json:"target_fps,omitempty"`
	MaxWidth         int    `json:"max_width,omitempty"`
	MaxHeight        int    `json:"max_height,omitempty"`
	Codec            string `json:"codec,omitempty"`
	HDR              bool   `json:"hdr,omitempty"`
	Chroma444        bool   `json:"chroma_444,omitempty"`
	BitrateKbps      int    `json:"bitrate_kbps,omitempty"`
	AudioEnabled     *bool  `json:"audio_enabled,omitempty"`
	ExcludeSelfAudio *bool  `json:"exclude_self_audio,omitempty"`
	AllowTestPattern bool   `json:"allow_test_pattern,omitempty"`
	ResetPortalToken bool   `json:"reset_portal_token,omitempty"`
}
