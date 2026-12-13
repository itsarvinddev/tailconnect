package files

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"testing"
)

func BenchmarkListTransfersForRoom(b *testing.B) {
	const perRoom = 32
	for _, rooms := range []int{1, 128} {
		b.Run(fmt.Sprintf("%d_rooms", rooms), func(b *testing.B) {
			m, err := NewManager(b.TempDir(), 0)
			if err != nil {
				b.Fatal(err)
			}
			for i := range rooms * perRoom {
				if _, err := m.CreateOffer(Offer{RoomID: fmt.Sprintf("rm_%d", i%rooms), FileName: "data.bin"}); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if got := m.ListTransfersForRoom("rm_0"); len(got) != perRoom {
					b.Fatalf("got %d transfers", len(got))
				}
			}
		})
	}
}

func TestConcurrentTransfersDoNotBlockEachOtherAndVerifyIncrementalSHA256(t *testing.T) {
	mgr, err := NewManager(t.TempDir(), 64*1024*1024)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	const numTransfers = 4
	const chunkSize = 64 * 1024
	const chunks = 8
	payload := bytes.Repeat([]byte("tailassist-chunk-data-0123456789"), (chunkSize*chunks)/32)
	sum := sha256.Sum256(payload)
	wantHash := hex.EncodeToString(sum[:])

	var wg sync.WaitGroup
	errCh := make(chan error, numTransfers)

	for i := 0; i < numTransfers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tr, err := mgr.CreateOffer(Offer{
				RoomID:       "rm_bench",
				SenderPeerID: "p_peer",
				FileName:     "bundle.bin",
				SizeBytes:    int64(len(payload)),
				ExpectedHash: wantHash,
			})
			if err != nil {
				errCh <- err
				return
			}
			if _, err := mgr.Approve(tr.ID); err != nil {
				errCh <- err
				return
			}
			for off := 0; off < len(payload); off += chunkSize {
				end := off + chunkSize
				if end > len(payload) {
					end = len(payload)
				}
				if _, err := mgr.WriteChunk(tr.ID, int64(off), payload[off:end]); err != nil {
					errCh <- err
					return
				}
			}
			done, err := mgr.Finalize(tr.ID)
			if err != nil {
				errCh <- err
				return
			}
			if done.ComputedSHA256 != wantHash {
				errCh <- ErrDigestMismatch
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent transfer failed: %v", err)
	}
}

func TestReadChunkRejectsInvalidBounds(t *testing.T) {
	mgr, err := NewManager(t.TempDir(), 1024*1024)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer func() { _ = mgr.Close() }()
	tr, _ := mgr.CreateOffer(Offer{FileName: "a.txt", SizeBytes: 4})
	_, _ = mgr.Approve(tr.ID)
	_, _ = mgr.WriteChunk(tr.ID, 0, []byte("test"))

	if _, err := mgr.ReadChunk(tr.ID, -1, 4); err == nil {
		t.Fatal("expected error for negative offset")
	}
	if _, err := mgr.ReadChunk(tr.ID, 0, 0); err == nil {
		t.Fatal("expected error for zero maxLen")
	}
	got, err := mgr.ReadChunk(tr.ID, 0, 1024)
	if err != nil || string(got) != "test" {
		t.Fatalf("ReadChunk valid read got %q err=%v", string(got), err)
	}
}

func BenchmarkFileTransfer_WriteAndFinalize_4MB(b *testing.B) {
	mgr, err := NewManager(b.TempDir(), 64*1024*1024)
	if err != nil {
		b.Fatal(err)
	}
	const chunkSize = 256 * 1024
	const totalSize = 4 * 1024 * 1024
	chunk := bytes.Repeat([]byte{0x42}, chunkSize)
	b.SetBytes(totalSize)
	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		tr, err := mgr.CreateOffer(Offer{
			RoomID:       "rm_b",
			SenderPeerID: "p_1",
			FileName:     "data.bin",
			SizeBytes:    totalSize,
		})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := mgr.Approve(tr.ID); err != nil {
			b.Fatal(err)
		}
		for off := int64(0); off < totalSize; off += chunkSize {
			if _, err := mgr.WriteChunk(tr.ID, off, chunk); err != nil {
				b.Fatal(err)
			}
		}
		if _, err := mgr.Finalize(tr.ID); err != nil {
			b.Fatal(err)
		}
		// Clean up staged file to keep tempfs tidy across iterations.
		_, _ = mgr.Cancel(tr.ID)
	}
}

// Exercise the short final chunk when the caller asks for a normal-sized block.
func BenchmarkReadChunkShortTail(b *testing.B) {
	m, err := NewManager(b.TempDir(), 0)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = m.Close() })
	tr, err := m.CreateOffer(Offer{FileName: "tail", SizeBytes: 4})
	if err != nil {
		b.Fatal(err)
	}
	if _, err := m.Approve(tr.ID); err != nil {
		b.Fatal(err)
	}
	if _, err := m.WriteChunk(tr.ID, 0, []byte("tail")); err != nil {
		b.Fatal(err)
	}
	if _, err := m.Finalize(tr.ID); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if data, err := m.ReadChunk(tr.ID, 0, 256*1024); err != nil || string(data) != "tail" {
			b.Fatalf("read %q: %v", data, err)
		}
	}
}
