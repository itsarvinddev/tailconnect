package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func importFixture(t *testing.T, payload []byte, limit int64) (*Manager, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "copied report.txt")
	if err := os.WriteFile(path, payload, 0600); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(filepath.Join(root, "staging"), limit)
	if err != nil {
		t.Fatal(err)
	}
	return manager, path
}

func TestImportLocalFileCompletesVerifiedStagingWithoutDelivery(t *testing.T) {
	for _, payload := range [][]byte{nil, []byte("clipboard file bytes"), bytes.Repeat([]byte("x"), 256*1024)} {
		manager, path := importFixture(t, payload, 1<<20)
		transfer, err := manager.ImportLocalFile(context.Background(), "room-A", "Host machine", path)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(payload)
		want := hex.EncodeToString(digest[:])
		if transfer.Status != StatusCompleted || !transfer.ClipboardExport || transfer.RoomID != "room-A" || transfer.SenderPeerID != "p_host" || transfer.ComputedSHA256 != want || transfer.ExpectedSHA256 != want || transfer.BytesTransferred != int64(len(payload)) {
			t.Fatalf("invalid completed import: %+v", transfer)
		}
		if transfer.DeliveredPath != "" || transfer.Destination != "" {
			t.Fatal("clipboard export delivered source into a destination")
		}
		staged, err := os.ReadFile(transfer.StagingPath)
		if err != nil || !bytes.Equal(staged, payload) {
			t.Fatalf("staged bytes changed: %v", err)
		}
		wire, _ := json.Marshal(transfer)
		if bytes.Contains(wire, []byte(path)) || bytes.Contains(wire, []byte(transfer.StagingPath)) {
			t.Fatalf("local path escaped into protocol: %s", wire)
		}
		if got, err := manager.GetTransfer(transfer.ID); err != nil || got.Status != StatusCompleted {
			t.Fatalf("completed transfer not registered: %v", err)
		}
	}
}

func TestImportLocalFileRejectsSourcesAndCleansFailures(t *testing.T) {
	manager, path := importFixture(t, []byte("too big"), 3)
	if _, err := manager.ImportLocalFile(context.Background(), "room", "Host", path); !errors.Is(err, ErrSizeExceeded) {
		t.Fatalf("oversize source accepted: %v", err)
	}
	for _, source := range []string{"relative.txt", filepath.Dir(path), path + "missing", "//remote/share/file.txt"} {
		if _, err := manager.ImportLocalFile(context.Background(), "room", "Host", source); err == nil {
			t.Fatalf("invalid source accepted: %q", source)
		}
	}
	if got := manager.ListTransfers(); len(got) != 0 {
		t.Fatalf("failed sources published metadata: %+v", got)
	}
	entries, err := os.ReadDir(manager.stagingDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("failed sources left staged bytes: %v %v", entries, err)
	}
}

func TestImportLocalFileRejectsSymlinkAndSymlinkParent(t *testing.T) {
	manager, path := importFixture(t, []byte("secret"), 1<<20)
	link := path + "-link"
	if err := os.Symlink(path, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := manager.ImportLocalFile(context.Background(), "room", "Host", link); err == nil {
		t.Fatal("symbolic link source accepted")
	}
	dirLink := filepath.Join(filepath.Dir(path), "directory-link")
	if err := os.Symlink(filepath.Dir(path), dirLink); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.ImportLocalFile(context.Background(), "room", "Host", filepath.Join(dirLink, filepath.Base(path))); err == nil {
		t.Fatal("symbolic link parent accepted")
	}
}

type cancelImportContext struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (c *cancelImportContext) Err() error {
	c.checks++
	if c.checks == 4 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestImportLocalFileCancellationRemovesPartialCopy(t *testing.T) {
	manager, path := importFixture(t, bytes.Repeat([]byte("x"), 256*1024), 1<<20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	controlled := &cancelImportContext{Context: ctx, cancel: cancel}
	if _, err := manager.ImportLocalFile(controlled, "room", "Host", path); !errors.Is(err, context.Canceled) {
		t.Fatalf("copy did not cancel: %v", err)
	}
	if controlled.checks < 4 {
		t.Fatal("test did not cancel inside copy")
	}
	entries, err := os.ReadDir(manager.stagingDir)
	if err != nil || len(entries) != 0 || len(manager.ListTransfers()) != 0 {
		t.Fatalf("cancelled import left bytes or metadata: %v %v", entries, err)
	}
}

func TestClipboardImportAudienceIsAssignedOnceAndNeverSerialized(t *testing.T) {
	manager, path := importFixture(t, []byte("copied"), 1<<20)
	transfer, err := manager.ImportLocalFile(context.Background(), "room", "Host", path)
	if err != nil {
		t.Fatal(err)
	}
	if len(transfer.ClipboardRecipients) != 0 {
		t.Fatal("new import has an audience before authorization")
	}
	recipients := []string{"p_original", "p_original"}
	assigned, err := manager.SetClipboardRecipients(transfer.ID, recipients)
	if err != nil {
		t.Fatal(err)
	}
	recipients[0] = "p_future"
	assigned.ClipboardRecipients[0] = "p_future"
	stored, err := manager.GetTransfer(transfer.ID)
	if err != nil || len(stored.ClipboardRecipients) != 1 || stored.ClipboardRecipients[0] != "p_original" {
		t.Fatalf("caller mutated fixed audience: %+v %v", stored, err)
	}
	if _, err := manager.SetClipboardRecipients(transfer.ID, []string{"p_future"}); !errors.Is(err, ErrTransferNotAllowed) {
		t.Fatalf("later control grant expanded audience: %v", err)
	}
	wire, _ := json.Marshal(stored)
	if bytes.Contains(wire, []byte("p_original")) || bytes.Contains(wire, []byte("clipboard_recipients")) {
		t.Fatalf("private audience escaped onto wire: %s", wire)
	}
}
