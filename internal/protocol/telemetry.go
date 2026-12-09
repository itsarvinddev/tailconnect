package protocol

// TelemetryEvent mirrors the exact zero-PII JSON event schema emitted by
// internal/telemetry and accepted by services/stats-worker (POST /v1/event).
type TelemetryEvent struct {
	SchemaVersion      int    `json:"schema_version"`
	Type               string `json:"type"`
	InstallHash        string `json:"install_hash"`
	OS                 string `json:"os"`
	Arch               string `json:"arch"`
	AppVersion         string `json:"app_version"`
	Day                string `json:"day"`
	Mode               string `json:"mode,omitempty"`
	Connection         string `json:"connection,omitempty"`
	ParticipantsBucket string `json:"participants_bucket,omitempty"`
	DurationBucket     string `json:"duration_bucket,omitempty"`
}

// TelemetryStatus is returned by GET/PATCH /api/settings/telemetry.
type TelemetryStatus struct {
	Enabled            bool           `json:"enabled"`
	LockedByEnv        bool           `json:"locked_by_env"`
	LockReason         string         `json:"lock_reason,omitempty"`
	Backend            string         `json:"backend"`
	Endpoint           string         `json:"endpoint,omitempty"`
	InstallHashPreview string         `json:"install_hash_preview"`
	CurrentMonth       string         `json:"current_month"`
	LastHeartbeatDay   string         `json:"last_heartbeat_day,omitempty"`
	SampleHeartbeat    TelemetryEvent `json:"sample_heartbeat"`
	SampleSessionEnd   TelemetryEvent `json:"sample_session_end"`
}

// UpdateTelemetryRequest is sent to PATCH /api/settings/telemetry.
type UpdateTelemetryRequest struct {
	Enabled bool `json:"enabled"`
}
