package signaling

import (
	"context"
	"net/http"
	"path/filepath"
	"time"

	"github.com/itsarvinddev/tailassist/internal/clipboard"
	"github.com/itsarvinddev/tailassist/internal/files"
)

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

func (s *Server) deliverTransfer(ctx context.Context, tr files.Transfer) files.Transfer {
	delivered, err := s.files.Deliver(tr.ID)
	if err != nil {
		return s.files.SetDeliveryError(tr.ID, "Destination delivery failed; the verified file is still available to download.")
	}
	if delivered.Destination == string(files.DestinationClipboard) && delivered.DeliveredPath != "" {
		writer, ok := s.clipboardSyncer.(clipboard.FileSyncer)
		if !ok {
			return s.files.SetDeliveryError(tr.ID, "File clipboard is unavailable; the verified file is still available to download.")
		}
		// Mark BEFORE writing so the OS clipboard watcher never echoes this
		// delivered file back into this or any other active room.
		s.markDeliveredClipboardPath(delivered.DeliveredPath)
		writeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := writer.WriteFiles(writeCtx, []string{delivered.DeliveredPath}); err != nil {
			return s.files.SetDeliveryError(tr.ID, "Clipboard delivery failed; the verified file is still available to download.")
		}
	}
	return s.files.SetDeliveryError(tr.ID, "")
}

func (s *Server) handleRoomTransferDestinations(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireApprovedRoomParticipant(w, r); !ok {
		return
	}
	s.handleListTransferDestinations(w, r)
}
