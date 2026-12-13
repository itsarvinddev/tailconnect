package clipboard

import (
	"errors"
	"testing"
	"time"
)

func TestLoopGuardDedupeSensitiveAndSizeCap(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	guard := NewLoopGuard(LoopGuardConfig{
		MaxBytes: 16,
		TTL:      5 * time.Second,
		Now:      func() time.Time { return now },
	})

	// Sensitive entries are always skipped.
	if _, err := guard.CheckAndRecord(Item{
		MIMEType:  "text/plain",
		Data:      []byte("s3cr3t"),
		Sensitive: true,
	}); !errors.Is(err, ErrSensitiveContent) {
		t.Fatalf("expected ErrSensitiveContent, got %v", err)
	}

	// Oversized entries are rejected.
	if _, err := guard.CheckAndRecord(Item{
		MIMEType: "text/plain",
		Data:     make([]byte, 32),
	}); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("expected ErrPayloadTooLarge, got %v", err)
	}

	// First copy succeeds.
	digest, err := guard.CheckAndRecord(Item{
		MIMEType: "text/plain",
		Data:     []byte("hello world"),
	})
	if err != nil {
		t.Fatalf("first CheckAndRecord failed: %v", err)
	}
	if len(digest) != 64 {
		t.Fatalf("expected 64-char sha256 digest, got %q", digest)
	}

	// Immediate echo with identical payload is suppressed.
	if _, err := guard.CheckAndRecord(Item{
		MIMEType: "text/plain",
		Data:     []byte("hello world"),
	}); !errors.Is(err, ErrLoopSuppressed) {
		t.Fatalf("expected ErrLoopSuppressed on echo, got %v", err)
	}

	// After TTL elapses, same payload is allowed again.
	now = now.Add(6 * time.Second)
	if _, err := guard.CheckAndRecord(Item{
		MIMEType: "text/plain",
		Data:     []byte("hello world"),
	}); err != nil {
		t.Fatalf("expected payload allowed after TTL, got %v", err)
	}
}

func TestLoopGuardFIFOForgetAndExpiryAtCapacity(t *testing.T) {
	now := time.Now()
	g := NewLoopGuard(LoopGuardConfig{Now: func() time.Time { return now }, TTL: time.Second})
	item := func(i int) Item { return Item{Data: []byte{byte(i), byte(i >> 8)}} }
	record := func(i int, want error) {
		t.Helper()
		if _, err := g.CheckAndRecord(item(i)); !errors.Is(err, want) {
			t.Fatalf("entry %d got %v, want %v", i, err, want)
		}
	}
	for i := range maxLoopGuardEntries {
		record(i, nil)
	}
	g.Forget(item(1))
	g.Forget(item(1))
	record(1, nil)
	now = now.Add(time.Millisecond)
	record(0, ErrLoopSuppressed) // hits must not refresh TTL or eviction order
	record(maxLoopGuardEntries, nil)
	record(1, ErrLoopSuppressed)
	record(0, nil)
	record(2, nil)
	now = now.Add(time.Second - time.Millisecond)
	record(1, nil)
	record(0, ErrLoopSuppressed)
	if len(g.seen) != maxLoopGuardEntries || g.order.Len() != len(g.seen) {
		t.Fatalf("inconsistent bounded history: map=%d order=%d", len(g.seen), g.order.Len())
	}
}
