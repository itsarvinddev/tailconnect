// Package windowdrop resolves which host window lies under a remote pointer so
// a viewer can drop files into it, and holds the pure helpers shared by the
// per-platform probes.
package windowdrop

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Kind classifies what a dropped file would land on.
type Kind string

const (
	// KindApp is an ordinary application window; a drop pastes into it.
	KindApp Kind = "app"
	// KindDesktop is the desktop background; a drop goes to the Desktop zone.
	KindDesktop Kind = "desktop"
	// KindNone means there is no usable drop target under the pointer.
	KindNone Kind = "none"
)

// MaxLabelRunes caps an application label.
const MaxLabelRunes = 64

// Result is the outcome of one probe.
type Result struct {
	Kind  Kind   `json:"kind"`
	Label string `json:"label"`
}

// None is the result for "no usable window".
func None() Result { return Result{Kind: KindNone} }

// Point locates a probe. X and Y are normalized within the captured display,
// exactly as pointer input carries them. VX and VY are the same point
// normalized across the host's virtual desktop. CaptureID names the captured
// macOS display ("cg-<id>-<serial>"), or is empty.
type Point struct {
	X, Y      float64
	VX, VY    float64
	CaptureID string
}

// Prober finds the window under a point on the host's console.
type Prober interface {
	Probe(ctx context.Context, p Point) (Result, error)
}

// SanitizeLabel removes control and format characters, trims surrounding
// space and caps the label at MaxLabelRunes.
func SanitizeLabel(raw string) string {
	var b strings.Builder
	n := 0
	for _, r := range raw {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if unicode.IsSpace(r) {
			r = ' '
		}
		if n == MaxLabelRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// Normalize enforces the response contract on a platform result.
func Normalize(r Result) Result {
	switch r.Kind {
	case KindApp:
		return Result{Kind: KindApp, Label: SanitizeLabel(r.Label)}
	case KindDesktop:
		return Result{Kind: KindDesktop}
	default:
		return None()
	}
}

// WindowsWindow describes the root window under the pointer on Windows.
type WindowsWindow struct {
	Found bool
	// Own is set for windows owned by the engine's own process.
	Own     bool
	Empty   bool
	Class   string
	ExePath string
}

// ClassifyWindows maps a Windows root window onto a drop target.
func ClassifyWindows(w WindowsWindow) Result {
	if !w.Found || w.Own || w.Empty {
		return None()
	}
	switch w.Class {
	case "Progman", "WorkerW":
		return Result{Kind: KindDesktop}
	case "CabinetWClass", "ExploreWClass":
		return Result{Kind: KindApp, Label: "File Explorer"}
	case "Shell_TrayWnd", "Shell_SecondaryTrayWnd":
		return None()
	}
	base := w.ExePath
	if i := strings.LastIndexAny(base, `\/`); i >= 0 {
		base = base[i+1:]
	}
	if len(base) >= 4 && strings.EqualFold(base[len(base)-4:], ".exe") {
		base = base[:len(base)-4]
	}
	if strings.HasPrefix(strings.ToLower(base), "tailassist") {
		return None()
	}
	label := SanitizeLabel(base)
	if label == "" {
		return None()
	}
	return Result{Kind: KindApp, Label: label}
}

// RateLimiter is a per-key token bucket.
type RateLimiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

// NewRateLimiter allows perSecond events per key with the given burst.
func NewRateLimiter(perSecond, burst float64) *RateLimiter {
	return &RateLimiter{rate: perSecond, burst: burst, buckets: make(map[string]*bucket)}
}

// Allow spends one token for key at now.
func (l *RateLimiter) Allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buckets) > 1024 {
		for k, b := range l.buckets {
			if now.Sub(b.last) > time.Minute {
				delete(l.buckets, k)
			}
		}
	}
	b := l.buckets[key]
	if b == nil {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = min(l.burst, b.tokens+elapsed*l.rate)
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
