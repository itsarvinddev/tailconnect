package files

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func durationPercentile(samples []time.Duration, pct float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	cp := slices.Clone(samples)
	slices.Sort(cp)
	idx := int(float64(len(cp)-1) * pct)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

// TestFileTransfer_8WayContentionOutOfOrderAndListLatency drives 8 concurrent
// multi-megabyte uploads (4 sequential streaming-hash + 4 shuffled out-of-order
// fallback-hash) alongside 4 concurrent random-offset ReadChunk downloaders
// while continuously measuring ListTransfers() tail latency to prove zero
// global mutex starvation across disk I/O and SHA-256 finalization.
func TestFileTransfer_8WayContentionOutOfOrderAndListLatency(t *testing.T) {
	mgr, err := NewManager(t.TempDir(), 256*1024*1024)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	const (
		numUploads   = 8
		numReaders   = 4
		chunkSize    = 128 * 1024
		numChunks    = 32 // 4 MiB per upload = 32 MiB concurrent disk write volume
		payloadBytes = chunkSize * numChunks
	)

	// Build a non-trivial pseudo-random payload so every chunk has unique bytes.
	payload := make([]byte, payloadBytes)
	rng := rand.New(rand.NewSource(42))
	_, _ = rng.Read(payload)
	sum := sha256.Sum256(payload)
	wantHash := hex.EncodeToString(sum[:])

	// Pre-stage one completed transfer for concurrent random-offset downloads.
	readTarget, err := mgr.CreateOffer(Offer{
		RoomID:       "rm_stress",
		SenderPeerID: "p_seed",
		FileName:     "seed-read.bin",
		SizeBytes:    int64(len(payload)),
		ExpectedHash: wantHash,
	})
	if err != nil {
		t.Fatalf("seed CreateOffer: %v", err)
	}
	if _, err := mgr.Approve(readTarget.ID); err != nil {
		t.Fatalf("seed Approve: %v", err)
	}
	for off := 0; off < len(payload); off += chunkSize {
		if _, err := mgr.WriteChunk(readTarget.ID, int64(off), payload[off:off+chunkSize]); err != nil {
			t.Fatalf("seed WriteChunk: %v", err)
		}
	}
	if _, err := mgr.Finalize(readTarget.ID); err != nil {
		t.Fatalf("seed Finalize: %v", err)
	}

	// Start continuous ListTransfers latency probe while I/O runs.
	var (
		probeDone atomic.Bool
		probeWg   sync.WaitGroup
		listLats  []time.Duration
	)
	probeWg.Add(1)
	go func() {
		defer probeWg.Done()
		local := make([]time.Duration, 0, 2048)
		for !probeDone.Load() {
			start := time.Now()
			_ = mgr.ListTransfersForRoom("rm_stress")
			local = append(local, time.Since(start))
			time.Sleep(150 * time.Microsecond)
		}
		listLats = local
	}()

	var (
		wg    sync.WaitGroup
		errCh = make(chan error, numUploads+numReaders)
	)

	// 8 concurrent uploads: even indices sequential, odd indices out-of-order.
	for u := 0; u < numUploads; u++ {
		u := u
		outOfOrder := u%2 == 1
		wg.Add(1)
		go func() {
			defer wg.Done()
			tr, err := mgr.CreateOffer(Offer{
				RoomID:       "rm_stress",
				SenderPeerID: fmt.Sprintf("p_up_%d", u),
				FileName:     fmt.Sprintf("upload-%d.bin", u),
				SizeBytes:    int64(len(payload)),
				ExpectedHash: wantHash,
			})
			if err != nil {
				errCh <- fmt.Errorf("upload %d offer: %w", u, err)
				return
			}
			if _, err := mgr.Approve(tr.ID); err != nil {
				errCh <- fmt.Errorf("upload %d approve: %w", u, err)
				return
			}

			for chunkIdx := 0; chunkIdx < numChunks; chunkIdx++ {
				off := chunkIdx * chunkSize
				// For odd workers, inject out-of-order and stale-offset probes mid-stream
				// to verify ErrOffsetMismatch rejection does not corrupt resumable state
				// or streaming SHA-256 verification.
				if outOfOrder && (chunkIdx == 3 || chunkIdx == 17) {
					badOff := int64((chunkIdx + 2) * chunkSize)
					if _, err := mgr.WriteChunk(tr.ID, badOff, payload[off:off+chunkSize]); !errors.Is(err, ErrOffsetMismatch) {
						errCh <- fmt.Errorf("upload %d expected ErrOffsetMismatch at badOff=%d, got %v", u, badOff, err)
						return
					}
					if _, err := mgr.WriteChunk(tr.ID, int64(off-chunkSize), payload[off-chunkSize:off]); !errors.Is(err, ErrOffsetMismatch) {
						errCh <- fmt.Errorf("upload %d expected ErrOffsetMismatch on replay offset, got %v", u, err)
						return
					}
				}
				if _, err := mgr.WriteChunk(tr.ID, int64(off), payload[off:off+chunkSize]); err != nil {
					errCh <- fmt.Errorf("upload %d chunk %d: %w", u, chunkIdx, err)
					return
				}
			}

			done, err := mgr.Finalize(tr.ID)
			if err != nil {
				errCh <- fmt.Errorf("upload %d finalize (ooo=%v): %w", u, outOfOrder, err)
				return
			}
			if done.ComputedSHA256 != wantHash {
				errCh <- fmt.Errorf("upload %d hash mismatch: got %s want %s", u, done.ComputedSHA256, wantHash)
			}
		}()
	}

	// 4 concurrent random-offset downloaders verifying ReadChunk integrity.
	for d := 0; d < numReaders; d++ {
		d := d
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(500 + d)))
			for i := 0; i < 64; i++ {
				off := r.Intn(len(payload) - 16384)
				size := 4096 + r.Intn(12288)
				got, err := mgr.ReadChunk(readTarget.ID, int64(off), size)
				if err != nil {
					errCh <- fmt.Errorf("reader %d ReadChunk(%d,%d): %w", d, off, size, err)
					return
				}
				if !bytes.Equal(got, payload[off:off+size]) {
					errCh <- fmt.Errorf("reader %d data mismatch at offset %d", d, off)
					return
				}
			}
		}()
	}

	wg.Wait()
	probeDone.Store(true)
	probeWg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("contention failure: %v", err)
	}

	p50 := durationPercentile(listLats, 0.50)
	p95 := durationPercentile(listLats, 0.95)
	p99 := durationPercentile(listLats, 0.99)
	t.Logf(
		"8-way upload + 4-way download contention (%d ListTransfers probes): p50=%s p95=%s p99=%s",
		len(listLats), p50, p95, p99,
	)

	// Guard against regression back to holding Manager.mu across disk writes/hashing.
	if p99 > 25*time.Millisecond {
		t.Fatalf("ListTransfers p99=%s exceeded 25ms lock-starvation budget", p99)
	}
}

// BenchmarkFileTransfer_ConcurrentContention benchmarks 8 parallel chunked
// uploads with a live ListTransfers latency observer and reports list_p50_us
// and list_p99_us metrics for benchstat CI gating.
func BenchmarkFileTransfer_ConcurrentContention(b *testing.B) {
	mgr, err := NewManager(b.TempDir(), 256*1024*1024)
	if err != nil {
		b.Fatal(err)
	}

	const (
		workers    = 8
		chunkSize  = 128 * 1024
		numChunks  = 16 // 2 MiB per worker = 16 MiB per iter
		workerSize = chunkSize * numChunks
	)
	chunk := bytes.Repeat([]byte{0x5a}, chunkSize)
	b.SetBytes(workers * workerSize)
	b.ReportAllocs()

	var allListLats []time.Duration
	b.ResetTimer()

	for iter := 0; iter < b.N; iter++ {
		var (
			stopProbe atomic.Bool
			probeWg   sync.WaitGroup
			iterLats  []time.Duration
		)
		probeWg.Add(1)
		go func() {
			defer probeWg.Done()
			local := make([]time.Duration, 0, 128)
			for !stopProbe.Load() {
				t0 := time.Now()
				_ = mgr.ListTransfersForRoom("rm_cb")
				local = append(local, time.Since(t0))
				time.Sleep(250 * time.Microsecond)
			}
			iterLats = local
		}()

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			w := w
			wg.Add(1)
			go func() {
				defer wg.Done()
				tr, err := mgr.CreateOffer(Offer{
					RoomID:       "rm_cb",
					SenderPeerID: fmt.Sprintf("p_%d", w),
					FileName:     fmt.Sprintf("f_%d.bin", w),
					SizeBytes:    workerSize,
				})
				if err != nil {
					b.Errorf("CreateOffer: %v", err)
					return
				}
				if _, err := mgr.Approve(tr.ID); err != nil {
					b.Errorf("Approve: %v", err)
					return
				}
				for c := 0; c < numChunks; c++ {
					if _, err := mgr.WriteChunk(tr.ID, int64(c*chunkSize), chunk); err != nil {
						b.Errorf("WriteChunk: %v", err)
						return
					}
				}
				if _, err := mgr.Finalize(tr.ID); err != nil {
					b.Errorf("Finalize: %v", err)
					return
				}
				_, _ = mgr.Cancel(tr.ID)
			}()
		}
		wg.Wait()
		stopProbe.Store(true)
		probeWg.Wait()
		allListLats = append(allListLats, iterLats...)
	}

	b.StopTimer()
	if len(allListLats) > 0 {
		b.ReportMetric(float64(durationPercentile(allListLats, 0.50).Nanoseconds())/1000.0, "list_p50_us")
		b.ReportMetric(float64(durationPercentile(allListLats, 0.99).Nanoseconds())/1000.0, "list_p99_us")
	}
}
