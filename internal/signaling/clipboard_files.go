package signaling

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

type clipboardFileExportState struct {
	referenceHash string
	source        os.FileInfo
	transferID    string
}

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
		seen := s.clipboardExportKeys[roomID]
		if seen == nil {
			seen = make(map[string]clipboardFileExportState)
			s.clipboardExportKeys[roomID] = seen
		}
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
			if prior, ok := seen[path]; ok && prior.referenceHash == referenceHash && sameClipboardFileSource(prior.source, source) {
				if transfer, err := s.files.GetTransfer(prior.transferID); err == nil && transfer.Status == files.StatusCompleted {
					allCovered := true
					for _, peerID := range audienceBefore {
						if _, ok := slices.BinarySearch(transfer.ClipboardRecipients, peerID); !ok {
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
				if _, ok := slices.BinarySearch(audienceAfter, peerID); ok {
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
			seen[path] = clipboardFileExportState{referenceHash: referenceHash, source: source, transferID: transfer.ID}
			s.broadcastClipboardFileTransfer(ctx, transfer)
		}
	}
}

func sameClipboardFileSource(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func (s *Server) clipboardFileExportRecipients(roomID string) []string {
	access := s.clipboardAccess(roomID)
	var recipients []string
	for id := range access.host {
		if id != hostParticipantID && access.allows(id, hostParticipantID) {
			recipients = append(recipients, id)
		}
	}
	if access.peer[hostParticipantID] {
		for id := range access.peer {
			if !access.host[id] {
				recipients = append(recipients, id)
			}
		}
	}
	slices.Sort(recipients)
	return recipients
}

func (s *Server) broadcastClipboardFileTransfer(ctx context.Context, transfer files.Transfer) {
	payload, err := json.Marshal(toProtocolTransfer(transfer))
	if err != nil {
		return
	}
	for _, peerID := range s.clipboardFileExportRecipients(transfer.RoomID) {
		if _, ok := slices.BinarySearch(transfer.ClipboardRecipients, peerID); !ok {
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
