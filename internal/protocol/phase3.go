package protocol

import "time"

type CreateTransferRequest struct {
	RoomID         string `json:"room_id,omitempty"`
	SenderPeerID   string `json:"sender_peer_id,omitempty"`
	SenderName     string `json:"sender_name,omitempty"`
	FileName       string `json:"file_name"`
	SizeBytes      int64  `json:"size_bytes"`
	MIMEType       string `json:"mime_type,omitempty"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`

	Destination string `json:"destination,omitempty"`

	RelativePath string `json:"relative_path,omitempty"`
}

const TransferOriginClipboard = "clipboard"

type TransferRecord struct {
	ID               string    `json:"id"`
	RoomID           string    `json:"room_id,omitempty"`
	SenderPeerID     string    `json:"sender_peer_id"`
	SenderName       string    `json:"sender_name,omitempty"`
	SafeFileName     string    `json:"safe_file_name"`
	SizeBytes        int64     `json:"size_bytes"`
	MIMEType         string    `json:"mime_type"`
	ExpectedSHA256   string    `json:"expected_sha256,omitempty"`
	ComputedSHA256   string    `json:"computed_sha256,omitempty"`
	BytesTransferred int64     `json:"bytes_transferred"`
	Status           string    `json:"status"`
	Destination      string    `json:"destination,omitempty"`
	RelativePath     string    `json:"relative_path,omitempty"`
	DeliveredPath    string    `json:"delivered_path,omitempty"`
	DeliveryError    string    `json:"delivery_error,omitempty"`
	Origin           string    `json:"origin,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type TransferDestinationsResponse struct {
	Destinations []string `json:"destinations"`
}

type WindowProbeRequest struct {
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	DisplayID string  `json:"display_id,omitempty"`
}

type WindowProbeResponse struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
}

type WindowDropRequest struct {
	TransferIDs []string `json:"transfer_ids"`
	X           float64  `json:"x"`
	Y           float64  `json:"y"`
	DisplayID   string   `json:"display_id,omitempty"`
}

type WindowDropResponse struct {
	Pasted int `json:"pasted"`
}

type ListTransfersResponse struct {
	Transfers []TransferRecord `json:"transfers"`
}

type ClipboardSyncRequest struct {
	RoomID        string `json:"room_id,omitempty"`
	OriginPeerID  string `json:"origin_peer_id,omitempty"`
	MIMEType      string `json:"mime_type,omitempty"`
	ContentBase64 string `json:"content_base64"`
	Sensitive     bool   `json:"sensitive,omitempty"`
}

type ClipboardSyncResponse struct {
	Applied bool   `json:"applied"`
	SHA256  string `json:"sha256,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

type ClipboardStatusResponse struct {
	LastSHA256       string           `json:"last_sha256,omitempty"`
	RecentEvents     []ClipboardEvent `json:"recent_events"`
	SuppressedLoops  uint64           `json:"suppressed_loops"`
	BlockedSensitive uint64           `json:"blocked_sensitive"`
}

type SendChatRequest struct {
	SenderID   string `json:"sender_id,omitempty"`
	SenderName string `json:"sender_name,omitempty"`
	Body       string `json:"body"`
}

type RoomChatResponse struct {
	RoomID   string        `json:"room_id"`
	Messages []ChatMessage `json:"messages"`
}

type MeetParticipant struct {
	ID           string `json:"id"`
	DisplayName  string `json:"display_name"`
	Role         string `json:"role"`
	TailnetLogin string `json:"tailnet_login,omitempty"`
	MicOn        bool   `json:"mic_on"`
	CamOn        bool   `json:"cam_on"`
}

type MeetStatusResponse struct {
	RoomID           string            `json:"room_id"`
	PeerCount        int               `json:"peer_count"`
	MaxPeers         int               `json:"max_peers"`
	ActiveTrackCount int               `json:"active_track_count"`
	ForwardedPackets uint64            `json:"forwarded_packets"`
	PeerIDs          []string          `json:"peer_ids"`
	Participants     []MeetParticipant `json:"participants,omitempty"`
}

type ReadinessCheck struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Ready    bool   `json:"ready"`
	Required bool   `json:"required"`
	Detail   string `json:"detail"`
	Guidance string `json:"guidance,omitempty"`
}

type SystemReadinessResponse struct {
	HostOS      string           `json:"host_os"`
	PanicHotkey string           `json:"panic_hotkey"`
	AllReady    bool             `json:"all_ready"`
	Checks      []ReadinessCheck `json:"checks"`
}

type AudioModelPackStatus struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Version         string            `json:"version"`
	License         string            `json:"license"`
	Installed       bool              `json:"installed"`
	Installing      bool              `json:"installing"`
	DownloadedBytes int64             `json:"downloaded_bytes"`
	TotalBytes      int64             `json:"total_bytes"`
	AssetURLs       map[string]string `json:"asset_urls,omitempty"`
	Error           string            `json:"error,omitempty"`
}
