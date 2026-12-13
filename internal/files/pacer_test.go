package files

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestPacerServesEarlierChargesBeforeLaterOnes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := NewPacer()
		p.NoteCongestion() // 16 MiB/s
		p.tokens = 0
		start := time.Now()
		charge := func(ctx context.Context, n int) <-chan error {
			result := make(chan error, 1)
			go func() { result <- p.Wait(ctx, n) }()
			synctest.Wait()
			return result
		}
		first := charge(t.Context(), 1<<20)
		cancelCtx, cancel := context.WithCancel(t.Context())
		aborted := charge(cancelCtx, 4<<20)
		second := charge(t.Context(), 1<<20)
		cancel()
		if err := <-aborted; !errors.Is(err, context.Canceled) {
			t.Fatalf("queued cancellation: %v", err)
		}
		if err := <-first; err != nil || time.Since(start) != time.Second/16 {
			t.Fatalf("first wait charged later requests: %v, %v", time.Since(start), err)
		}
		if err := <-second; err != nil || time.Since(start) != time.Second/8 {
			t.Fatalf("second wait: %v, %v", time.Since(start), err)
		}
	})
}

func TestPacerHonorsCancelledUnthrottledRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := NewPacer().Wait(ctx, 128); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wait: %v", err)
	}
}
