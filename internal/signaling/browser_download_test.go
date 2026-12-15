package signaling

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type browserFile struct {
	s                    *Server
	room                 protocol.Room
	actor, session, path string
	tr                   files.Transfer
	data                 []byte
}

func newBrowserFile(t *testing.T) *browserFile {
	t.Helper()
	s := fileTestServer(t)
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	peer := approvedClipboardPeer(t, s, room, "Viewer", false)
	session, err := s.issueParticipantSession(room.ID, peer.ID)
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("abc"), 96*1024)
	tr, err := s.files.CreateOffer(files.Offer{RoomID: room.ID, FileName: "test file.html", MIMEType: "text/html", SizeBytes: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.files.Approve(tr.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.files.WriteChunk(tr.ID, 0, data); err != nil {
		t.Fatal(err)
	}
	tr, err = s.files.Finalize(tr.ID)
	if err != nil {
		t.Fatal(err)
	}
	return &browserFile{s, room, peer.ID, session, "/api/rooms/" + room.ID + "/transfers/" + tr.ID, tr, data}
}

func (f *browserFile) issue(body string) *http.Request {
	if body == "" {
		body = fmt.Sprintf(`{"size_bytes":%d,"sha256":%q}`, f.tr.SizeBytes, f.tr.ComputedSHA256)
	}
	r := httptest.NewRequest(http.MethodPost, f.path+"/ticket", strings.NewReader(body))
	r.Header.Set("Origin", "http://example.com")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Room-Token", f.room.Token)
	r.Header.Set("X-Participant-ID", f.actor)
	r.Header.Set("X-Participant-Session", f.session)
	return r
}

func (f *browserFile) post(ticket string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, f.path+"/download", strings.NewReader("ticket="+ticket))
	r.Header.Set("Origin", "http://example.com")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func (f *browserFile) serve(t *testing.T, r *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	f.s.GuestHandler().ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s returned %d, want %d", r.URL.Path, w.Code, want)
	}
	return w
}

func (f *browserFile) ticket(t *testing.T) string {
	t.Helper()
	w := f.serve(t, f.issue(""), 201)
	var grant map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &grant); err != nil || len(grant) != 1 || len(grant["ticket"]) != 43 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected ticket response, err=%v", err)
	}
	return grant["ticket"]
}

func TestBrowserDownloadOneUseAttachment(t *testing.T) {
	f := newBrowserFile(t)
	ticket := f.ticket(t)
	responses := make(chan *httptest.ResponseRecorder, 8)
	for range cap(responses) {
		go func() {
			w := httptest.NewRecorder()
			f.s.GuestHandler().ServeHTTP(w, f.post(ticket))
			responses <- w
		}()
	}
	successes := 0
	for range cap(responses) {
		w := <-responses
		if w.Code == 403 {
			continue
		}
		successes++
		h := w.Header()
		kind, params, err := mime.ParseMediaType(h.Get("Content-Disposition"))
		if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), f.data) || h.Get("Content-Length") != strconv.Itoa(len(f.data)) ||
			err != nil || kind != "attachment" || params["filename"] != f.tr.SafeFileName || h.Get("Content-Type") != "application/octet-stream" ||
			h.Get("X-TailAssist-SHA256") != f.tr.ComputedSHA256 || h.Get("Cache-Control") != "no-store" || h.Get("Accept-Ranges") != "none" {
			t.Fatalf("invalid native response %d (%d bytes), headers %v", w.Code, w.Body.Len(), h)
		}
	}
	if successes != 1 || len(f.s.fileHTTPDownloads) != 0 {
		t.Fatalf("successful redemptions=%d, leaked slots=%d", successes, len(f.s.fileHTTPDownloads))
	}
}

func TestBrowserDownloadRejectsInvalidRequests(t *testing.T) {
	f := newBrowserFile(t)
	for _, tc := range []struct {
		header, value string
		code          int
	}{
		{"X-Participant-Session", "", 403}, {"X-Participant-Session", strings.Repeat("a", 43), 403},
		{"X-Room-Token", "", 401}, {"Origin", "https://another.example", 403}, {"Content-Type", "text/plain", 415},
	} {
		r := f.issue("")
		r.Header.Set(tc.header, tc.value)
		f.serve(t, r, tc.code)
	}
	r := f.issue("")
	r.URL.RawQuery = "token=bad"
	f.serve(t, r, 400)
	f.serve(t, f.issue("{}"), 400)
	f.serve(t, f.issue(strings.Repeat(" ", 513)+"{}"), 400)
	f.serve(t, f.issue(`{"size_bytes":5}`), 409)
	f.serve(t, f.issue(fmt.Sprintf(`{"size_bytes":%d,"sha256":"stale"}`, f.tr.SizeBytes)), 409)
	ticket := f.ticket(t)
	for _, tc := range []struct {
		header, value string
		code          int
	}{
		{"Content-Type", "application/json", 415}, {"Origin", "null", 403}, {"Sec-Fetch-Site", "cross-site", 403}, {"Range", "bytes=0-", 400},
	} {
		r := f.post(ticket)
		r.Header.Set(tc.header, tc.value)
		f.serve(t, r, tc.code)
	}
	r = f.post(ticket)
	r.URL.RawQuery = "ticket=" + ticket
	f.serve(t, r, 400)
	f.serve(t, f.post(ticket+"&ticket="+ticket), 400)
	f.serve(t, f.post(ticket+"&a="+strings.Repeat("a", 180)), 400)
	f.serve(t, f.post(strings.Repeat("x", 43)), 403)
	for _, id := range []string{f.room.ID, f.tr.ID} {
		r = f.post(ticket)
		r.URL.Path = strings.Replace(r.URL.Path, id, "different", 1)
		f.serve(t, r, 403)
	}
	f.serve(t, f.post(ticket), 200)
}

func TestBrowserDownloadRevocationAndExpiry(t *testing.T) {
	f := newBrowserFile(t)
	ticket := f.ticket(t)
	for k, grant := range f.s.browserTickets {
		grant.expires = time.Now().Add(-time.Second)
		f.s.browserTickets[k] = grant
	}
	f.serve(t, f.post(ticket), 403)
	ticket = f.ticket(t)
	var err error
	old := f.session
	f.session, err = f.s.issueParticipantSession(f.room.ID, f.actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.issueBrowserTicket(fileDownloadKey{f.room.ID, f.actor, f.tr.ID}, old); err == nil {
		t.Fatal("rotated session issued a ticket")
	}
	f.serve(t, f.post(ticket), 403)
	ticket = f.ticket(t)
	if _, err = f.s.manager.RevokeParticipant(f.room.ID, protocol.RevokeParticipantRequest{ParticipantID: f.actor}); err != nil {
		t.Fatal(err)
	}
	f.serve(t, f.post(ticket), 403)
}

func TestBrowserDownloadLimitsAndResume(t *testing.T) {
	f := newBrowserFile(t)
	var ticket string
	for range fileDataMaxDownloadsPerPeer {
		ticket = f.ticket(t)
	}
	f.serve(t, f.issue(""), 429)
	key := fileDownloadKey{f.room.ID, f.actor, f.tr.ID}
	if !f.s.reserveFileDownload(key, &rtcFileDownload{}) {
		t.Fatal("reserve direct")
	}
	defer f.s.releaseFileDownload(key)
	// A pending direct cancellation cannot prevent an HTTP resume.
	r := f.issue("")
	r.URL.Path = f.path + "/chunks"
	r.Method = http.MethodGet
	r.Header.Set("Range", "bytes=7-11")
	if w := f.serve(t, r, 206); !bytes.Equal(w.Body.Bytes(), f.data[7:12]) {
		t.Fatal("incorrect resumed range")
	}
	f.serve(t, f.post(ticket), 200)
	ticket = f.ticket(t)
	for range fileDataMaxDownloadsPerPeer {
		if _, ok := f.s.checkHTTPDownload(key, false, true); !ok {
			t.Fatal("range reservation denied")
		}
		defer f.s.releaseHTTPDownload(key)
	}
	f.serve(t, r, 429)
	f.serve(t, f.post(ticket), 429)
	f.serve(t, f.issue(""), 429)
}

func TestBrowserDownloadStopsBeforeLastBlock(t *testing.T) {
	for _, mode := range []string{"session", "approval", "corrupt", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			f := newBrowserFile(t)
			r := f.post(f.ticket(t))
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			if mode == "corrupt" {
				info, err := os.Stat(f.tr.StagingPath)
				if err != nil {
					t.Fatal(err)
				}
				tampered := bytes.Clone(f.data)
				tampered[len(tampered)-1] ^= 1
				if err := os.WriteFile(f.tr.StagingPath, tampered, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(f.tr.StagingPath, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
			w := &revokeAfterFirstWrite{httptest.NewRecorder(), func() {
				switch mode {
				case "session":
					f.s.forgetParticipantSession(f.room.ID, f.actor)
				case "approval":
					if _, err := f.s.manager.RevokeParticipant(f.room.ID, protocol.RevokeParticipantRequest{ParticipantID: f.actor}); err != nil {
						t.Fatal(err)
					}
				case "cancel":
					cancel()
				}
			}}
			f.s.GuestHandler().ServeHTTP(w, r.WithContext(ctx))
			want := httpTransferBlockBytes
			if mode == "corrupt" {
				// The server withholds only the final block on a hash mismatch.
				want = (len(f.data) - 1) / httpTransferBlockBytes * httpTransferBlockBytes
			}
			if w.Code != 200 || w.Body.Len() != want || w.Header().Get("Content-Length") != strconv.Itoa(len(f.data)) || len(f.s.fileHTTPDownloads) != 0 {
				t.Fatalf("response %d sent %d/%d bytes and retained %d slots", w.Code, w.Body.Len(), len(f.data), len(f.s.fileHTTPDownloads))
			}
		})
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	read, write []time.Time
}

func (r *deadlineRecorder) SetReadDeadline(d time.Time) error {
	r.read = append(r.read, d)
	return nil
}

func (r *deadlineRecorder) SetWriteDeadline(d time.Time) error {
	r.write = append(r.write, d)
	return nil
}

func TestBrowserDownloadDeadlines(t *testing.T) {
	f := newBrowserFile(t)
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	f.s.GuestHandler().ServeHTTP(w, f.post(f.ticket(t)))
	blocks := (len(f.data) + httpTransferBlockBytes - 1) / httpTransferBlockBytes
	if w.Code != http.StatusOK || len(w.read) != 2 || w.read[0].IsZero() || !w.read[1].IsZero() ||
		len(w.write) != blocks+1 || w.write[0].IsZero() || !w.write[blocks].IsZero() {
		t.Fatalf("expected bounded form read, rolling writes and cleared deadlines, got read=%v write=%v", w.read, w.write)
	}
	for i := 1; i < blocks; i++ {
		if w.write[i].Before(w.write[i-1]) {
			t.Fatalf("non-monotonic write deadlines: %v", w.write)
		}
	}
}

func TestBrowserDownloadGlobalLimits(t *testing.T) {
	f := newBrowserFile(t)
	for i := range fileDataMaxDownloads {
		other := fileDownloadKey{f.room.ID, strconv.Itoa(i), f.tr.ID}
		if _, ok := f.s.checkHTTPDownload(other, false, true); !ok {
			t.Fatal("failed to fill HTTP slots")
		}
		defer f.s.releaseHTTPDownload(other)
	}
	f.serve(t, f.issue(""), http.StatusTooManyRequests)
	// Fill pending grants from distinct users without opening a file. Only the
	// expired entry may be reclaimed when another user asks for a ticket.
	session := f.s.participantSessions[participantSessionKey(f.room.ID, f.actor)]
	f.s.browserTickets = make(map[[32]byte]browserDownloadTicket)
	for i := range maxBrowserTickets {
		actor := strconv.Itoa(i)
		f.s.participantSessions[participantSessionKey(f.room.ID, actor)] = session
		k := fileDownloadKey{f.room.ID, actor, f.tr.ID}
		f.s.browserTickets[sha256.Sum256([]byte(actor))] = browserDownloadTicket{k, session, time.Now().Add(time.Minute)}
	}
	key := fileDownloadKey{f.room.ID, f.actor, f.tr.ID}
	if _, err := f.s.issueBrowserTicket(key, f.session); err != errBrowserTicketLimit {
		t.Fatalf("expected ticket limit, got %v", err)
	}
	id := sha256.Sum256([]byte("0"))
	expired := f.s.browserTickets[id]
	expired.expires = time.Now().Add(-time.Second)
	f.s.browserTickets[id] = expired
	if _, err := f.s.issueBrowserTicket(key, f.session); err != nil || len(f.s.browserTickets) != maxBrowserTickets {
		t.Fatalf("expected ticket reclamation, got %v", err)
	}
}
