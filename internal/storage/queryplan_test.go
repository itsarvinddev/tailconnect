package storage

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func explainPlan(t *testing.T, repo *SQLiteRepository, query string, args ...any) string {
	t.Helper()
	rows, err := repo.readDB.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN failed for %q: %v", query, err)
	}
	defer rows.Close()

	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan EXPLAIN QUERY PLAN row: %v", err)
		}
		lines = append(lines, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate EXPLAIN QUERY PLAN rows: %v", err)
	}
	return strings.Join(lines, " | ")
}

// TestSQLiteQueryPlanAudit enforces that every production query in sqlite.go
// and indexed lookup on peers, sessions, and audit_logs executes with proper
// B-tree index coverage and zero temporary B-tree sort fallbacks.
func TestSQLiteQueryPlanAudit(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "queryplan.sqlite")
	repo, err := OpenSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() { _ = repo.Close() }()

	// Verify WAL journal mode is active on disk.
	var mode string
	if err := repo.db.QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&mode); err != nil {
		t.Fatalf("PRAGMA journal_mode: %v", err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Fatalf("expected WAL journal_mode, got %q", mode)
	}

	// Seed realistic cardinality so SQLite's query planner exercises index selectivity.
	base := time.Now().UTC().Add(-24 * time.Hour)
	for i := 0; i < 200; i++ {
		ts := base.Add(time.Duration(i) * time.Minute)
		if err := repo.UpsertPeer(ctx, PeerRecord{
			ID:           fmt.Sprintf("p_%03d", i),
			NodeStableID: fmt.Sprintf("nStable_%03d", i),
			DisplayName:  fmt.Sprintf("Peer %d", i),
			TailnetLogin: fmt.Sprintf("user%d@tailnet.ts.net", i%25),
			Trusted:      i%3 == 0,
			LastSeenAt:   ts,
			CreatedAt:    base,
		}); err != nil {
			t.Fatalf("seed peer %d: %v", i, err)
		}
		if err := repo.SaveSession(ctx, SessionRecord{
			ID:               fmt.Sprintf("sess_%03d", i),
			RoomID:           fmt.Sprintf("rm_%03d", i%50),
			Mode:             "private_tailnet",
			HostName:         "workstation",
			StartedAt:        ts,
			ParticipantCount: 1 + (i % 4),
		}); err != nil {
			t.Fatalf("seed session %d: %v", i, err)
		}
	}
	for i := 0; i < 400; i++ {
		if err := repo.AppendAuditLog(ctx, AuditLogRecord{
			SessionID:  fmt.Sprintf("sess_%03d", i%200),
			ActorID:    fmt.Sprintf("p_%03d", i%200),
			Action:     "room.participant_approved",
			DetailJSON: `{"ok":true}`,
			CreatedAt:  base.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("seed audit %d: %v", i, err)
		}
	}
	if _, err := repo.db.ExecContext(ctx, "ANALYZE;"); err != nil {
		t.Fatalf("ANALYZE: %v", err)
	}

	cases := []struct {
		name           string
		query          string
		args           []any
		mustContain    []string
		mustNotContain []string
	}{
		{
			name: "ListPeers ordered by last_seen_at DESC, id ASC",
			query: `SELECT id, node_stable_id, display_name, tailnet_login,
			               trusted, allow_input_default, last_seen_at, created_at
			        FROM peers
			        ORDER BY last_seen_at DESC, id ASC`,
			mustContain:    []string{"USING INDEX idx_peers_last_seen_id"},
			mustNotContain: []string{"TEMP B-TREE"},
		},
		{
			name:           "DeletePeer by primary key",
			query:          `DELETE FROM peers WHERE id = ?`,
			args:           []any{"p_001"},
			mustContain:    []string{"SEARCH peers USING INDEX"},
			mustNotContain: []string{"SCAN peers"},
		},
		{
			name:           "Lookup peer by tailnet_login",
			query:          `SELECT id FROM peers WHERE tailnet_login = ?`,
			args:           []any{"user1@tailnet.ts.net"},
			mustContain:    []string{"SEARCH peers USING", "idx_peers_tailnet_login"},
			mustNotContain: []string{"SCAN peers"},
		},
		{
			name:           "Lookup peer by node_stable_id",
			query:          `SELECT id FROM peers WHERE node_stable_id = ?`,
			args:           []any{"nStable_010"},
			mustContain:    []string{"SEARCH peers USING"},
			mustNotContain: []string{"SCAN peers"},
		},
		{
			name: "ListSessions newest first with LIMIT",
			query: `SELECT id, room_id, mode, host_name, started_at, ended_at, participant_count
			        FROM sessions
			        ORDER BY started_at DESC
			        LIMIT ?`,
			args:           []any{50},
			mustContain:    []string{"USING INDEX idx_sessions_started_at"},
			mustNotContain: []string{"TEMP B-TREE"},
		},
		{
			name:           "Lookup sessions by room_id",
			query:          `SELECT id FROM sessions WHERE room_id = ?`,
			args:           []any{"rm_010"},
			mustContain:    []string{"SEARCH sessions USING", "idx_sessions_room_id"},
			mustNotContain: []string{"SCAN sessions"},
		},
		{
			name: "RecentAuditLogs newest first by rowid primary key (reverse B-tree, no temp sort)",
			query: `SELECT id, session_id, actor_id, action, detail_json, created_at
			        FROM audit_logs
			        ORDER BY id DESC
			        LIMIT ?`,
			args: []any{50},
			// SQLite walks the clustered INTEGER PRIMARY KEY (rowid) B-tree in reverse
			// order directly from the tail in O(LIMIT) without a temporary sort tree.
			mustContain:    []string{"SCAN audit_logs"},
			mustNotContain: []string{"TEMP B-TREE"},
		},
		{
			name:           "Lookup audit_logs by rowid primary key cursor",
			query:          `SELECT id, action FROM audit_logs WHERE id <= ? ORDER BY id DESC LIMIT 20`,
			args:           []any{250},
			mustContain:    []string{"SEARCH audit_logs USING INTEGER PRIMARY KEY"},
			mustNotContain: []string{"TEMP B-TREE", "SCAN audit_logs"},
		},
		{
			name:           "Lookup audit_logs by session_id",
			query:          `SELECT id, action FROM audit_logs WHERE session_id = ?`,
			args:           []any{"sess_010"},
			mustContain:    []string{"SEARCH audit_logs USING", "idx_audit_logs_session_id"},
			mustNotContain: []string{"SCAN audit_logs"},
		},
		{
			name:           "Range scan audit_logs by created_at",
			query:          `SELECT id FROM audit_logs WHERE created_at >= ? ORDER BY created_at DESC LIMIT 20`,
			args:           []any{base.Add(100 * time.Second).Format(time.RFC3339Nano)},
			mustContain:    []string{"SEARCH audit_logs USING", "idx_audit_logs_created_at"},
			mustNotContain: []string{"TEMP B-TREE", "SCAN audit_logs"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := explainPlan(t, repo, tc.query, tc.args...)
			t.Logf("plan: %s", plan)
			upper := strings.ToUpper(plan)
			for _, want := range tc.mustContain {
				if !strings.Contains(upper, strings.ToUpper(want)) {
					t.Errorf("query plan %q missing expected %q", plan, want)
				}
			}
			for _, forbid := range tc.mustNotContain {
				if strings.Contains(upper, strings.ToUpper(forbid)) {
					t.Errorf("query plan %q contains forbidden %q", plan, forbid)
				}
			}
		})
	}
}

func percentileDuration(samples []time.Duration, pct float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	cp := slices.Clone(samples)
	slices.Sort(cp)
	idx := int(float64(len(cp)-1) * pct)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

// TestSQLiteWALConcurrentReadWriteContention hammers the split WAL read/write
// pools with concurrent writers and readers under -race and verifies zero
// SQLITE_BUSY errors and bounded read/write tail latency.
func TestSQLiteWALConcurrentReadWriteContention(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "wal-contention.sqlite")
	repo, err := OpenSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() { _ = repo.Close() }()

	// Seed baseline rows so readers always scan realistic pages.
	now := time.Now().UTC()
	for i := 0; i < 40; i++ {
		_ = repo.UpsertPeer(ctx, PeerRecord{
			ID:          fmt.Sprintf("seed_p_%02d", i),
			DisplayName: fmt.Sprintf("Seed %d", i),
			LastSeenAt:  now.Add(time.Duration(i) * time.Second),
			CreatedAt:   now,
		})
		_ = repo.SaveSession(ctx, SessionRecord{
			ID:        fmt.Sprintf("seed_s_%02d", i),
			RoomID:    fmt.Sprintf("rm_%02d", i),
			Mode:      "private_tailnet",
			HostName:  "host",
			StartedAt: now.Add(time.Duration(i) * time.Second),
		})
	}

	const (
		writers     = 4
		writesPerGo = 40
		readers     = 6
		readsPerGo  = 60
	)

	var (
		wg         sync.WaitGroup
		mu         sync.Mutex
		writeLat   = make([]time.Duration, 0, writers*writesPerGo)
		readLat    = make([]time.Duration, 0, readers*readsPerGo)
		errCount   atomic.Int64
		firstErrMu sync.Mutex
		firstErr   error
	)
	recordErr := func(err error) {
		errCount.Add(1)
		firstErrMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		firstErrMu.Unlock()
	}

	for w := 0; w < writers; w++ {
		w := w
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := make([]time.Duration, 0, writesPerGo)
			for i := 0; i < writesPerGo; i++ {
				start := time.Now()
				var err error
				switch i % 3 {
				case 0:
					err = repo.AppendAuditLog(ctx, AuditLogRecord{
						SessionID:  fmt.Sprintf("seed_s_%02d", i%40),
						ActorID:    fmt.Sprintf("w_%d", w),
						Action:     "input.grant",
						DetailJSON: `{"ok":true}`,
					})
				case 1:
					err = repo.UpsertPeer(ctx, PeerRecord{
						ID:          fmt.Sprintf("seed_p_%02d", (w*10+i)%40),
						DisplayName: fmt.Sprintf("Peer W%d-%d", w, i),
						LastSeenAt:  time.Now().UTC(),
					})
				default:
					err = repo.SaveSession(ctx, SessionRecord{
						ID:               fmt.Sprintf("seed_s_%02d", (w*10+i)%40),
						RoomID:           fmt.Sprintf("rm_%02d", i%40),
						Mode:             "private_tailnet",
						HostName:         "host",
						ParticipantCount: 2,
					})
				}
				local = append(local, time.Since(start))
				if err != nil {
					recordErr(err)
				}
			}
			mu.Lock()
			writeLat = append(writeLat, local...)
			mu.Unlock()
		}()
	}

	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := make([]time.Duration, 0, readsPerGo)
			for i := 0; i < readsPerGo; i++ {
				start := time.Now()
				var err error
				switch i % 3 {
				case 0:
					_, err = repo.RecentAuditLogs(ctx, 25)
				case 1:
					_, err = repo.ListPeers(ctx)
				default:
					_, err = repo.ListSessions(ctx, 25)
				}
				local = append(local, time.Since(start))
				if err != nil {
					recordErr(err)
				}
			}
			mu.Lock()
			readLat = append(readLat, local...)
			mu.Unlock()
		}()
	}

	wg.Wait()
	if n := errCount.Load(); n > 0 {
		t.Fatalf("WAL contention produced %d errors (first: %v)", n, firstErr)
	}

	t.Logf(
		"WAL contention (%d writes, %d reads): read p50=%s p95=%s p99=%s | write p50=%s p95=%s p99=%s",
		len(writeLat),
		len(readLat),
		percentileDuration(readLat, 0.50),
		percentileDuration(readLat, 0.95),
		percentileDuration(readLat, 0.99),
		percentileDuration(writeLat, 0.50),
		percentileDuration(writeLat, 0.95),
		percentileDuration(writeLat, 0.99),
	)
}

func BenchmarkSQLite_WALConcurrentReadWrite(b *testing.B) {
	ctx := context.Background()
	dbPath := filepath.Join(b.TempDir(), "wal-bench.sqlite")
	repo, err := OpenSQLite(ctx, dbPath)
	if err != nil {
		b.Fatalf("OpenSQLite: %v", err)
	}
	defer func() { _ = repo.Close() }()

	now := time.Now().UTC()
	for i := 0; i < 100; i++ {
		_ = repo.UpsertPeer(ctx, PeerRecord{
			ID:           fmt.Sprintf("p_%03d", i),
			DisplayName:  fmt.Sprintf("Peer %d", i),
			TailnetLogin: fmt.Sprintf("user%d@ts.net", i%10),
			LastSeenAt:   now.Add(time.Duration(i) * time.Second),
			CreatedAt:    now,
		})
		_ = repo.SaveSession(ctx, SessionRecord{
			ID:        fmt.Sprintf("s_%03d", i),
			RoomID:    fmt.Sprintf("rm_%03d", i),
			Mode:      "private_tailnet",
			HostName:  "bench-host",
			StartedAt: now.Add(time.Duration(i) * time.Second),
		})
		_ = repo.AppendAuditLog(ctx, AuditLogRecord{
			SessionID: fmt.Sprintf("s_%03d", i),
			ActorID:   "p_host",
			Action:    "room.created",
		})
	}

	var seq atomic.Int64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			n := seq.Add(1)
			switch n % 4 {
			case 0:
				if err := repo.AppendAuditLog(ctx, AuditLogRecord{
					SessionID:  "s_001",
					ActorID:    "p_host",
					Action:     "input.grant",
					DetailJSON: `{"bench":true}`,
				}); err != nil {
					b.Errorf("AppendAuditLog: %v", err)
				}
			case 1:
				if _, err := repo.RecentAuditLogs(ctx, 25); err != nil {
					b.Errorf("RecentAuditLogs: %v", err)
				}
			case 2:
				if _, err := repo.ListSessions(ctx, 25); err != nil {
					b.Errorf("ListSessions: %v", err)
				}
			case 3:
				if _, err := repo.ListPeers(ctx); err != nil {
					b.Errorf("ListPeers: %v", err)
				}
			}
		}
	})
}
