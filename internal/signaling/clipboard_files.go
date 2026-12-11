package signaling

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"time"

	"github.com/itsarvinddev/tailassist/internal/clipboard"
	"github.com/itsarvinddev/tailassist/internal/files"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
)

// All fields remain private to this host; in particular Source and the map key
// can reveal local paths and must never be marshalled into clipboard messages.
type clipboardFileExportState struct {
	ReferenceHash string
	Source        os.FileInfo
	TransferID    string
}

// exportClipboardFiles handles only native watcher markers. Remote clipboard
// messages cannot invoke this path: URI-list MIME is rejected by that protocol.
// A single exporter avoids copying the same multi-gigabyte file concurrently.
func (s *Server) exportClipboardFiles(ctx context.Context, item clipboard.Item) {
	if s.files == nil || s.manager == nil || !s.clipboardExportMu.TryLock() {
		return
	}
	defer s.clipboardExportMu.Unlock()
	if err := ctx.Err(); err != nil {
		return
	}
	paths, err := clipboard.DecodeFileReferences(item)
	if err != nil {
		return
	}
	// Never echo files back out that TailAssist itself just delivered into
	// the host's Clipboard drop-zone directory.
	filtered := paths[:0]
	for _, p := range paths {
		if !s.isRecentlyDeliveredClipboardPath(p) {
			filtered = append(filtered, p)
		}
	}
	paths = filtered
	if len(paths) == 0 {
		return
	}
	rooms := s.activeRemoteControlRoomIDs()
	active := make(map[string]bool, len(rooms))
	for _, roomID := range rooms {
		active[roomID] = true
	}
	for roomID := range s.clipboardExportKeys {
		if !active[roomID] {
			delete(s.clipboardExportKeys, roomID)
		}
	}
	if len(rooms) == 0 {
		return
	}
	if s.clipboardExportKeys == nil {
		s.clipboardExportKeys = make(map[string]map[string]clipboardFileExportState)
	}
	wanted := make(map[string]bool, len(paths))
	for _, path := range paths {
		wanted[path] = true
	}
	referenceHash := clipboard.ComputeSHA256(item.Data)
	for _, roomID := range rooms {
		if len(s.clipboardFileExportRecipients(roomID)) == 0 {
			continue
		}
		seen := s.clipboardExportKeys[roomID]
		if seen == nil {
			seen = make(map[string]clipboardFileExportState)
			s.clipboardExportKeys[roomID] = seen
		}
		// Keep at most the current clipboard's bounded set of file references.
		for path := range seen {
			if !wanted[path] {
				delete(seen, path)
			}
		}
		for _, path := range paths {
			if err := ctx.Err(); err != nil {
				return
			}
			source, err := os.Lstat(path)
			if err != nil || !source.Mode().IsRegular() {
				continue
			}
			audienceBefore := s.clipboardFileExportRecipients(roomID)
			if len(audienceBefore) == 0 {
				continue
			}
			if prior, ok := seen[path]; ok && prior.ReferenceHash == referenceHash && sameClipboardFileSource(prior.Source, source) {
				if transfer, err := s.files.GetTransfer(prior.TransferID); err == nil && transfer.Status == files.StatusCompleted {
					allCovered := true
					for _, peerID := range audienceBefore {
						if !slices.Contains(transfer.ClipboardRecipients, peerID) {
							allCovered = false
							break
						}
					}
					if allCovered {
						continue
					}
				}
			}
			transfer, err := s.files.ImportLocalFile(ctx, roomID, s.manager.hostName, path)
			if err != nil {
				continue
			}
			audienceAfter := s.clipboardFileExportRecipients(roomID)
			audience := make([]string, 0, len(audienceBefore))
			for _, peerID := range audienceBefore {
				if slices.Contains(audienceAfter, peerID) {
					audience = append(audience, peerID)
				}
			}
			if ctx.Err() != nil || len(audience) == 0 {
				_, _ = s.files.Cancel(transfer.ID)
				continue
			}
			transfer, err = s.files.SetClipboardRecipients(transfer.ID, audience)
			if err != nil {
				_, _ = s.files.Cancel(transfer.ID)
				continue
			}
			seen[path] = clipboardFileExportState{ReferenceHash: referenceHash, Source: source, TransferID: transfer.ID}
			s.broadcastClipboardFileTransfer(ctx, transfer)
		}
	}
}

func sameClipboardFileSource(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// Host file references are shared only across a current control relationship
// involving this host. A separate peer-to-peer control grant is insufficient.
func (s *Server) clipboardFileExportRecipients(roomID string) []string {
	room, err := s.manager.GetRoom(roomID)
	if err != nil || room.Closed || time.Now().UTC().After(room.ExpiresAt) {
		return nil
	}
	var recipients []string
	for _, participant := range room.Participants {
		if participant.ApprovalState == protocol.ApprovalApproved && s.canSyncClipboard(roomID, participant.ID) && s.shouldWriteHostClipboard(roomID, participant.ID) {
			recipients = append(recipients, participant.ID)
		}
	}
	return recipients
}

func (s *Server) broadcastClipboardFileTransfer(ctx context.Context, transfer files.Transfer) {
	payload, err := json.Marshal(toProtocolTransfer(transfer))
	if err != nil {
		return
	}
	for _, peerID := range s.clipboardFileExportRecipients(transfer.RoomID) {
		if !slices.Contains(transfer.ClipboardRecipients, peerID) {
			continue
		}
		if s.rtc != nil {
			_ = s.rtc.SendToPeer(ctx, transfer.RoomID, rtcPeerIDForActor(peerID), rtc.ChannelFiles, payload)
		}
		if s.hub != nil {
			s.hub.SendTo(transfer.RoomID, peerID, protocol.SignalEnvelope{
				Version: protocol.Version, Type: protocol.SignalTransferUpdate, RoomID: transfer.RoomID,
				SenderID: hostParticipantID, TargetID: peerID, SentAt: time.Now().UTC(), Payload: payload,
			})
		}
	}
}
