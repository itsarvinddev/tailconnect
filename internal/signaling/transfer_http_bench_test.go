package signaling

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/files"
)

func benchmarkHTTPDownload(b *testing.B, size, guests int) (*Server, fileDownloadKey) {
	b.Helper()
	m, err := files.NewManager(b.TempDir(), 0)
	if err != nil {
		b.Fatal(err)
	}
	s := NewServer(ServerConfig{Files: m})
	b.Cleanup(func() { _ = s.Close() })
	room, peer := benchmarkRoom(b, s.manager, guests)
	tr, err := m.CreateOffer(files.Offer{FileName: "test.bin", RoomID: room.ID, SizeBytes: int64(size)})
	if err != nil {
		b.Fatal(err)
	}
	if _, err = m.Approve(tr.ID); err != nil {
		b.Fatal(err)
	}
	if _, err = m.WriteChunk(tr.ID, 0, make([]byte, size)); err != nil {
		b.Fatal(err)
	}
	if _, err = m.Finalize(tr.ID); err != nil {
		b.Fatal(err)
	}

	b.SetBytes(int64(size))
	b.ReportAllocs()
	return s, fileDownloadKey{room.ID, peer.ID, tr.ID}
}

type downloadSink struct {
	header        http.Header
	status, bytes int
	start         time.Time
	firstWrite    time.Duration
}

func (w *downloadSink) SetWriteDeadline(time.Time) error { return nil }
func (w *downloadSink) Header() http.Header              { return w.header }
func (w *downloadSink) WriteHeader(status int)           { w.status = status }
func (w *downloadSink) Write(data []byte) (int, error) {
	if w.bytes == 0 {
		w.firstWrite += time.Since(w.start)
	}
	w.bytes += len(data)
	return len(data), nil
}

// Exercise staged file reads, per-write authorization, pacing checks and
// native SHA-256 verification. Count writes without buffering the response.
// first_write_us measures time to the first server Write, excluding network.
func BenchmarkHTTPRoomDownload(b *testing.B) {
	for _, tc := range []struct {
		name   string
		size   int
		native bool
	}{
		{"room_256KiB", 256 << 10, false},
		{"room_8MiB", 8 << 20, false},
		{"native_8MiB", 8 << 20, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s, key := benchmarkHTTPDownload(b, tc.size, 1)
			var grant *participantSession
			method := http.MethodGet
			if tc.native {
				if _, err := s.issueParticipantSession(key.roomID, key.actorID); err != nil {
					b.Fatal(err)
				}
				session := s.participantSessions[participantSessionKey(key.roomID, key.actorID)]
				grant = &session
				method = http.MethodPost
			}
			req := httptest.NewRequest(method, "/", nil)
			w := downloadSink{header: make(http.Header)}
			for b.Loop() {
				w.bytes, w.status = 0, 0
				w.start = time.Now()
				s.downloadChunk(&w, req, key, grant)
				if w.status != http.StatusOK || w.bytes != tc.size {
					b.Fatalf("received %d bytes with status %d", w.bytes, w.status)
				}
			}
			b.ReportMetric(float64(w.firstWrite.Nanoseconds())/1e3/float64(b.N), "first_write_us")
		})
	}
}

// Include the Go client and real sockets to measure the cost of additional
// response writes, both in plaintext and over HTTP/2 with TLS.
func BenchmarkLoopbackHTTPRoomDownload(b *testing.B) {
	const size = 8 << 20
	for _, tc := range []struct {
		name string
		tls  bool
	}{
		{"8MiB", false}, {"tls8MiB", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s, key := benchmarkHTTPDownload(b, size, 1)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				s.downloadChunk(w, r, key, nil)
			}))
			if tc.tls {
				srv.EnableHTTP2 = true
				srv.StartTLS()
			} else {
				srv.Start()
			}
			defer srv.Close()
			client := srv.Client()
			for b.Loop() {
				r, err := client.Get(srv.URL)
				if err != nil {
					b.Fatal(err)
				}
				n, err := io.Copy(io.Discard, r.Body)
				_ = r.Body.Close()
				if err != nil || n != size || r.StatusCode != http.StatusOK || (tc.tls && r.ProtoMajor != 2) {
					b.Fatalf("%s status %d, read %d bytes, err=%v", r.Proto, r.StatusCode, n, err)
				}
			}
		})
	}
}

// One operation completes a wave of authenticated downloads of the same
// file. Use one guest per reader to exercise the server's download limit.
func BenchmarkConcurrentRoomDownloads(b *testing.B) {
	const size = 2 << 20
	for _, n := range []int{1, 4, 32} {
		b.Run(fmt.Sprintf("%d_readers", n), func(b *testing.B) {
			s, key := benchmarkHTTPDownload(b, size, n)
			room, err := s.manager.GetRoom(key.roomID)
			if err != nil {
				b.Fatal(err)
			}
			srv := httptest.NewServer(s.GuestHandler())
			defer srv.Close()
			client := srv.Client()
			client.Transport.(*http.Transport).MaxIdleConnsPerHost = n
			url := srv.URL + "/api/rooms/" + room.ID + "/transfers/" + key.transferID + "/chunks"
			reqs := make([]*http.Request, 0, n)
			for _, peer := range room.Participants {
				if peer.ID == hostParticipantID {
					continue
				}
				token, err := s.issueParticipantSession(room.ID, peer.ID)
				if err != nil {
					b.Fatal(err)
				}
				req, err := http.NewRequestWithContext(b.Context(), http.MethodGet, url, nil)
				if err != nil {
					b.Fatal(err)
				}
				req.Header.Set("X-Room-Token", room.Token)
				req.Header.Set("X-Participant-ID", peer.ID)
				req.Header.Set("X-Participant-Session", token)
				reqs = append(reqs, req)
			}
			if len(reqs) != n {
				b.Fatalf("found %d participants, want %d", len(reqs), n)
			}
			b.SetBytes(int64(n * size))
			for b.Loop() {
				var batch sync.WaitGroup
				for _, req := range reqs {
					batch.Go(func() {
						r, err := client.Do(req.Clone(b.Context()))
						if err != nil {
							b.Error(err)
							return
						}
						read, err := io.Copy(io.Discard, r.Body)
						_ = r.Body.Close()
						if r.StatusCode != http.StatusOK || err != nil || read != size {
							b.Errorf("response %d, received %d bytes, err=%v", r.StatusCode, read, err)
						}
					})
				}
				batch.Wait()
			}
		})
	}
}
