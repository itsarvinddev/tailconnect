package files

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func managedStore(t *testing.T, dir string, policy StagingPolicy) *Manager {
	t.Helper()
	m, err := NewManagerWithPolicy(dir, 1024, policy)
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

func completeStage(t *testing.T, m *Manager) Transfer {
	t.Helper()
	tr := stagedOffer(t, m, "a", 4)
	if _, err := m.WriteChunk(tr.ID, 0, []byte("data")); err != nil {
		t.Fatal(err)
	}
	done, err := m.Finalize(tr.ID)
	if err != nil {
		t.Fatal(err)
	}
	return done
}

func TestStagingRetentionAutomaticallyExpiresIdleAndCompleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := managedStore(t, t.TempDir(), StagingPolicy{IdleTTL: time.Minute, CompletedTTL: 2 * time.Minute})
		m.SetDestinationDirs(DestinationDirs{Downloads: t.TempDir()})
		completed := completeStage(t, m)
		delivered, err := m.Deliver(completed.ID)
		if err != nil {
			t.Fatal(err)
		}
		partial := stagedOffer(t, m, "a", 6)
		if _, err := m.WriteChunk(partial.ID, 0, []byte("abc")); err != nil {
			t.Fatal(err)
		}
		if _, err := m.CreateOffer(Offer{RoomID: "b"}); err != nil {
			t.Fatal(err)
		}
		if got := m.Usage(); got.Transfers != 3 || got.ReservedBytes != 10 {
			t.Fatalf("initial usage %+v", got)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if _, err := os.Stat(partial.StagingPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("abandoned stage: %v", err)
		}
		if got := m.ListTransfersForRoom("a"); len(got) != 1 || got[0].ID != completed.ID {
			t.Fatalf("room index %+v", got)
		}
		if got := m.Usage(); got.Transfers != 1 || got.ReservedBytes != 4 {
			t.Fatalf("partial expiry %+v", got)
		}
		reader, _, err := m.OpenStagedFile(completed.ID)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if !m.IsCompleted(completed.ID) {
			t.Fatal("active download expired")
		}
		if data, err := io.ReadAll(reader); err != nil || string(data) != "data" {
			t.Fatalf("active reader: %q %v", data, err)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := m.Usage(); got.ReservedBytes != 0 || got.Transfers != 0 || len(m.byRoom) != 0 {
			t.Fatalf("expired usage %+v", got)
		}
		if data, err := os.ReadFile(delivered.DeliveredPath); err != nil || string(data) != "data" {
			t.Fatalf("destination: %q %v", data, err)
		}
		if entries, err := os.ReadDir(m.stagingDir); err != nil || len(entries) != 0 {
			t.Fatalf("leftover stages %v %v", entries, err)
		}
	})
}

func TestStageQuotaAndReaderPin(t *testing.T) {
	m := managedStore(t, t.TempDir(), StagingPolicy{MaxBytes: 4, MaxTransfers: 2})
	tr := completeStage(t, m)
	next := stagedOffer(t, m, "b", 4)
	reader, _, err := m.OpenStagedFile(tr.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Cancel(tr.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = m.WriteChunk(next.ID, 0, []byte("x")); !errors.Is(err, ErrStagingQuota) {
		t.Fatalf("quota overcommit %v", err)
	}
	if _, err = m.CreateOffer(Offer{}); !errors.Is(err, ErrTransferLimit) {
		t.Fatalf("admitted over limit: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = m.WriteChunk(next.ID, 0, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateOffer(Offer{}); err != nil {
		t.Fatal(err)
	}
	if len(m.ListTransfersForRoom("a")) != 0 || len(m.ListTransfers()) != 2 {
		t.Fatal("stale indexes reached limit")
	}
	if got := m.Usage(); got.ReservedBytes != 4 || got.Transfers != 2 {
		t.Fatalf("usage %+v", got)
	}
}

func TestStageQuotaConcurrentReservation(t *testing.T) {
	m := managedStore(t, t.TempDir(), StagingPolicy{MaxBytes: 15, MaxTransfers: 40})
	var wg sync.WaitGroup
	for range 40 {
		tr := stagedOffer(t, m, "a", 4)
		wg.Go(func() {
			if _, err := m.WriteChunk(tr.ID, 0, []byte("x")); err != nil && !errors.Is(err, ErrStagingQuota) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := m.Usage(); got.ReservedBytes != 12 || got.Transfers != 40 {
		t.Fatalf("overcommitted quota %+v", got)
	}
	for _, tr := range m.ListTransfers() {
		if _, err := m.Cancel(tr.ID); err != nil {
			t.Fatal(err)
		}
	}
	if m.Usage().ReservedBytes != 0 {
		t.Fatal("quota not refunded")
	}
}

func TestImportAndFailedStageShareQuota(t *testing.T) {
	dir := realTempDir(t)
	source := filepath.Join(dir, "source")
	if err := os.WriteFile(source, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	m := managedStore(t, dir, StagingPolicy{MaxBytes: 4})
	tr := stagedOffer(t, m, "room", 4)
	if err := os.WriteFile(tr.StagingPath, []byte("unowned"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.WriteChunk(tr.ID, 0, []byte("x")); err == nil || m.Usage().ReservedBytes != 0 {
		t.Fatalf("failed stage consumed capacity: %v", err)
	}
	copy, err := m.ImportLocalFile(t.Context(), "a", "host", source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.ImportLocalFile(t.Context(), "b", "host", source); !errors.Is(err, ErrStagingQuota) {
		t.Fatalf("second import got %v", err)
	}
	if _, err = m.Cancel(copy.ID); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(source); err != nil || string(data) != "data" {
		t.Fatalf("source file: %q %v", data, err)
	}
	if m.Usage().ReservedBytes != 0 {
		t.Fatal("quota not released on cancelled import")
	}
}

func TestRestartRecoveryHonorsDirectoryLeaseAndOwnership(t *testing.T) {
	dir := t.TempDir()
	m := managedStore(t, dir, StagingPolicy{})
	held := completeStage(t, m)
	partial := stagedOffer(t, m, "room", 4)
	if _, err := m.WriteChunk(partial.ID, 0, []byte("x")); err != nil {
		t.Fatal(err)
	}
	checkBusy := func() {
		t.Helper()
		other, err := NewManager(dir, 0)
		if other != nil {
			_ = other.Close()
		}
		if !errors.Is(err, ErrStagingBusy) {
			t.Fatalf("expected staging lease error, got %v", err)
		}
	}
	checkBusy()
	replaced := completeStage(t, m)
	if err := os.Rename(replaced.StagingPath, replaced.StagingPath+".old"); err != nil {
		t.Fatal(err)
	}
	untouched := []string{
		filepath.Join(dir, "tr_0000000000000000-legacy"),
		filepath.Join(m.stagingDir, "tr_0000000000000000.stage"),
		filepath.Join(m.stagingDir, "tr_0000000000000000.stage.owner"),
		replaced.StagingPath,
	}
	for _, path := range untouched {
		if err := os.WriteFile(path, []byte(strings.Repeat("z", 16)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	reader, _, err := m.OpenStagedFile(held.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	checkBusy()
	if _, err := m.WriteChunk(partial.ID, 1, []byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("closed upload: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	_ = managedStore(t, dir, StagingPolicy{})
	for _, stage := range []Transfer{held, partial} {
		for _, path := range []string{stage.StagingPath, stage.StagingPath + ownerSuffix} {
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("orphan remained: %s %v", path, err)
			}
		}
	}
	for _, path := range untouched {
		if data, err := os.ReadFile(path); err != nil || string(data) != strings.Repeat("z", 16) {
			t.Fatalf("removed unrelated file %s", path)
		}
	}
}

func TestStageStoreRejectsAliasedArea(t *testing.T) {
	base, other := t.TempDir(), t.TempDir()
	if err := os.Symlink(other, filepath.Join(base, stagingArea)); err != nil {
		t.Skip(err)
	}
	if m, err := NewManager(base, 0); err == nil {
		m.Close()
		t.Fatal("accepted symlinked staging area")
	}
}

func TestStagePinProtectsUnlinkedAndRecreatedPath(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "cancel"
		if restart {
			name = "restart"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			m := managedStore(t, dir, StagingPolicy{})
			tr := completeStage(t, m)
			original, err := os.Stat(tr.StagingPath)
			if err != nil {
				t.Fatal(err)
			}
			pin, err := os.Stat(tr.StagingPath + pinSuffix)
			if errors.Is(err, os.ErrNotExist) && len(m.descriptorPins) == 1 {
				t.Skip("volume lacks hard links")
			}
			if err != nil || !os.SameFile(pin, original) {
				t.Fatalf("missing identity pin: %v", err)
			}
			if err := os.Remove(tr.StagingPath); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(tr.StagingPath, []byte("fake"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(tr.StagingPath, original.ModTime(), original.ModTime()); err != nil {
				t.Fatal(err)
			}
			if f, _, err := m.OpenStagedFile(tr.ID); !errors.Is(err, ErrStageChanged) {
				if f != nil {
					_ = f.Close()
				}
				t.Fatalf("opened replacement: %v", err)
			}
			if restart {
				if err := m.Close(); err != nil {
					t.Fatal(err)
				}
				_ = managedStore(t, dir, StagingPolicy{})
			} else if _, err := m.Cancel(tr.ID); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(tr.StagingPath); err != nil || string(got) != "fake" {
				t.Fatalf("unrelated replacement changed: %q, %v", got, err)
			}
			for _, suffix := range []string{pinSuffix, ownerSuffix} {
				if _, err := os.Stat(tr.StagingPath + suffix); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("leaked %s after %s: %v", suffix, name, err)
				}
			}
		})
	}
}

func TestStageDescriptorFallbackCleanup(t *testing.T) {
	m := managedStore(t, t.TempDir(), StagingPolicy{})
	for _, name := range []string{"cancel.stage", "close.stage"} {
		if err := m.root.WriteFile(name, []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
		info, err := m.root.Lstat(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.pinDescriptor(name, info); err != nil {
			t.Fatal(err)
		}
		if _, err := m.ownedStageInfo(name, info); err != nil {
			t.Fatal(err)
		}
		if name == "cancel.stage" {
			if err := m.removeOwnedStage(name, info); err != nil {
				t.Fatal(err)
			}
		} else if err := m.Close(); err != nil {
			t.Fatal(err)
		}
		if len(m.descriptorPins) != 0 {
			t.Fatal("descriptor pin leaked")
		}
		if _, err := os.Stat(filepath.Join(m.stagingDir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("descriptor-pinned stage remained: %v", err)
		}
	}
}

func TestStageCleanupRetriesMissingPinAndPreservesForeignMarker(t *testing.T) {
	m := managedStore(t, t.TempDir(), StagingPolicy{MaxBytes: 4})
	tr := completeStage(t, m)
	if len(m.descriptorPins) != 0 {
		t.Skip("volume lacks hard links")
	}
	if err := os.Remove(tr.StagingPath + pinSuffix); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Cancel(tr.ID); !errors.Is(err, ErrStageChanged) || m.Usage().ReservedBytes != 4 {
		t.Fatalf("missing pin released quota: %+v, %v", m.Usage(), err)
	}
	if err := os.Link(tr.StagingPath, tr.StagingPath+pinSuffix); err != nil {
		t.Fatal(err)
	}
	foreign := ownerMagic + strings.Repeat("x", 16)
	if err := os.WriteFile(tr.StagingPath+ownerSuffix, []byte(foreign), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Cleanup(); err != nil || m.Usage().ReservedBytes != 0 {
		t.Fatalf("cleanup retry failed: %+v, %v", m.Usage(), err)
	}
	if got, err := os.ReadFile(tr.StagingPath + ownerSuffix); err != nil || string(got) != foreign {
		t.Fatalf("foreign marker removed: %q, %v", got, err)
	}
}

func TestStageStoreAdoptsAStagingAreaFromBeforeTheRename(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, legacyStagingArea)
	if err := os.Mkdir(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, legacyStagingLock), nil, 0600); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(base, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if info, err := os.Lstat(filepath.Join(base, stagingArea)); err != nil || !info.IsDir() {
		t.Fatalf("staging area after adoption: %v", err)
	}
	for _, gone := range []string{legacyStagingArea, legacyStagingLock} {
		if _, err := os.Lstat(filepath.Join(base, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s is still there: %v", gone, err)
		}
	}
}

func TestStageStoreIgnoresALegacyStagingAreaThatIsALink(t *testing.T) {
	base, other := t.TempDir(), t.TempDir()
	if err := os.Symlink(other, filepath.Join(base, legacyStagingArea)); err != nil {
		t.Skip("symlinks are not available")
	}
	m, err := NewManager(base, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if info, err := os.Lstat(filepath.Join(base, stagingArea)); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("staging area must be a new real folder: %v", err)
	}
	if info, err := os.Lstat(filepath.Join(base, legacyStagingArea)); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the linked legacy area was touched: %v", err)
	}
}

func TestStageStoreRefusesAStagingAreaAnOlderCopyStillHolds(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, legacyStagingArea), 0700); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(base, legacyStagingArea, "live.stage")
	if err := os.WriteFile(live, []byte("in progress"), 0600); err != nil {
		t.Fatal(err)
	}
	older, err := os.OpenFile(filepath.Join(base, legacyStagingLock), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer older.Close()
	if err := lockStaging(older); err != nil {
		t.Fatal(err)
	}
	if !StoreInUse(base) {
		t.Fatal("a held staging lock was not reported as in use")
	}
	if m, err := NewManager(base, 1<<20); !errors.Is(err, ErrStagingBusy) {
		if m != nil {
			_ = m.Close()
		}
		t.Fatalf("NewManager beside an older running copy = %v, want ErrStagingBusy", err)
	}
	if raw, err := os.ReadFile(live); err != nil || string(raw) != "in progress" {
		t.Fatalf("the older copy's transfer was touched: %q, %v", raw, err)
	}
	if _, err := os.Lstat(filepath.Join(base, legacyStagingLock)); err != nil {
		t.Fatalf("the older copy's lock was removed: %v", err)
	}
}

func TestStoreInUseIsFalseForAnIdleFolder(t *testing.T) {
	base := t.TempDir()
	if StoreInUse(base) || StoreInUse(filepath.Join(base, "missing")) {
		t.Fatal("an idle folder was reported as in use")
	}
	if err := os.WriteFile(filepath.Join(base, legacyStagingLock), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if StoreInUse(base) {
		t.Fatal("an unheld lock file was reported as in use")
	}
}
