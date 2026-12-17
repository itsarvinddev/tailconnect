package signaling

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const (
	maxClipboardHistory   = 20
	hostClipboardWriteTTL = 2 * time.Second
)

func (s *Server) handleGetClipboardStatus(w http.ResponseWriter, _ *http.Request) {
	s.writeClipboardStatus(w)
}

func (s *Server) writeClipboardStatus(w http.ResponseWriter) {
	s.clipboardMu.RLock()
	history := append([]protocol.ClipboardEvent(nil), s.clipboardHistory...)
	s.clipboardMu.RUnlock()
	events := make([]protocol.ClipboardEvent, 0, len(history))
	byRoom := make(map[string]clipboardAccess)
	for _, event := range history {
		access, ok := byRoom[event.RoomID]
		if !ok {
			access = s.clipboardAccess(event.RoomID)
			byRoom[event.RoomID] = access
		}
		if access.allowsEvent(event, hostParticipantID) {
			events = append(events, event)
		}
	}
	lastHash := ""
	if len(events) > 0 {
		lastHash = events[0].SHA256
	}

	writeJSON(w, http.StatusOK, protocol.ClipboardStatusResponse{
		LastSHA256:       lastHash,
		RecentEvents:     events,
		SuppressedLoops:  s.clipboardLoops.Load(),
		BlockedSensitive: s.clipboardSensitive.Load(),
	})
}

func (s *Server) scopedClipboardGuard(roomID string, audience []string) *clipboard.LoopGuard {
	key := roomID + "\x00" + strings.Join(audience, ",")
	s.clipboardGuardsMu.Lock()
	defer s.clipboardGuardsMu.Unlock()
	if s.clipboardGuards == nil {
		s.clipboardGuards = make(map[string]*clipboard.LoopGuard)
	}
	g, ok := s.clipboardGuards[key]
	if !ok {
		if len(s.clipboardGuards) >= 256 {
			s.clipboardGuards = make(map[string]*clipboard.LoopGuard)
		}
		cfg := clipboard.LoopGuardConfig{TTL: 10 * time.Second}
		if s.clipboardGuard != nil {
			cfg.MaxBytes = s.clipboardGuard.MaxBytes()
			cfg.TTL = s.clipboardGuard.TTL()
		}
		g = clipboard.NewLoopGuard(cfg)
		s.clipboardGuards[key] = g
	}
	return g
}

func (s *Server) applyClipboardUpdate(
	ctx context.Context,
	roomID string,
	origin string,
	mime string,
	rawData []byte,
	sensitive bool,
) (protocol.ClipboardEvent, protocol.ClipboardSyncResponse, int, error) {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		origin = "p_host"
	}
	origin = canonicalActorID(origin)
	if roomID != "" && !s.canSyncClipboard(roomID, origin) {
		return protocol.ClipboardEvent{}, protocol.ClipboardSyncResponse{}, http.StatusForbidden, errors.New("active remote control permission is required for clipboard sync")
	}
	if s.signIn != nil && s.signIn.controller.consoleState(ctx, true) != consoleDesktop {
		return protocol.ClipboardEvent{}, protocol.ClipboardSyncResponse{}, http.StatusForbidden, errors.New("clipboard sync is paused during sign-in")
	}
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

	audience := s.clipboardAudience(roomID, origin)
	if len(audience) == 0 {
		return protocol.ClipboardEvent{}, protocol.ClipboardSyncResponse{}, http.StatusForbidden, errors.New("clipboard permission expired")
	}
	scopedGuard := s.scopedClipboardGuard(roomID, audience)
	digest, guardErr := scopedGuard.CheckAndRecord(clipboard.Item{
		MIMEType:  mime,
		Data:      rawData,
		Sensitive: sensitive,
	})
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
		AuthorizedRecipients: audience,
		RoomID:               roomID,
		EventID:              fmt.Sprintf("cb_%d", time.Now().UTC().UnixNano()),
		OriginPeerID:         origin,
		MIMEType:             mime,
		ContentBase64:        base64.StdEncoding.EncodeToString(rawData),
		ByteSize:             int64(len(rawData)),
		SHA256:               digest,
		Sensitive:            false,
		SentAt:               time.Now().UTC(),
	}

	s.clipboardMu.Lock()
	if s.clipboardSyncer != nil && origin != hostParticipantID && s.clipboardEventAllowed(ev, hostParticipantID) {
		if err := s.writeHostClipboardWithoutEcho(ctx, item); err != nil {
			s.clipboardMu.Unlock()
			scopedGuard.Forget(item)
			return protocol.ClipboardEvent{}, protocol.ClipboardSyncResponse{}, http.StatusBadGateway, fmt.Errorf("OS clipboard write: %w", err)
		}
	}
	s.clipboardHistory = append([]protocol.ClipboardEvent{ev}, s.clipboardHistory...)
	if len(s.clipboardHistory) > maxClipboardHistory {
		s.clipboardHistory = s.clipboardHistory[:maxClipboardHistory]
	}
	s.clipboardMu.Unlock()

	if roomID != "" {
		s.broadcastClipboardEvent(ctx, roomID, origin, ev)
	}

	return ev, protocol.ClipboardSyncResponse{
		Applied: true,
		SHA256:  digest,
	}, http.StatusOK, nil
}

func (s *Server) writeHostClipboardWithoutEcho(ctx context.Context, item clipboard.Item) error {
	wCtx, cancel := context.WithTimeout(ctx, hostClipboardWriteTTL)
	err := s.clipboardSyncer.Write(wCtx, item)
	cancel()
	if err != nil {
		return err
	}
	if s.clipboardGuard != nil {
		_, _ = s.clipboardGuard.CheckAndRecord(item)
	}
	return nil
}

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
				if s.signIn != nil && s.signIn.controller.consoleState(watchCtx, true) != consoleDesktop {
					continue
				}
				if item.MIMEType == clipboard.FileReferenceMIME {
					go s.exportClipboardFiles(watchCtx, item)
					continue
				}
				if !item.Sensitive && len(item.Data) == 0 {
					continue
				}
				activeRooms := s.activeRemoteControlRoomIDs()
				if len(activeRooms) == 0 {
					continue
				}
				if s.clipboardGuard != nil {
					if _, gErr := s.clipboardGuard.CheckAndRecord(item); gErr != nil {
						if errors.Is(gErr, clipboard.ErrSensitiveContent) {
							s.clipboardSensitive.Add(1)
						} else if errors.Is(gErr, clipboard.ErrLoopSuppressed) {
							s.clipboardLoops.Add(1)
						}
						continue
					}
				}
				for _, roomID := range activeRooms {
					_, _, _, _ = s.applyClipboardUpdate(
						watchCtx,
						roomID,
						"p_host",
						item.MIMEType,
						item.Data,
						item.Sensitive,
					)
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

func (s *Server) activeRemoteControlRoomIDs() []string {
	rooms := s.manager.activeRoomIDs()
	out := rooms[:0]
	for _, id := range rooms {
		if len(s.clipboardFileExportRecipients(id)) != 0 {
			out = append(out, id)
		}
	}
	return out
}

func (s *Server) handleSyncClipboard(w http.ResponseWriter, r *http.Request) {
	var req protocol.ClipboardSyncRequest
	if err := decodeClipboardJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	rawData, err := decodeClipboardContent(req.ContentBase64)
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
	actor := hostParticipantID
	if hasRoomAuthParams(r) {
		room, participant, ok := s.requireApprovedRoomParticipant(w, r)
		if !ok {
			return
		}
		if !s.canSyncClipboard(room.ID, participant.ID) {
			writeError(w, http.StatusForbidden, "control_required", "active remote control permission is required for clipboard sync")
			return
		}
		actor = participant.ID
	} else {
		roomID := r.PathValue("id")
		if _, err := s.manager.GetRoom(roomID); err != nil {
			writeManagerError(w, err)
			return
		}
	}
	s.writeRoomClipboardStatus(w, r.PathValue("id"), actor)
}

func (s *Server) handleGuestRoomClipboardGet(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	if !s.canSyncClipboard(room.ID, participant.ID) {
		writeError(w, http.StatusForbidden, "control_required", "active remote control permission is required for clipboard sync")
		return
	}
	s.writeRoomClipboardStatus(w, room.ID, participant.ID)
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
	if !s.canSyncClipboard(room.ID, participant.ID) {
		writeError(w, http.StatusForbidden, "control_required", "active remote control permission is required for clipboard sync")
		return
	}
	s.syncRoomClipboardBody(w, r, room.ID, participant.ID)
}

func (s *Server) syncRoomClipboardBody(w http.ResponseWriter, r *http.Request, roomID, origin string) {
	var req protocol.ClipboardSyncRequest
	if err := decodeClipboardJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	rawData, err := decodeClipboardContent(req.ContentBase64)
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
