package signaling

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

const (
	fileDataOpUploadChunk   byte = 0x01
	fileDataOpDownloadChunk byte = 0x02

	// 64 KiB payload per SCTP message stays well below Chrome/Safari/Firefox/Pion
	// maxMessageSize limits (256 KiB) while saturating direct LAN & WAN P2P links.
	fileDataMaxChunkBytes       = 64 * 1024
	fileDataMaxDownloadsPerPeer = 4
	fileDataMaxDownloads        = 32
	fileDataDownloadIdle        = 20 * time.Second

	// Throttle room-wide progress broadcasts during high-speed P2P streaming so
	// hundreds of 64 KiB frames/sec never flood WebSocket/control channels.
	fileDataProgressInterval = 250 * time.Millisecond
	fileDataProgressBytes    = 4 * 1024 * 1024
	fileDataMaxProgressIDs   = 1024
)

type fileDownloadKey struct {
	roomID, actorID, transferID string
}

type rtcFileDownload struct {
	peerID, requestID string
	cancel            context.CancelFunc
}

type fileDataPushState struct {
	at    time.Time
	bytes int64
}

type fileDataControlMsg struct {
	Kind      string `json:"kind"`
	V         int    `json:"v,omitempty"`
	MaxChunk  int    `json:"max_chunk,omitempty"`
	ID        string `json:"id,omitempty"`
	RequestID string `json:"request_id,omitempty"`
	Offset    int64  `json:"offset,omitempty"`
	Bytes     int64  `json:"bytes,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Status    string `json:"status,omitempty"`
	Code      string `json:"code,omitempty"`
	Error     string `json:"error,omitempty"`
}

// newFileDataFrame reserves a payload buffer and writes the fixed part of its header:
//
//	[0]             opcode (0x01 upload, 0x02 download)
//	[1]             transferID byte length (1..64)
//	[2..2+idLen]    UTF-8 transferID
//	[2+idLen..+8]   big-endian uint64 byte offset
//	[10+idLen..]    raw file payload bytes
func newFileDataFrame(op byte, transferID string, payloadLen int) ([]byte, error) {
	if len(transferID) == 0 || len(transferID) > 64 {
		return nil, errors.New("invalid transfer ID length")
	}
	if payloadLen < 0 || payloadLen > fileDataMaxChunkBytes {
		return nil, errors.New("invalid file chunk size")
	}
	frame := make([]byte, 10+len(transferID)+payloadLen)
	frame[0] = op
	frame[1] = byte(len(transferID))
	copy(frame[2:], transferID)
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
	s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
		Kind: "ready", V: 1, MaxChunk: fileDataMaxChunkBytes,
	})
}

func (s *Server) sendFileDataControl(ctx context.Context, roomID, peerID string, msg fileDataControlMsg) {
	if s.rtc == nil || ctx.Err() != nil {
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
	if !ok {
		// Abandoned uploads expire without a terminal event. Prune only on
		// new IDs, at most once per throttle interval, never on every chunk.
		if now.Sub(s.fileDataLastSweep) >= fileDataProgressInterval {
			for id, state := range s.fileDataLastPush {
				if now.Sub(state.at) >= fileDataProgressInterval {
					delete(s.fileDataLastPush, id)
				}
			}
			s.fileDataLastSweep = now
		}
		// A burst of new transfers can outpace expiry. Losing a throttle
		// entry only allows one extra progress update for that upload.
		if len(s.fileDataLastPush) >= fileDataMaxProgressIDs {
			for id := range s.fileDataLastPush {
				delete(s.fileDataLastPush, id)
				break
			}
		}
	}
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

	if err := ctx.Err(); err != nil {
		return err
	}
	if payload[0] == '{' {
		// Download control messages contain only short IDs and an optional offset.
		if len(payload) > 1024 {
			return errors.New("oversized filedata control frame")
		}
		var msg fileDataControlMsg
		if err := json.Unmarshal(payload, &msg); err != nil {
			return err
		}
		if msg.Kind != "download_req" && msg.Kind != "download_cancel" {
			return nil
		}
		if len(msg.ID) == 0 || len(msg.ID) > 64 || len(msg.RequestID) > 64 {
			return errors.New("invalid filedata control ID")
		}
		if msg.Kind == "download_req" {
			s.startRTCFileDownload(ctx, roomID, peerID, msg)
		} else {
			s.cancelRTCFileDownload(roomID, peerID, msg)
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
	if len(chunk) > fileDataMaxChunkBytes {
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind: "err", ID: tid, Code: "chunk_too_large", Error: "chunk exceeds maximum size",
		})
		return nil
	}
	existing, err := s.files.GetTransfer(tid)
	// Local clipboard exports are immutable. An upload must not disclose
	// whether another participant's private export exists.
	if err != nil || existing.RoomID != roomID || existing.ClipboardExport {
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind: "err", ID: tid, Code: "transfer_not_found", Error: files.ErrTransferNotFound.Error(),
		})
		return nil
	}
	if existing.SenderPeerID != peerID {
		s.sendFileDataControl(ctx, roomID, peerID, fileDataControlMsg{
			Kind: "err", ID: tid, Code: "transfer_sender_mismatch", Error: "only the offer sender may upload chunks",
		})
		return nil
	}

	// Reject stale, empty or oversized writes before charging the shared pacer.
	// WriteChunk repeats these checks under the transfer lock after the wait.
	switch {
	case existing.Status != files.StatusApproved && existing.Status != files.StatusInProgress:
		err = files.ErrTransferNotAllowed
	case existing.BytesTransferred != offset || (len(chunk) == 0 && existing.SizeBytes != 0):
		err = files.ErrOffsetMismatch
	case int64(len(chunk)) > existing.SizeBytes-offset:
		err = files.ErrSizeExceeded
	case offset == 0:
		err = s.files.CheckStagingCapacity(tid)
	}
	if err != nil {
		s.sendRTCUploadError(ctx, peerID, existing, err)
		return nil
	}
	if s.transferPacer != nil && len(chunk) > 0 {
		if err := s.transferPacer.Wait(ctx, len(chunk)); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.manager.isApproved(roomID, peerID) {
		return files.ErrTransferNotAllowed
	}

	tr, err := s.files.WriteChunk(tid, offset, chunk)
	if err != nil {
		s.clearFileDataProgress(tid)
		s.sendRTCUploadError(ctx, peerID, existing, err)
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
				Error: "file verification failed",
			})
			return nil
		}
		return s.finishRTCUpload(ctx, done)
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

func (s *Server) finishRTCUpload(ctx context.Context, done files.Transfer) error {
	// Once committed, delivery and room updates must survive a lost ACK.
	tr := s.finishTransfer(ctx, done, done.SenderPeerID, "webrtc_p2p")
	if err := ctx.Err(); err != nil {
		return err
	}
	if tr.Status != files.StatusCompleted || !s.files.IsCompleted(tr.ID) || !s.manager.isApproved(tr.RoomID, tr.SenderPeerID) {
		return files.ErrTransferNotAllowed
	}
	s.sendFileDataControl(ctx, tr.RoomID, tr.SenderPeerID, fileDataControlMsg{
		Kind: "ack", ID: tr.ID, Bytes: tr.BytesTransferred, Status: string(tr.Status),
	})
	return nil
}

func (s *Server) sendRTCUploadError(ctx context.Context, peerID string, tr files.Transfer, err error) {
	s.sendFileDataControl(ctx, tr.RoomID, peerID, rtcUploadError(tr, err))
}

func rtcUploadError(tr files.Transfer, err error) fileDataControlMsg {
	code, message := "write_failed", "file write failed"
	switch {
	case errors.Is(err, files.ErrTransferNotFound):
		code, message = "transfer_not_found", files.ErrTransferNotFound.Error()
	case errors.Is(err, files.ErrStagingQuota):
		code, message = "staging_quota", files.ErrStagingQuota.Error()
	case errors.Is(err, files.ErrTransferLimit):
		code, message = "transfer_limit", files.ErrTransferLimit.Error()
	case errors.Is(err, files.ErrOffsetMismatch):
		code, message = "offset_mismatch", files.ErrOffsetMismatch.Error()
	case errors.Is(err, files.ErrTransferNotAllowed):
		code, message = "transfer_not_approved", files.ErrTransferNotAllowed.Error()
	case errors.Is(err, files.ErrSizeExceeded):
		code, message = "size_exceeded", files.ErrSizeExceeded.Error()
	}
	return fileDataControlMsg{
		Kind: "err", ID: tr.ID, Bytes: tr.BytesTransferred, Status: string(tr.Status), Code: code, Error: message,
	}
}

// reserveFileDownload bounds workers and open descriptors before launching a
// goroutine. Publisher aliases share their owner's limit within each room.
func (s *Server) reserveFileDownload(key fileDownloadKey, worker *rtcFileDownload) bool {
	s.fileDataMu.Lock()
	defer s.fileDataMu.Unlock()
	if _, duplicate := s.fileDataDownloads[key]; duplicate || len(s.fileDataDownloads) >= fileDataMaxDownloads {
		return false
	}
	n := 0
	for k := range s.fileDataDownloads {
		if k.roomID == key.roomID && k.actorID == key.actorID {
			n++
			if n >= fileDataMaxDownloadsPerPeer {
				return false
			}
		}
	}
	if s.fileDataDownloads == nil {
		s.fileDataDownloads = make(map[fileDownloadKey]*rtcFileDownload)
	}
	s.fileDataDownloads[key] = worker
	return true
}

func (s *Server) releaseFileDownload(key fileDownloadKey) {
	s.fileDataMu.Lock()
	delete(s.fileDataDownloads, key)
	s.fileDataMu.Unlock()
}

func (s *Server) cancelRTCFileDownload(roomID, peerID string, msg fileDataControlMsg) {
	// Legacy requests lack an attempt ID and cannot be cancelled safely.
	if msg.RequestID == "" {
		return
	}
	key := fileDownloadKey{roomID, canonicalActorID(peerID), msg.ID}
	s.fileDataMu.Lock()
	worker := s.fileDataDownloads[key]
	s.fileDataMu.Unlock()
	// Only this worker releases its slot, after closing the descriptor.
	if worker != nil && worker.peerID == peerID && worker.requestID == msg.RequestID {
		worker.cancel()
	}
}

func (s *Server) startRTCFileDownload(ctx context.Context, roomID, peerID string, msg fileDataControlMsg) {
	if s.rtc == nil {
		return
	}
	key := fileDownloadKey{roomID, canonicalActorID(peerID), msg.ID}
	tr, err := s.files.GetTransfer(msg.ID)
	switch {
	case err != nil || tr.RoomID != roomID || !s.canReadTransfer(tr, key.actorID):
		err = files.ErrTransferNotFound
	case tr.Status != files.StatusCompleted:
		err = files.ErrTransferNotAllowed
	case msg.Offset < 0 || msg.Offset > tr.BytesTransferred:
		err = files.ErrOffsetMismatch
	}
	failure := fileDataControlMsg{Kind: "download_err", ID: msg.ID, RequestID: msg.RequestID}
	if err != nil {
		failure.Error = err.Error()
		s.sendFileDataControl(ctx, roomID, peerID, failure)
		return
	}
	streamCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	if !s.reserveFileDownload(key, &rtcFileDownload{peerID, msg.RequestID, cancel}) {
		cancel()
		failure.Error = "download already active or download limit reached"
		s.sendFileDataControl(ctx, roomID, peerID, failure)
		return
	}

	go func() {
		defer s.releaseFileDownload(key)
		defer cancel()
		if err := s.streamRTCFileDownload(streamCtx, peerID, tr, msg); err != nil && !errors.Is(streamCtx.Err(), context.Canceled) {
			// Filesystem and transport errors can contain private host details.
			failure.Error = "file download failed"
			s.sendFileDataControl(ctx, roomID, peerID, failure)
		}
	}()
}

func (s *Server) streamRTCFileDownload(ctx context.Context, peerID string, tr files.Transfer, msg fileDataControlMsg) error {
	actor := canonicalActorID(peerID)
	allowed := func() bool {
		return s.manager.isApproved(tr.RoomID, peerID) && s.files.IsCompleted(tr.ID) && s.canReadTransfer(tr, actor)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !allowed() {
		return files.ErrTransferNotAllowed
	}
	f, _, err := s.files.OpenStagedFile(tr.ID)
	if err != nil {
		return err
	}
	defer f.Close()

	// Stop stalled streams even if a client can't send its cancellation.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := time.AfterFunc(fileDataDownloadIdle, cancel)
	defer idle.Stop()
	err = streamFileDataFrames(ctx, f, tr.ID, msg.Offset, tr.BytesTransferred, func(frame []byte) error {
		if s.transferPacer != nil {
			if err := s.transferPacer.Wait(ctx, len(frame)); err != nil {
				return err
			}
		}
		// Check again after both pacing and SCTP backpressure.
		if err := s.rtc.SendBinaryToPeerIf(ctx, tr.RoomID, peerID, rtc.ChannelFileData, frame, allowed); err != nil {
			return err
		}
		idle.Reset(fileDataDownloadIdle)
		return nil
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !allowed() {
		return files.ErrTransferNotAllowed
	}
	s.sendFileDataControl(ctx, tr.RoomID, peerID, fileDataControlMsg{
		Kind: "download_done", ID: tr.ID, RequestID: msg.RequestID, Size: tr.BytesTransferred,
	})
	return nil
}

// streamFileDataFrames owns one reusable frame. Pion SCTP copies the payload
// during Send, so the next read may overwrite the same bytes once send returns.
func streamFileDataFrames(ctx context.Context, src io.ReaderAt, id string, offset, size int64, send func([]byte) error) error {
	if offset < 0 || offset > size {
		return files.ErrOffsetMismatch
	}
	frame, err := newFileDataFrame(fileDataOpDownloadChunk, id, int(min(fileDataMaxChunkBytes, size-offset)))
	if err != nil {
		return err
	}
	headerLen := 10 + len(id)
	reader := io.NewSectionReader(src, offset, size-offset)
	for offset < size {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := int(min(fileDataMaxChunkBytes, size-offset))
		binary.BigEndian.PutUint64(frame[headerLen-8:headerLen], uint64(offset))
		if _, err := io.ReadFull(reader, frame[headerLen:headerLen+n]); err != nil {
			return err
		}
		if err := send(frame[:headerLen+n]); err != nil {
			return err
		}
		offset += int64(n)
	}
	return nil
}
