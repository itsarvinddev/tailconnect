package signaling

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/itsarvinddev/tailassist/internal/clipboard"
	"github.com/itsarvinddev/tailassist/internal/files"
	"github.com/itsarvinddev/tailassist/internal/notify"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
)

const (
	maxChunkUploadBytes = 8 * 1024 * 1024 // 8 MiB per HTTP chunk
	maxChatHistory      = 200
	maxClipboardHistory = 20
)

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

	s.recordAudit(r.Context(), tr.RoomID, sender, "file.offered", map[string]any{
		"transfer_id": tr.ID,
		"file_name":   tr.SafeFileName,
		"size_bytes":  tr.SizeBytes,
	})
	s.broadcastTransferUpdate(r.Context(), tr)
	if sender != "p_host" {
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

	// Bulk uploads share the uplink with the live screen stream, so yield when
	// the congestion controller has flagged the media path.
	if s.transferPacer != nil {
		if declared := r.ContentLength; declared > 0 {
			if err := s.transferPacer.Wait(r.Context(), int(declared)); err != nil {
				return
			}
		}
	}

	data, err := io.ReadAll(io.LimitReader(r.Body, maxChunkUploadBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read_failed", err.Error())
		return
	}
	if len(data) > maxChunkUploadBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "chunk_too_large", "chunk exceeds 8 MiB limit")
		return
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
		if delivered, dErr := s.files.Deliver(id); dErr == nil {
			tr = delivered
		}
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
	if delivered, dErr := s.files.Deliver(id); dErr == nil {
		tr = delivered
	}
	s.recordAudit(r.Context(), tr.RoomID, tr.SenderPeerID, "file.completed", map[string]any{
		"transfer_id": tr.ID,
		"file_name":   tr.SafeFileName,
		"sha256":      tr.ComputedSHA256,
	})
	s.broadcastTransferUpdate(r.Context(), tr)
	writeJSON(w, http.StatusOK, toProtocolTransfer(tr))
}

// handleDownloadTransferChunk serves resumable downloads with HTTP Range support.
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
	if tr.Status != files.StatusCompleted && tr.Status != files.StatusInProgress {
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

	if chunkLen > maxChunkUploadBytes {
		chunkLen = maxChunkUploadBytes
		isPartial = true
	}

	chunk, err := s.files.ReadChunk(id, offset, int(chunkLen))
	if err != nil {
		writeTransferError(w, err)
		return
	}

	w.Header().Set("Content-Type", tr.MIMEType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, tr.SafeFileName))
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Accept-Ranges", "bytes")
	if tr.ComputedSHA256 != "" {
		w.Header().Set("X-TailAssist-SHA256", tr.ComputedSHA256)
	}
	if isPartial && len(chunk) > 0 {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+int64(len(chunk))-1, tr.BytesTransferred))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	_, _ = w.Write(chunk)
}

func (s *Server) handleGetClipboardStatus(w http.ResponseWriter, _ *http.Request) {
	s.writeClipboardStatus(w)
}

func (s *Server) writeClipboardStatus(w http.ResponseWriter) {
	s.clipboardMu.RLock()
	events := append([]protocol.ClipboardEvent(nil), s.clipboardHistory...)
	lastHash := s.lastClipboardHash
	s.clipboardMu.RUnlock()

	writeJSON(w, http.StatusOK, protocol.ClipboardStatusResponse{
		LastSHA256:       lastHash,
		RecentEvents:     events,
		SuppressedLoops:  s.clipboardLoops.Load(),
		BlockedSensitive: s.clipboardSensitive.Load(),
	})
}

// applyClipboardUpdate validates an incoming clipboard payload via LoopGuard,
// records it, writes remote clipboard updates to the host OS clipboard (if a
// platform syncer is configured), and broadcasts instantaneously over both
// WebRTC DataChannels and room signaling WebSockets.
func (s *Server) applyClipboardUpdate(
	ctx context.Context,
	roomID string,
	origin string,
	mime string,
	rawData []byte,
	sensitive bool,
) (protocol.ClipboardEvent, protocol.ClipboardSyncResponse, int, error) {
	var mimeErr error
	mime, mimeErr = clipboard.NormalizeMIME(mime)
	if mimeErr != nil {
		return protocol.ClipboardEvent{}, protocol.ClipboardSyncResponse{}, http.StatusBadRequest, mimeErr
	}
	item := clipboard.Item{MIMEType: mime, Data: rawData, Sensitive: sensitive}
	if err := clipboard.ValidateItem(item); err != nil && !errors.Is(err, clipboard.ErrSensitiveContent) {
		status := http.StatusBadRequest
		if errors.Is(err, clipboard.ErrPayloadTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		return protocol.ClipboardEvent{}, protocol.ClipboardSyncResponse{}, status, err
	}
	origin = strings.TrimSpace(origin)
	if origin == "" {
		origin = "p_host"
	}

	var (
		digest   string
		guardErr error
	)
	if s.clipboardGuard != nil {
		digest, guardErr = s.clipboardGuard.CheckAndRecord(clipboard.Item{
			MIMEType:  mime,
			Data:      rawData,
			Sensitive: sensitive,
		})
	} else {
		digest = clipboard.ComputeSHA256(rawData)
		if sensitive {
			guardErr = clipboard.ErrSensitiveContent
		}
	}
	if guardErr != nil {
		switch {
		case errors.Is(guardErr, clipboard.ErrSensitiveContent):
			s.clipboardSensitive.Add(1)
			return protocol.ClipboardEvent{}, protocol.ClipboardSyncResponse{
				Applied: false,
				Reason:  "sensitive_content_skipped",
			}, http.StatusUnprocessableEntity, nil
		case errors.Is(guardErr, clipboard.ErrPayloadTooLarge):
			return protocol.ClipboardEvent{}, protocol.ClipboardSyncResponse{}, http.StatusRequestEntityTooLarge, guardErr
		case errors.Is(guardErr, clipboard.ErrLoopSuppressed):
			s.clipboardLoops.Add(1)
			return protocol.ClipboardEvent{}, protocol.ClipboardSyncResponse{
				Applied: false,
				SHA256:  digest,
				Reason:  "loop_suppressed",
			}, http.StatusOK, nil
		default:
			return protocol.ClipboardEvent{}, protocol.ClipboardSyncResponse{}, http.StatusBadRequest, guardErr
		}
	}

	ev := protocol.ClipboardEvent{
		EventID:       fmt.Sprintf("cb_%d", time.Now().UTC().UnixNano()),
		OriginPeerID:  origin,
		MIMEType:      mime,
		ContentBase64: base64.StdEncoding.EncodeToString(rawData),
		ByteSize:      int64(len(rawData)),
		SHA256:        digest,
		Sensitive:     false,
		SentAt:        time.Now().UTC(),
	}

	// Serialize OS writes with history updates so a slower image helper cannot
	// overwrite a newer clipboard event after it has already been acknowledged.
	s.clipboardMu.Lock()
	if s.clipboardSyncer != nil && origin != "p_host" {
		wCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := s.clipboardSyncer.Write(wCtx, item)
		cancel()
		if err != nil {
			s.clipboardMu.Unlock()
			if s.clipboardGuard != nil {
				s.clipboardGuard.Forget(item)
			}
			return protocol.ClipboardEvent{}, protocol.ClipboardSyncResponse{}, http.StatusBadGateway, fmt.Errorf("OS clipboard write: %w", err)
		}
	}
	s.lastClipboardHash = digest
	s.clipboardHistory = append([]protocol.ClipboardEvent{ev}, s.clipboardHistory...)
	if len(s.clipboardHistory) > maxClipboardHistory {
		s.clipboardHistory = s.clipboardHistory[:maxClipboardHistory]
	}
	s.clipboardMu.Unlock()

	if roomID != "" {
		if payload, err := json.Marshal(ev); err == nil {
			if s.rtc != nil {
				s.rtc.BroadcastRoom(ctx, roomID, origin, rtc.ChannelClipboard, payload)
			}
			s.hub.BroadcastRoom(roomID, "", protocol.SignalEnvelope{
				Version:  protocol.Version,
				Type:     protocol.SignalClipboardEvent,
				RoomID:   roomID,
				SenderID: origin,
				SentAt:   ev.SentAt,
				Payload:  payload,
			})
		}
	}

	return ev, protocol.ClipboardSyncResponse{
		Applied: true,
		SHA256:  digest,
	}, http.StatusOK, nil
}

// startClipboardWatcher monitors the host OS clipboard in the background and
// automatically forwards fresh non-sensitive local copies to active rooms
// while LoopGuard suppresses echoes of remote clipboard updates.
func (s *Server) startClipboardWatcher() {
	watchCtx, cancel := context.WithCancel(context.Background())
	ch, err := s.clipboardSyncer.Watch(watchCtx)
	if err != nil {
		cancel()
		return
	}
	done := make(chan struct{})
	s.clipWatchCancel = cancel
	s.clipWatchDone = done

	go func() {
		defer close(done)
		for {
			select {
			case <-watchCtx.Done():
				return
			case item, ok := <-ch:
				if !ok {
					return
				}
				if !item.Sensitive && len(item.Data) == 0 {
					continue
				}
				activeRooms := s.activeRemoteControlRoomIDs()
				if len(activeRooms) == 0 {
					continue
				}
				ev, resp, _, applyErr := s.applyClipboardUpdate(
					watchCtx,
					activeRooms[0],
					"p_host",
					item.MIMEType,
					item.Data,
					item.Sensitive,
				)
				if applyErr != nil || !resp.Applied || len(activeRooms) <= 1 {
					continue
				}
				if payload, err := json.Marshal(ev); err == nil {
					for _, roomID := range activeRooms[1:] {
						if s.rtc != nil {
							s.rtc.BroadcastRoom(watchCtx, roomID, "p_host", rtc.ChannelClipboard, payload)
						}
						s.hub.BroadcastRoom(roomID, "", protocol.SignalEnvelope{
							Version:  protocol.Version,
							Type:     protocol.SignalClipboardEvent,
							RoomID:   roomID,
							SenderID: "p_host",
							SentAt:   ev.SentAt,
							Payload:  payload,
						})
					}
				}
			}
		}
	}()
}

func (s *Server) stopClipboardWatcher() {
	if s.clipWatchCancel != nil {
		s.clipWatchCancel()
	}
	if s.clipWatchDone != nil {
		select {
		case <-s.clipWatchDone:
		case <-time.After(1 * time.Second):
		}
	}
}

func (s *Server) activeRoomIDs() []string {
	rooms := s.manager.ListRooms()
	out := make([]string, 0, len(rooms))
	for _, r := range rooms {
		if !r.Closed {
			out = append(out, r.ID)
		}
	}
	return out
}

// activeRemoteControlRoomIDs returns active rooms where remote control is
// currently granted so OS clipboard auto-sync runs automatically only during
// active remote control sessions (AnyDesk/TeamViewer behavior).
func (s *Server) activeRemoteControlRoomIDs() []string {
	rooms := s.manager.ListRooms()
	out := make([]string, 0, len(rooms))
	for _, r := range rooms {
		if !r.Closed && s.hasActiveRemoteControl(r.ID) {
			out = append(out, r.ID)
		}
	}
	return out
}

func (s *Server) handleSyncClipboard(w http.ResponseWriter, r *http.Request) {
	var req protocol.ClipboardSyncRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	rawData, err := base64.StdEncoding.DecodeString(req.ContentBase64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_base64", err.Error())
		return
	}

	_, resp, statusCode, applyErr := s.applyClipboardUpdate(
		r.Context(),
		strings.TrimSpace(req.RoomID),
		req.OriginPeerID,
		req.MIMEType,
		rawData,
		req.Sensitive,
	)
	if applyErr != nil {
		code := "clipboard_error"
		if statusCode == http.StatusRequestEntityTooLarge {
			code = "payload_too_large"
		}
		writeError(w, statusCode, code, applyErr.Error())
		return
	}
	writeJSON(w, statusCode, resp)
}

func (s *Server) handleRoomClipboardGet(w http.ResponseWriter, r *http.Request) {
	if hasRoomAuthParams(r) {
		if _, _, ok := s.requireApprovedRoomParticipant(w, r); !ok {
			return
		}
	} else {
		roomID := r.PathValue("id")
		if _, err := s.manager.GetRoom(roomID); err != nil {
			writeManagerError(w, err)
			return
		}
	}
	s.writeClipboardStatus(w)
}

func (s *Server) handleGuestRoomClipboardGet(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireApprovedRoomParticipant(w, r); !ok {
		return
	}
	s.writeClipboardStatus(w)
}

func (s *Server) handleRoomClipboardSync(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	origin := "p_host"
	if hasRoomAuthParams(r) {
		room, participant, ok := s.requireApprovedRoomParticipant(w, r)
		if !ok {
			return
		}
		roomID = room.ID
		origin = participant.ID
	} else {
		if _, err := s.manager.GetRoom(roomID); err != nil {
			writeManagerError(w, err)
			return
		}
	}
	s.syncRoomClipboardBody(w, r, roomID, origin)
}

func (s *Server) handleGuestRoomClipboardSync(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	s.syncRoomClipboardBody(w, r, room.ID, participant.ID)
}

func (s *Server) syncRoomClipboardBody(w http.ResponseWriter, r *http.Request, roomID, origin string) {
	var req protocol.ClipboardSyncRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	rawData, err := base64.StdEncoding.DecodeString(req.ContentBase64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_base64", err.Error())
		return
	}
	_, resp, statusCode, applyErr := s.applyClipboardUpdate(
		r.Context(),
		roomID,
		origin,
		req.MIMEType,
		rawData,
		req.Sensitive,
	)
	if applyErr != nil {
		code := "clipboard_error"
		if statusCode == http.StatusRequestEntityTooLarge {
			code = "payload_too_large"
		}
		writeError(w, statusCode, code, applyErr.Error())
		return
	}
	writeJSON(w, statusCode, resp)
}

func (s *Server) handleGetRoomChat(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	if hasRoomAuthParams(r) {
		if _, _, ok := s.requireApprovedRoomParticipant(w, r); !ok {
			return
		}
	} else {
		if _, err := s.manager.GetRoom(roomID); err != nil {
			writeManagerError(w, err)
			return
		}
	}
	s.writeRoomChatHistory(w, roomID)
}

func (s *Server) handleGuestRoomChatGet(w http.ResponseWriter, r *http.Request) {
	room, _, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	s.writeRoomChatHistory(w, room.ID)
}

func (s *Server) writeRoomChatHistory(w http.ResponseWriter, roomID string) {
	s.chatMu.RLock()
	msgs := append([]protocol.ChatMessage(nil), s.chatByRoom[roomID]...)
	s.chatMu.RUnlock()
	if msgs == nil {
		msgs = []protocol.ChatMessage{}
	}
	writeJSON(w, http.StatusOK, protocol.RoomChatResponse{
		RoomID:   roomID,
		Messages: msgs,
	})
}

func (s *Server) handleSendRoomChat(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var (
		authParticipant *protocol.Participant
	)
	if hasRoomAuthParams(r) {
		_, participant, ok := s.requireApprovedRoomParticipant(w, r)
		if !ok {
			return
		}
		authParticipant = &participant
	} else {
		if _, err := s.manager.GetRoom(roomID); err != nil {
			writeManagerError(w, err)
			return
		}
	}
	s.postRoomChat(w, r, roomID, authParticipant)
}

func (s *Server) handleGuestRoomChatPost(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	s.postRoomChat(w, r, room.ID, &participant)
}

func (s *Server) postRoomChat(w http.ResponseWriter, r *http.Request, roomID string, participant *protocol.Participant) {
	var req protocol.SendChatRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	var senderID, senderName string
	if participant != nil {
		// Authoritative participant identity — viewers cannot spoof host/peer names.
		senderID = participant.ID
		senderName = participant.DisplayName
		if senderName == "" {
			senderName = participant.ID
		}
	} else {
		senderID = strings.TrimSpace(req.SenderID)
		if senderID == "" {
			senderID = "p_host"
		}
		senderName = strings.TrimSpace(req.SenderName)
		if senderName == "" {
			senderName = s.resolveHostDisplayName()
		}
	}

	msg := protocol.ChatMessage{
		MessageID:  fmt.Sprintf("msg_%d", time.Now().UTC().UnixNano()),
		RoomID:     roomID,
		SenderID:   senderID,
		SenderName: senderName,
		Body:       strings.TrimSpace(req.Body),
		SentAt:     time.Now().UTC(),
	}
	if err := msg.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_chat", err.Error())
		return
	}

	s.recordAndBroadcastChat(r.Context(), roomID, msg)
	writeJSON(w, http.StatusCreated, msg)
}

func (s *Server) recordAndBroadcastChat(ctx context.Context, roomID string, msg protocol.ChatMessage) {
	s.appendChatMessage(roomID, msg)
	payload, err := json.Marshal(msg)
	if err != nil {
		return
	}
	if s.rtc != nil {
		s.rtc.BroadcastRoom(ctx, roomID, msg.SenderID, rtc.ChannelChat, payload)
	}
	s.hub.BroadcastRoom(roomID, "", protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalChatMessage,
		RoomID:   roomID,
		SenderID: msg.SenderID,
		SentAt:   msg.SentAt,
		Payload:  payload,
	})
}

func (s *Server) appendChatMessage(roomID string, msg protocol.ChatMessage) {
	s.chatMu.Lock()
	list := append(s.chatByRoom[roomID], msg)
	if len(list) > maxChatHistory {
		list = list[len(list)-maxChatHistory:]
	}
	s.chatByRoom[roomID] = list
	s.chatMu.Unlock()
}

func (s *Server) handleGetMeetStatus(w http.ResponseWriter, r *http.Request) {
	var room protocol.Room
	if hasRoomAuthParams(r) {
		var ok bool
		room, _, ok = s.requireApprovedRoomParticipant(w, r)
		if !ok {
			return
		}
	} else {
		var err error
		room, err = s.manager.GetRoom(r.PathValue("id"))
		if err != nil {
			writeManagerError(w, err)
			return
		}
	}
	s.writeMeetStatus(w, room)
}

func (s *Server) handleGuestMeetStatus(w http.ResponseWriter, r *http.Request) {
	room, _, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	s.writeMeetStatus(w, room)
}

func (s *Server) writeMeetStatus(w http.ResponseWriter, room protocol.Room) {
	stats := rtc.MiniSFUStats{MaxPeers: rtc.DefaultMaxMeetPeers, PeerIDs: []string{}}
	if s.rtc != nil {
		stats = s.rtc.MeetStats(room.ID)
	}
	participants := make([]protocol.MeetParticipant, 0, len(room.Participants)+1)
	for _, p := range room.Participants {
		if p.ApprovalState != protocol.ApprovalApproved {
			continue
		}
		participants = append(participants, protocol.MeetParticipant{
			ID:          p.ID,
			DisplayName: p.DisplayName,
			Role:        string(p.Role),
		})
	}
	participants = append(participants, protocol.MeetParticipant{
		ID:          rtc.HostMeetPeerID,
		DisplayName: room.HostName,
		Role:        string(protocol.RoleHost),
	})
	writeJSON(w, http.StatusOK, protocol.MeetStatusResponse{
		RoomID:           room.ID,
		PeerCount:        stats.PeerCount,
		MaxPeers:         stats.MaxPeers,
		ActiveTrackCount: stats.ActiveTrackCount,
		ForwardedPackets: stats.ForwardedPackets,
		PeerIDs:          stats.PeerIDs,
		Participants:     participants,
	})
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

func hasRoomAuthParams(r *http.Request) bool {
	return strings.TrimSpace(r.URL.Query().Get("token")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Room-Token")) != "" ||
		strings.TrimSpace(r.URL.Query().Get("participant_id")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Participant-ID")) != ""
}

// requireApprovedRoomParticipant validates constant-time room token + approved
// participant identity for guest-accessible room-scoped routes.
func (s *Server) requireApprovedRoomParticipant(w http.ResponseWriter, r *http.Request) (protocol.Room, protocol.Participant, bool) {
	roomID := r.PathValue("id")
	room, err := s.manager.GetRoom(roomID)
	if err != nil {
		writeManagerError(w, err)
		return protocol.Room{}, protocol.Participant{}, false
	}
	if room.Closed {
		writeManagerError(w, ErrRoomClosed)
		return protocol.Room{}, protocol.Participant{}, false
	}
	if time.Now().UTC().After(room.ExpiresAt) {
		writeManagerError(w, ErrRoomExpired)
		return protocol.Room{}, protocol.Participant{}, false
	}
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("X-Room-Token"))
	}
	if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(room.Token)) != 1 {
		writeError(w, http.StatusUnauthorized, "invalid_token", ErrInvalidToken.Error())
		return protocol.Room{}, protocol.Participant{}, false
	}
	pid := strings.TrimSpace(r.URL.Query().Get("participant_id"))
	if pid == "" {
		pid = strings.TrimSpace(r.Header.Get("X-Participant-ID"))
	}
	participant, ok := findParticipant(room.Participants, pid)
	if !ok || participant.ApprovalState != protocol.ApprovalApproved {
		writeError(w, http.StatusForbidden, "not_approved", "approved room participant required")
		return protocol.Room{}, protocol.Participant{}, false
	}
	return room, participant, true
}

func (s *Server) handleRoomListTransfers(w http.ResponseWriter, r *http.Request) {
	room, _, ok := s.requireApprovedRoomParticipant(w, r)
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
	s.recordAudit(r.Context(), room.ID, participant.ID, "file.offered", map[string]any{
		"transfer_id": tr.ID,
		"file_name":   tr.SafeFileName,
		"size_bytes":  tr.SizeBytes,
	})
	s.broadcastTransferUpdate(r.Context(), tr)
	if participant.ID != "p_host" {
		s.sendHostNotification(notify.Message{
			Title:   "TailAssist — Incoming File Offer",
			Body:    fmt.Sprintf("%s wants to send %s (%d bytes).", participant.DisplayName, tr.SafeFileName, tr.SizeBytes),
			Urgency: notify.UrgencyNormal,
			Key:     "file:" + tr.ID,
		})
	}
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
	if tr.RoomID != "" && tr.RoomID != room.ID {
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
	room, _, ok := s.requireApprovedRoomParticipant(w, r)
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
	if tr.RoomID != "" && tr.RoomID != room.ID {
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
	if existing.RoomID != "" && existing.RoomID != room.ID {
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
		DeliveredPath:    tr.DeliveredPath,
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
			if dirs.Dir(dest) != "" {
				resp.Destinations = append(resp.Destinations, string(dest))
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
