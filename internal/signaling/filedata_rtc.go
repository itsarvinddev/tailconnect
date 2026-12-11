package signaling

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/itsarvinddev/tailassist/internal/files"
	"github.com/itsarvinddev/tailassist/internal/rtc"
)

const (
	fileDataOpUploadChunk   byte = 0x01
	fileDataOpDownloadChunk byte = 0x02

	// 64 KiB payload per SCTP message stays well below Chrome/Safari/Firefox/Pion
	// maxMessageSize limits (256 KiB) while saturating direct LAN & WAN P2P links.
	fileDataMaxChunkBytes = 64 * 1024

	// Throttle room-wide progress broadcasts during high-speed P2P streaming so
	// hundreds of 64 KiB frames/sec never flood WebSocket/control channels.
	fileDataProgressInterval = 250 * time.Millisecond
	fileDataProgressBytes    = 4 * 1024 * 1024
)

type fileDataPushState struct {
	at    time.Time
	bytes int64
}

type fileDataControlMsg struct {
	Kind     string `json:"kind"`
	V        int    `json:"v,omitempty"`
	MaxChunk int    `json:"max_chunk,omitempty"`
	ID       string `json:"id,omitempty"`
	Offset   int64  `json:"offset,omitempty"`
	Bytes    int64  `json:"bytes,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Status   string `json:"status,omitempty"`
	Code     string `json:"code,omitempty"`
	Error    string `json:"error,omitempty"`
}

// encodeFileDataFrame packs a binary upload (0x01) or download (0x02) chunk frame:
//
//	[0]             opcode (0x01 upload, 0x02 download)
//	[1]             transferID byte length (1..64)
//	[2..2+idLen]    UTF-8 transferID
//	[2+idLen..+8]   big-endian uint64 byte offset
//	[10+idLen..]    raw file payload bytes
func encodeFileDataFrame(op byte, transferID string, offset int64, chunk []byte) ([]byte, error) {
	if len(transferID) == 0 || len(transferID) > 64 {
		return nil, errors.New("invalid transfer ID length")
	}
	if offset < 0 {
		return nil, errors.New("negative file chunk offset")
	}
	headerLen := 2 + len(transferID) + 8
	frame := make([]byte, headerLen+len(chunk))
	frame[0] = op
	frame[1] = byte(len(transferID))
	copy(frame[2:], transferID)
	binary.BigEndian.PutUint64(frame[2+len(transferID):headerLen], uint64(offset))
	copy(frame[headerLen:], chunk)
	return frame, nil
}

// decodeFileDataFrame unpacks a binary upload/download chunk frame.
func decodeFileDataFrame(payload []byte) (op byte, transferID string, offset int64, chunk []byte, err error) {
	if len(payload) < 11 {
		return 0, "", 0, nil, errors.New("filedata frame too short")
	}
	op = payload[0]
	idLen := int(payload[1])
	headerLen := 2 + idLen + 8
	if idLen == 0 || idLen > 64 || len(payload) < headerLen {
		return 0, "", 0, nil, errors.New("malformed filedata frame header")
	}
	transferID = string(payload[2 : 2+idLen])
	rawOff := binary.BigEndian.Uint64(payload[2+idLen : headerLen])
	if rawOff > uint64(1<<62) {
		return 0, "", 0, nil, errors.New("filedata offset out of range")
	}
	return op, transferID, int64(rawOff), payload[headerLen:], nil
}

func (s *Server) sendFileDataReady(ctx context.Context, roomID, peerID string) {
	if s.rtc == nil {
		return
	}
	raw, err := json.Marshal(fileDataControlMsg{
		Kind:     "ready",
		V:        1,
		MaxChunk: fileDataMaxChunkBytes,
	})
	if err != nil {
		return
	}
	_ = s.rtc.SendToPeer(ctx, roomID, peerID, rtc.ChannelFileData, raw)
}

func (s *Server) sendFileDataControl(ctx context.Context, roomID, peerID string, msg fileDataControlMsg) {
	if s.rtc == nil {
		return
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	_ = s.rtc.SendToPeer(ctx, roomID, peerID, rtc.ChannelFileData, raw)
}

func (s *Server) shouldEmitFileDataProgress(transferID string, bytesTransferred int64) bool {
	now := time.Now()
	s.fileDataMu.Lock()
	defer s.fileDataMu.Unlock()
	if s.fileDataLastPush == nil {
		s.fileDataLastPush = make(map[string]fileDataPushState)
	}
	prev, ok := s.fileDataLastPush[transferID]
	if !ok || now.Sub(prev.at) >= fileDataProgressInterval || bytesTransferred-prev.bytes >= fileDataProgressBytes {
		s.fileDataLastPush[transferID] = fileDataPushState{at: now, bytes: bytesTransferred}
		return true
	}
	return false
}

func (s *Server) clearFileDataProgress(transferID string) {
	s.fileDataMu.Lock()
	delete(s.fileDataLastPush, transferID)
	s.fileDataMu.Unlock()
}

// handleRTCFileData processes direct P2P WebRTC SCTP file upload chunks (0x01)
// and JSON download requests ({"kind":"download_req",...}) on ChannelFileData,
// bypassing Tailscale Funnel cloud relays for cross-account LAN/WAN transfers.
func (s *Server) handleRTCFileData(ctx context.Context, roomID, peerID string, payload []byte) error {
	if len(payload) == 0 || roomID == "" || s.files == nil {
		return nil
	}

	// JSON control frames start with '{'.
	if payload[0] == '{' {
		var msg fileDataControlMsg
		if err := json.Unmarshal(payload, &msg); err != nil {
			return err
		}
		if msg.Kind == "download_req" && strings.TrimSpace(msg.ID) != "" {
			go s.streamRTCFileDownload(roomID, peerID, strings.TrimSpace(msg.ID), msg.Offset)
		}
		return nil
	}

	if payload[0] != fileDataOpUploadChunk {
		return nil
	}

	_, tid, offset, chunk, err := decodeFileDataFrame(payload)
	if err != nil {
		return err
	}
	if len(chunk) > maxChunkUploadBytes {
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind:  "err",
			ID:    tid,
			Code:  "chunk_too_large",
			Error: "chunk exceeds maximum size",
		})
		return nil
	}

	existing, err := s.files.GetTransfer(tid)
	if err != nil {
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind:  "err",
			ID:    tid,
			Code:  "transfer_not_found",
			Error: err.Error(),
		})
		return nil
	}
	if existing.RoomID != roomID {
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind:  "err",
			ID:    tid,
			Code:  "transfer_not_found",
			Error: files.ErrTransferNotFound.Error(),
		})
		return nil
	}
	if existing.SenderPeerID != peerID {
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind:  "err",
			ID:    tid,
			Code:  "transfer_sender_mismatch",
			Error: "only the offer sender may upload chunks",
		})
		return nil
	}

	if s.transferPacer != nil && len(chunk) > 0 {
		if waitErr := s.transferPacer.Wait(ctx, len(chunk)); waitErr != nil {
			return waitErr
		}
	}

	tr, err := s.files.WriteChunk(tid, offset, chunk)
	if err != nil {
		s.clearFileDataProgress(tid)
		code := "write_failed"
		if errors.Is(err, files.ErrOffsetMismatch) {
			code = "offset_mismatch"
		} else if errors.Is(err, files.ErrTransferNotAllowed) {
			code = "transfer_not_approved"
		} else if errors.Is(err, files.ErrSizeExceeded) {
			code = "size_exceeded"
		}
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind:   "err",
			ID:     tid,
			Bytes:  existing.BytesTransferred,
			Status: string(existing.Status),
			Code:   code,
			Error:  err.Error(),
		})
		return nil
	}

	if tr.BytesTransferred == tr.SizeBytes {
		s.clearFileDataProgress(tid)
		done, finErr := s.files.Finalize(tid)
		if finErr != nil {
			code := "finalize_failed"
			if errors.Is(finErr, files.ErrDigestMismatch) {
				code = "sha256_mismatch"
			}
			s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
				Kind:  "err",
				ID:    tid,
				Code:  code,
				Error: finErr.Error(),
			})
			return nil
		}
		tr = s.deliverTransfer(ctx, done)
		s.recordAudit(ctx, tr.RoomID, tr.SenderPeerID, "file.completed", map[string]any{
			"transfer_id": tr.ID,
			"file_name":   tr.SafeFileName,
			"sha256":      tr.ComputedSHA256,
			"transport":   "webrtc_p2p",
		})
		s.broadcastTransferUpdate(ctx, tr)
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind:   "ack",
			ID:     tr.ID,
			Bytes:  tr.BytesTransferred,
			Status: string(tr.Status),
		})
		return nil
	}

	if s.shouldEmitFileDataProgress(tr.ID, tr.BytesTransferred) {
		s.broadcastTransferUpdate(ctx, tr)
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind:   "ack",
			ID:     tr.ID,
			Bytes:  tr.BytesTransferred,
			Status: string(tr.Status),
		})
	}
	return nil
}

// streamRTCFileDownload streams a completed staged file to an authorized room
// peer over direct P2P WebRTC SCTP with BufferedAmount backpressure.
func (s *Server) streamRTCFileDownload(roomID, peerID, transferID string, startOffset int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	if s.files == nil || s.rtc == nil {
		return
	}
	tr, err := s.files.GetTransfer(transferID)
	if err != nil || tr.RoomID != roomID {
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind:  "download_err",
			ID:    transferID,
			Error: files.ErrTransferNotFound.Error(),
		})
		return
	}
	if tr.Status != files.StatusCompleted {
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind:  "download_err",
			ID:    transferID,
			Error: files.ErrTransferNotAllowed.Error(),
		})
		return
	}
	actor := canonicalActorID(peerID)
	if tr.ClipboardExport && !(actor == hostParticipantID || slices.Contains(tr.ClipboardRecipients, actor) && s.canSyncClipboard(roomID, actor) && s.shouldWriteHostClipboard(roomID, actor)) {
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind:  "download_err",
			ID:    transferID,
			Error: files.ErrTransferNotFound.Error(),
		})
		return
	}

	f, snap, err := s.files.OpenStagedFile(transferID)
	if err != nil {
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind:  "download_err",
			ID:    transferID,
			Error: fmt.Sprintf("open staged file: %v", err),
		})
		return
	}
	defer func() { _ = f.Close() }()

	offset := startOffset
	if offset < 0 {
		offset = 0
	}
	if offset > snap.BytesTransferred {
		offset = snap.BytesTransferred
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
				Kind:  "download_err",
				ID:    transferID,
				Error: err.Error(),
			})
			return
		}
	}

	buf := make([]byte, fileDataMaxChunkBytes)
	for offset < snap.BytesTransferred {
		toRead := len(buf)
		if rem := snap.BytesTransferred - offset; int64(toRead) > rem {
			toRead = int(rem)
		}
		n, readErr := f.Read(buf[:toRead])
		if n > 0 {
			if s.transferPacer != nil {
				if waitErr := s.transferPacer.Wait(ctx, n); waitErr != nil {
					return
				}
			}
			frame, encErr := encodeFileDataFrame(fileDataOpDownloadChunk, transferID, offset, buf[:n])
			if encErr != nil {
				s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
					Kind:  "download_err",
					ID:    transferID,
					Error: encErr.Error(),
				})
				return
			}
			if sendErr := s.rtc.SendBinaryToPeer(ctx, roomID, peerID, rtc.ChannelFileData, frame); sendErr != nil {
				return
			}
			offset += int64(n)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
				Kind:  "download_err",
				ID:    transferID,
				Error: readErr.Error(),
			})
			return
		}
	}

	s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
		Kind: "download_done",
		ID:   transferID,
		Size: snap.BytesTransferred,
	})
}
