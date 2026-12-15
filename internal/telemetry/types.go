// Package telemetry implements privacy-first, opt-out proof-of-work telemetry
// for TailConnect. It never collects PII (no IPs, emails, tailnet names,
// hostnames, tokens, clipboard data, or filenames), rotates install hashes
// monthly via SHA-256(seed + ":" + YYYY-MM), throttles heartbeats locally to at
// most once per UTC day, honors DO_NOT_TRACK=1 and TAILASSIST_NO_TELEMETRY=1
// unconditionally, and never blocks application startup or shutdown.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// SchemaVersion is the wire schema version sent to the stats collector.
const SchemaVersion = 1

// DefaultWorkerEndpoint is the primary self-hosted Cloudflare Worker collector URL.
const DefaultWorkerEndpoint = "https://stats.tailassist.dev/v1/event"

// DefaultPostHogHost is the default PostHog ingestion host when PostHog mode is enabled.
const DefaultPostHogHost = "https://us.i.posthog.com"

// DefaultTimeout bounds outbound telemetry requests so offline networks fail fast.
const DefaultTimeout = 3 * time.Second

// EventType identifies the two supported anonymous telemetry events.
type EventType string

const (
	EventHeartbeat  EventType = "heartbeat"
	EventSessionEnd EventType = "session_end"
)

// SessionMode categorizes a completed session without identifying participants or rooms.
type SessionMode string

const (
	SessionModeOwnDevice SessionMode = "own_device"
	SessionModeMeetGuest SessionMode = "meet_guest"
	SessionModeGroupMeet SessionMode = "group_meet"
)

// ConnectionType records the transport path used for a completed session.
type ConnectionType string

const (
	ConnectionP2PDirect      ConnectionType = "p2p_direct"
	ConnectionDERPRelay      ConnectionType = "derp_relay"
	ConnectionFunnelFallback ConnectionType = "funnel_fallback"
)

// ParticipantsBucket coarsely groups session participant counts.
type ParticipantsBucket string

const (
	Participants2     ParticipantsBucket = "2"
	Participants3To4  ParticipantsBucket = "3_4"
	Participants5To6  ParticipantsBucket = "5_6"
	Participants7Plus ParticipantsBucket = "7_plus"
)

// DurationBucket coarsely groups session durations without exact timestamps.
type DurationBucket string

const (
	DurationLt5m    DurationBucket = "lt_5m"
	Duration5mTo30m DurationBucket = "5m_30m"
	Duration30mTo2h DurationBucket = "30m_2h"
	DurationGt2h    DurationBucket = "gt_2h"
)

var (
	hex64Pattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	versionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]{0,31}$`)
)

// Event is the exact JSON payload emitted to a Reporter. Every field is
// strictly validated against closed enums or sanitized formats to prevent PII.
type Event struct {
	SchemaVersion      int                `json:"schema_version"`
	Type               EventType          `json:"type"`
	InstallHash        string             `json:"install_hash"`
	OS                 string             `json:"os"`
	Arch               string             `json:"arch"`
	AppVersion         string             `json:"app_version"`
	Day                string             `json:"day"`
	Mode               SessionMode        `json:"mode,omitempty"`
	Connection         ConnectionType     `json:"connection,omitempty"`
	ParticipantsBucket ParticipantsBucket `json:"participants_bucket,omitempty"`
	DurationBucket     DurationBucket     `json:"duration_bucket,omitempty"`
}

// SessionSummary describes a completed session before coarse bucketing.
type SessionSummary struct {
	Mode         SessionMode
	Connection   ConnectionType
	Participants int
	Duration     time.Duration
}

// Status snapshots the current telemetry settings, opt-out locks, and exact
// sample payloads for user transparency in the Settings UI.
type Status struct {
	Enabled            bool   `json:"enabled"`
	LockedByEnv        bool   `json:"locked_by_env"`
	LockReason         string `json:"lock_reason,omitempty"`
	Backend            string `json:"backend"`
	Endpoint           string `json:"endpoint,omitempty"`
	InstallHashPreview string `json:"install_hash_preview"`
	CurrentMonth       string `json:"current_month"`
	LastHeartbeatDay   string `json:"last_heartbeat_day,omitempty"`
	SampleHeartbeat    Event  `json:"sample_heartbeat"`
	SampleSessionEnd   Event  `json:"sample_session_end"`
}

// Reporter delivers validated anonymous events to a backend collector.
type Reporter interface {
	Name() string
	Endpoint() string
	Report(ctx context.Context, ev Event) error
	Close() error
}

// Validate enforces strict zero-PII schema rules on an Event.
func (e Event) Validate() error {
	if e.SchemaVersion != SchemaVersion {
		return fmt.Errorf("unsupported telemetry schema_version %d", e.SchemaVersion)
	}
	if !hex64Pattern.MatchString(e.InstallHash) {
		return errors.New("install_hash must be a 64-character lowercase hex SHA-256 digest")
	}
	switch e.OS {
	case "darwin", "windows", "linux":
	default:
		return fmt.Errorf("unsupported telemetry os %q", e.OS)
	}
	switch e.Arch {
	case "amd64", "arm64", "386", "arm":
	default:
		return fmt.Errorf("unsupported telemetry arch %q", e.Arch)
	}
	if !versionPattern.MatchString(e.AppVersion) {
		return fmt.Errorf("invalid telemetry app_version %q", e.AppVersion)
	}
	if _, err := time.Parse("2006-01-02", e.Day); err != nil {
		return fmt.Errorf("invalid telemetry day %q: %w", e.Day, err)
	}

	switch e.Type {
	case EventHeartbeat:
		if e.Mode != "" || e.Connection != "" || e.ParticipantsBucket != "" || e.DurationBucket != "" {
			return errors.New("heartbeat event must not contain session fields")
		}
		return nil
	case EventSessionEnd:
		switch e.Mode {
		case SessionModeOwnDevice, SessionModeMeetGuest, SessionModeGroupMeet:
		default:
			return fmt.Errorf("invalid session mode %q", e.Mode)
		}
		switch e.Connection {
		case ConnectionP2PDirect, ConnectionDERPRelay, ConnectionFunnelFallback:
		default:
			return fmt.Errorf("invalid connection type %q", e.Connection)
		}
		switch e.ParticipantsBucket {
		case Participants2, Participants3To4, Participants5To6, Participants7Plus:
		default:
			return fmt.Errorf("invalid participants_bucket %q", e.ParticipantsBucket)
		}
		switch e.DurationBucket {
		case DurationLt5m, Duration5mTo30m, Duration30mTo2h, DurationGt2h:
		default:
			return fmt.Errorf("invalid duration_bucket %q", e.DurationBucket)
		}
		return nil
	default:
		return fmt.Errorf("unsupported telemetry event type %q", e.Type)
	}
}

// BucketParticipants converts an exact participant count into a coarse bucket.
func BucketParticipants(count int) ParticipantsBucket {
	switch {
	case count <= 2:
		return Participants2
	case count <= 4:
		return Participants3To4
	case count <= 6:
		return Participants5To6
	default:
		return Participants7Plus
	}
}

// BucketDuration converts an exact duration into a coarse bucket.
func BucketDuration(d time.Duration) DurationBucket {
	switch {
	case d < 5*time.Minute:
		return DurationLt5m
	case d < 30*time.Minute:
		return Duration5mTo30m
	case d < 2*time.Hour:
		return Duration30mTo2h
	default:
		return DurationGt2h
	}
}

// NormalizeOS maps Go runtime.GOOS values to the strict OS enum.
func NormalizeOS(goos string) string {
	switch strings.ToLower(strings.TrimSpace(goos)) {
	case "darwin":
		return "darwin"
	case "windows":
		return "windows"
	default:
		return "linux"
	}
}

// NormalizeArch maps Go runtime.GOARCH values to the strict Arch enum.
func NormalizeArch(goarch string) string {
	switch strings.ToLower(strings.TrimSpace(goarch)) {
	case "amd64":
		return "amd64"
	case "arm64":
		return "arm64"
	case "386":
		return "386"
	case "arm":
		return "arm"
	default:
		return "amd64"
	}
}

// SanitizeVersion strips leading "v" and ensures app_version matches the strict allowlist.
func SanitizeVersion(raw string) string {
	v := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if versionPattern.MatchString(v) {
		return v
	}
	return "0.0.0-dev"
}
