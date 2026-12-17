package files

import (
	"context"
	"sync"
	"time"
)

type Pacer struct {
	mu       sync.Mutex
	waitTurn chan struct{}

	now func() time.Time

	capBytesPerSec float64
	lastChange     time.Time
	lastDecrease   time.Time
	congested      bool

	tokens     float64
	lastRefill time.Time
}

const (
	pacerInitialCapBytesPerSec = 32 << 20
	pacerMinCapBytesPerSec     = 2 << 20
	pacerMaxCapBytesPerSec     = 32 << 20
	pacerDecreaseCooldown      = 500 * time.Millisecond
	pacerRecoveryDelay         = 2 * time.Second
	pacerRecoveryStepInterval  = time.Second
	pacerRecoveryFactor        = 1.5
	pacerCongestionFactor      = 0.5
	pacerMaxBurst              = 20 * time.Millisecond
	pacerMaxSingleWait         = 250 * time.Millisecond
)

func NewPacer() *Pacer {
	return newPacerWithClock(time.Now)
}

func newPacerWithClock(now func() time.Time) *Pacer {
	start := now()
	return &Pacer{
		now:            now,
		waitTurn:       make(chan struct{}, 1),
		capBytesPerSec: pacerInitialCapBytesPerSec,
		lastChange:     start,
		lastRefill:     start,
		tokens:         pacerInitialCapBytesPerSec * pacerMaxBurst.Seconds(),
	}
}

func (p *Pacer) NoteCongestion() {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	p.congested = true
	if !p.lastDecrease.IsZero() && now.Sub(p.lastDecrease) < pacerDecreaseCooldown {
		return
	}
	p.refillLocked(now)
	next := p.capBytesPerSec * pacerCongestionFactor
	if next < pacerMinCapBytesPerSec {
		next = pacerMinCapBytesPerSec
	}
	p.capBytesPerSec = next
	p.tokens = min(p.tokens, next*pacerMaxBurst.Seconds())
	p.lastDecrease = now
	p.lastChange = now
}

func (p *Pacer) NoteClear() {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	if p.congested {
		p.congested = false
		p.lastChange = now
		return
	}
	p.recoverLocked(now)
}

func (p *Pacer) CapBytesPerSec() float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recoverLocked(p.now())
	return p.capBytesPerSec
}

func (p *Pacer) Throttled() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recoverLocked(p.now())
	return p.capBytesPerSec < pacerMaxCapBytesPerSec
}

func (p *Pacer) Wait(ctx context.Context, n int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if n <= 0 {
		return nil
	}

	if !p.Throttled() {
		return nil
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case p.waitTurn <- struct{}{}:
		defer func() { <-p.waitTurn }()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	now := p.now()
	p.recoverLocked(now)
	if p.capBytesPerSec >= pacerMaxCapBytesPerSec {
		p.mu.Unlock()
		return nil
	}
	p.refillLocked(now)
	p.tokens -= float64(n)
	p.mu.Unlock()

	for {
		deficit, capBytesPerSec := p.deficit()
		if deficit <= 0 || capBytesPerSec <= 0 {
			return nil
		}
		wait := time.Duration(deficit / capBytesPerSec * float64(time.Second))
		if wait <= 0 {
			return nil
		}
		if wait > pacerMaxSingleWait {
			wait = pacerMaxSingleWait
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			p.refund(n)
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (p *Pacer) refund(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refillLocked(p.now())
	p.tokens += float64(n)
	burst := p.capBytesPerSec * pacerMaxBurst.Seconds()
	if p.tokens > burst {
		p.tokens = burst
	}
}

func (p *Pacer) deficit() (float64, float64) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	p.recoverLocked(now)
	p.refillLocked(now)
	return -p.tokens, p.capBytesPerSec
}

func (p *Pacer) refillLocked(now time.Time) {
	elapsed := now.Sub(p.lastRefill)
	if elapsed <= 0 {
		return
	}
	p.lastRefill = now
	burst := p.capBytesPerSec * pacerMaxBurst.Seconds()
	p.tokens += p.capBytesPerSec * elapsed.Seconds()
	if p.tokens > burst {
		p.tokens = burst
	}
}

func (p *Pacer) recoverLocked(now time.Time) {
	if p.congested {
		return
	}
	if now.Sub(p.lastChange) < pacerRecoveryDelay {
		return
	}
	steps := int(now.Sub(p.lastChange) / pacerRecoveryStepInterval)
	if steps < 1 {
		return
	}
	next := p.capBytesPerSec
	for i := 0; i < steps && next < pacerMaxCapBytesPerSec; i++ {
		next *= pacerRecoveryFactor
	}
	if next > pacerMaxCapBytesPerSec {
		next = pacerMaxCapBytesPerSec
	}
	p.capBytesPerSec = next
	p.lastChange = now
}
