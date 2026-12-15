package display

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// restorableFake behaves like a backend whose displays die with the process.
type restorableFake struct {
	next    int
	owned   map[string]Mode
	failFor map[int]bool // widths whose create fails
	creates []Mode
}

func newRestorableFake() *restorableFake {
	return &restorableFake{owned: map[string]Mode{}, failFor: map[int]bool{}}
}

func (b *restorableFake) status(context.Context) (Status, error) { return Status{}, nil }
func (b *restorableFake) create(_ context.Context, m Mode) (Display, error) {
	b.creates = append(b.creates, m)
	if b.failFor[m.Width] {
		return Display{}, errors.New("helper refused")
	}
	b.next++
	id := fmt.Sprintf("v%d", b.next)
	b.owned[id] = m
	return Display{ID: id, Name: "TailConnect virtual display", Virtual: true, Current: m}, nil
}
func (b *restorableFake) remove(_ context.Context, id string) error {
	if _, ok := b.owned[id]; !ok {
		return ErrNotFound
	}
	delete(b.owned, id)
	return nil
}
func (b *restorableFake) setMode(_ context.Context, id string, m Mode) error {
	if _, ok := b.owned[id]; !ok {
		return ErrNotFound
	}
	b.owned[id] = m
	return nil
}
func (b *restorableFake) close() error { clear(b.owned); return nil }
func (b *restorableFake) ownedVirtualIDs() []string {
	ids := make([]string, 0, len(b.owned))
	for id := range b.owned {
		ids = append(ids, id)
	}
	return ids
}

func readSpecs(t *testing.T, dir string) []VirtualSpec {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, VirtualDisplaysFileName))
	if err != nil {
		t.Fatalf("read specs: %v", err)
	}
	var file virtualSpecFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decode specs: %v", err)
	}
	return file.Displays
}

func TestVirtualDisplaySpecsRoundTripAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	first := &Manager{backend: newRestorableFake()}
	first.RestoreVirtualDisplays(ctx, dir)

	hidpi := Mode{Width: 1920, Height: 1080, Scale: 2, RefreshHz: 60}
	plain := Mode{Width: 1280, Height: 720, Scale: 1, RefreshHz: 30}
	for _, m := range []Mode{hidpi, plain} {
		if _, err := first.Create(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := first.Create(Transient(ctx), Mode{Width: 1024, Height: 768, Scale: 1, RefreshHz: 60}); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	specs := readSpecs(t, dir)
	want := []VirtualSpec{
		{Width: 1920, Height: 1080, HiDPI: true, RefreshHz: 60, Name: "TailConnect virtual display"},
		{Width: 1280, Height: 720, RefreshHz: 30, Name: "TailConnect virtual display"},
	}
	if fmt.Sprint(specs) != fmt.Sprint(want) {
		t.Fatalf("persisted specs = %+v, want %+v", specs, want)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir, VirtualDisplaysFileName))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("file mode = %o", info.Mode().Perm())
		}
	}

	backend := newRestorableFake()
	second := &Manager{backend: backend}
	second.RestoreVirtualDisplays(ctx, dir)
	if len(backend.creates) != 2 || !modeMatches(backend.creates[0], hidpi) || !modeMatches(backend.creates[1], plain) {
		t.Fatalf("restored modes = %+v", backend.creates)
	}
	if got := readSpecs(t, dir); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("specs after restore = %+v", got)
	}
}

func TestRemovingVirtualDisplayForgetsItsSpec(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	m := &Manager{backend: newRestorableFake()}
	m.RestoreVirtualDisplays(ctx, dir)
	a, _ := m.Create(ctx, Mode{Width: 1920, Height: 1080, Scale: 1, RefreshHz: 60})
	if _, err := m.Create(ctx, Mode{Width: 1280, Height: 720, Scale: 1, RefreshHz: 60}); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	specs := readSpecs(t, dir)
	if len(specs) != 1 || specs[0].Width != 1280 {
		t.Fatalf("specs after remove = %+v", specs)
	}

	// A mode change on a persisted display is what comes back next time.
	b := newRestorableFake()
	restarted := &Manager{backend: b}
	restarted.RestoreVirtualDisplays(ctx, dir)
	if err := restarted.SetMode(ctx, "v1", Mode{Width: 1600, Height: 900, Scale: 2, RefreshHz: 60}); err != nil {
		t.Fatal(err)
	}
	specs = readSpecs(t, dir)
	if len(specs) != 1 || specs[0].Width != 1600 || !specs[0].HiDPI {
		t.Fatalf("specs after mode change = %+v", specs)
	}
}

func TestFailedVirtualDisplayRestoreIsDroppedNotRetried(t *testing.T) {
	dir := t.TempDir()
	data := `{"version":1,"displays":[` +
		`{"width":2560,"height":1440,"hidpi":false,"refresh_hz":60},` +
		`{"width":1920,"height":1080,"hidpi":true,"refresh_hz":60},` +
		`{"width":10,"height":10,"refresh_hz":60}]}`
	if err := os.WriteFile(filepath.Join(dir, VirtualDisplaysFileName), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	backend := newRestorableFake()
	backend.failFor[2560] = true
	m := &Manager{backend: backend}
	m.RestoreVirtualDisplays(context.Background(), dir)

	if len(backend.creates) != 2 {
		t.Fatalf("create attempts = %d, want one per valid spec", len(backend.creates))
	}
	specs := readSpecs(t, dir)
	if len(specs) != 1 || specs[0].Width != 1920 {
		t.Fatalf("specs after failed restore = %+v", specs)
	}

	// Calling again must not retry anything.
	m.RestoreVirtualDisplays(context.Background(), dir)
	if len(backend.creates) != 2 {
		t.Fatalf("restore ran twice: %d creates", len(backend.creates))
	}
}

func TestVirtualDisplayRestoreIgnoresCorruptFileAndClosedManager(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, VirtualDisplaysFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	backend := newRestorableFake()
	m := &Manager{backend: backend}
	m.RestoreVirtualDisplays(context.Background(), dir)
	if len(backend.creates) != 0 || len(readSpecs(t, dir)) != 0 {
		t.Fatalf("corrupt file produced displays: %+v", backend.creates)
	}

	closedBackend := newRestorableFake()
	closed := &Manager{backend: closedBackend}
	_ = closed.Close()
	if err := os.WriteFile(filepath.Join(dir, VirtualDisplaysFileName), []byte(`{"displays":[{"width":1920,"height":1080,"refresh_hz":60}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	closed.RestoreVirtualDisplays(context.Background(), dir)
	if len(closedBackend.creates) != 0 {
		t.Fatal("a closed manager re-created displays")
	}
}

func TestVirtualDisplayRestoreSkipsBackendsThatOutliveTheEngine(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, VirtualDisplaysFileName), []byte(`{"displays":[{"width":1920,"height":1080,"refresh_hz":60}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b := &countingBackend{}
	m := &Manager{backend: b}
	m.RestoreVirtualDisplays(context.Background(), dir)
	if b.calls != 0 {
		t.Fatalf("non-restorable backend called %d times", b.calls)
	}
}
