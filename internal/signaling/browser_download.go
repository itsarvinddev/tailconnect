package signaling

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/files"
)

const (
	browserTicketTTL  = 45 * time.Second
	maxBrowserTickets = 256
)

// A native browser navigation cannot send our custom session headers. Exchange
// them for a one-use, short-lived POST body scoped to this exact staged file.
// Neither the room secret nor the participant credential goes into a URL.
type browserDownloadTicket struct {
	key     fileDownloadKey
	session participantSession
	expires time.Time
}

// Bound the two small POST bodies even on listeners without a server-wide
// read timeout. Clear the deadline before a long attachment response.
func limitDownloadBody(w http.ResponseWriter, r *http.Request, size int64) func() {
	r.Body = http.MaxBytesReader(w, r.Body, size)
	c := http.NewResponseController(w)
	_ = c.SetReadDeadline(time.Now().Add(15 * time.Second))
	return func() { _ = c.SetReadDeadline(time.Time{}) }
}

func (s *Server) handleBrowserDownloadTicket(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !rejectCrossOriginStateChange(w, r) || !requireJSONContentType(w, r) {
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, 400, "invalid_request", "use room credential headers")
		return
	}
	room, actor, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	if s.files == nil {
		writeError(w, 503, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	var expected struct {
		Size   *int64 `json:"size_bytes"`
		Digest string `json:"sha256"`
	}
	clearDeadline := limitDownloadBody(w, r, 512)
	err := decodeStrictJSON(r.Body, &expected)
	clearDeadline()
	if err != nil || expected.Size == nil {
		writeError(w, 400, "invalid_request", "expected file size and optional digest")
		return
	}
	tr, err := s.files.GetTransfer(r.PathValue("tid"))
	if err != nil || tr.RoomID != room.ID || !s.canReadTransfer(tr, actor.ID) {
		writeTransferError(w, files.ErrTransferNotFound)
		return
	}
	if tr.Status != files.StatusCompleted || tr.BytesTransferred != *expected.Size || tr.SizeBytes != *expected.Size || tr.ComputedSHA256 == "" ||
		(expected.Digest != "" && !strings.EqualFold(tr.ComputedSHA256, expected.Digest)) {
		writeError(w, 409, "file_changed", "download does not match this file")
		return
	}
	key := fileDownloadKey{room.ID, actor.ID, tr.ID}
	// Report a busy server in the page while we can still return a JSON error.
	// The final reservation is made atomically when the form is redeemed.
	if _, ok := s.checkHTTPDownload(key, true, false); !ok {
		writeError(w, 429, "download_busy", "download already active or too many concurrent downloads")
		return
	}
	ticket, err := s.issueBrowserTicket(key, r.Header.Get("X-Participant-Session"))
	if err != nil {
		if errors.Is(err, errBrowserTicketLimit) {
			writeError(w, 429, "download_busy", errBrowserTicketLimit.Error())
			return
		}
		writeError(w, 403, "invalid_session_token", "a current guest session is required")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"ticket": ticket})
}

var errBrowserTicketLimit = errors.New("too many pending browser downloads")

func (s *Server) issueBrowserTicket(key fileDownloadKey, credential string) (string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(credential))
	ticket := base64.RawURLEncoding.EncodeToString(random[:])
	now := time.Now()
	s.participantSessionMu.Lock()
	defer s.participantSessionMu.Unlock()
	session, ok := s.participantSessions[participantSessionKey(key.roomID, key.actorID)]
	if !ok || len(credential) != 43 || subtle.ConstantTimeCompare(digest[:], session.digest[:]) != 1 || !now.Before(session.expiresAt) {
		return "", ErrParticipantNotFound
	}
	if s.browserTickets == nil {
		s.browserTickets = make(map[[32]byte]browserDownloadTicket)
	}
	pending := 0
	for hash, t := range s.browserTickets {
		if !now.Before(t.expires) || s.participantSessions[participantSessionKey(t.key.roomID, t.key.actorID)] != t.session {
			delete(s.browserTickets, hash)
		} else if t.key.roomID == key.roomID && t.key.actorID == key.actorID {
			pending++
		}
	}
	if len(s.browserTickets) >= maxBrowserTickets || pending >= fileDataMaxDownloadsPerPeer {
		return "", errBrowserTicketLimit
	}
	s.browserTickets[sha256.Sum256([]byte(ticket))] = browserDownloadTicket{key, session, now.Add(browserTicketTTL)}
	return ticket, nil
}

func (s *Server) consumeBrowserTicket(ticket, roomID, transferID string) (browserDownloadTicket, bool) {
	hash := sha256.Sum256([]byte(ticket))
	s.participantSessionMu.Lock()
	defer s.participantSessionMu.Unlock()
	grant, ok := s.browserTickets[hash]
	if !ok || grant.key.roomID != roomID || grant.key.transferID != transferID {
		return browserDownloadTicket{}, false
	}
	delete(s.browserTickets, hash)
	session, ok := s.participantSessions[participantSessionKey(roomID, grant.key.actorID)]
	now := time.Now()
	return grant, ok && session == grant.session && now.Before(grant.expires) && now.Before(session.expiresAt)
}

func (s *Server) handleBrowserDownload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !rejectCrossOriginStateChange(w, r) {
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		writeError(w, 415, "form_required", "a download form is required")
		return
	}
	clearDeadline := limitDownloadBody(w, r, 128)
	err = r.ParseForm()
	clearDeadline()
	if r.URL.RawQuery != "" || r.Header.Get("Range") != "" || err != nil || len(r.PostForm) != 1 ||
		len(r.PostForm["ticket"]) != 1 || len(r.PostForm.Get("ticket")) != 43 {
		writeError(w, 400, "invalid_request", "expected a single download ticket")
		return
	}
	grant, valid := s.consumeBrowserTicket(r.PostForm.Get("ticket"), r.PathValue("id"), r.PathValue("tid"))
	key := grant.key
	if !valid || !s.manager.isApproved(key.roomID, key.actorID) {
		writeError(w, 403, "invalid_download", "download permission expired")
		return
	}
	s.downloadChunk(w, r, key, &grant.session)
}

// Ticket expiry is a deadline to start the transfer. A long download may
// continue while its participant session remains current.
func (s *Server) browserSessionCurrent(key fileDownloadKey, session participantSession) bool {
	s.participantSessionMu.RLock()
	current := s.participantSessions[participantSessionKey(key.roomID, key.actorID)]
	s.participantSessionMu.RUnlock()
	return current == session && time.Now().Before(session.expiresAt)
}
