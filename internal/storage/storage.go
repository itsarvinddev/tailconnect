// Package storage implements TailConnect's local persistence interfaces and
// pure-Go SQLite (modernc.org/sqlite) repository backed by schema.sql for
// peers, sessions, and audit_logs.
package storage

import (
	"context"
	_ "embed"
	"slices"
	"sync"
	"time"
)

//go:embed schema.sql
var schemaSQL string

// SchemaSQL returns the embedded SQLite DDL schema.
func SchemaSQL() string {
	return schemaSQL
}

// PeerRecord stores a known Tailscale or guest peer.
type PeerRecord struct {
	ID                string    `json:"id"`
	NodeStableID      string    `json:"node_stable_id,omitempty"`
	DisplayName       string    `json:"display_name"`
	TailnetLogin      string    `json:"tailnet_login,omitempty"`
	Trusted           bool      `json:"trusted"`
	AllowInputDefault bool      `json:"allow_input_default"`
	LastSeenAt        time.Time `json:"last_seen_at"`
	CreatedAt         time.Time `json:"created_at"`
}

// SessionRecord captures a hosted remote desktop or Meet session summary.
type SessionRecord struct {
	ID               string     `json:"id"`
	RoomID           string     `json:"room_id"`
	Mode             string     `json:"mode"`
	HostName         string     `json:"host_name"`
	StartedAt        time.Time  `json:"started_at"`
	EndedAt          *time.Time `json:"ended_at,omitempty"`
	ParticipantCount int        `json:"participant_count"`
}

// AuditLogRecord captures security-relevant host events (approvals, grants, panics, transfers).
type AuditLogRecord struct {
	ID         int64     `json:"id"`
	SessionID  string    `json:"session_id,omitempty"`
	ActorID    string    `json:"actor_id"`
	Action     string    `json:"action"`
	DetailJSON string    `json:"detail_json"`
	CreatedAt  time.Time `json:"created_at"`
}

// Repository defines storage operations backed by SQLite in production.
type Repository interface {
	UpsertPeer(ctx context.Context, peer PeerRecord) error
	ListPeers(ctx context.Context) ([]PeerRecord, error)
	DeletePeer(ctx context.Context, id string) error
	SaveSession(ctx context.Context, sess SessionRecord) error
	ListSessions(ctx context.Context, limit int) ([]SessionRecord, error)
	AppendAuditLog(ctx context.Context, entry AuditLogRecord) error
	RecentAuditLogs(ctx context.Context, limit int) ([]AuditLogRecord, error)
	Close() error
}

// MemoryRepository is an in-memory Repository used for unit tests and --dev-local.
type MemoryRepository struct {
	mu       sync.RWMutex
	peers    map[string]PeerRecord
	sessions map[string]SessionRecord
	audits   []AuditLogRecord
	nextID   int64
}

// NewMemoryRepository returns an initialized MemoryRepository.
func NewMemoryRepository() *MemoryRepository {
	return &MemoryRepository{
		peers:    make(map[string]PeerRecord),
		sessions: make(map[string]SessionRecord),
	}
}

func (r *MemoryRepository) UpsertPeer(_ context.Context, peer PeerRecord) error {
	r.mu.Lock()
	r.peers[peer.ID] = peer
	r.mu.Unlock()
	return nil
}

func (r *MemoryRepository) ListPeers(_ context.Context) ([]PeerRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]PeerRecord, 0, len(r.peers))
	for _, p := range r.peers {
		out = append(out, p)
	}
	return out, nil
}

func (r *MemoryRepository) DeletePeer(_ context.Context, id string) error {
	r.mu.Lock()
	delete(r.peers, id)
	r.mu.Unlock()
	return nil
}

func (r *MemoryRepository) SaveSession(_ context.Context, sess SessionRecord) error {
	r.mu.Lock()
	r.sessions[sess.ID] = sess
	r.mu.Unlock()
	return nil
}

func (r *MemoryRepository) ListSessions(_ context.Context, limit int) ([]SessionRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]SessionRecord, 0, len(r.sessions))
	for _, s := range r.sessions {
		out = append(out, s)
	}
	// Newest first in O(N log N).
	slices.SortFunc(out, func(a, b SessionRecord) int {
		if a.StartedAt.After(b.StartedAt) {
			return -1
		}
		if b.StartedAt.After(a.StartedAt) {
			return 1
		}
		return 0
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (r *MemoryRepository) AppendAuditLog(_ context.Context, entry AuditLogRecord) error {
	r.mu.Lock()
	r.nextID++
	entry.ID = r.nextID
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}
	r.audits = append(r.audits, entry)
	r.mu.Unlock()
	return nil
}

func (r *MemoryRepository) RecentAuditLogs(_ context.Context, limit int) ([]AuditLogRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if limit <= 0 || limit > len(r.audits) {
		limit = len(r.audits)
	}
	start := len(r.audits) - limit
	out := make([]AuditLogRecord, 0, limit)
	for i := len(r.audits) - 1; i >= start; i-- {
		out = append(out, r.audits[i])
	}
	return out, nil
}

func (r *MemoryRepository) Close() error { return nil }
