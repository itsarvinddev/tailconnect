package capture

import (
	"context"
	"testing"
)

func TestSuperviseAudioRestartsWithinItsBudget(t *testing.T) {
	runs := 0
	superviseAudio(t.Context(), 0, func() bool { runs++; return true })
	if runs != audioRestartLimit {
		t.Fatalf("runs = %d, want %d", runs, audioRestartLimit)
	}

	runs = 0
	superviseAudio(t.Context(), 0, func() bool { runs++; return false })
	if runs != 1 {
		t.Fatalf("audio that is unavailable was started %d times", runs)
	}

	runs = 0
	ctx, cancel := context.WithCancel(t.Context())
	superviseAudio(ctx, 0, func() bool { runs++; cancel(); return true })
	if runs != 1 {
		t.Fatalf("audio restarted after the share stopped: %d runs", runs)
	}
}
