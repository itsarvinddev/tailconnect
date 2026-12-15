// Package notify delivers lightweight native OS desktop notifications for
// TailConnect host events (guest knocks, incoming file offers, panic cuts)
// without CGo dependencies.
package notify

import (
	"context"
	"strings"
	"sync"
	"time"
)

// Urgency controls platform notification priority.
type Urgency string

const (
	UrgencyLow      Urgency = "low"
	UrgencyNormal   Urgency = "normal"
	UrgencyCritical Urgency = "critical"
)

// Message describes a host desktop notification.
type Message struct {
	Title   string
	Body    string
	Urgency Urgency
	Key     string // Optional deduplication/throttle key (e.g. "knock:rm_1:p_2")
}

// Notifier dispatches OS notifications.
type Notifier interface {
	Notify(ctx context.Context, msg Message) error
}

// NoopNotifier discards notifications (used in tests or when disabled).
type NoopNotifier struct{}

func (NoopNotifier) Notify(context.Context, Message) error { return nil }

// ThrottledNotifier wraps a Notifier and suppresses duplicate keys within Window.
type ThrottledNotifier struct {
	inner  Notifier
	window time.Duration
	mu     sync.Mutex
	seen   map[string]time.Time
}

// NewThrottled wraps inner so identical notification keys fire at most once per window.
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

// Notify forwards msg to the underlying notifier unless its Key was sent recently.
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
	// Prune stale entries occasionally so map stays tiny.
	if len(t.seen) > 128 {
		for k, ts := range t.seen {
			if now.Sub(ts) >= t.window {
				delete(t.seen, k)
			}
		}
	}
	t.mu.Unlock()

	return t.inner.Notify(ctx, msg)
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
