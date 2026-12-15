// Package clipboard defines TailConnect's clipboard synchronization interface
// and LoopGuard (SHA-256 deduplication, sensitive password-manager skip flag,
// and maximum payload byte cap).
//
// Milestone 3 integrates golang.design/x/clipboard along with OS concealed
// pasteboard detection.
package clipboard

import (
	"container/list"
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
	switch value {
	case "text/plain", "text/html", "image/png":
		return value, nil
	}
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
	t, err := NormalizeMIME(item.MIMEType)
	if err != nil {
		t = strings.ToLower(strings.TrimSpace(item.MIMEType))
	}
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
	seen     map[loopGuardKey]*list.Element
	order    list.List // oldest first, including entries with identical deadlines
}

type guardEntry struct {
	key     loopGuardKey
	expires time.Time
}

type loopGuardKey struct {
	mimeType string
	digest   [32]byte
}

func clipboardLoopKey(item Item) loopGuardKey {
	m, err := NormalizeMIME(item.MIMEType)
	if err != nil {
		m = strings.ToLower(strings.TrimSpace(item.MIMEType))
	}
	return loopGuardKey{mimeType: m, digest: sha256.Sum256(item.Data)}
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
		cfg.Now = time.Now
	}
	return &LoopGuard{
		maxBytes: cfg.MaxBytes,
		ttl:      cfg.TTL,
		now:      cfg.Now,
		seen:     make(map[loopGuardKey]*list.Element),
	}
}

// MaxBytes returns the configured maximum payload size in bytes.
func (g *LoopGuard) MaxBytes() int64 {
	if g == nil {
		return 0
	}
	return g.maxBytes
}

// TTL returns the configured loop deduplication window.
func (g *LoopGuard) TTL() time.Duration {
	if g == nil {
		return 0
	}
	return g.ttl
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

	key := clipboardLoopKey(item)
	digest := hex.EncodeToString(key.digest[:])

	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	elem := g.seen[key]
	if elem != nil && now.Before(elem.Value.(*guardEntry).expires) {
		return digest, ErrLoopSuppressed
	}

	// All entries have the same TTL. Reuse an expired slot or the oldest
	// slot at capacity. A lookup always checks its own deadline, so there
	// is no need to scan the other keys, even after a long idle period.
	if elem == nil {
		oldest := g.order.Front()
		if oldest != nil && (len(g.seen) == maxLoopGuardEntries || !now.Before(oldest.Value.(*guardEntry).expires)) {
			elem = oldest
		}
	}
	if elem == nil {
		elem = g.order.PushBack(&guardEntry{})
	} else {
		delete(g.seen, elem.Value.(*guardEntry).key)
		g.order.MoveToBack(elem)
	}
	*elem.Value.(*guardEntry) = guardEntry{key: key, expires: now.Add(g.ttl)}
	g.seen[key] = elem
	return digest, nil
}

// Forget permits a retry after an OS clipboard write failed. Failed writes
// must not poison the deduplication window.
func (g *LoopGuard) Forget(item Item) {
	key := clipboardLoopKey(item)
	g.mu.Lock()
	if elem := g.seen[key]; elem != nil {
		delete(g.seen, key)
		g.order.Remove(elem)
	}
	g.mu.Unlock()
}
