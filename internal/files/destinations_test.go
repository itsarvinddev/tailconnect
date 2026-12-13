package files

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseDestination(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want Destination
	}{
		{"", DestinationDownloads},
		{"downloads", DestinationDownloads},
		{"Downloads", DestinationDownloads},
		{" desktop ", DestinationDesktop},
		{"clipboard", DestinationClipboard},
	}
	for _, tc := range cases {
		got, err := ParseDestination(tc.in)
		if err != nil {
			t.Fatalf("ParseDestination(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("ParseDestination(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	for _, bad := range []string{"root", "/etc", "..", "downloads/../etc"} {
		if _, err := ParseDestination(bad); err == nil {
			t.Fatalf("ParseDestination(%q) should have failed", bad)
		}
	}
}

func TestParseSafeRelativePath(t *testing.T) {
	t.Parallel()

	valid := []struct {
		in   string
		want string
	}{
		{"file.txt", "file.txt"},
		{"folder/file.txt", "folder/file.txt"},
		{"a/b/c/d.png", "a/b/c/d.png"},
		{"folder name/файл.txt", "folder name/файл.txt"},
	}
	for _, tc := range valid {
		got, err := ParseSafeRelativePath(tc.in)
		if err != nil {
			t.Fatalf("ParseSafeRelativePath(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("ParseSafeRelativePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"",
		"/absolute",
		"trailing/",
		"back\\slash",
		"../escape",
		"folder/../../escape",
		"folder/./file",
		"folder//file",
		"drive:letter",
		"folder/file:name",
		"control\x00char",
		strings.Repeat("a/", MaxRelativePathDepth+1) + "f",
		strings.Repeat("x", MaxSegmentBytes+1),
		strings.Repeat("a/", 600) + strings.Repeat("b", 600),
	}
	for _, in := range invalid {
		if _, err := ParseSafeRelativePath(in); err == nil {
			t.Fatalf("ParseSafeRelativePath(%q) should have failed", in)
		}
	}
}

func TestDeliverRoutesToConfiguredDestination(t *testing.T) {
	t.Parallel()

	staging := t.TempDir()
	downloads := t.TempDir()
	desktop := t.TempDir()

	m, err := NewManager(staging, 1<<20)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	m.SetDestinationDirs(DestinationDirs{Downloads: downloads, Desktop: desktop})

	tr, err := m.CreateOffer(Offer{
		RoomID:      "rm_1",
		FileName:    "report.pdf",
		SizeBytes:   5,
		Destination: DestinationDesktop,
	})
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	if tr.Destination != string(DestinationDesktop) {
		t.Fatalf("destination = %q, want %q", tr.Destination, DestinationDesktop)
	}
	if _, err := m.Approve(tr.ID); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if _, err := m.WriteChunk(tr.ID, 0, []byte("hello")); err != nil {
		t.Fatalf("WriteChunk: %v", err)
	}
	if _, err := m.Finalize(tr.ID); err != nil {
		t.Fatalf("Finalize: %v", err)
	}

	delivered, err := m.Deliver(tr.ID)
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if delivered.DeliveredPath == "" {
		t.Fatal("expected a delivered path")
	}
	if filepath.Dir(delivered.DeliveredPath) != filepath.Clean(desktop) {
		t.Fatalf("delivered to %s, want inside %s", delivered.DeliveredPath, desktop)
	}
	data, err := os.ReadFile(delivered.DeliveredPath)
	if err != nil {
		t.Fatalf("read delivered file: %v", err)
	}
	if string(data) != "hello" {
		t.Fatalf("delivered content = %q, want %q", data, "hello")
	}
	// The staged copy must survive so downloads still work.
	if _, err := m.ReadChunk(tr.ID, 0, 16); err != nil {
		t.Fatalf("staged file should remain readable: %v", err)
	}
}

func TestDeliverPreservesFolderStructure(t *testing.T) {
	t.Parallel()

	staging := t.TempDir()
	downloads := t.TempDir()

	m, err := NewManager(staging, 1<<20)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	m.SetDestinationDirs(DestinationDirs{Downloads: downloads})

	tr, err := m.CreateOffer(Offer{
		FileName:     "photo.png",
		SizeBytes:    3,
		Destination:  DestinationDownloads,
		RelativePath: "trip/2026/photo.png",
	})
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	if tr.RelativePath != "trip/2026/photo.png" {
		t.Fatalf("relative path = %q", tr.RelativePath)
	}
	if _, err := m.Approve(tr.ID); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if _, err := m.WriteChunk(tr.ID, 0, []byte("abc")); err != nil {
		t.Fatalf("WriteChunk: %v", err)
	}
	if _, err := m.Finalize(tr.ID); err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	delivered, err := m.Deliver(tr.ID)
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}

	want := filepath.Join(downloads, "trip", "2026", "photo.png")
	if delivered.DeliveredPath != want {
		t.Fatalf("delivered to %s, want %s", delivered.DeliveredPath, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("expected file at %s: %v", want, err)
	}
}

func TestDeliverNeverOverwritesAndNeverEscapesRoot(t *testing.T) {
	t.Parallel()

	staging := t.TempDir()
	downloads := t.TempDir()

	m, err := NewManager(staging, 1<<20)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	m.SetDestinationDirs(DestinationDirs{Downloads: downloads})

	existing := filepath.Join(downloads, "dup.txt")
	if err := os.WriteFile(existing, []byte("original"), 0o600); err != nil {
		t.Fatalf("seed existing file: %v", err)
	}

	tr, err := m.CreateOffer(Offer{FileName: "dup.txt", SizeBytes: 3, Destination: DestinationDownloads})
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	if _, err := m.Approve(tr.ID); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if _, err := m.WriteChunk(tr.ID, 0, []byte("new")); err != nil {
		t.Fatalf("WriteChunk: %v", err)
	}
	if _, err := m.Finalize(tr.ID); err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	delivered, err := m.Deliver(tr.ID)
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}

	if delivered.DeliveredPath == existing {
		t.Fatal("Deliver must never overwrite an existing file")
	}
	if got, _ := os.ReadFile(existing); string(got) != "original" {
		t.Fatalf("existing file was modified: %q", got)
	}
	if filepath.Dir(delivered.DeliveredPath) != filepath.Clean(downloads) {
		t.Fatalf("delivered outside the destination root: %s", delivered.DeliveredPath)
	}
}

func TestCreateOfferRejectsUnsafeRelativePath(t *testing.T) {
	t.Parallel()

	m, err := NewManager(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if _, err := m.CreateOffer(Offer{FileName: "x", RelativePath: "../../etc/passwd"}); err == nil {
		t.Fatal("expected traversal to be rejected at offer time")
	}
	if _, err := m.CreateOffer(Offer{FileName: "x", Destination: Destination("root")}); err == nil {
		t.Fatal("expected an unknown destination to be rejected")
	}
}

func TestDeliverIsNoOpWithoutConfiguredDestinations(t *testing.T) {
	t.Parallel()

	staging := t.TempDir()
	m, err := NewManager(staging, 1<<20)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	tr, err := m.CreateOffer(Offer{FileName: "x.txt", SizeBytes: 1})
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	if _, err := m.Approve(tr.ID); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if _, err := m.WriteChunk(tr.ID, 0, []byte("x")); err != nil {
		t.Fatalf("WriteChunk: %v", err)
	}
	if _, err := m.Finalize(tr.ID); err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	delivered, err := m.Deliver(tr.ID)
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if delivered.DeliveredPath != "" {
		t.Fatalf("expected no delivery without configured destinations, got %q", delivered.DeliveredPath)
	}
}

func TestPacerUnthrottledByDefault(t *testing.T) {
	t.Parallel()

	p := NewPacer()
	if p.Throttled() {
		t.Fatal("a fresh pacer must not throttle")
	}
	start := time.Now()
	if err := p.Wait(context.Background(), 8<<20); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("unthrottled Wait slept for %s", elapsed)
	}
}

func TestPacerYieldsUnderCongestionAndRecovers(t *testing.T) {
	t.Parallel()

	p := NewPacer()
	p.NoteCongestion()

	if !p.Throttled() {
		t.Fatal("expected the pacer to throttle after congestion")
	}
	if got := p.CapBytesPerSec(); got != pacerInitialCapBytesPerSec*pacerCongestionFactor {
		t.Fatalf("cap after one congestion event = %v", got)
	}

	// Repeated congestion inside the cooldown must not collapse the cap further.
	for i := 0; i < 5; i++ {
		p.NoteCongestion()
	}
	if got := p.CapBytesPerSec(); got != pacerInitialCapBytesPerSec*pacerCongestionFactor {
		t.Fatalf("cooldown violated: cap = %v", got)
	}

	// Waiting must now actually block for a large payload.
	start := time.Now()
	if err := p.Wait(context.Background(), 1<<20); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if elapsed := time.Since(start); elapsed < time.Millisecond {
		t.Fatalf("throttled Wait returned immediately (%s)", elapsed)
	}
}

func TestPacerRespectsContextCancellation(t *testing.T) {
	t.Parallel()

	p := NewPacer()
	p.NoteCongestion()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Wait(ctx, 64<<20); err == nil {
		t.Fatal("expected Wait to honour a cancelled context")
	}
}

func TestPacerFloorIsNeverBelowMinimum(t *testing.T) {
	t.Parallel()

	base := time.Now()
	now := base
	p := newPacerWithClock(func() time.Time { return now })

	for i := 0; i < 20; i++ {
		p.NoteCongestion()
		now = now.Add(pacerDecreaseCooldown + time.Millisecond)
	}
	if got := p.CapBytesPerSec(); got < pacerMinCapBytesPerSec {
		t.Fatalf("cap %v fell below the floor %v", got, pacerMinCapBytesPerSec)
	}
	if got := p.CapBytesPerSec(); got != pacerMinCapBytesPerSec {
		t.Fatalf("cap = %v, want the floor %v", got, pacerMinCapBytesPerSec)
	}
}

func TestPacerRecoversAfterCalm(t *testing.T) {
	t.Parallel()

	base := time.Now()
	now := base
	p := newPacerWithClock(func() time.Time { return now })

	p.NoteCongestion()
	throttled := p.CapBytesPerSec()
	if throttled >= pacerInitialCapBytesPerSec {
		t.Fatalf("congestion did not lower the cap: %v", throttled)
	}

	p.NoteClear()
	// Still inside the calm period.
	now = now.Add(pacerRecoveryDelay / 2)
	if got := p.CapBytesPerSec(); got != throttled {
		t.Fatalf("cap recovered too early: %v", got)
	}

	now = now.Add(pacerRecoveryDelay + 5*pacerRecoveryStepInterval)
	recovered := p.CapBytesPerSec()
	if recovered <= throttled {
		t.Fatalf("cap did not recover: %v -> %v", throttled, recovered)
	}

	now = now.Add(60 * time.Second)
	if got := p.CapBytesPerSec(); got != pacerMaxCapBytesPerSec {
		t.Fatalf("cap = %v, want the unthrottled maximum %v", got, pacerMaxCapBytesPerSec)
	}
	if p.Throttled() {
		t.Fatal("pacer should be unthrottled after full recovery")
	}
}

func TestPacerChargesEachPayloadOnlyOnce(t *testing.T) {
	t.Parallel()

	// The injected clock is mutated by the test goroutine while Wait reads it,
	// so guard it explicitly rather than relying on -race being off.
	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	p := newPacerWithClock(clock)
	p.NoteCongestion()

	// A single charge must converge: advancing the clock past the deficit ends
	// the wait instead of re-charging and looping forever.
	done := make(chan error, 1)
	go func() { done <- p.Wait(context.Background(), 1<<20) }()

	deadline := time.After(3 * time.Second)
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Wait: %v", err)
			}
			return
		case <-deadline:
			t.Fatal("Wait did not converge; the payload was charged more than once")
		default:
			advance(100 * time.Millisecond)
			time.Sleep(5 * time.Millisecond)
		}
	}
}

func TestParseDestinationAllowList(t *testing.T) {
	t.Parallel()

	all := parseDestinationAllowList("", false)
	if len(all) != 4 || !all[DestinationWindow] {
		t.Fatalf("an unset variable must enable every zone, got %v", all)
	}

	for _, raw := range []string{"", "none", "NONE", "  none  "} {
		if got := parseDestinationAllowList(raw, true); len(got) != 0 {
			t.Fatalf("%q must disable delivery, got %v", raw, got)
		}
	}

	got := parseDestinationAllowList("downloads, clipboards, desktop", true)
	if !got[DestinationDownloads] || !got[DestinationDesktop] {
		t.Fatalf("expected downloads and desktop, got %v", got)
	}
	if got[DestinationClipboard] {
		t.Fatal("an unknown zone must be ignored, not enabled")
	}

	single := parseDestinationAllowList("clipboard", true)
	if len(single) != 1 || !single[DestinationClipboard] {
		t.Fatalf("expected only clipboard, got %v", single)
	}
}

func TestResolveDestinationDirsHonoursAllowList(t *testing.T) {
	t.Setenv(DestinationEnvVar, "none")
	if dirs := ResolveDestinationDirs(); dirs.Configured() {
		t.Fatalf("none must disable every drop zone, got %+v", dirs)
	}

	t.Setenv(DestinationEnvVar, "downloads")
	dirs := ResolveDestinationDirs()
	if dirs.Downloads == "" {
		t.Fatal("downloads should resolve when explicitly enabled")
	}
	if dirs.Desktop != "" || dirs.Clipboard != "" || dirs.Window != "" {
		t.Fatalf("only downloads was enabled, got %+v", dirs)
	}
}

func TestWindowZoneRequiresClipboardZone(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv(DestinationEnvVar, "window")
	if dirs := ResolveDestinationDirs(); dirs.Window != "" || dirs.Clipboard != "" {
		t.Fatalf("window without clipboard must stay disabled, got %+v", dirs)
	}
	t.Setenv(DestinationEnvVar, "clipboard")
	if dirs := ResolveDestinationDirs(); dirs.Window != "" || dirs.Clipboard == "" {
		t.Fatalf("clipboard alone must not enable window, got %+v", dirs)
	}
	t.Setenv(DestinationEnvVar, "clipboard,window")
	dirs := ResolveDestinationDirs()
	if dirs.Window == "" || dirs.Window != dirs.Clipboard || dirs.Dir(DestinationWindow) != dirs.Clipboard {
		t.Fatalf("window must share the clipboard staging folder, got %+v", dirs)
	}
	if dest, err := ParseDestination(" Window "); err != nil || dest != DestinationWindow {
		t.Fatalf("ParseDestination(window) = %q, %v", dest, err)
	}
}

func TestDeliveryCannotEscapeThroughDestinationSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skip(err)
	}
	manager, err := NewManager(t.TempDir(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetDestinationDirs(DestinationDirs{Downloads: root})
	tr, err := manager.CreateOffer(Offer{FileName: "report.txt", SizeBytes: 3, Destination: DestinationDownloads, RelativePath: "escape/report.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = manager.Approve(tr.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = manager.WriteChunk(tr.ID, 0, []byte("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err = manager.Finalize(tr.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = manager.Deliver(tr.ID); err == nil {
		t.Fatal("symlink escape succeeded")
	}
	if _, err = os.Stat(filepath.Join(outside, "report.txt")); !os.IsNotExist(err) {
		t.Fatalf("file escaped destination: %v", err)
	}
}
