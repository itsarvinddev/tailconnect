package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// SQLiteRepository implements Repository using pure-Go modernc.org/sqlite
// with WAL journaling, foreign keys, owner-only (0600) database files, and
// split read/write connection pools for lock-free concurrent WAL reads.
type SQLiteRepository struct {
	db     *sql.DB // serialized writer pool (MaxOpenConns=1 prevents SQLITE_BUSY)
	readDB *sql.DB // concurrent WAL reader pool (shares db for :memory:)
	path   string
}

// OpenSQLite opens (or creates) a SQLite database at path (or ":memory:")
// and applies the embedded schema.sql DDL.
func OpenSQLite(ctx context.Context, path string) (*SQLiteRepository, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("sqlite database path is required")
	}

	isMemory := path == ":memory:" || strings.HasPrefix(path, "file::memory:")
	if !isMemory {
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create sqlite data dir: %w", err)
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}

	// Single connection serializes writes cleanly without SQLITE_BUSY and keeps
	// :memory: databases deterministic across queries.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	pragmas := []string{
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA temp_store = MEMORY;",
	}
	if !isMemory {
		pragmas = append(pragmas, "PRAGMA journal_mode = WAL;", "PRAGMA cache_size = -16000;")
	}
	for _, p := range pragmas {
		if _, err := db.ExecContext(ctx, p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %s: %w", p, err)
		}
	}

	if _, err := db.ExecContext(ctx, SchemaSQL()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply schema.sql: %w", err)
	}

	readDB := db
	if !isMemory {
		_ = os.Chmod(path, 0o600)
		// Open a dedicated read-only pool so WAL readers never serialize behind
		// writer transactions. Embed per-connection PRAGMAs in the URI DSN so
		// every pooled reader connection inherits busy_timeout & query_only.
		readDSN := fmt.Sprintf(
			"file:%s?_pragma=busy_timeout(5000)&_pragma=query_only(ON)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-16000)",
			filepath.ToSlash(path),
		)
		rdb, err := sql.Open("sqlite", readDSN)
		if err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("open sqlite reader pool %s: %w", path, err)
		}
		rdb.SetMaxOpenConns(4)
		rdb.SetMaxIdleConns(4)
		if err := rdb.PingContext(ctx); err != nil {
			_ = rdb.Close()
			_ = db.Close()
			return nil, fmt.Errorf("ping sqlite reader pool: %w", err)
		}
		readDB = rdb
	}

	return &SQLiteRepository{db: db, readDB: readDB, path: path}, nil
}

// UpsertPeer inserts or updates a known Tailscale or guest peer.
func (r *SQLiteRepository) UpsertPeer(ctx context.Context, peer PeerRecord) error {
	if strings.TrimSpace(peer.ID) == "" {
		return errors.New("peer id is required")
	}
	now := time.Now().UTC()
	if peer.CreatedAt.IsZero() {
		peer.CreatedAt = now
	}
	if peer.LastSeenAt.IsZero() {
		peer.LastSeenAt = now
	}

	var stableID sql.NullString
	if s := strings.TrimSpace(peer.NodeStableID); s != "" {
		stableID = sql.NullString{String: s, Valid: true}
	}

	_, err := r.db.ExecContext(ctx, `
		INSERT INTO peers (
			id, node_stable_id, display_name, tailnet_login,
			trusted, allow_input_default, last_seen_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			node_stable_id = COALESCE(excluded.node_stable_id, peers.node_stable_id),
			display_name = excluded.display_name,
			tailnet_login = excluded.tailnet_login,
			trusted = excluded.trusted,
			allow_input_default = excluded.allow_input_default,
			last_seen_at = excluded.last_seen_at
	`,
		peer.ID,
		stableID,
		peer.DisplayName,
		peer.TailnetLogin,
		boolToInt(peer.Trusted),
		boolToInt(peer.AllowInputDefault),
		peer.LastSeenAt.UTC().Format(time.RFC3339Nano),
		peer.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("upsert peer %s: %w", peer.ID, err)
	}
	return nil
}

// ListPeers returns stored peers ordered by most recently seen first.
func (r *SQLiteRepository) ListPeers(ctx context.Context) ([]PeerRecord, error) {
	rows, err := r.readDB.QueryContext(ctx, `
		SELECT id, node_stable_id, display_name, tailnet_login,
		       trusted, allow_input_default, last_seen_at, created_at
		FROM peers
		ORDER BY last_seen_at DESC, id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("list peers: %w", err)
	}
	defer rows.Close()

	out := make([]PeerRecord, 0)
	for rows.Next() {
		var (
			p        PeerRecord
			stableID sql.NullString
			trusted  int
			allowIn  int
			lastSeen string
			created  string
		)
		if err := rows.Scan(
			&p.ID, &stableID, &p.DisplayName, &p.TailnetLogin,
			&trusted, &allowIn, &lastSeen, &created,
		); err != nil {
			return nil, fmt.Errorf("scan peer: %w", err)
		}
		if stableID.Valid {
			p.NodeStableID = stableID.String
		}
		p.Trusted = trusted != 0
		p.AllowInputDefault = allowIn != 0
		p.LastSeenAt = parseTimestamp(lastSeen)
		p.CreatedAt = parseTimestamp(created)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// DeletePeer removes a persisted peer record by ID.
func (r *SQLiteRepository) DeletePeer(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("peer id is required")
	}
	if _, err := r.db.ExecContext(ctx, `DELETE FROM peers WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete peer %s: %w", id, err)
	}
	return nil
}

// SaveSession inserts or updates a hosted remote desktop or Meet session summary.
func (r *SQLiteRepository) SaveSession(ctx context.Context, sess SessionRecord) error {
	if strings.TrimSpace(sess.ID) == "" {
		return errors.New("session id is required")
	}
	if sess.StartedAt.IsZero() {
		sess.StartedAt = time.Now().UTC()
	}

	var endedAt sql.NullString
	if sess.EndedAt != nil && !sess.EndedAt.IsZero() {
		endedAt = sql.NullString{String: sess.EndedAt.UTC().Format(time.RFC3339Nano), Valid: true}
	}

	_, err := r.db.ExecContext(ctx, `
		INSERT INTO sessions (
			id, room_id, mode, host_name, started_at, ended_at, participant_count
		) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			room_id = excluded.room_id,
			mode = excluded.mode,
			host_name = excluded.host_name,
			ended_at = COALESCE(excluded.ended_at, sessions.ended_at),
			participant_count = MAX(sessions.participant_count, excluded.participant_count)
	`,
		sess.ID,
		sess.RoomID,
		sess.Mode,
		sess.HostName,
		sess.StartedAt.UTC().Format(time.RFC3339Nano),
		endedAt,
		sess.ParticipantCount,
	)
	if err != nil {
		return fmt.Errorf("save session %s: %w", sess.ID, err)
	}
	return nil
}

// ListSessions returns recent session summaries ordered newest first.
func (r *SQLiteRepository) ListSessions(ctx context.Context, limit int) ([]SessionRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := r.readDB.QueryContext(ctx, `
		SELECT id, room_id, mode, host_name, started_at, ended_at, participant_count
		FROM sessions
		ORDER BY started_at DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()

	out := make([]SessionRecord, 0)
	for rows.Next() {
		var (
			s       SessionRecord
			started string
			ended   sql.NullString
		)
		if err := rows.Scan(
			&s.ID, &s.RoomID, &s.Mode, &s.HostName,
			&started, &ended, &s.ParticipantCount,
		); err != nil {
			return nil, fmt.Errorf("scan session: %w", err)
		}
		s.StartedAt = parseTimestamp(started)
		if ended.Valid && ended.String != "" {
			t := parseTimestamp(ended.String)
			s.EndedAt = &t
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// AppendAuditLog writes an immutable security audit event to audit_logs.
func (r *SQLiteRepository) AppendAuditLog(ctx context.Context, entry AuditLogRecord) error {
	if strings.TrimSpace(entry.Action) == "" {
		return errors.New("audit action is required")
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}
	detail := strings.TrimSpace(entry.DetailJSON)
	if detail == "" {
		detail = "{}"
	}
	var sessionID sql.NullString
	if s := strings.TrimSpace(entry.SessionID); s != "" {
		sessionID = sql.NullString{String: s, Valid: true}
	}

	_, err := r.db.ExecContext(ctx, `
		INSERT INTO audit_logs (session_id, actor_id, action, detail_json, created_at)
		VALUES (?, ?, ?, ?, ?)
	`,
		sessionID,
		entry.ActorID,
		entry.Action,
		detail,
		entry.CreatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("append audit log %s: %w", entry.Action, err)
	}
	return nil
}

// RecentAuditLogs returns the most recent security audit records ordered newest first.
func (r *SQLiteRepository) RecentAuditLogs(ctx context.Context, limit int) ([]AuditLogRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := r.readDB.QueryContext(ctx, `
		SELECT id, session_id, actor_id, action, detail_json, created_at
		FROM audit_logs
		ORDER BY id DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("query audit logs: %w", err)
	}
	defer rows.Close()

	out := make([]AuditLogRecord, 0)
	for rows.Next() {
		var (
			rec       AuditLogRecord
			sessionID sql.NullString
			created   string
		)
		if err := rows.Scan(&rec.ID, &sessionID, &rec.ActorID, &rec.Action, &rec.DetailJSON, &created); err != nil {
			return nil, fmt.Errorf("scan audit log: %w", err)
		}
		if sessionID.Valid {
			rec.SessionID = sessionID.String
		}
		rec.CreatedAt = parseTimestamp(created)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// Close closes the underlying SQLite read and write connection pools.
func (r *SQLiteRepository) Close() error {
	var errs []error
	if r.readDB != nil && r.readDB != r.db {
		if err := r.readDB.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if r.db != nil {
		if err := r.db.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func parseTimestamp(raw string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC()
	}
	return time.Time{}
}
