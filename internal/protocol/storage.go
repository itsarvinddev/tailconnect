package protocol

import (
	"errors"
	"strings"
	"time"
)

type AuditLogEntry struct {
	ID         int64     `json:"id"`
	SessionID  string    `json:"session_id,omitempty"`
	ActorID    string    `json:"actor_id"`
	Action     string    `json:"action"`
	DetailJSON string    `json:"detail_json"`
	CreatedAt  time.Time `json:"created_at"`
}

type AuditLogsResponse struct {
	Logs []AuditLogEntry `json:"logs"`
}

type PeerTrustEntry struct {
	ID                string    `json:"id"`
	NodeStableID      string    `json:"node_stable_id,omitempty"`
	DisplayName       string    `json:"display_name"`
	TailnetLogin      string    `json:"tailnet_login,omitempty"`
	Trusted           bool      `json:"trusted"`
	AllowInputDefault bool      `json:"allow_input_default"`
	LastSeenAt        time.Time `json:"last_seen_at"`
	CreatedAt         time.Time `json:"created_at"`
}

type ListPeersResponse struct {
	Peers []PeerTrustEntry `json:"peers"`
}

type UpsertTrustedPeerRequest struct {
	DisplayName       string `json:"display_name"`
	TailnetLogin      string `json:"tailnet_login"`
	NodeStableID      string `json:"node_stable_id,omitempty"`
	Trusted           bool   `json:"trusted"`
	AllowInputDefault bool   `json:"allow_input_default"`
}

func (r UpsertTrustedPeerRequest) Validate() error {
	if strings.TrimSpace(r.TailnetLogin) == "" {
		return errors.New("tailnet_login is required to trust a peer")
	}
	if len(r.TailnetLogin) > 160 {
		return errors.New("tailnet_login exceeds maximum length")
	}
	if len(r.DisplayName) > 120 {
		return errors.New("display_name exceeds maximum length")
	}
	return nil
}

type UpdatePeerTrustRequest struct {
	Trusted           *bool `json:"trusted,omitempty"`
	AllowInputDefault *bool `json:"allow_input_default,omitempty"`
}
