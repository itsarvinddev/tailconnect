package notify

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

type spyNotifier struct {
	count atomic.Int32
	last  Message
}

func (s *spyNotifier) Notify(_ context.Context, msg Message) error {
	s.count.Add(1)
	s.last = msg
	return nil
}

func TestThrottledNotifierDeduplicatesAndSanitizes(t *testing.T) {
	spy := &spyNotifier{}
	n := NewThrottled(spy, 50*time.Millisecond)

	err := n.Notify(context.Background(), Message{
		Title: "Guest\nKnock",
		Body:  "Alice\rwants to join",
		Key:   "knock:rm1:p1",
	})
	if err != nil {
		t.Fatalf("Notify failed: %v", err)
	}
	if spy.count.Load() != 1 {
		t.Fatalf("count = %d, want 1", spy.count.Load())
	}
	if spy.last.Title != "Guest Knock" || spy.last.Body != "Alice wants to join" {
		t.Fatalf("unexpected sanitized message: %+v", spy.last)
	}

	// Same key within throttle window is suppressed.
	_ = n.Notify(context.Background(), Message{Title: "Guest Knock", Body: "dup", Key: "knock:rm1:p1"})
	if spy.count.Load() != 1 {
		t.Fatalf("expected duplicate suppressed, got count=%d", spy.count.Load())
	}

	// Distinct key goes through immediately.
	_ = n.Notify(context.Background(), Message{Title: "File Offer", Body: "report.pdf", Key: "file:tr1"})
	if spy.count.Load() != 2 {
		t.Fatalf("expected distinct key delivered, got count=%d", spy.count.Load())
	}

	// After window expires, original key can fire again.
	time.Sleep(60 * time.Millisecond)
	_ = n.Notify(context.Background(), Message{Title: "Guest Knock", Body: "retry", Key: "knock:rm1:p1"})
	if spy.count.Load() != 3 {
		t.Fatalf("expected delivery after throttle window, got count=%d", spy.count.Load())
	}
}
