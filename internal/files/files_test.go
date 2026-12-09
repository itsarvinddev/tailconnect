package files

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
)

func TestSanitizeFileName(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":    "passwd",
		`C:\Users\me\doc.pdf`: "doc.pdf",
		"...":                 "unnamed-file",
		"report 2026.tar.gz":  "report 2026.tar.gz",
	}
	for in, want := range cases {
		if got := SanitizeFileName(in); got != want {
			t.Fatalf("SanitizeFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResumableTransferAndSHA256Verification(t *testing.T) {
	mgr, err := NewManager(t.TempDir(), 1024*1024)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	payload := []byte("tailassist-resumable-transfer-payload-1234567890")
	sum := sha256.Sum256(payload)
	expectedHash := hex.EncodeToString(sum[:])

	tr, err := mgr.CreateOffer(Offer{
		SenderPeerID: "p_peer1",
		FileName:     "../logs/bundle.txt",
		SizeBytes:    int64(len(payload)),
		MIMEType:     "text/plain",
		ExpectedHash: expectedHash,
	})
	if err != nil {
		t.Fatalf("CreateOffer failed: %v", err)
	}
	if tr.SafeFileName != "bundle.txt" {
		t.Fatalf("unexpected sanitized name: %q", tr.SafeFileName)
	}

	// Writing before approval fails.
	if _, err := mgr.WriteChunk(tr.ID, 0, payload[:10]); !errors.Is(err, ErrTransferNotAllowed) {
		t.Fatalf("expected ErrTransferNotAllowed before approval, got %v", err)
	}

	// Approve and write in two resumable chunks.
	if _, err := mgr.Approve(tr.ID); err != nil {
		t.Fatalf("Approve failed: %v", err)
	}
	if _, err := mgr.WriteChunk(tr.ID, 0, payload[:20]); err != nil {
		t.Fatalf("first WriteChunk failed: %v", err)
	}
	// Wrong resume offset rejected.
	if _, err := mgr.WriteChunk(tr.ID, 5, payload[5:10]); !errors.Is(err, ErrOffsetMismatch) {
		t.Fatalf("expected ErrOffsetMismatch, got %v", err)
	}
	if _, err := mgr.WriteChunk(tr.ID, 20, payload[20:]); err != nil {
		t.Fatalf("second WriteChunk failed: %v", err)
	}

	// Finalize verifies SHA-256.
	done, err := mgr.Finalize(tr.ID)
	if err != nil {
		t.Fatalf("Finalize failed: %v", err)
	}
	if done.Status != StatusCompleted || done.ComputedSHA256 != expectedHash {
		t.Fatalf("unexpected finalized transfer: %+v", done)
	}

	// Resumable ReadChunk round-trips exact bytes.
	gotA, err := mgr.ReadChunk(tr.ID, 0, 15)
	if err != nil {
		t.Fatalf("ReadChunk part 1 failed: %v", err)
	}
	gotB, err := mgr.ReadChunk(tr.ID, 15, len(payload))
	if err != nil {
		t.Fatalf("ReadChunk part 2 failed: %v", err)
	}
	if !bytes.Equal(append(gotA, gotB...), payload) {
		t.Fatal("ReadChunk output did not match original payload")
	}
}

func TestFinalizeDetectsSHA256Mismatch(t *testing.T) {
	mgr, err := NewManager(t.TempDir(), 1024)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	data := []byte("corrupted-bytes")
	tr, err := mgr.CreateOffer(Offer{
		SenderPeerID: "p_peer1",
		FileName:     "bad.bin",
		SizeBytes:    int64(len(data)),
		ExpectedHash: hex.EncodeToString(make([]byte, 32)),
	})
	if err != nil {
		t.Fatalf("CreateOffer failed: %v", err)
	}
	_, _ = mgr.Approve(tr.ID)
	_, _ = mgr.WriteChunk(tr.ID, 0, data)

	if _, err := mgr.Finalize(tr.ID); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("expected ErrDigestMismatch, got %v", err)
	}
}
