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
