package files

import (
	"context"
	"sync"
	"time"
)

// Pacer throttles bulk HTTP file transfers while the desktop session's media
// path is congested.
//
// A large upload or download competes with the live screen stream for the same
// uplink. Without pacing, a multi-gigabyte transfer can starve the encoder and
// make the remote desktop unusable. The pacer yields bandwidth when the
// congestion controller reports a drop, then recovers gradually once the link
// is clear again, so a transfer never permanently caps itself.
type Pacer struct {
	mu sync.Mutex
	// Only the next throttled payload may borrow from the bucket. Otherwise
	// each later arrival increases the debt all earlier callers wait for.
	turn chan struct{}

	now func() time.Time

	capBytesPerSec float64
	lastChange     time.Time
	lastDecrease   time.Time
	congested      bool

	// tokens is a simple byte budget refilled at capBytesPerSec.
	tokens     float64
	lastRefill time.Time
}

// Pacer tuning. The starting cap is deliberately generous so an uncongested
// link runs at full speed, while the floor keeps a transfer from stalling
// completely when the desktop session is struggling.
const (
	pacerInitialCapBytesPerSec = 32 * 1024 * 1024 // 32 MiB/s — effectively unthrottled
	pacerMinCapBytesPerSec     = 2 * 1024 * 1024  // 2 MiB/s floor (keeps congested transfers brisk)
	pacerMaxCapBytesPerSec     = 32 * 1024 * 1024
	pacerDecreaseCooldown      = 500 * time.Millisecond
	pacerRecoveryDelay         = 2 * time.Second
	pacerRecoveryStepInterval  = time.Second
	pacerRecoveryFactor        = 1.5
	pacerCongestionFactor      = 0.5
	pacerMaxBurst              = 20 * time.Millisecond
	pacerMaxSingleWait         = 250 * time.Millisecond
)

// NewPacer returns a Pacer running unthrottled until congestion is reported.
func NewPacer() *Pacer {
	return newPacerWithClock(time.Now)
}

func newPacerWithClock(now func() time.Time) *Pacer {
	start := now()
	return &Pacer{
		now:            now,
		turn:           make(chan struct{}, 1),
		capBytesPerSec: pacerInitialCapBytesPerSec,
		lastChange:     start,
		// Zero so the very first congestion signal always applies; a host that
		// starts streaming and immediately congests must not be ignored for
		// half a second.
		lastDecrease: time.Time{},
		lastRefill:   start,
		tokens:       pacerInitialCapBytesPerSec * pacerMaxBurst.Seconds(),
	}
}

// NoteCongestion halves the current cap (never below the floor) and is safe to
// call on every encoder bitrate drop: a cooldown prevents a burst of drops from
// collapsing the transfer to the floor in a single frame.
func (p *Pacer) NoteCongestion() {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	p.congested = true
	if now.Sub(p.lastDecrease) < pacerDecreaseCooldown {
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

// NoteClear reports that the media path is no longer congested. The cap only
// starts recovering after a calm period and then grows geometrically, so a
// flapping link does not oscillate between full speed and the floor.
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

// CapBytesPerSec returns the current throughput ceiling.
func (p *Pacer) CapBytesPerSec() float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recoverLocked(p.now())
	return p.capBytesPerSec
}

// Throttled reports whether the pacer is currently holding transfers back.
func (p *Pacer) Throttled() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recoverLocked(p.now())
	return p.capBytesPerSec < pacerMaxCapBytesPerSec
}

// Wait blocks until n bytes may be transferred under the current cap, or until
// ctx is cancelled. It returns ctx.Err() when cancelled.
//
// The bytes are charged against a shared token bucket exactly once, so
// concurrent transfers divide one budget instead of each sleeping for the full
// duration. Sleeping is sliced so a cancelled context is honoured promptly even
// for a multi-gigabyte charge.
func (p *Pacer) Wait(ctx context.Context, n int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if n <= 0 {
		return nil
	}

	// An unthrottled pacer must not add latency to the common case.
	if !p.Throttled() {
		return nil
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case p.turn <- struct{}{}:
		defer func() { <-p.turn }()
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
			// Refund the unconsumed charge so aborted/forged requests cannot
			// poison the shared token bucket for other transfers.
			p.mu.Lock()
			p.refillLocked(p.now())
			p.tokens += float64(n)
			burst := p.capBytesPerSec * pacerMaxBurst.Seconds()
			if p.tokens > burst {
				p.tokens = burst
			}
			p.mu.Unlock()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// deficit returns the outstanding byte debt and the cap currently in force.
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
