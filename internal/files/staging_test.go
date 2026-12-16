package files

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stagedOffer(t *testing.T, m *Manager, room string, size int64) Transfer {
	t.Helper()
	tr, err := m.CreateOffer(Offer{RoomID: room, FileName: "data", SizeBytes: size})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Approve(tr.ID); err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestRoomIndexIncludesImportsAndReturnsIndependentSnapshots(t *testing.T) {
	// Imports refuse a path through a symbolic link, and macOS keeps
	// temporary folders under one (/var).
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	first := stagedOffer(t, m, "a", 0)
	other := stagedOffer(t, m, "b", 0)
	global := stagedOffer(t, m, "", 0)
	src := filepath.Join(dir, "local")
	if err := os.WriteFile(src, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	imported, err := m.ImportLocalFile(t.Context(), "a", "host", src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetClipboardRecipients(imported.ID, []string{"original"}); err != nil {
		t.Fatal(err)
	}
	list := m.ListTransfersForRoom(" a ")
	if len(list) != 2 || list[0].ID != imported.ID || list[1].ID != first.ID {
		t.Fatalf("incorrect room index: %+v", list)
	}
	if all := m.ListTransfers(); len(all) != 4 || all[0].ID != imported.ID || all[1].ID != global.ID || all[2].ID != other.ID {
		t.Fatalf("incorrect global index: %+v", all)
	}
	list[0].ClipboardRecipients[0] = "mutated"
	f, snap, err := m.OpenStagedFile(imported.ID)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	snap.ClipboardRecipients[0] = "mutated"
	if got := m.ListTransfersForRoom("a")[0].ClipboardRecipients[0]; got != "original" {
		t.Fatalf("snapshot mutated the stored audience to %q", got)
	}
}

func TestStagingRejectsOccupiedPathAndNeverRemovesIt(t *testing.T) {
	m, err := NewManager(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	for _, size := range []int64{0, 1} {
		tr := stagedOffer(t, m, "room", size)
		if err := os.WriteFile(tr.StagingPath, []byte("untouched"), 0600); err != nil {
			t.Fatal(err)
		}
		if size == 0 {
			_, err = m.Finalize(tr.ID)
		} else {
			_, err = m.WriteChunk(tr.ID, 0, []byte("x"))
		}
		if err == nil {
			t.Errorf("accepted preexisting file for size %d", size)
		}
		if _, err := m.Cancel(tr.ID); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(tr.StagingPath); err != nil || string(got) != "untouched" {
			t.Errorf("unowned file changed or deleted: %q %v", got, err)
		}
	}
}

func TestStagingValidatesStateAndActualSize(t *testing.T) {
	m, err := NewManager(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	for _, write := range []bool{false, true} {
		empty := stagedOffer(t, m, "room", 0)
		if write {
			if _, err := m.WriteChunk(empty.ID, 0, nil); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := m.Finalize(empty.ID); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(empty.StagingPath); err != nil || info.Size() != 0 {
			t.Fatalf("empty file not staged: %v", err)
		}
	}
	tr := stagedOffer(t, m, "room", 4)
	if _, err := m.WriteChunk(tr.ID, 0, nil); err == nil {
		t.Error("empty non-final chunk accepted")
	}
	if _, err := m.WriteChunk(tr.ID, 0, []byte("test")); err != nil {
		t.Fatal(err)
	}
	if f, _, err := m.OpenStagedFile(tr.ID); !errors.Is(err, ErrTransferNotAllowed) {
		if f != nil {
			_ = f.Close()
		}
		t.Error("opened unverified download")
	}
	if err := os.Truncate(tr.StagingPath, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Finalize(tr.ID); err == nil {
		t.Fatal("marked a truncated stage complete")
	}
	if got, err := m.GetTransfer(tr.ID); err != nil || got.Status != StatusRejected {
		t.Fatalf("truncated stage left resumable: %+v %v", got, err)
	}
	if _, err := os.Stat(tr.StagingPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("truncated stage was not cleaned up: %v", err)
	}
}

func TestCompletedStageReplacementCannotBeDownloadedOrDelivered(t *testing.T) {
	m, err := NewManager(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	m.SetDestinationDirs(DestinationDirs{Downloads: t.TempDir()})
	tr := stagedOffer(t, m, "room", 4)
	if _, err := m.WriteChunk(tr.ID, 0, []byte("test")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Finalize(tr.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tr.StagingPath, tr.StagingPath+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tr.StagingPath, []byte("fake"), 0600); err != nil {
		t.Fatal(err)
	}
	if f, _, err := m.OpenStagedFile(tr.ID); err == nil {
		_ = f.Close()
		t.Error("opened replacement")
	}
	if _, err := m.ReadChunk(tr.ID, 0, 4); err == nil {
		t.Error("read replacement")
	}
	if _, err := m.Deliver(tr.ID); err == nil {
		t.Error("delivered replacement")
	}
	if _, err := m.Cancel(tr.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tr.StagingPath); err != nil {
		t.Error("removed replacement")
	}
}

func TestOfferValidatesOptionalDigestBeforeRegistration(t *testing.T) {
	m, err := NewManager(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{"abc", strings.Repeat("x", 64), strings.Repeat("0", 65)} {
		if _, err := m.CreateOffer(Offer{ExpectedHash: hash}); err == nil {
			t.Error("accepted invalid digest")
		}
	}
	tr, err := m.CreateOffer(Offer{ExpectedHash: strings.Repeat("AB", 32)})
	if err != nil || tr.ExpectedSHA256 != strings.Repeat("ab", 32) || len(m.ListTransfers()) != 1 {
		t.Fatalf("digest validation: %+v %v", tr, err)
	}
}

func TestBoundedStageCacheAllowsVerifiedResume(t *testing.T) {
	m, err := NewManager(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	m.cachedStages = make(chan struct{}, 1)
	first := stagedOffer(t, m, "a", 2)
	second := stagedOffer(t, m, "b", 2)
	for _, tr := range []Transfer{first, second} {
		if _, err := m.WriteChunk(tr.ID, 0, []byte("a")); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.cachedStages) != 1 || m.transfers[second.ID].stageFile != nil {
		t.Fatal("retained too many descriptors")
	}
	if _, err := m.Cancel(first.ID); err != nil || len(m.cachedStages) != 0 {
		t.Fatalf("cancel did not release descriptor: %v", err)
	}
	if _, err := m.WriteChunk(second.ID, 1, []byte("b")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Finalize(second.ID); err != nil || len(m.cachedStages) != 0 {
		t.Fatalf("finalize did not release descriptor: %v", err)
	}
	if data, err := m.ReadChunk(second.ID, 0, 2); err != nil || string(data) != "ab" {
		t.Fatalf("resumed data = %q, %v", data, err)
	}
}

func TestCancelledDeliveryOnlyRemovesOwnedCopy(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	m := &Manager{}
	entry := &transferEntry{tr: Transfer{Status: StatusCancelled}}
	for _, replace := range []bool{false, true} {
		const name = "file"
		if err := root.WriteFile(name, []byte("payload"), 0600); err != nil {
			t.Fatal(err)
		}
		identity, err := root.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if replace {
			if err := root.Rename(name, "old"); err != nil {
				t.Fatal(err)
			}
			if err := root.WriteFile(name, []byte("replacement"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := m.commitDelivery(entry, root, name, identity); !errors.Is(err, ErrTransferNotAllowed) || entry.tr.DeliveredPath != "" {
			t.Fatalf("published cancelled delivery: %v", err)
		}
		data, err := root.ReadFile(name)
		if replace && (err != nil || string(data) != "replacement") || !replace && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected destination after cancellation: %q, %v", data, err)
		}
	}
}
