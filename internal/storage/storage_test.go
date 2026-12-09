package storage

import (
	"context"
	"strings"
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
