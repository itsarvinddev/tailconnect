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
	ErrSensitiveContent = errors.New("clipboard item marked sensitive; sync skipped")
	ErrPayloadTooLarge  = errors.New("clipboard payload exceeds maximum allowed bytes")
	ErrLoopSuppressed   = errors.New("clipboard payload suppressed by SHA-256 loop guard")
	ErrUnsupportedMIME  = errors.New("unsupported clipboard MIME type")
)

type Item struct {
	MIMEType  string
	Data      []byte
	Sensitive bool
}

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

func Fingerprint(item Item) string {
	t, err := NormalizeMIME(item.MIMEType)
	if err != nil {
		t = strings.ToLower(strings.TrimSpace(item.MIMEType))
	}
	return t + ":" + ComputeSHA256(item.Data)
}

type Syncer interface {
	Read(ctx context.Context) (Item, error)
	Write(ctx context.Context, item Item) error
	Watch(ctx context.Context) (<-chan Item, error)
}

type BackgroundPollChecker interface {
	CanPollInBackground() bool
}

type LoopGuard struct {
	mu        sync.Mutex
	maxBytes  int64
	ttl       time.Duration
	now       func() time.Time
	seen      map[loopGuardKey]*list.Element
	fifoOrder list.List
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

type LoopGuardConfig struct {
	MaxBytes int64
	TTL      time.Duration
	Now      func() time.Time
}

func NewLoopGuard(cfg LoopGuardConfig) *LoopGuard {
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = MaxPlatformBytes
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

func (g *LoopGuard) MaxBytes() int64 {
	if g == nil {
		return 0
	}
	return g.maxBytes
}

func (g *LoopGuard) TTL() time.Duration {
	if g == nil {
		return 0
	}
	return g.ttl
}

func ComputeSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

const maxLoopGuardEntries = 1024

func (g *LoopGuard) acquireSlotLocked(existing *list.Element, now time.Time) *list.Element {
	elem := existing
	if elem == nil {
		oldest := g.fifoOrder.Front()
		if oldest != nil && (len(g.seen) == maxLoopGuardEntries || !now.Before(oldest.Value.(*guardEntry).expires)) {
			elem = oldest
		}
	}
	if elem == nil {
		return g.fifoOrder.PushBack(&guardEntry{})
	}
	delete(g.seen, elem.Value.(*guardEntry).key)
	g.fifoOrder.MoveToBack(elem)
	return elem
}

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

	elem = g.acquireSlotLocked(elem, now)
	*elem.Value.(*guardEntry) = guardEntry{key: key, expires: now.Add(g.ttl)}
	g.seen[key] = elem
	return digest, nil
}

func (g *LoopGuard) Forget(item Item) {
	key := clipboardLoopKey(item)
	g.mu.Lock()
	if elem := g.seen[key]; elem != nil {
		delete(g.seen, key)
		g.fifoOrder.Remove(elem)
	}
	g.mu.Unlock()
}
