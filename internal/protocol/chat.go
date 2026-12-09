package protocol

import (
	"errors"
	"strings"
	"time"
)

// ChatMessage represents a single real-time room chat message.
type ChatMessage struct {
	MessageID  string    `json:"message_id"`
	RoomID     string    `json:"room_id"`
	SenderID   string    `json:"sender_id"`
	SenderName string    `json:"sender_name"`
	Body       string    `json:"body"`
	SentAt     time.Time `json:"sent_at"`
}

// Validate checks that a ChatMessage has non-empty identifiers and body.
func (m ChatMessage) Validate() error {
	if strings.TrimSpace(m.MessageID) == "" {
		return errors.New("message_id is required")
	}
	if strings.TrimSpace(m.RoomID) == "" {
		return errors.New("room_id is required")
	}
	if strings.TrimSpace(m.SenderID) == "" {
		return errors.New("sender_id is required")
	}
	if strings.TrimSpace(m.Body) == "" {
		return errors.New("body must not be empty")
	}
	if len(m.Body) > 4096 {
		return errors.New("body exceeds 4096 byte limit")
	}
	return nil
}
