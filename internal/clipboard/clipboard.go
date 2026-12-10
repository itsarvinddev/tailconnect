// Package clipboard defines TailAssist's clipboard synchronization interface
// and LoopGuard (SHA-256 deduplication, sensitive password-manager skip flag,
// and maximum payload byte cap).
//
// Milestone 3 integrates golang.design/x/clipboard along with OS concealed
// pasteboard detection.
package clipboard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"mime"
	"strings"
	"sync"
	"time"
)

var (
	// ErrSensitiveContent indicates a clipboard entry was marked sensitive (e.g. password manager).
	ErrSensitiveContent = errors.New("clipboard item marked sensitive; sync skipped")
	// ErrPayloadTooLarge indicates a clipboard item exceeds the configured size cap.
	ErrPayloadTooLarge = errors.New("clipboard payload exceeds maximum allowed bytes")
	// ErrLoopSuppressed indicates the digest was recently applied/seen and skipped to avoid echo loops.
	ErrLoopSuppressed  = errors.New("clipboard payload suppressed by SHA-256 loop guard")
	ErrUnsupportedMIME = errors.New("unsupported clipboard MIME type")
)

// Item represents a clipboard payload observed locally or received from a peer.
type Item struct {
	MIMEType  string
	Data      []byte
	Sensitive bool
}

// NormalizeMIME permits only interoperable data formats. File references and
// arbitrary application types must never be installed by a remote peer.
func NormalizeMIME(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "text/plain", nil
	}
	t, _, err := mime.ParseMediaType(value)
	if err != nil {
		return "", ErrUnsupportedMIME
	}
	switch strings.ToLower(t) {
	case "text/plain", "text/html", "image/png":
		return strings.ToLower(t), nil
	default:
		return "", ErrUnsupportedMIME
	}
}

// Fingerprint includes the type, so identical bytes copied as text and HTML
// remain distinct clipboard changes. Wire digests continue to hash data only.
func Fingerprint(item Item) string {
	t, _ := NormalizeMIME(item.MIMEType)
	return t + ":" + ComputeSHA256(item.Data)
}

// Syncer abstracts OS clipboard read/write/watch operations.
type Syncer interface {
	Read(ctx context.Context) (Item, error)
	Write(ctx context.Context, item Item) error
	Watch(ctx context.Context) (<-chan Item, error)
}

// BackgroundPollChecker is optionally implemented by platform syncers whose
// out-of-window CLI reads (such as `wl-paste` on GNOME/Mutter Wayland) create
// transient compositor windows and MUST NOT be polled periodically.
type BackgroundPollChecker interface {
	CanPollInBackground() bool
}

// LoopGuard prevents infinite clipboard echo loops using SHA-256 digests while
// enforcing size caps and skipping sensitive password-manager entries.
type LoopGuard struct {
	mu       sync.Mutex
	maxBytes int64
	ttl      time.Duration
	now      func() time.Time
	seen     map[string]time.Time
}

// LoopGuardConfig configures a LoopGuard.
type LoopGuardConfig struct {
	MaxBytes int64
	TTL      time.Duration
	Now      func() time.Time
}

// NewLoopGuard creates a LoopGuard with sensible defaults (2 MiB cap, 10s dedupe window).
func NewLoopGuard(cfg LoopGuardConfig) *LoopGuard {
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = 2 * 1024 * 1024
	}
	if cfg.TTL <= 0 {
		cfg.TTL = 10 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	return &LoopGuard{
		maxBytes: cfg.MaxBytes,
		ttl:      cfg.TTL,
		now:      cfg.Now,
		seen:     make(map[string]time.Time),
	}
}

// ComputeSHA256 returns the lowercase hex SHA-256 digest of data.
func ComputeSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

const maxLoopGuardEntries = 1024

// CheckAndRecord validates an item against sensitive flag, size cap, and recent
// SHA-256 history. If accepted, it records the digest and returns the digest.
func (g *LoopGuard) CheckAndRecord(item Item) (string, error) {
	if item.Sensitive {
		return "", ErrSensitiveContent
	}
	if int64(len(item.Data)) > g.maxBytes {
		return "", ErrPayloadTooLarge
	}

	digest := ComputeSHA256(item.Data)
	key := Fingerprint(item)
	now := g.now()

	g.mu.Lock()
	defer g.mu.Unlock()

	if exp, ok := g.seen[key]; ok && now.Before(exp) {
		return digest, ErrLoopSuppressed
	}
	if len(g.seen) >= 32 {
		g.pruneLocked(now)
	}
	if len(g.seen) >= maxLoopGuardEntries {
		// Evict oldest entry so sustained clipboard churn stays bounded in O(1) memory.
		var oldestKey string
		var oldestExp time.Time
		for k, exp := range g.seen {
			if oldestKey == "" || exp.Before(oldestExp) {
				oldestKey = k
				oldestExp = exp
			}
		}
		if oldestKey != "" {
			delete(g.seen, oldestKey)
		}
	}
	g.seen[key] = now.Add(g.ttl)
	return digest, nil
}

func (g *LoopGuard) pruneLocked(now time.Time) {
	for k, exp := range g.seen {
		if !now.Before(exp) {
			delete(g.seen, k)
		}
	}
}

// Forget permits a retry after an OS clipboard write failed. Failed writes
// must not poison the deduplication window.
func (g *LoopGuard) Forget(item Item) {
	g.mu.Lock()
	delete(g.seen, Fingerprint(item))
	g.mu.Unlock()
}
