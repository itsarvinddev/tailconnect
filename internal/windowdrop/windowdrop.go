package windowdrop

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

type Kind string

const (
	KindApp     Kind = "app"
	KindDesktop Kind = "desktop"
	KindNone    Kind = "none"
)

const MaxLabelRunes = 64

type Result struct {
	Kind  Kind   `json:"kind"`
	Label string `json:"label"`
}

func None() Result { return Result{Kind: KindNone} }

type Point struct {
	X, Y      float64
	VX, VY    float64
	CaptureID string
}

type Prober interface {
	Probe(ctx context.Context, p Point) (Result, error)
}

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

type WindowsWindow struct {
	Found   bool
	Own     bool
	Empty   bool
	Class   string
	ExePath string
}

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
	if lower := strings.ToLower(base); strings.HasPrefix(lower, "tailconnect") || strings.HasPrefix(lower, "tailassist") {
		return None()
	}
	label := SanitizeLabel(base)
	if label == "" {
		return None()
	}
	return Result{Kind: KindApp, Label: label}
}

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

func NewRateLimiter(perSecond, burst float64) *RateLimiter {
	return &RateLimiter{rate: perSecond, burst: burst, buckets: make(map[string]*bucket)}
}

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
