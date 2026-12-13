package clipboard

import (
	"encoding/binary"
	"fmt"
	"testing"
	"time"
)

// Exercise eviction at capacity. The repeated-item benchmark only measures hits.
func BenchmarkLoopGuard_UniqueAtCapacity(b *testing.B) {
	now := time.Now()
	guard := NewLoopGuard(LoopGuardConfig{Now: func() time.Time { return now }})
	item := Item{MIMEType: "text/plain", Data: make([]byte, 8)}
	record := func(i int) {
		binary.LittleEndian.PutUint64(item.Data, uint64(i))
		if _, err := guard.CheckAndRecord(item); err != nil {
			b.Fatal(err)
		}
	}
	for i := range maxLoopGuardEntries {
		record(i)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		record(i + maxLoopGuardEntries)
	}
}

func TestLoopGuardBoundsMemoryUnderBurst(t *testing.T) {
	now := time.Now().UTC()
	guard := NewLoopGuard(LoopGuardConfig{
		MaxBytes: 1024 * 1024,
		TTL:      30 * time.Second,
		Now:      func() time.Time { return now },
	})

	for i := 0; i < maxLoopGuardEntries+400; i++ {
		_, err := guard.CheckAndRecord(Item{
			MIMEType: "text/plain",
			Data:     []byte(fmt.Sprintf("unique-clip-%d", i)),
		})
		if err != nil {
			t.Fatalf("unexpected error at %d: %v", i, err)
		}
	}

	guard.mu.Lock()
	size := len(guard.seen)
	guard.mu.Unlock()

	if size > maxLoopGuardEntries {
		t.Fatalf("expected LoopGuard map capped at %d entries, got %d", maxLoopGuardEntries, size)
	}
}

func BenchmarkLoopGuard_CheckAndRecord(b *testing.B) {
	guard := NewLoopGuard(LoopGuardConfig{TTL: 10 * time.Second})
	item := Item{MIMEType: "text/plain", Data: []byte("https://tailassist.dev/docs/architecture")}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = guard.CheckAndRecord(item)
	}
}
