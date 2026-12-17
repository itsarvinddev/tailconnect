package notify

import (
	"context"
	"strings"
	"sync"
	"time"
)

type Urgency string

const (
	UrgencyLow      Urgency = "low"
	UrgencyNormal   Urgency = "normal"
	UrgencyCritical Urgency = "critical"

	maxSeenBeforePrune = 128
)

type Message struct {
	Title   string
	Body    string
	Urgency Urgency
	Key     string
}

type Notifier interface {
	Notify(ctx context.Context, msg Message) error
}

type NoopNotifier struct{}

func (NoopNotifier) Notify(context.Context, Message) error { return nil }

type ThrottledNotifier struct {
	inner  Notifier
	window time.Duration
	mu     sync.Mutex
	seen   map[string]time.Time
}

func NewThrottled(inner Notifier, window time.Duration) *ThrottledNotifier {
	if inner == nil {
		inner = NoopNotifier{}
	}
	if window <= 0 {
		window = 3 * time.Second
	}
	return &ThrottledNotifier{
		inner:  inner,
		window: window,
		seen:   make(map[string]time.Time),
	}
}

func (t *ThrottledNotifier) Notify(ctx context.Context, msg Message) error {
	msg.Title = sanitizeLine(msg.Title, 120)
	msg.Body = sanitizeLine(msg.Body, 280)
	if msg.Title == "" {
		msg.Title = "TailConnect"
	}
	if msg.Urgency == "" {
		msg.Urgency = UrgencyNormal
	}

	key := strings.TrimSpace(msg.Key)
	if key == "" {
		key = msg.Title + "|" + msg.Body
	}
	now := time.Now()

	t.mu.Lock()
	if prev, ok := t.seen[key]; ok && now.Sub(prev) < t.window {
		t.mu.Unlock()
		return nil
	}
	t.seen[key] = now
	if len(t.seen) > maxSeenBeforePrune {
		t.pruneExpiredLocked(now)
	}
	t.mu.Unlock()

	return t.inner.Notify(ctx, msg)
}

func (t *ThrottledNotifier) pruneExpiredLocked(now time.Time) {
	for k, ts := range t.seen {
		if now.Sub(ts) >= t.window {
			delete(t.seen, k)
		}
	}
}

func sanitizeLine(s string, maxLen int) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(s)
	if len(s) > maxLen {
		return s[:maxLen]
	}
	return s
}
