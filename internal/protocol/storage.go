package protocol

import "time"

// AuditLogEntry mirrors storage.AuditLogRecord for GET /api/audit.
type AuditLogEntry struct {
	ID         int64     `json:"id"`
	SessionID  string    `json:"session_id,omitempty"`
	ActorID    string    `json:"actor_id"`
	Action     string    `json:"action"`
	DetailJSON string    `json:"detail_json"`
	CreatedAt  time.Time `json:"created_at"`
}

// AuditLogsResponse is returned by GET /api/audit.
type AuditLogsResponse struct {
	Logs []AuditLogEntry `json:"logs"`
}
