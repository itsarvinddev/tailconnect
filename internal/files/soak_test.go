package files

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Use real files and the actual periodic timers, with one minute of virtual
// time between bursts. This exercises many expiry and descriptor-lease cycles
// without turning normal test runs into wall-clock endurance tests.
func TestStagingSoakVirtualFourHours(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runStagingSoak(t, 4*time.Hour, time.Minute, true)
	})
}

// TAILASSIST_FILE_SOAK=2h go test -race -count=1 -timeout=2h5m -run '^TestStagingSoakWallClock$' ./internal/files
// Keep the payload writes below 24 MiB regardless of the requested duration.
// All I/O stays inside the test's disposable directory, including clipboard
// file imports. No system clipboard, network or destination folders are used.
func TestStagingSoakWallClock(t *testing.T) {
	raw := os.Getenv("TAILASSIST_FILE_SOAK")
	if raw == "" {
		t.Skip("set TAILASSIST_FILE_SOAK to a Go duration for a real-time run")
	}
	duration, err := time.ParseDuration(raw)
	if err != nil || duration < time.Second || duration > 24*time.Hour {
		t.Fatal("TAILASSIST_FILE_SOAK must be between 1s and 24h")
	}
	interval := max(duration/1800, min(5*time.Second, duration/10))
	runStagingSoak(t, duration, interval, false)
}

func runStagingSoak(t *testing.T, duration, step time.Duration, virtual bool) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const size = 4096
	payload := bytes.Repeat([]byte("tail"), size/4)
	source := filepath.Join(dir, "source")
	if err := os.WriteFile(source, payload, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	wantHash := hex.EncodeToString(sum[:])
	m := managedStoreForSoak(t, dir, step, size)
	var pinned *StagedFile
	defer func() {
		if pinned != nil {
			_ = pinned.Close()
		}
	}()
	verify := func(f *StagedFile) {
		t.Helper()
		data, err := io.ReadAll(f)
		if err != nil || !bytes.Equal(data, payload) {
			t.Errorf("download verification failed: %v (%d bytes)", err, len(data))
		}
		if err := f.Close(); err != nil {
			t.Errorf("close download: %v", err)
		}
	}
	start := time.Now()
	nextReport := time.Minute
	cycles := 0
	peakBytes := int64(0)
	peakRecords, peakLeases := 0, 0
	for cycles < 1800 && time.Since(start) < duration {
		if cycles%7 == 6 && pinned != nil {
			verify(pinned)
			pinned = nil
		}
		tr, err := m.CreateOffer(Offer{RoomID: "upload", FileName: "payload", SizeBytes: size, ExpectedHash: wantHash})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = m.Approve(tr.ID); err != nil {
			t.Fatal(err)
		}
		for off := 0; off < size; off += size / 2 {
			if _, err = m.WriteChunk(tr.ID, int64(off), payload[off:off+size/2]); err != nil {
				t.Fatal(err)
			}
		}
		if done, err := m.Finalize(tr.ID); err != nil || done.ComputedSHA256 != wantHash {
			t.Fatalf("finalize: %v", err)
		}
		if cycles%7 == 0 {
			pinned, _, err = m.OpenStagedFile(tr.ID)
			if err != nil {
				t.Fatal(err)
			}
		}

		// Read the current file while unrelated transfers are registered,
		// abandoned, imported and cancelled in two other rooms.
		var readers sync.WaitGroup
		for range 3 {
			readers.Go(func() {
				f, _, err := m.OpenStagedFile(tr.ID)
				if err != nil {
					t.Errorf("open download: %v", err)
					return
				}
				verify(f)
			})
		}
		clip, clipErr := m.ImportLocalFile(t.Context(), "clipboard", "host", source)
		readers.Wait()
		if clipErr != nil || clip.ComputedSHA256 != wantHash {
			t.Fatalf("clipboard import: %v", clipErr)
		}
		if _, err := m.SetClipboardRecipients(clip.ID, []string{"viewer"}); err != nil {
			t.Fatal(err)
		}
		for i := range 2 {
			pending := stagedOffer(t, m, "partial", size)
			if _, err = m.WriteChunk(pending.ID, 0, payload[:size/2]); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				if _, err = m.Cancel(pending.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
		usage := m.Usage()
		peakBytes = max(peakBytes, usage.ReservedBytes)
		peakLeases = max(peakLeases, len(m.cachedStages))
		peakRecords = max(peakRecords, usage.Transfers)
		if usage.ReservedBytes > usage.MaxBytes || usage.Transfers > usage.MaxTransfers || peakLeases > 5 {
			t.Fatalf("unbounded resources at cycle %d: %+v, %d cached files", cycles, usage, peakLeases)
		}
		cycles++
		if elapsed := time.Since(start); !virtual && elapsed >= nextReport {
			t.Logf("elapsed=%s cycles=%d records=%d reserved=%d cached=%d",
				elapsed.Round(time.Second), cycles, usage.Transfers, usage.ReservedBytes, len(m.cachedStages))
			nextReport = (elapsed/time.Minute + 1) * time.Minute
		}
		time.Sleep(min(step, duration-time.Since(start)))
		if virtual {
			synctest.Wait()
		}
	}
	if pinned != nil {
		verify(pinned)
		pinned = nil
	}
	// Advance past the final retention window for virtual runs. The manual
	// close of a real-time run should not prolong a requested multi-hour soak.
	if virtual {
		if time.Since(start) != duration || cycles != 240 {
			t.Fatalf("virtual duration %s, cycles %d", time.Since(start), cycles)
		}
		time.Sleep(6 * step)
		synctest.Wait()
		if usage := m.Usage(); usage.Transfers != 0 || usage.ReservedBytes != 0 || len(m.cachedStages) > 0 || len(m.byRoom) > 0 {
			t.Fatalf("store failed to drain: %+v", usage)
		}
		if entries, err := os.ReadDir(m.stagingDir); err != nil || len(entries) != 0 {
			t.Fatalf("staged files after drain: %d, %v", len(entries), err)
		}
	}
	if got, err := os.ReadFile(source); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("clipboard source changed: %v", err)
	}
	t.Logf("duration %s, cycles %d, maximum records %d, reserved bytes %d, cached writers %d", duration, cycles, peakRecords, peakBytes, peakLeases)
}

func managedStoreForSoak(t *testing.T, dir string, step time.Duration, size int64) *Manager {
	t.Helper()
	m, err := NewManagerWithPolicy(filepath.Join(dir, "staging"), size, StagingPolicy{
		MaxBytes: 32 * size, MaxTransfers: 32, IdleTTL: 3 * step, CompletedTTL: 5 * step, CleanupInterval: step,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	return m
}
