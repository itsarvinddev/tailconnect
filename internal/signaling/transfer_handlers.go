package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itsarvinddev/tailassist/internal/clipboard"
	"github.com/itsarvinddev/tailassist/internal/files"
	"github.com/itsarvinddev/tailassist/internal/notify"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
)

const maxChunkUploadBytes = 16 * 1024 * 1024 // 16 MiB per HTTP chunk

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
			Title:   "TailAssist — Incoming File Offer",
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
	if s.files == nil {
		writeError(w, http.StatusServiceUnavailable, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	id := r.PathValue("id")
	offset, err := parseUploadOffset(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_offset", err.Error())
		return
	}
	existing, err := s.files.GetTransfer(id)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	if existing.Status != files.StatusApproved && existing.Status != files.StatusInProgress {
		writeTransferError(w, files.ErrTransferNotAllowed)
		return
	}
	if r.ContentLength > maxChunkUploadBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "chunk_too_large", "chunk exceeds 16 MiB limit")
		return
	}

	// Bulk uploads share the uplink with the live screen stream, so yield when
	// the congestion controller has flagged the media path. Only pace validated,
	// bounded requests so forged Content-Length headers cannot poison the bucket.
	pacedDeclared := false
	if s.transferPacer != nil && r.ContentLength > 0 {
		pacedDeclared = true
		if err := s.transferPacer.Wait(r.Context(), int(r.ContentLength)); err != nil {
			return
		}
	}

	data, err := io.ReadAll(io.LimitReader(r.Body, maxChunkUploadBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read_failed", err.Error())
		return
	}
	if len(data) > maxChunkUploadBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "chunk_too_large", "chunk exceeds 16 MiB limit")
		return
	}
	if s.transferPacer != nil && !pacedDeclared && len(data) > 0 {
		if err := s.transferPacer.Wait(r.Context(), len(data)); err != nil {
			return
		}
	}

	tr, err := s.files.WriteChunk(id, offset, data)
	if err != nil {
		writeTransferError(w, err)
		return
	}

	// Auto-finalize once exact declared byte length is reached.
	if tr.BytesTransferred == tr.SizeBytes {
		done, finErr := s.files.Finalize(id)
		if finErr != nil {
			writeTransferError(w, finErr)
			return
		}
		tr = done
		// Best-effort delivery into the requested drop zone; the staged copy
		// stays downloadable either way.
		tr = s.deliverTransfer(r.Context(), tr)
		s.recordAudit(r.Context(), tr.RoomID, tr.SenderPeerID, "file.completed", map[string]any{
			"transfer_id": tr.ID,
			"file_name":   tr.SafeFileName,
			"sha256":      tr.ComputedSHA256,
		})
	}
	s.broadcastTransferUpdate(r.Context(), tr)

	writeJSON(w, http.StatusOK, toProtocolTransfer(tr))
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
	// Delivery is best-effort: a finalized transfer is always downloadable from
	// staging even when the drop zone is unavailable.
	tr = s.deliverTransfer(r.Context(), tr)
	s.recordAudit(r.Context(), tr.RoomID, tr.SenderPeerID, "file.completed", map[string]any{
		"transfer_id": tr.ID,
		"file_name":   tr.SafeFileName,
		"sha256":      tr.ComputedSHA256,
	})
	s.broadcastTransferUpdate(r.Context(), tr)
	writeJSON(w, http.StatusOK, toProtocolTransfer(tr))
}

// handleDownloadTransferChunk serves full file downloads (streaming directly
// from disk with no 8 MiB cap) and resumable HTTP Range slices cleanly.
func (s *Server) handleDownloadTransferChunk(w http.ResponseWriter, r *http.Request) {
	if s.files == nil {
		writeError(w, http.StatusServiceUnavailable, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	id := r.PathValue("id")
	tr, err := s.files.GetTransfer(id)
	if err != nil {
		writeTransferError(w, err)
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
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, tr.SafeFileName))
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Accept-Ranges", "bytes")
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
	if chunkLen > 0 {
		if s.transferPacer != nil && s.transferPacer.Throttled() {
			buf := make([]byte, 256*1024)
			remaining := chunkLen
			for remaining > 0 {
				want := int64(len(buf))
				if want > remaining {
					want = remaining
				}
				n, readErr := f.Read(buf[:want])
				if n > 0 {
					if err := s.transferPacer.Wait(r.Context(), n); err != nil {
						return
					}
					if _, writeErr := w.Write(buf[:n]); writeErr != nil {
						return
					}
					remaining -= int64(n)
				}
				if readErr != nil {
					return
				}
			}
		} else {
			buf := make([]byte, 256*1024)
			_, _ = io.CopyBuffer(w, io.LimitReader(f, chunkLen), buf)
		}
	}
}

func parseUploadOffset(r *http.Request) (int64, error) {
	if raw := strings.TrimSpace(r.Header.Get("X-Chunk-Offset")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			return 0, errors.New("X-Chunk-Offset must be a non-negative integer")
		}
		return n, nil
	}
	if cr := strings.TrimSpace(r.Header.Get("Content-Range")); strings.HasPrefix(cr, "bytes ") {
		rest := strings.TrimPrefix(cr, "bytes ")
		rangePart, _, _ := strings.Cut(rest, "/")
		startStr, _, ok := strings.Cut(rangePart, "-")
		if !ok {
			return 0, errors.New("invalid Content-Range header")
		}
		n, err := strconv.ParseInt(strings.TrimSpace(startStr), 10, 64)
		if err != nil || n < 0 {
			return 0, errors.New("invalid Content-Range start")
		}
		return n, nil
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("offset")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			return 0, errors.New("offset query parameter must be non-negative")
		}
		return n, nil
	}
	return 0, nil
}

func (s *Server) broadcastTransferUpdate(ctx context.Context, tr files.Transfer) {
	if tr.ClipboardExport {
		s.broadcastClipboardFileTransfer(ctx, tr)
		return
	}

	payload, err := json.Marshal(toProtocolTransfer(tr))
	if err != nil {
		return
	}
	if tr.RoomID != "" {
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
		return
	}
	if s.rtc != nil {
		s.rtc.BroadcastAll(ctx, rtc.ChannelFiles, payload)
	}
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
		if tr.ClipboardExport && !(participant.ID == hostParticipantID || slices.Contains(tr.ClipboardRecipients, participant.ID) && s.canSyncClipboard(room.ID, participant.ID) && s.shouldWriteHostClipboard(room.ID, participant.ID)) {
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
		Destination:  files.Destination(strings.TrimSpace(req.Destination)),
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
	if s.files == nil {
		writeError(w, http.StatusServiceUnavailable, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	tid := r.PathValue("tid")
	tr, err := s.files.GetTransfer(tid)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	if tr.RoomID != room.ID {
		writeTransferError(w, files.ErrTransferNotFound)
		return
	}
	if tr.SenderPeerID != participant.ID {
		writeError(w, http.StatusForbidden, "transfer_sender_mismatch", "only the offer sender may upload chunks")
		return
	}
	r2 := r.Clone(r.Context())
	r2.SetPathValue("id", tid)
	s.handleUploadTransferChunk(w, r2)
}

func (s *Server) handleRoomDownloadTransferChunk(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	if s.files == nil {
		writeError(w, http.StatusServiceUnavailable, "files_unavailable", "file transfer manager is not initialized")
		return
	}
	tid := r.PathValue("tid")
	tr, err := s.files.GetTransfer(tid)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	if tr.RoomID != room.ID {
		writeTransferError(w, files.ErrTransferNotFound)
		return
	}
	if tr.ClipboardExport && !(participant.ID == hostParticipantID || slices.Contains(tr.ClipboardRecipients, participant.ID) && s.canSyncClipboard(room.ID, participant.ID) && s.shouldWriteHostClipboard(room.ID, participant.ID)) {
		writeTransferError(w, files.ErrTransferNotFound)
		return
	}
	r2 := r.Clone(r.Context())
	r2.SetPathValue("id", tid)
	s.handleDownloadTransferChunk(w, r2)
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
		CreatedAt:        tr.CreatedAt,
		UpdatedAt:        tr.UpdatedAt,
	}
}

func writeTransferError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, files.ErrTransferNotFound):
		writeError(w, http.StatusNotFound, "transfer_not_found", err.Error())
	case errors.Is(err, files.ErrTransferNotAllowed):
		writeError(w, http.StatusForbidden, "transfer_not_approved", err.Error())
	case errors.Is(err, files.ErrOffsetMismatch):
		writeError(w, http.StatusConflict, "offset_mismatch", err.Error())
	case errors.Is(err, files.ErrSizeExceeded):
		writeError(w, http.StatusRequestEntityTooLarge, "size_exceeded", err.Error())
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
				if _, ok := s.clipboardSyncer.(clipboard.FileSyncer); !ok {
					continue
				}
			}
			if dirs.Dir(dest) != "" {
				resp.Destinations = append(resp.Destinations, string(dest))
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
