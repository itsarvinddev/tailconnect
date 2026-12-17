package files

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSanitizeFileNameValidatesAfterTruncation(t *testing.T) {
	tricky := "CON" + strings.Repeat(" ", 205) + ".txt"
	safe := SanitizeFileName(tricky)
	if strings.EqualFold(strings.TrimRight(safe, ". "), "CON") {
		t.Fatalf("reserved Windows name survived truncation: %q", safe)
	}
	longName := strings.Repeat("a", 240) + ".png"
	got := SanitizeFileName(longName)
	if len(got) > maxSanitizedFileNameBytes {
		t.Fatalf("sanitized name length = %d, want <= %d", len(got), maxSanitizedFileNameBytes)
	}
}

func TestApproveRestrictedToOfferedAndCorruptFinalizeRejected(t *testing.T) {
	mgr, err := NewManager(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	tr, err := mgr.CreateOffer(Offer{
		RoomID:       "rm_1",
		SenderPeerID: "p_1",
		FileName:     "hello.txt",
		SizeBytes:    5,
		ExpectedHash: "0000000000000000000000000000000000000000000000000000000000000000",
	})
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	if _, err := mgr.Approve(tr.ID); err != nil {
		t.Fatalf("first Approve: %v", err)
	}
	if _, err := mgr.WriteChunk(tr.ID, 0, []byte("hello")); err != nil {
		t.Fatalf("WriteChunk: %v", err)
	}
	if _, err := mgr.Approve(tr.ID); err == nil {
		t.Fatal("Approve must not reset StatusInProgress back to StatusApproved")
	}

	if _, err := mgr.Finalize(tr.ID); err == nil {
		t.Fatal("Finalize with bad SHA-256 unexpectedly succeeded")
	}
	after, err := mgr.GetTransfer(tr.ID)
	if err != nil {
		t.Fatalf("GetTransfer: %v", err)
	}
	if after.Status != StatusRejected {
		t.Fatalf("corrupt transfer status = %q, want %q", after.Status, StatusRejected)
	}
	if _, statErr := os.Stat(after.StagingPath); !os.IsNotExist(statErr) {
		t.Fatalf("corrupt staged file %q was not removed: %v", after.StagingPath, statErr)
	}
}

func TestPacerRefundsTokensOnCancelAndResetsClearTimer(t *testing.T) {
	now := time.Now()
	p := newPacerWithClock(func() time.Time { return now })
	for i := 0; i < 10; i++ {
		now = now.Add(time.Second)
		p.NoteCongestion()
	}
	p.mu.Lock()
	p.tokens = 0
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	if err := p.Wait(ctx, 4*1024*1024); err == nil {
		t.Fatal("expected cancelled wait to return context error")
	}

	p.mu.Lock()
	afterTokens := p.tokens
	p.mu.Unlock()
	if afterTokens < 0 {
		t.Fatalf("cancelled waiter left negative token debt: %f", afterTokens)
	}

	now = now.Add(5 * time.Second)
	p.NoteClear()
	capBeforeDelay := p.CapBytesPerSec()
	if capBeforeDelay != pacerMinCapBytesPerSec {
		t.Fatalf("NoteClear recovered immediately without waiting recovery delay: got %f want %f", capBeforeDelay, float64(pacerMinCapBytesPerSec))
	}
	now = now.Add(pacerRecoveryDelay + pacerRecoveryStepInterval)
	if p.CapBytesPerSec() <= capBeforeDelay {
		t.Fatal("pacer failed to recover after recovery delay + step interval")
	}
}
