package storage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSchemaEmbeddedAndMemoryRepository(t *testing.T) {
	ddl := SchemaSQL()
	for _, table := range []string{"peers", "sessions", "audit_logs"} {
		if !strings.Contains(ddl, "CREATE TABLE IF NOT EXISTS "+table) {
			t.Fatalf("expected schema.sql to define table %q", table)
		}
	}

	ctx := context.Background()
	repo := NewMemoryRepository()
	defer func() { _ = repo.Close() }()

	if err := repo.UpsertPeer(ctx, PeerRecord{
		ID:           "p_1",
		DisplayName:  "Arvind MacBook",
		TailnetLogin: "arvind@example.com",
		Trusted:      true,
		LastSeenAt:   time.Now().UTC(),
		CreatedAt:    time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertPeer failed: %v", err)
	}

	peers, err := repo.ListPeers(ctx)
	if err != nil || len(peers) != 1 {
		t.Fatalf("ListPeers failed: len=%d err=%v", len(peers), err)
	}

	if err := repo.SaveSession(ctx, SessionRecord{
		ID:               "rm_1",
		RoomID:           "rm_1",
		Mode:             "guest_funnel",
		HostName:         "host-1",
		StartedAt:        time.Now().UTC(),
		ParticipantCount: 2,
	}); err != nil {
		t.Fatalf("SaveSession failed: %v", err)
	}

	sessions, err := repo.ListSessions(ctx, 10)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("ListSessions failed: len=%d err=%v", len(sessions), err)
	}

	if err := repo.AppendAuditLog(ctx, AuditLogRecord{
		SessionID:  "s_1",
		ActorID:    "p_host",
		Action:     "input.panic_revoke",
		DetailJSON: `{"revoked_peers":1}`,
	}); err != nil {
		t.Fatalf("AppendAuditLog failed: %v", err)
	}

	logs, err := repo.RecentAuditLogs(ctx, 10)
	if err != nil || len(logs) != 1 || logs[0].Action != "input.panic_revoke" {
		t.Fatalf("RecentAuditLogs unexpected: %+v err=%v", logs, err)
	}
}

func TestSQLiteRepositoryPersistenceAndConcurrency(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "tailassist.sqlite")

	repo, err := OpenSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite failed: %v", err)
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(dbPath)
		if err != nil {
			t.Fatalf("stat sqlite db: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected sqlite file mode 0600, got %04o", perm)
		}
	}

	// Multiple guests without NodeStableID must not conflict on UNIQUE(node_stable_id).
	now := time.Now().UTC()
	for _, peer := range []PeerRecord{
		{ID: "p_guest_1", DisplayName: "Guest One", LastSeenAt: now.Add(-2 * time.Minute), CreatedAt: now.Add(-2 * time.Minute)},
		{ID: "p_guest_2", DisplayName: "Guest Two", LastSeenAt: now.Add(-1 * time.Minute), CreatedAt: now.Add(-1 * time.Minute)},
		{ID: "p_ts_1", NodeStableID: "nStableA", DisplayName: "Studio Mac", TailnetLogin: "arvind@example.com", Trusted: true, LastSeenAt: now, CreatedAt: now},
	} {
		if err := repo.UpsertPeer(ctx, peer); err != nil {
			t.Fatalf("UpsertPeer(%s) failed: %v", peer.ID, err)
		}
	}

	// Update existing Tailscale peer.
	if err := repo.UpsertPeer(ctx, PeerRecord{
		ID:                "p_ts_1",
		NodeStableID:      "nStableA",
		DisplayName:       "Studio MacBook Pro",
		TailnetLogin:      "arvind@example.com",
		Trusted:           true,
		AllowInputDefault: true,
		LastSeenAt:        now.Add(time.Minute),
	}); err != nil {
		t.Fatalf("UpsertPeer update failed: %v", err)
	}

	// Save session, then close it with EndedAt and higher ParticipantCount.
	if err := repo.SaveSession(ctx, SessionRecord{
		ID:               "rm_abc",
		RoomID:           "rm_abc",
		Mode:             "private_tailnet",
		HostName:         "workstation-linux",
		StartedAt:        now,
		ParticipantCount: 1,
	}); err != nil {
		t.Fatalf("SaveSession start failed: %v", err)
	}
	ended := now.Add(15 * time.Minute)
	if err := repo.SaveSession(ctx, SessionRecord{
		ID:               "rm_abc",
		RoomID:           "rm_abc",
		Mode:             "private_tailnet",
		HostName:         "workstation-linux",
		StartedAt:        now,
		EndedAt:          &ended,
		ParticipantCount: 3,
	}); err != nil {
		t.Fatalf("SaveSession end failed: %v", err)
	}

	// Concurrent audit writes + reads under -race.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := repo.AppendAuditLog(ctx, AuditLogRecord{
				SessionID:  "rm_abc",
				ActorID:    fmt.Sprintf("p_%d", i),
				Action:     "room.participant_approved",
				DetailJSON: fmt.Sprintf(`{"seq":%d}`, i),
			}); err != nil {
				t.Errorf("concurrent AppendAuditLog failed: %v", err)
			}
			if _, err := repo.RecentAuditLogs(ctx, 5); err != nil {
				t.Errorf("concurrent RecentAuditLogs failed: %v", err)
			}
		}()
	}
	wg.Wait()

	if err := repo.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	// Re-open database and verify full durability across restarts.
	reopened, err := OpenSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen OpenSQLite failed: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	peers, err := reopened.ListPeers(ctx)
	if err != nil || len(peers) != 3 {
		t.Fatalf("expected 3 persisted peers, got len=%d err=%v", len(peers), err)
	}
	if peers[0].ID != "p_ts_1" || peers[0].DisplayName != "Studio MacBook Pro" || !peers[0].AllowInputDefault {
		t.Fatalf("unexpected updated top peer: %+v", peers[0])
	}

	sessions, err := reopened.ListSessions(ctx, 10)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("expected 1 persisted session, got len=%d err=%v", len(sessions), err)
	}
	if sessions[0].EndedAt == nil || sessions[0].ParticipantCount != 3 {
		t.Fatalf("unexpected persisted session: %+v", sessions[0])
	}

	audits, err := reopened.RecentAuditLogs(ctx, 10)
	if err != nil || len(audits) != 10 {
		t.Fatalf("expected 10 recent audit logs, got len=%d err=%v", len(audits), err)
	}
	if audits[0].ID <= audits[len(audits)-1].ID {
		t.Fatalf("expected audit logs newest-first, got first ID=%d last ID=%d", audits[0].ID, audits[len(audits)-1].ID)
	}
}
