package signaling

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

func TestJSONBodyRequiresOneBoundedDocument(t *testing.T) {
	for name, decode := range map[string]func(io.Reader, any) error{"optional": decodeOptionalJSON, "required": decodeStrictJSON} {
		t.Run(name, func(t *testing.T) {
			full := "{}" + strings.Repeat(" ", (1<<20)-2)
			for _, invalid := range []string{full + " ", full + "{}", "{} {}", "{} trailing"} {
				if err := decode(strings.NewReader(invalid), &struct{}{}); err == nil {
					t.Errorf("accepted invalid body of length %d", len(invalid))
				}
			}
			if err := decode(strings.NewReader(full), &struct{}{}); err != nil {
				t.Fatal(err)
			}
			if err := decode(strings.NewReader(" \n"), &struct{}{}); (err == nil) != (name == "optional") {
				t.Fatalf("unexpected empty input result: %v", err)
			}
		})
	}
}

func fileTestServer(t *testing.T) *Server {
	t.Helper()
	m, err := files.NewManager(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(ServerConfig{Files: m})
	t.Cleanup(func() {
		_ = s.Close()
		_ = m.Close()
	})
	return s
}

func TestUploadValidatesFullRangeAndBodyBeforeCommitting(t *testing.T) {
	s := fileTestServer(t)
	for _, tc := range []struct {
		name, cr, offset, body string
		length                 int64
		want                   int
	}{
		{"wrong_total", "bytes 0-1/5", "", "ab", 2, 400},
		{"bad_end", "bytes 0-4/4", "", "abcd", 4, 400},
		{"wrong_length", "bytes 0-2/4", "", "ab", 2, 400},
		{"malformed", "wrong", "0", "ab", 2, 400},
		{"conflict", "bytes 1-2/4", "0", "ab", 2, 400},
		{"short_stream", "bytes 0-2/4", "", "ab", -1, 400},
		{"long_stream", "bytes 0-1/4", "", "abc", -1, 400},
		{"short_body", "", "0", "a", 2, 400},
		{"long_body", "", "0", "abc", 2, 400},
		{"empty_body", "", "0", "", 0, 400},
		{"oversized", "", "0", "abcde", 5, 413},
		{"oversized_stream", "", "0", "abcde", -1, 413},
		{"stale_offset", "", "1", "ab", 2, 409},
		{"good_stream", "bytes 0-1/4", "", "ab", -1, 200},
		{"good_combined", "bytes 0-1/4", "0", "ab", 2, 200},
		{"good_whole", "", "0", "abcd", 4, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr, err := s.files.CreateOffer(files.Offer{FileName: "test", SizeBytes: 4})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.files.Approve(tr.ID); err != nil {
				t.Fatal(err)
			}
			body := bytes.NewBufferString(tc.body)
			r := httptest.NewRequest(http.MethodPost, "/", body)
			r.SetPathValue("id", tr.ID)
			r.ContentLength = tc.length
			if tc.cr != "" {
				r.Header.Set("Content-Range", tc.cr)
			}
			if tc.offset != "" {
				r.Header.Set("X-Chunk-Offset", tc.offset)
			}
			w := httptest.NewRecorder()
			s.handleUploadTransferChunk(w, r)
			if w.Code != tc.want {
				t.Errorf("status %d, want %d: %s", w.Code, tc.want, w.Body.String())
			}
			after, err := s.files.GetTransfer(tr.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want != 200 && (after.BytesTransferred != 0 || after.Status != files.StatusApproved) {
				t.Error("invalid request changed resume position or status")
			}
			if tc.want == 409 && body.Len() != len(tc.body) {
				t.Error("stale offset consumed body")
			}
		})
	}
}

func TestUploadRechecksApprovalAfterBodyRead(t *testing.T) {
	s := fileTestServer(t)
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{})
	if err != nil {
		t.Fatal(err)
	}
	peer := approvedClipboardPeer(t, s, room, "Guest", false)
	tr, err := s.files.CreateOffer(files.Offer{RoomID: room.ID, SenderPeerID: peer.ID, FileName: "test", SizeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.files.Approve(tr.ID); err != nil {
		t.Fatal(err)
	}
	text := strings.NewReader("a")
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/?token="+room.Token+"&participant_id="+peer.ID, revokeOnRead{read: func(b []byte) (int, error) {
		if text.Len() != 0 {
			if _, err := s.manager.RevokeParticipant(room.ID, protocol.RevokeParticipantRequest{ParticipantID: peer.ID}); err != nil {
				t.Fatal(err)
			}
		}
		return text.Read(b)
	}})
	r.SetPathValue("id", room.ID)
	r.SetPathValue("tid", tr.ID)
	w := httptest.NewRecorder()
	s.handleRoomUploadTransferChunk(w, r)
	after, _ := s.files.GetTransfer(tr.ID)
	if w.Code != http.StatusForbidden || after.BytesTransferred != 0 {
		t.Fatalf("revoked sender uploaded %d bytes, got %d", after.BytesTransferred, w.Code)
	}
}

type revokeOnRead struct{ read func([]byte) (int, error) }

func (r revokeOnRead) Read(b []byte) (int, error) { return r.read(b) }

type revokeAfterFirstWrite struct {
	*httptest.ResponseRecorder
	revoke func()
}

func (w *revokeAfterFirstWrite) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if w.revoke != nil {
		w.revoke()
		w.revoke = nil
	}
	return n, err
}

func TestRoomDownloadStopsAfterRevoke(t *testing.T) {
	s := fileTestServer(t)
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{})
	if err != nil {
		t.Fatal(err)
	}
	peer := approvedClipboardPeer(t, s, room, "Viewer", false)
	payload := make([]byte, 512*1024)
	tr, err := s.files.CreateOffer(files.Offer{RoomID: room.ID, FileName: "test", SizeBytes: int64(len(payload))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.files.Approve(tr.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.files.WriteChunk(tr.ID, 0, payload); err != nil {
		t.Fatal(err)
	}
	if _, err = s.files.Finalize(tr.ID); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/?token="+room.Token+"&participant_id="+peer.ID, nil)
	r.SetPathValue("id", room.ID)
	r.SetPathValue("tid", tr.ID)
	w := revokeAfterFirstWrite{httptest.NewRecorder(), func() {
		if _, err := s.manager.RevokeParticipant(room.ID, protocol.RevokeParticipantRequest{ParticipantID: peer.ID}); err != nil {
			t.Fatal(err)
		}
	}}
	s.handleRoomDownloadTransferChunk(&w, r)
	if w.Code != http.StatusOK || w.Body.Len() != 128*1024 {
		t.Fatalf("response after revocation: status %d with %d bytes", w.Code, w.Body.Len())
	}
}

type fileClipboardSpy struct {
	richClipboardFixture
	calls int
}

func (f *fileClipboardSpy) WriteFiles(context.Context, []string) error {
	f.calls++
	return nil
}

func TestClipboardDestinationRequiresCurrentControl(t *testing.T) {
	s := fileTestServer(t)
	spy := &fileClipboardSpy{}
	s.clipboardSyncer = spy
	s.files.SetDestinationDirs(files.DestinationDirs{Clipboard: t.TempDir()})
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{})
	if err != nil {
		t.Fatal(err)
	}
	peer := approvedClipboardPeer(t, s, room, "Controller", true)
	create := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/?token="+room.Token+"&participant_id="+peer.ID, strings.NewReader(`{"file_name":"test","destination":"CLIPBOARD","size_bytes":0}`))
		r.SetPathValue("id", room.ID)
		w := httptest.NewRecorder()
		s.handleRoomCreateTransfer(w, r)
		return w
	}
	if w := create(); w.Code != http.StatusCreated {
		t.Fatalf("authorized clipboard offer returned %d: %s", w.Code, w.Body.String())
	}
	tr, err := s.files.Finalize(s.files.ListTransfersForRoom(room.ID)[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	s.inputGuard.Revoke(peer.ID)
	if w := create(); w.Code != http.StatusForbidden {
		t.Fatalf("accepted clipboard offer without control: %d", w.Code)
	}
	if got := s.deliverTransfer(t.Context(), tr); got.DeliveryError == "" || spy.calls != 0 || got.DeliveredPath != "" {
		t.Fatalf("delivered file after control revocation: %+v", got)
	}
	s.inputGuard.Grant(peer.ID)
	if got := s.deliverTransfer(t.Context(), tr); got.DeliveryError != "" || spy.calls != 1 {
		t.Fatalf("failed to deliver with control: %+v", got)
	}
}

// An 8 MiB HTTP upload and a competing 64 KiB transfer share the same
// 2 MiB/s pacer. The large upload must yield without undercharging bytes
// or committing a partial HTTP request.
func TestHTTPUploadPacingYieldsToPeer(t *testing.T) {
	for _, outcome := range []string{"complete", "cancel", "revoke"} {
		t.Run(outcome, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, peer := pacedFileTransfer(t)
				size := 512 << 10
				if outcome == "complete" {
					size = 8 << 20
				}
				tr, err := s.files.CreateOffer(files.Offer{RoomID: peer.RoomID, SenderPeerID: peer.SenderPeerID, FileName: "bulk", SizeBytes: int64(size) + 1})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = s.files.Approve(tr.ID); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", bytes.NewReader(make([]byte, size)))
				w := httptest.NewRecorder()
				done := make(chan struct{})
				start := time.Now()
				go func() {
					defer close(done)
					s.uploadChunk(w, r, tr.ID, tr.RoomID, tr.SenderPeerID)
				}()
				synctest.Wait()
				if err := s.transferPacer.Wait(t.Context(), 64<<10); err != nil {
					t.Fatal(err)
				}
				latency := time.Since(start)
				progress, err := s.files.GetTransfer(tr.ID)
				if err != nil {
					t.Fatal(err)
				}
				switch outcome {
				case "cancel":
					cancel()
				case "revoke":
					if _, err := s.manager.RevokeParticipant(tr.RoomID, protocol.RevokeParticipantRequest{ParticipantID: tr.SenderPeerID}); err != nil {
						t.Fatal(err)
					}
				}
				<-done
				elapsed := time.Since(start)
				t.Logf("peer wait %v, aggregate wait %v", latency, elapsed)
				if latency > 100*time.Millisecond || progress.BytesTransferred != 0 {
					t.Fatalf("peer waited %v behind upload with %d bytes committed", latency, progress.BytesTransferred)
				}
				after, err := s.files.GetTransfer(tr.ID)
				if err != nil {
					t.Fatal(err)
				}
				if outcome != "complete" {
					if after.BytesTransferred != 0 || elapsed-latency > 70*time.Millisecond || (outcome == "revoke" && w.Code != http.StatusForbidden) {
						t.Fatalf("interruption after %v committed %d bytes, HTTP %d", elapsed-latency, after.BytesTransferred, w.Code)
					}
					return
				}
				if after.BytesTransferred != int64(size) || elapsed < 4*time.Second || elapsed > 4100*time.Millisecond || w.Code != http.StatusOK {
					t.Fatalf("unexpected aggregate pacing %v, HTTP %d", elapsed, w.Code)
				}
			})
		})
	}
}

func TestDownloadBuffersScrubbedAndBounded(t *testing.T) {
	cache := make(downloadBufferCache, 1)
	large := cache.take(4 << 30)
	second := cache.take(128 << 10)
	if len(large) != 128<<10 || &large[0] == &second[0] {
		t.Fatal("active readers must own separate 128 KiB blocks")
	}
	for i := range large {
		large[i] = 0x5a
	}
	cache.put(large)
	cache.put(second)
	if len(cache) != 1 {
		t.Fatal("idle cache exceeded its bound")
	}
	small := cache.take(1)
	if len(small) != 1 || cap(small) != 1 || len(cache) != 1 {
		t.Fatal("short range retained a full block")
	}
	cache.put(small)
	next := cache.take(128 << 10)
	if &next[0] != &large[0] || !bytes.Equal(next, make([]byte, len(next))) {
		t.Fatal("reused download block retained private data")
	}
}

// Record the actual byte limit offered to io.ReaderFrom, including the
// last partial block. A short successful copy must terminate the stream.
type fileCopyRecorder struct {
	*deadlineRecorder
	copies []int64
	short  bool
	after  func()
}

func (w *fileCopyRecorder) ReadFrom(src io.Reader) (int64, error) {
	if w.short {
		src = io.LimitReader(src, 7)
	}
	n, err := io.Copy(w.ResponseRecorder, src)
	w.copies = append(w.copies, n)
	if w.after != nil {
		w.after()
		w.after = nil
	}
	return n, err
}

func TestRoomDownloadConcurrentRange(t *testing.T) {
	f := newBrowserFile(t)
	other := fileDownloadKey{f.room.ID, "other", f.tr.ID}
	if _, ok := f.s.checkHTTPDownload(other, false, true); !ok {
		t.Fatal("failed to reserve first reader")
	}
	defer f.s.releaseHTTPDownload(other)
	const start = 23
	const end = start + 2*httpTransferBlockBytes + 11
	rangeHeader := fmt.Sprintf("bytes=%d-%d", start, end-1)
	// Exercise the platform's real net/http ReaderFrom implementation. The
	// non-zero offset and unaligned tail catch skipped or repeated bytes.
	t.Run("loopback", func(t *testing.T) {
		srv := httptest.NewServer(f.s.GuestHandler())
		defer srv.Close()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+f.path+"/chunks", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header = f.issue("").Header
		req.Header.Set("Range", rangeHeader)
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusPartialContent || !bytes.Equal(data, f.data[start:end]) {
			t.Fatalf("range returned %d, bytes %d, error %v", res.StatusCode, len(data), err)
		}
	})
	for _, mode := range []string{"file copy", "short copy", "TLS", "browser save"} {
		t.Run(mode, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, f.path+"/chunks", nil)
			r.Header = f.issue("").Header
			r.Header.Set("Range", rangeHeader)
			w := &fileCopyRecorder{deadlineRecorder: &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}}
			status, data, reads := http.StatusPartialContent, f.data[start:end], 3
			switch mode {
			case "short copy":
				w.short = true
				data, reads = data[:7], 1
			case "TLS":
				r.TLS, reads = &tls.ConnectionState{}, 0
			case "browser save":
				r = f.post(f.ticket(t))
				status, data, reads = http.StatusOK, f.data, 0
			}
			f.s.GuestHandler().ServeHTTP(w, r)
			if w.Code != status || !bytes.Equal(w.Body.Bytes(), data) || len(w.copies) != reads || len(f.s.fileHTTPDownloads) != 1 {
				t.Fatalf("status %d, bytes %d, copies %v, slots %d", w.Code, w.Body.Len(), w.copies, len(f.s.fileHTTPDownloads))
			}
			if reads == 3 && (!slices.Equal(w.copies, []int64{httpTransferBlockBytes, httpTransferBlockBytes, 11}) ||
				len(w.write) != 4 || !w.write[3].IsZero()) {
				t.Fatalf("unexpected copy sizes %v, write deadlines %v", w.copies, w.write)
			}
		})
	}
}

func TestRoomDownloadRevocationDuringPacing(t *testing.T) {
	for _, mode := range []string{"buffered", "direct", "during wait"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newBrowserFile(t)
				for range 5 {
					f.s.transferPacer.NoteCongestion()
					time.Sleep(time.Second)
				}
				revoke := func() {
					if _, err := f.s.manager.RevokeParticipant(f.room.ID, protocol.RevokeParticipantRequest{ParticipantID: f.actor}); err != nil {
						t.Error(err)
					}
				}
				start := time.Now()
				r := httptest.NewRequest(http.MethodGet, f.path+"/chunks", nil)
				r.Header = f.issue("").Header
				rec := httptest.NewRecorder()
				var w http.ResponseWriter = &revokeAfterFirstWrite{rec, revoke}
				want := httpTransferBlockBytes
				if mode != "buffered" {
					other := fileDownloadKey{f.room.ID, "other", f.tr.ID}
					if _, ok := f.s.checkHTTPDownload(other, false, true); !ok {
						t.Fatal("failed to reserve first reader")
					}
					defer f.s.releaseHTTPDownload(other)
					direct := &fileCopyRecorder{deadlineRecorder: &deadlineRecorder{ResponseRecorder: rec}, after: revoke}
					w = direct
					if mode == "during wait" {
						direct.after, want = nil, 0
						time.AfterFunc(20*time.Millisecond, revoke)
					}
				}
				f.s.GuestHandler().ServeHTTP(w, r)
				elapsed := time.Since(start)
				t.Logf("released after %v, sent %d bytes", elapsed, rec.Body.Len())
				// At 2 MiB/s, one block costs 62.5 ms minus the initial 20 ms burst.
				if rec.Code != 200 || rec.Body.Len() != want || elapsed < 42*time.Millisecond || elapsed > 43*time.Millisecond {
					t.Fatalf("expected only one pacing turn, got %v and %d bytes (HTTP %d)", elapsed, rec.Body.Len(), rec.Code)
				}
			})
		})
	}
}
