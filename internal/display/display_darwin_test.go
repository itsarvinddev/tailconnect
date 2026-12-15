//go:build darwin

package display

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Opt-in native smoke test: it only creates/changes/removes its own virtual
// displays, and verifies physical display modes remain unchanged.
func TestNativeVirtualDisplayLifecycle(t *testing.T) {
	path := os.Getenv("TAILASSIST_TEST_NATIVE_DISPLAY")
	if path == "" {
		t.Skip("set TAILASSIST_TEST_NATIVE_DISPLAY to the built helper for a native smoke test")
	}
	b := &darwinBackend{path: path}
	defer b.close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	before, err := b.status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []Mode{{1280, 720, 1, 60}, {1280, 720, 2, 120}, {1280, 720, 2, 60}} {
		d, err := b.create(ctx, mode)
		if err != nil {
			t.Fatalf("create %+v: %v", mode, err)
		}
		if !d.Virtual || !modeMatches(d.Current, mode) {
			t.Fatalf("created %+v, wanted %+v", d, mode)
		}
		selected := mode
		for _, available := range d.Modes {
			if available.Width < mode.Width && available.Height < mode.Height && available.Scale == mode.Scale && available.Validate() == nil {
				selected = available
				break
			}
		}
		if err := b.setMode(ctx, d.ID, selected); err != nil {
			t.Fatalf("change own mode from %+v to %+v: %v", mode, selected, err)
		}
		changed, err := b.status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range changed.Displays {
			if entry.ID == d.ID && !modeMatches(entry.Current, selected) {
				t.Fatalf("selected mode was not applied: %+v", entry.Current)
			}
		}
		if err := b.remove(ctx, d.ID); err != nil {
			t.Fatalf("remove own output: %v", err)
		}
		t.Logf("created, selected and removed %+v", mode)
	}
	// Deleting one managed output must preserve another output's owner process.
	first, err := b.create(ctx, Mode{1280, 720, 1, 60})
	if err != nil {
		t.Fatal(err)
	}
	second, err := b.create(ctx, Mode{1280, 720, 2, 60})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.remove(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	after, err := b.status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range after.Displays {
		if d.ID == second.ID && d.Virtual && modeMatches(d.Current, second.Current) {
			found = true
		}
	}
	if !found {
		t.Fatalf("removing output %s invalidated output %s", first.ID, second.ID)
	}
	if err := b.remove(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	after, err = b.status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, original := range before.Displays {
		for _, d := range after.Displays {
			if d.ID == original.ID && !modeMatches(d.Current, original.Current) {
				t.Errorf("physical display %s changed from %+v to %+v", d.ID, original.Current, d.Current)
			}
		}
	}
}

func TestDarwinSetModeTimeoutPreservesOwnerAndPrunesExited(t *testing.T) {
	helper := filepath.Join(t.TempDir(), "mock-display")
	script := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"action":"create"'*)
      printf '{"data":{"id":"42","name":"TailConnect virtual display 42","virtual":true,"current":{"width":1280,"height":720,"scale":1,"refresh_hz":60},"modes":[]}}\n'
      ;;
    *'"action":"mode"'*)
      sleep 0.15
      printf '{"data":{}}\n'
      ;;
    *'"action":"remove"'*)
      printf '{"data":{}}\n'
      ;;
    *)
      printf '{"error":"unexpected"}\n'
      ;;
  esac
done
`
	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	b := &darwinBackend{path: helper}
	defer b.close()

	d, err := b.create(context.Background(), Mode{1280, 720, 1, 60})
	if err != nil || d.ID != "42" {
		t.Fatalf("create = (%+v, %v)", d, err)
	}
	owner := b.owned["42"]
	if owner == nil || !owner.running() {
		t.Fatal("expected running owner process")
	}

	shortCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	err = b.setMode(shortCtx, "42", Mode{1920, 1080, 1, 60})
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if !owner.running() {
		t.Fatal("setMode timeout must not kill owned virtual display process")
	}
	if b.owned["42"] != owner {
		t.Fatal("owner entry must remain registered after timeout")
	}

	// Subsequent remove must drain the late mode reply and succeed cleanly.
	if err := b.remove(context.Background(), "42"); err != nil {
		t.Fatalf("remove after timed-out setMode failed: %v", err)
	}

	// Dead owner processes must be pruned in remove() and setMode().
	d2, err := b.create(context.Background(), Mode{1280, 720, 1, 60})
	if err != nil {
		t.Fatal(err)
	}
	_ = b.owned[d2.ID].cmd.Process.Kill()
	<-b.owned[d2.ID].done
	if err := b.remove(context.Background(), d2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove of dead owner = %v, want ErrNotFound", err)
	}
	if _, exists := b.owned[d2.ID]; exists {
		t.Fatal("dead owner was not pruned from owned map")
	}
}
