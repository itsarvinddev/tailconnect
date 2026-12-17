package signaling

import (
	"context"
	"net/http"
	"path/filepath"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const clipboardFileWriteTimeout = 3 * time.Second

func (s *Server) markDeliveredClipboardPath(path string) {
	clean := filepath.Clean(path)
	if clean == "" {
		return
	}
	now := time.Now()
	s.clipboardDeliveredMu.Lock()
	defer s.clipboardDeliveredMu.Unlock()
	if s.clipboardDelivered == nil {
		s.clipboardDelivered = make(map[string]time.Time)
	}
	for k, exp := range s.clipboardDelivered {
		if now.After(exp) {
			delete(s.clipboardDelivered, k)
		}
	}
	s.clipboardDelivered[clean] = now.Add(30 * time.Second)
}

func (s *Server) isRecentlyDeliveredClipboardPath(path string) bool {
	clean := filepath.Clean(path)
	now := time.Now()
	s.clipboardDeliveredMu.Lock()
	defer s.clipboardDeliveredMu.Unlock()
	exp, ok := s.clipboardDelivered[clean]
	if !ok {
		return false
	}
	if now.After(exp) {
		delete(s.clipboardDelivered, clean)
		return false
	}
	return true
}

func (s *Server) canDeliverClipboardFile(roomID, actor string) bool {
	return roomID == "" || actor == hostParticipantID || s.shouldWriteHostClipboard(roomID, actor)
}

func (s *Server) writeDeliveredClipboardFiles(ctx context.Context, writer clipboard.FileSyncer, paths []string) error {
	for _, p := range paths {
		s.markDeliveredClipboardPath(p)
	}
	writeCtx, cancel := context.WithTimeout(ctx, clipboardFileWriteTimeout)
	defer cancel()
	return writer.WriteFiles(writeCtx, paths)
}

func (s *Server) finishTransfer(ctx context.Context, tr files.Transfer, actor, transport string) files.Transfer {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if actor != "" && !s.manager.isApproved(tr.RoomID, actor) {
		tr = s.files.SetDeliveryError(tr.ID, "Room access ended before delivery.")
	} else {
		tr = s.deliverTransfer(ctx, tr)
	}
	if tr.Status == files.StatusCompleted {
		s.recordAudit(ctx, tr.RoomID, tr.SenderPeerID, "file.completed", map[string]any{
			"transfer_id": tr.ID,
			"file_name":   tr.SafeFileName,
			"sha256":      tr.ComputedSHA256,
			"transport":   transport,
		})
		s.broadcastTransferUpdate(ctx, tr)
	}
	return tr
}

func (s *Server) deliverTransfer(ctx context.Context, tr files.Transfer) files.Transfer {
	const denied = "Clipboard delivery requires active host control permission."
	staged := tr.Destination == string(files.DestinationClipboard) || tr.Destination == string(files.DestinationWindow)
	if staged && !s.canDeliverClipboardFile(tr.RoomID, tr.SenderPeerID) {
		return s.files.SetDeliveryError(tr.ID, denied)
	}
	delivered, err := s.files.Deliver(tr.ID)
	if err != nil {
		return s.files.SetDeliveryError(tr.ID, "Destination delivery failed; the verified file is still available to download.")
	}
	if delivered.Destination == string(files.DestinationClipboard) && delivered.DeliveredPath != "" {
		if !s.canDeliverClipboardFile(delivered.RoomID, delivered.SenderPeerID) || !s.files.IsCompleted(tr.ID) {
			return s.files.SetDeliveryError(tr.ID, denied)
		}
		writer, ok := s.clipboardSyncer.(clipboard.FileSyncer)
		if !ok {
			return s.files.SetDeliveryError(tr.ID, "File clipboard is unavailable; the verified file is still available to download.")
		}
		if err := s.writeDeliveredClipboardFiles(ctx, writer, []string{delivered.DeliveredPath}); err != nil {
			return s.files.SetDeliveryError(tr.ID, "Clipboard delivery failed; the verified file is still available to download.")
		}
	}
	return s.files.SetDeliveryError(tr.ID, "")
}

func (s *Server) handleRoomTransferDestinations(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	s.writeTransferDestinations(w, s.canDeliverClipboardFile(room.ID, participant.ID), participant.Role != protocol.RoleHost)
}
