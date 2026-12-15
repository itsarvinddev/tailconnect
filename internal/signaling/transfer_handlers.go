package signaling

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/notify"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

const (
	maxChunkUploadBytes    = 16 * 1024 * 1024 // 16 MiB per HTTP chunk
	httpTransferBlockBytes = 128 << 10
)

// A room read owns one block through the last Write. Keep at most 256 KiB
// when idle, independent of the number of processors or past readers.
type downloadBufferCache chan []byte

var httpDownloadBuffers = make(downloadBufferCache, 2)

func (c downloadBufferCache) take(length int64) []byte {
	if length < httpTransferBlockBytes {
		return make([]byte, length)
	}
	select {
	case buf := <-c:
		return buf
	default:
		return make([]byte, httpTransferBlockBytes)
	}
}

func (c downloadBufferCache) put(buf []byte) {
	if len(buf) != httpTransferBlockBytes || cap(buf) != httpTransferBlockBytes {
		return
	}
	// Scrub the entire block before another request can borrow it, including
	// on disconnect, digest failure or revocation after a partial final read.
	clear(buf)
	select {
	case c <- buf:
	default:
	}
}

func (s *Server) handleListTransfers(w http.ResponseWriter, r *http.Request) {
	if s.files == nil {
		writeJSON(w, http.StatusOK, protocol.ListTransfersResponse{Transfers: []protocol.TransferRecord{}})
		return
	}
	roomID := strings.TrimSpace(r.URL.Query().Get("room_id"))
	list := s.files.ListTransfersForRoom(roomID)
	out := make([]protocol.TransferRecord, 0, len(list))
	for _, tr := range list {
		out = append(out, toProtocolTransfer(tr))
	}
	writeJSON(w, http.StatusOK, protocol.ListTransfersResponse{Transfers: out})
}

func (s *Server) handleCreateTransfer(w http.ResponseWriter, r *http.Request) {
	if s.files == nil {
		writeError(w, http.StatusServiceUnavailable, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	var req protocol.CreateTransferRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if strings.TrimSpace(req.FileName) == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "file_name is required")
		return
	}
	sender := strings.TrimSpace(req.SenderPeerID)
	if sender == "" {
		sender = "p_host"
	}
	senderName := strings.TrimSpace(req.SenderName)
	if senderName == "" && sender == "p_host" {
		senderName = s.resolveHostDisplayName()
	}
	mime := strings.TrimSpace(req.MIMEType)
	if mime == "" {
		mime = "application/octet-stream"
	}

	tr, err := s.files.CreateOffer(files.Offer{
		RoomID:       strings.TrimSpace(req.RoomID),
		SenderPeerID: sender,
		SenderName:   senderName,
		FileName:     req.FileName,
		SizeBytes:    req.SizeBytes,
		MIMEType:     mime,
		ExpectedHash: req.ExpectedSHA256,
		Destination:  files.Destination(strings.TrimSpace(req.Destination)),
		RelativePath: strings.TrimSpace(req.RelativePath),
	})
	if err != nil {
		writeTransferError(w, err)
		return
	}

	autoApproved := false
	if tr.RoomID != "" {
		// Room/chat transfers auto-approve immediately so neither host nor
		// approved room participants have to click a manual "Accept File" prompt.
		if approved, approveErr := s.files.Approve(tr.ID); approveErr == nil {
			tr = approved
			autoApproved = true
		}
	}

	s.recordAudit(r.Context(), tr.RoomID, sender, "file.offered", map[string]any{
		"transfer_id":   tr.ID,
		"file_name":     tr.SafeFileName,
		"size_bytes":    tr.SizeBytes,
		"auto_approved": autoApproved,
	})
	s.broadcastTransferUpdate(r.Context(), tr)
	if sender != "p_host" && !autoApproved {
		s.sendHostNotification(notify.Message{
			Title:   "TailConnect — Incoming File Offer",
			Body:    fmt.Sprintf("%s wants to send %s (%d bytes).", senderName, tr.SafeFileName, tr.SizeBytes),
			Urgency: notify.UrgencyNormal,
			Key:     "file:" + tr.ID,
		})
	}
	writeJSON(w, http.StatusCreated, toProtocolTransfer(tr))
}

func (s *Server) handleApproveTransfer(w http.ResponseWriter, r *http.Request) {
	if s.files == nil {
		writeError(w, http.StatusServiceUnavailable, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	id := r.PathValue("id")
	tr, err := s.files.Approve(id)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	s.recordAudit(r.Context(), tr.RoomID, "p_host", "file.approved", map[string]any{
		"transfer_id": tr.ID,
		"file_name":   tr.SafeFileName,
	})
	s.broadcastTransferUpdate(r.Context(), tr)
	writeJSON(w, http.StatusOK, toProtocolTransfer(tr))
}

func (s *Server) handleRejectTransfer(w http.ResponseWriter, r *http.Request) {
	if s.files == nil {
		writeError(w, http.StatusServiceUnavailable, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	id := r.PathValue("id")
	tr, err := s.files.Reject(id)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	s.recordAudit(r.Context(), tr.RoomID, "p_host", "file.rejected", map[string]any{
		"transfer_id": tr.ID,
		"file_name":   tr.SafeFileName,
	})
	s.broadcastTransferUpdate(r.Context(), tr)
	writeJSON(w, http.StatusOK, toProtocolTransfer(tr))
}

func (s *Server) handleCancelTransfer(w http.ResponseWriter, r *http.Request) {
	if s.files == nil {
		writeError(w, http.StatusServiceUnavailable, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	id := r.PathValue("id")
	tr, err := s.files.Cancel(id)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	s.recordAudit(r.Context(), tr.RoomID, "p_host", "file.cancelled", map[string]any{
		"transfer_id": tr.ID,
		"file_name":   tr.SafeFileName,
	})
	s.broadcastTransferUpdate(r.Context(), tr)
	writeJSON(w, http.StatusOK, toProtocolTransfer(tr))
}

// handleUploadTransferChunk supports resumable uploads via X-Chunk-Offset or Content-Range
// ("bytes <start>-<end>/<total>") and automatically finalizes & SHA-256 verifies on the last byte.
func (s *Server) handleUploadTransferChunk(w http.ResponseWriter, r *http.Request) {
	s.uploadChunk(w, r, r.PathValue("id"), "", "")
}

func (s *Server) uploadChunk(w http.ResponseWriter, r *http.Request, id, roomID, actor string) {
	if s.files == nil {
		writeError(w, http.StatusServiceUnavailable, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	existing, err := s.files.GetTransfer(id)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	if actor != "" {
		if existing.RoomID != roomID || existing.ClipboardExport {
			writeTransferError(w, files.ErrTransferNotFound)
			return
		}
		if existing.SenderPeerID != actor {
			writeError(w, http.StatusForbidden, "transfer_sender_mismatch", "only the offer sender may upload chunks")
			return
		}
	}
	if existing.Status != files.StatusApproved && existing.Status != files.StatusInProgress {
		writeTransferError(w, files.ErrTransferNotAllowed)
		return
	}
	offset, length, err := parseUploadRange(r, existing.SizeBytes)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_offset", err.Error())
		return
	}
	if offset != existing.BytesTransferred {
		writeTransferError(w, files.ErrOffsetMismatch)
		return
	}
	limit := min(int64(maxChunkUploadBytes), existing.SizeBytes-offset)
	if length > limit {
		writeTransferError(w, files.ErrSizeExceeded)
		return
	}
	if offset == 0 {
		if err := s.files.CheckStagingCapacity(id); err != nil {
			writeTransferError(w, err)
			return
		}
	}
	tr, ok := s.writeUploadPayload(w, r, existing, actor, length, limit)
	if !ok {
		return
	}

	// Auto-finalize once exact declared byte length is reached.
	if tr.BytesTransferred == tr.SizeBytes {
		done, finErr := s.files.Finalize(id)
		if finErr != nil {
			writeTransferError(w, finErr)
			return
		}
		tr = s.finishTransfer(r.Context(), done, actor, "http")
		if tr.Status != files.StatusCompleted || (actor != "" && !s.manager.isApproved(roomID, actor)) {
			writeTransferError(w, files.ErrTransferNotAllowed)
			return
		}
	} else {
		s.broadcastTransferUpdate(r.Context(), tr)
	}
	writeJSON(w, http.StatusOK, toProtocolTransfer(tr))
}

// Hold the shared payload budget only through the staged write. Delivery
// can involve a much larger copy and must not stall the next HTTP chunk.
func (s *Server) writeUploadPayload(w http.ResponseWriter, r *http.Request, existing files.Transfer, actor string, length, limit int64) (files.Transfer, bool) {
	// Bound simultaneous payloads. Unknown-length requests reserve the most
	// they can consume, and known lengths need just one exact allocation.
	budget := length
	if budget < 0 {
		budget = limit
	}
	if err := s.uploadBudget.Acquire(r.Context(), budget); err != nil {
		return files.Transfer{}, false
	}
	defer s.uploadBudget.Release(budget)
	data, err := readUploadChunk(r.Body, length, limit)
	if err != nil {
		if errors.Is(err, files.ErrSizeExceeded) {
			writeTransferError(w, err)
		} else {
			writeError(w, http.StatusBadRequest, "read_failed", "chunk length does not match the upload request")
		}
		return files.Transfer{}, false
	}
	if len(data) == 0 && existing.SizeBytes != 0 {
		writeError(w, http.StatusBadRequest, "empty_chunk", "chunk must contain data")
		return files.Transfer{}, false
	}
	// A single 16 MiB turn at the 2 MiB/s floor blocks every other upload
	// and download for eight seconds. Yield between charges during congestion
	// while retaining one validated body and one staged write. Authorization
	// can change during the body read or any wait.
	for remaining := len(data); ; {
		if r.Context().Err() != nil {
			return files.Transfer{}, false
		}
		if actor != "" && !s.manager.isApproved(existing.RoomID, actor) {
			writeTransferError(w, files.ErrTransferNotAllowed)
			return files.Transfer{}, false
		}
		if remaining == 0 || s.transferPacer == nil || !s.transferPacer.Throttled() {
			break
		}
		charge := min(remaining, httpTransferBlockBytes)
		if err := s.transferPacer.Wait(r.Context(), charge); err != nil {
			return files.Transfer{}, false
		}
		remaining -= charge
	}
	tr, err := s.files.WriteChunk(existing.ID, existing.BytesTransferred, data)
	if err != nil {
		writeTransferError(w, err)
		return files.Transfer{}, false
	}
	return tr, true
}

func (s *Server) handleFinalizeTransfer(w http.ResponseWriter, r *http.Request) {
	if s.files == nil {
		writeError(w, http.StatusServiceUnavailable, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	id := r.PathValue("id")
	tr, err := s.files.Finalize(id)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	tr = s.finishTransfer(r.Context(), tr, "", "http")
	if tr.Status != files.StatusCompleted {
		writeTransferError(w, files.ErrTransferNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, toProtocolTransfer(tr))
}

// handleDownloadTransferChunk serves full file downloads (streaming directly
// from disk with no 8 MiB cap) and resumable HTTP Range slices cleanly.
func (s *Server) handleDownloadTransferChunk(w http.ResponseWriter, r *http.Request) {
	s.downloadChunk(w, r, fileDownloadKey{transferID: r.PathValue("id")}, nil)
}

// Keep HTTP and RTC quotas separate so HTTP resume still works while a
// cancelled RTC worker drains. Parallel Range reads count individually.
// The returned count excludes this request and is only a hint for choosing
// the I/O path. Capacity is always checked under the reservation lock.
func (s *Server) checkHTTPDownload(key fileDownloadKey, native, reserve bool) (others int, ok bool) {
	s.fileDataMu.Lock()
	defer s.fileDataMu.Unlock()
	if native && s.fileHTTPDownloads[key] > 0 {
		return 0, false
	}
	total, actor := 0, 0
	for k, count := range s.fileHTTPDownloads {
		total += count
		if k.roomID == key.roomID && k.actorID == key.actorID {
			actor += count
		}
	}
	if total >= fileDataMaxDownloads || actor >= fileDataMaxDownloadsPerPeer {
		return 0, false
	}
	if reserve {
		if s.fileHTTPDownloads == nil {
			s.fileHTTPDownloads = make(map[fileDownloadKey]int)
		}
		s.fileHTTPDownloads[key]++
	}
	return total, true
}

func (s *Server) releaseHTTPDownload(key fileDownloadKey) {
	s.fileDataMu.Lock()
	defer s.fileDataMu.Unlock()
	if s.fileHTTPDownloads[key] <= 1 {
		delete(s.fileHTTPDownloads, key)
	} else {
		s.fileHTTPDownloads[key]--
	}
}

func (s *Server) downloadChunk(w http.ResponseWriter, r *http.Request, key fileDownloadKey, browserSession *participantSession) {
	id, roomID, actor := key.transferID, key.roomID, key.actorID
	if s.files == nil {
		writeError(w, http.StatusServiceUnavailable, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	tr, err := s.files.GetTransfer(id)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	if actor != "" && (tr.RoomID != roomID || !s.canReadTransfer(tr, actor)) {
		writeTransferError(w, files.ErrTransferNotFound)
		return
	}
	if tr.Status != files.StatusCompleted {
		writeTransferError(w, files.ErrTransferNotAllowed)
		return
	}

	offset := int64(0)
	chunkLen := tr.BytesTransferred
	isPartial := false

	if rng := strings.TrimSpace(r.Header.Get("Range")); strings.HasPrefix(rng, "bytes=") {
		spec := strings.TrimPrefix(rng, "bytes=")
		startStr, endStr, ok := strings.Cut(spec, "-")
		if !ok {
			writeError(w, http.StatusRequestedRangeNotSatisfiable, "invalid_range", "malformed Range header")
			return
		}
		start, err := strconv.ParseInt(strings.TrimSpace(startStr), 10, 64)
		if err != nil || start < 0 || start >= tr.BytesTransferred {
			writeError(w, http.StatusRequestedRangeNotSatisfiable, "invalid_range", "range start out of bounds")
			return
		}
		end := tr.BytesTransferred - 1
		if strings.TrimSpace(endStr) != "" {
			parsedEnd, err := strconv.ParseInt(strings.TrimSpace(endStr), 10, 64)
			if err != nil || parsedEnd < start {
				writeError(w, http.StatusRequestedRangeNotSatisfiable, "invalid_range", "range end invalid")
				return
			}
			if parsedEnd < end {
				end = parsedEnd
			}
		}
		offset = start
		chunkLen = end - start + 1
		isPartial = true
	}

	var others int
	if actor != "" {
		var ok bool
		others, ok = s.checkHTTPDownload(key, browserSession != nil, true)
		if !ok {
			writeError(w, http.StatusTooManyRequests, "download_busy", "too many concurrent downloads")
			return
		}
		defer s.releaseHTTPDownload(key)
	}
	f, _, err := s.files.OpenStagedFile(id)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	defer func() { _ = f.Close() }()

	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			writeTransferError(w, err)
			return
		}
	}

	w.Header().Set("Content-Type", tr.MIMEType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": tr.SafeFileName}))
	if browserSession != nil {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Accept-Ranges", "none")
	} else {
		w.Header().Set("Accept-Ranges", "bytes")
	}
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Content-Length", strconv.FormatInt(chunkLen, 10))
	if tr.ComputedSHA256 != "" {
		w.Header().Set("X-TailAssist-SHA256", tr.ComputedSHA256)
	}
	if isPartial && chunkLen > 0 {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+chunkLen-1, tr.BytesTransferred))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	if chunkLen == 0 || r.Method == http.MethodHead {
		return
	}
	if actor == "" && (s.transferPacer == nil || !s.transferPacer.Throttled()) {
		_, _ = io.CopyN(w, f, chunkLen)
		return
	}
	controller := http.NewResponseController(w)
	defer func() { _ = controller.SetWriteDeadline(time.Time{}) }()
	// A lone reader usually reuses a cached buffer. For simultaneous
	// HTTP/1 downloads, let net/http use sendfile where available instead
	// of allocating a buffer per reader. Limit each copy to one block so
	// pacing and revocation remain effective even for large Range requests.
	var src *io.LimitedReader
	var buf []byte
	direct, ok := w.(io.ReaderFrom)
	if others > 0 && ok && r.ProtoMajor == 1 && r.TLS == nil && browserSession == nil && chunkLen >= httpTransferBlockBytes {
		src = &io.LimitedReader{R: f.File}
	} else {
		buf = httpDownloadBuffers.take(chunkLen)
		defer httpDownloadBuffers.put(buf)
	}
	ctx := r.Context()
	authorized := func() bool {
		if ctx.Err() != nil || !s.files.IsCompleted(id) {
			return false
		}
		if browserSession != nil && !s.browserSessionCurrent(key, *browserSession) {
			return false
		}
		return actor == "" || (s.manager.isApproved(roomID, actor) && s.canReadTransfer(tr, actor))
	}
	digest := sha256.New()
	for remaining := chunkLen; remaining > 0; {
		size := min(remaining, httpTransferBlockBytes)
		if src == nil {
			chunk := buf[:size]
			if _, err := io.ReadFull(f, chunk); err != nil {
				return
			}
			// Browser saves bypass the page's incremental SHA-256 check.
			// Withhold the final block on corruption.
			if browserSession != nil {
				digest.Write(chunk)
				if remaining == size && hex.EncodeToString(digest.Sum(nil)) != tr.ComputedSHA256 {
					return
				}
			}
		}
		// Don't queue an already revoked reader for scarce bandwidth.
		// A grant can change during the wait, so always recheck afterwards.
		if s.transferPacer != nil && s.transferPacer.Throttled() {
			if !authorized() || s.transferPacer.Wait(ctx, int(size)) != nil {
				return
			}
		}
		if !authorized() {
			return
		}
		// Refresh on progress. A stalled client cannot keep a file lease
		// indefinitely, and a large, healthy transfer has no total deadline.
		_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if src != nil {
			src.N = size
			if n, err := direct.ReadFrom(src); err != nil || n != size {
				return
			}
		} else if n, err := w.Write(buf[:size]); err != nil || int64(n) != size {
			return
		}
		remaining -= size
	}
}

// parseUploadRange reconciles all supplied offsets. A negative length means
// the request is chunked and has no Content-Range to establish its exact size.
func parseUploadRange(r *http.Request, size int64) (int64, int64, error) {
	invalid := errors.New("invalid or conflicting upload offset, range or length")
	offset, length := int64(-1), r.ContentLength
	setOffset := func(raw string) bool {
		value, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 63)
		if err != nil || (offset >= 0 && offset != int64(value)) {
			return false
		}
		offset = int64(value)
		return true
	}
	for _, raw := range r.Header.Values("X-Chunk-Offset") {
		if !setOffset(raw) {
			return 0, 0, invalid
		}
	}
	for _, raw := range r.URL.Query()["offset"] {
		if !setOffset(raw) {
			return 0, 0, invalid
		}
	}
	for _, cr := range r.Header.Values("Content-Range") {
		spec, ok := strings.CutPrefix(strings.TrimSpace(cr), "bytes ")
		bounds, totalRaw, _ := strings.Cut(spec, "/")
		startRaw, endRaw, _ := strings.Cut(bounds, "-")
		end, endErr := strconv.ParseUint(endRaw, 10, 63)
		total, totalErr := strconv.ParseUint(totalRaw, 10, 63)
		if !ok || !setOffset(startRaw) || endErr != nil || totalErr != nil ||
			int64(total) != size || int64(end) < offset || int64(end) >= size {
			return 0, 0, invalid
		}
		n := int64(end) - offset + 1
		if length >= 0 && n != length {
			return 0, 0, invalid
		}
		length = n
	}
	return max(offset, 0), length, nil
}

func readUploadChunk(body io.Reader, length, limit int64) ([]byte, error) {
	if length < 0 {
		data, err := io.ReadAll(io.LimitReader(body, limit+1))
		if int64(len(data)) > limit {
			return nil, files.ErrSizeExceeded
		}
		return data, err
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(body, data); err != nil {
		return nil, err
	}
	var extra [1]byte
	if _, err := io.ReadFull(body, extra[:]); err != io.EOF {
		return nil, errors.New("unexpected data after upload chunk")
	}
	return data, nil
}

func (s *Server) broadcastTransferUpdate(ctx context.Context, tr files.Transfer) {
	switch tr.Status {
	case files.StatusCompleted, files.StatusCancelled, files.StatusRejected:
		s.clearFileDataProgress(tr.ID)
	}
	if tr.ClipboardExport {
		s.broadcastClipboardFileTransfer(ctx, tr)
		return
	}

	if tr.RoomID == "" {
		// Standalone, host-only offers have no room audience.
		return
	}
	payload, err := json.Marshal(toProtocolTransfer(tr))
	if err != nil {
		return
	}
	if s.rtc != nil {
		s.rtc.BroadcastRoom(ctx, tr.RoomID, "", rtc.ChannelFiles, payload)
	}
	s.hub.BroadcastRoom(tr.RoomID, "", protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalTransferUpdate,
		RoomID:   tr.RoomID,
		SenderID: tr.SenderPeerID,
		SentAt:   time.Now().UTC(),
		Payload:  payload,
	})
}

// canReadTransfer is called after checking room membership. A copied file
// requires both a copy-time grant and a current relationship with the host.
func (s *Server) canReadTransfer(tr files.Transfer, actor string) bool {
	if !tr.ClipboardExport || actor == hostParticipantID {
		return true
	}
	_, granted := slices.BinarySearch(tr.ClipboardRecipients, actor)
	return granted && s.shouldWriteHostClipboard(tr.RoomID, actor)
}

func (s *Server) handleRoomListTransfers(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	if s.files == nil {
		writeJSON(w, http.StatusOK, protocol.ListTransfersResponse{Transfers: []protocol.TransferRecord{}})
		return
	}
	list := s.files.ListTransfersForRoom(room.ID)
	out := make([]protocol.TransferRecord, 0, len(list))
	for _, tr := range list {
		if !s.canReadTransfer(tr, participant.ID) {
			continue
		}
		out = append(out, toProtocolTransfer(tr))
	}
	writeJSON(w, http.StatusOK, protocol.ListTransfersResponse{Transfers: out})
}

func (s *Server) handleRoomCreateTransfer(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	if s.files == nil {
		writeError(w, http.StatusServiceUnavailable, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	var req protocol.CreateTransferRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if strings.TrimSpace(req.FileName) == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "file_name is required")
		return
	}
	if !s.manager.isApproved(room.ID, participant.ID) {
		writeTransferError(w, files.ErrTransferNotAllowed)
		return
	}
	destination, err := files.ParseDestination(req.Destination)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	if (destination == files.DestinationClipboard || destination == files.DestinationWindow) && !s.canDeliverClipboardFile(room.ID, participant.ID) {
		writeError(w, http.StatusForbidden, "control_required", "host control permission is required for clipboard delivery")
		return
	}
	if destination == files.DestinationWindow && !s.windowDropZoneEnabled() {
		writeError(w, http.StatusForbidden, "window_drop_unavailable", "window drops are not available on this host")
		return
	}
	mime := strings.TrimSpace(req.MIMEType)
	if mime == "" {
		mime = "application/octet-stream"
	}
	tr, err := s.files.CreateOffer(files.Offer{
		RoomID:       room.ID,
		SenderPeerID: participant.ID,
		SenderName:   participant.DisplayName,
		FileName:     req.FileName,
		SizeBytes:    req.SizeBytes,
		MIMEType:     mime,
		ExpectedHash: req.ExpectedSHA256,
		Destination:  destination,
		RelativePath: strings.TrimSpace(req.RelativePath),
	})
	if err != nil {
		writeTransferError(w, err)
		return
	}
	// Approved room participants can share files directly into the room without
	// blocking on a manual "Accept File" click from the host.
	approved, approveErr := s.files.Approve(tr.ID)
	if approveErr == nil {
		tr = approved
	}
	s.recordAudit(r.Context(), room.ID, participant.ID, "file.offered", map[string]any{
		"transfer_id":   tr.ID,
		"file_name":     tr.SafeFileName,
		"size_bytes":    tr.SizeBytes,
		"auto_approved": approveErr == nil,
	})
	s.broadcastTransferUpdate(r.Context(), tr)
	writeJSON(w, http.StatusCreated, toProtocolTransfer(tr))
}

func (s *Server) handleRoomUploadTransferChunk(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	s.uploadChunk(w, r, r.PathValue("tid"), room.ID, participant.ID)
}

func (s *Server) handleRoomDownloadTransferChunk(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	s.downloadChunk(w, r, fileDownloadKey{room.ID, participant.ID, r.PathValue("tid")}, nil)
}

func (s *Server) handleRoomCancelTransfer(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	if s.files == nil {
		writeError(w, http.StatusServiceUnavailable, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	tid := r.PathValue("tid")
	existing, err := s.files.GetTransfer(tid)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	if existing.RoomID != room.ID {
		writeTransferError(w, files.ErrTransferNotFound)
		return
	}
	if existing.SenderPeerID != participant.ID && participant.Role != protocol.RoleHost {
		writeError(w, http.StatusForbidden, "transfer_sender_mismatch", "only the sender or host may cancel a transfer")
		return
	}
	tr, err := s.files.Cancel(tid)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	s.recordAudit(r.Context(), room.ID, participant.ID, "file.cancelled", map[string]any{
		"transfer_id": tr.ID,
		"file_name":   tr.SafeFileName,
	})
	s.broadcastTransferUpdate(r.Context(), tr)
	writeJSON(w, http.StatusOK, toProtocolTransfer(tr))
}

func toProtocolTransfer(tr files.Transfer) protocol.TransferRecord {
	origin := ""
	if tr.ClipboardExport {
		origin = protocol.TransferOriginClipboard
	}
	return protocol.TransferRecord{
		ID:               tr.ID,
		RoomID:           tr.RoomID,
		SenderPeerID:     tr.SenderPeerID,
		SenderName:       tr.SenderName,
		SafeFileName:     tr.SafeFileName,
		SizeBytes:        tr.SizeBytes,
		MIMEType:         tr.MIMEType,
		ExpectedSHA256:   tr.ExpectedSHA256,
		ComputedSHA256:   tr.ComputedSHA256,
		BytesTransferred: tr.BytesTransferred,
		Status:           string(tr.Status),
		Destination:      tr.Destination,
		RelativePath:     tr.RelativePath,
		DeliveryError:    tr.DeliveryError,
		Origin:           origin,
		CreatedAt:        tr.CreatedAt,
		UpdatedAt:        tr.UpdatedAt,
	}
}

func writeTransferError(w http.ResponseWriter, err error) {
	var pathError *os.PathError
	switch {
	case errors.As(err, &pathError), errors.Is(err, files.ErrStageChanged):
		writeError(w, http.StatusInternalServerError, "transfer_io_failed", "staged file unavailable")
	case errors.Is(err, files.ErrTransferNotFound):
		writeError(w, http.StatusNotFound, "transfer_not_found", err.Error())
	case errors.Is(err, files.ErrTransferNotAllowed):
		writeError(w, http.StatusForbidden, "transfer_not_approved", err.Error())
	case errors.Is(err, files.ErrOffsetMismatch):
		writeError(w, http.StatusConflict, "offset_mismatch", err.Error())
	case errors.Is(err, files.ErrSizeExceeded):
		writeError(w, http.StatusRequestEntityTooLarge, "size_exceeded", err.Error())
	case errors.Is(err, files.ErrStagingQuota):
		writeError(w, http.StatusInsufficientStorage, "staging_quota", files.ErrStagingQuota.Error())
	case errors.Is(err, files.ErrTransferLimit):
		writeError(w, http.StatusTooManyRequests, "transfer_limit", files.ErrTransferLimit.Error())
	case errors.Is(err, files.ErrDigestMismatch):
		writeError(w, http.StatusUnprocessableEntity, "sha256_mismatch", err.Error())
	default:
		writeError(w, http.StatusBadRequest, "transfer_error", err.Error())
	}
}

// handleListTransferDestinations reports which drop zones this host will
// deliver completed transfers into, so the viewer only offers zones that
// actually exist on the controlled machine.
func (s *Server) handleListTransferDestinations(w http.ResponseWriter, _ *http.Request) {
	s.writeTransferDestinations(w, true, false)
}

// "window" is a capability: each probe and drop is authorized on its own.
func (s *Server) writeTransferDestinations(w http.ResponseWriter, clipboardAllowed, windowOffered bool) {
	resp := protocol.TransferDestinationsResponse{
		Destinations: []string{},
	}
	if s.files != nil {
		dirs := s.files.DestinationDirs()
		for _, dest := range []files.Destination{
			files.DestinationDownloads,
			files.DestinationDesktop,
			files.DestinationClipboard,
		} {
			if dest == files.DestinationClipboard {
				if _, ok := s.clipboardSyncer.(clipboard.FileSyncer); !clipboardAllowed || !ok {
					continue
				}
			}
			if dirs.Dir(dest) != "" {
				resp.Destinations = append(resp.Destinations, string(dest))
			}
		}
		if windowOffered && s.windowDropZoneEnabled() {
			resp.Destinations = append(resp.Destinations, string(files.DestinationWindow))
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
