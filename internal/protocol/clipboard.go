package protocol

import (
	"errors"
	"strings"
	"time"
)

// ClipboardEvent carries a synchronized clipboard payload over the clipboard DataChannel.
type ClipboardEvent struct {
	// AuthorizedRecipients is the immutable control-pair audience at copy time.
	// It never leaves the server or comes from a remote clipboard payload.
	AuthorizedRecipients []string  `json:"-"`
	RoomID               string    `json:"room_id,omitempty"`
	EventID              string    `json:"event_id"`
	OriginPeerID         string    `json:"origin_peer_id"`
	MIMEType             string    `json:"mime_type"`
	ContentBase64        string    `json:"content_base64"`
	ByteSize             int64     `json:"byte_size"`
	SHA256               string    `json:"sha256"`
	Sensitive            bool      `json:"sensitive"`
	SentAt               time.Time `json:"sent_at"`
}

// Validate checks basic structural invariants for a ClipboardEvent.
func (e ClipboardEvent) Validate() error {
	if strings.TrimSpace(e.EventID) == "" {
		return errors.New("event_id is required")
	}
	if strings.TrimSpace(e.MIMEType) == "" {
		return errors.New("mime_type is required")
	}
	if e.ByteSize < 0 {
		return errors.New("byte_size must be non-negative")
	}
	if len(e.SHA256) != 64 {
		return errors.New("sha256 must be a 64-character hex digest")
	}
	return nil
}
