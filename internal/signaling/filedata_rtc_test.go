package signaling

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/pion/webrtc/v4"
)

func encodeFileDataFrame(op byte, transferID string, offset int64, chunk []byte) ([]byte, error) {
	if offset < 0 {
		return nil, errors.New("negative file chunk offset")
	}
	frame, err := newFileDataFrame(op, transferID, len(chunk))
	if err != nil {
		return nil, err
	}
	binary.BigEndian.PutUint64(frame[2+len(transferID):], uint64(offset))
	copy(frame[10+len(transferID):], chunk)
	return frame, nil
}

func TestEncodeDecodeFileDataFrame(t *testing.T) {
	payload := []byte("hello-direct-p2p-webrtc-file-transfer")
	frame, err := encodeFileDataFrame(fileDataOpUploadChunk, "tr_0123456789abcdef", 131072, payload)
	if err != nil {
		t.Fatalf("encodeFileDataFrame: %v", err)
	}
	op, tid, off, chunk, err := decodeFileDataFrame(frame)
	if err != nil {
		t.Fatalf("decodeFileDataFrame: %v", err)
	}
	if op != fileDataOpUploadChunk || tid != "tr_0123456789abcdef" || off != 131072 || !bytes.Equal(chunk, payload) {
		t.Fatalf("unexpected decoded frame: op=%d tid=%q off=%d chunk=%q", op, tid, off, string(chunk))
	}

	if _, _, _, _, err := decodeFileDataFrame([]byte{0x01, 0x05, 'a'}); err == nil {
		t.Fatal("expected error for truncated frame")
	}
}

func TestDirectP2PWebRTCFileUploadAndDownload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	mgr := NewManager(ManagerConfig{HostName: "p2p-host"})
	const payloadSize = 320*1024 + 123 // >5 chunks of 64 KiB
	fm, err := files.NewManagerWithPolicy(t.TempDir(), 64*1024*1024, files.StagingPolicy{MaxBytes: payloadSize})
	if err != nil {
		t.Fatalf("files.NewManager: %v", err)
	}
	srv := NewServer(ServerConfig{
		Manager:   mgr,
		Files:     fm,
		EnableRTC: true,
		ICE:       rtc.ICEConfig{},
	})
	defer srv.Close()

	room, err := mgr.CreateRoom(protocol.CreateRoomRequest{
		Title: "P2P File Room",
		Mode:  protocol.RoomModeGuestFunnel,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	viewer, err := mgr.RequestJoin(room.ID, protocol.JoinRoomRequest{
		DisplayName: "Linux Viewer",
		Token:       room.Token,
		PIN:         room.PIN,
		Role:        protocol.RoleGuest,
	}, "")
	if err != nil {
		t.Fatalf("RequestJoin: %v", err)
	}
	if _, err := mgr.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{
		ParticipantID: viewer.ID,
	}); err != nil {
		t.Fatalf("ApproveParticipant: %v", err)
	}

	// Negotiate a real loopback Pion WebRTC PeerConnection with ChannelFileData.
	guestAPI, err := rtc.NewPionAPI(false)
	if err != nil {
		t.Fatalf("NewPionAPI: %v", err)
	}
	guestPC, err := guestAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("NewPeerConnection: %v", err)
	}
	defer func() { _ = guestPC.Close() }()

	ordered := true
	fileDataDC, err := guestPC.CreateDataChannel(string(rtc.ChannelFileData), &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		t.Fatalf("CreateDataChannel: %v", err)
	}

	readyCh := make(chan fileDataControlMsg, 4)
	ackCh := make(chan fileDataControlMsg, 32)
	dlChunkCh := make(chan []byte, 64)
	dlDoneCh := make(chan fileDataControlMsg, 4)

	fileDataDC.OnMessage(func(msg webrtc.DataChannelMessage) {
		if msg.IsString || (len(msg.Data) > 0 && msg.Data[0] == '{') {
			var ctrl fileDataControlMsg
			if err := json.Unmarshal(msg.Data, &ctrl); err != nil {
				return
			}
			switch ctrl.Kind {
			case "ready":
				readyCh <- ctrl
			case "ack", "err":
				ackCh <- ctrl
			case "download_done", "download_err":
				dlDoneCh <- ctrl
			}
			return
		}
		cp := append([]byte(nil), msg.Data...)
		dlChunkCh <- cp
	})

	offer, err := guestPC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	gatherDone := webrtc.GatheringCompletePromise(guestPC)
	if err := guestPC.SetLocalDescription(offer); err != nil {
		t.Fatalf("SetLocalDescription: %v", err)
	}
	select {
	case <-gatherDone:
	case <-ctx.Done():
		t.Fatal("timed out gathering guest ICE")
	}

	answerSDP, err := srv.rtc.HandleOffer(ctx, room.ID, viewer.ID, guestPC.LocalDescription().SDP)
	if err != nil {
		t.Fatalf("HandleOffer: %v", err)
	}
	if err := guestPC.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  answerSDP,
	}); err != nil {
		t.Fatalf("SetRemoteDescription: %v", err)
	}

	// Wait for host's capability hello on ChannelFileData.
	select {
	case ready := <-readyCh:
		if ready.V < 1 || ready.MaxChunk < 16*1024 {
			t.Fatalf("unexpected ready payload: %+v", ready)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for filedata ready handshake")
	}

	// Create room transfer (auto-approved immediately for approved participants!).
	payload := make([]byte, payloadSize)
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	sum := sha256.Sum256(payload)
	body, _ := json.Marshal(protocol.CreateTransferRequest{
		FileName:       "recording.mov",
		SizeBytes:      int64(len(payload)),
		MIMEType:       "video/quicktime",
		ExpectedSHA256: hex.EncodeToString(sum[:]),
	})
	qs := "?token=" + room.Token + "&participant_id=" + viewer.ID
	rec := httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.ID+"/transfers"+qs, bytes.NewReader(body)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create room transfer status = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	var tr protocol.TransferRecord
	if err := json.NewDecoder(rec.Body).Decode(&tr); err != nil {
		t.Fatalf("decode transfer: %v", err)
	}
	if tr.Status != "approved" {
		t.Fatalf("expected auto-approved room transfer, got %q", tr.Status)
	}

	// Another upload has reserved space. Reject even a valid first byte,
	// then allow the same transfer to retry once the reservation is gone.
	blocker, err := fm.CreateOffer(files.Offer{FileName: "partial", SizeBytes: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fm.Approve(blocker.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = fm.WriteChunk(blocker.ID, 0, []byte("x")); err != nil {
		t.Fatal(err)
	}

	// Invalid uploads must leave the stream at offset zero.
	for _, tc := range []struct {
		body []byte
		off  int64
		code string
	}{
		{nil, 0, "offset_mismatch"},
		{payload[:1], 1, "offset_mismatch"},
		{payload[:fileDataMaxChunkBytes+1], 0, "chunk_too_large"},
		{payload[:1], 0, "staging_quota"},
	} {
		frame, err := encodeFileDataFrame(fileDataOpUploadChunk, tr.ID, tc.off, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := fileDataDC.Send(append(frame, tc.body...)); err != nil {
			t.Fatal(err)
		}
		select {
		case msg := <-ackCh:
			if msg.Kind != "err" || msg.Code != tc.code || msg.ID != tr.ID {
				t.Fatalf("expected %s, got %+v", tc.code, msg)
			}
		case <-ctx.Done():
			t.Fatal("missing upload rejection")
		}
	}

	if _, err = fm.Cancel(blocker.ID); err != nil {
		t.Fatal(err)
	}
	// Stream upload directly over WebRTC DataChannel in 64 KiB binary frames.
	for off := 0; off < len(payload); off += fileDataMaxChunkBytes {
		end := off + fileDataMaxChunkBytes
		if end > len(payload) {
			end = len(payload)
		}
		frame, err := encodeFileDataFrame(fileDataOpUploadChunk, tr.ID, int64(off), payload[off:end])
		if err != nil {
			t.Fatalf("encode upload frame: %v", err)
		}
		if err := fileDataDC.Send(frame); err != nil {
			t.Fatalf("Send upload frame: %v", err)
		}
	}

	// Wait for completion ack with SHA-256 verified status.
	for {
		select {
		case msg := <-ackCh:
			if msg.Kind == "err" {
				t.Fatalf("upload returned error: %+v", msg)
			}
			if msg.Status == "completed" {
				if msg.Bytes != int64(len(payload)) {
					t.Fatalf("ack bytes = %d, want %d", msg.Bytes, len(payload))
				}
				goto uploaded
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for P2P upload completion ack")
		}
	}

uploaded:
	gotTr, err := fm.GetTransfer(tr.ID)
	if err != nil {
		t.Fatalf("GetTransfer: %v", err)
	}
	if gotTr.Status != files.StatusCompleted || gotTr.ComputedSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("unexpected finalized transfer: %+v", gotTr)
	}

	for _, invalid := range []int64{-1, int64(len(payload)) + 1} {
		req, _ := json.Marshal(fileDataControlMsg{Kind: "download_req", ID: tr.ID, Offset: invalid})
		if err := fileDataDC.SendText(string(req)); err != nil {
			t.Fatal(err)
		}
		select {
		case done := <-dlDoneCh:
			if done.Kind != "download_err" || done.ID != tr.ID || len(dlChunkCh) != 0 {
				t.Fatalf("invalid download offset %d: %+v", invalid, done)
			}
		case <-ctx.Done():
			t.Fatal("missing download rejection")
		}
	}

	// Now download the exact same file back over Direct P2P WebRTC!
	reqRaw, _ := json.Marshal(fileDataControlMsg{
		Kind:      "download_req",
		ID:        tr.ID,
		RequestID: "attempt-1",
		Offset:    0,
	})
	if err := fileDataDC.SendText(string(reqRaw)); err != nil {
		t.Fatalf("SendText download_req: %v", err)
	}

	var downloaded bytes.Buffer
	for {
		select {
		case rawFrame := <-dlChunkCh:
			op, tid, off, chunk, err := decodeFileDataFrame(rawFrame)
			if err != nil {
				t.Fatalf("decode download frame: %v", err)
			}
			if op != fileDataOpDownloadChunk || tid != tr.ID || off != int64(downloaded.Len()) {
				t.Fatalf("unexpected download frame: op=%d tid=%q off=%d wantOff=%d", op, tid, off, downloaded.Len())
			}
			downloaded.Write(chunk)
		case done := <-dlDoneCh:
			if done.Kind != "download_done" || done.Size != int64(len(payload)) || done.ID != tr.ID || done.RequestID != "attempt-1" {
				t.Fatalf("download failed: %+v", done)
			}
			// Drain any buffered chunks that arrived right before download_done.
			for len(dlChunkCh) > 0 {
				rawFrame := <-dlChunkCh
				_, _, _, chunk, err := decodeFileDataFrame(rawFrame)
				if err != nil {
					t.Fatalf("decode trailing download frame: %v", err)
				}
				downloaded.Write(chunk)
			}
			goto verifyDownload
		case <-ctx.Done():
			t.Fatal("timed out waiting for P2P download completion")
		}
	}

verifyDownload:
	if !bytes.Equal(downloaded.Bytes(), payload) {
		t.Fatalf("downloaded %d bytes != expected %d bytes", downloaded.Len(), len(payload))
	}
}

func TestRTCDownloadLimits(t *testing.T) {
	s := &Server{}
	reserve := func(key fileDownloadKey) bool {
		return s.reserveFileDownload(key, &rtcFileDownload{})
	}
	for i := range fileDataMaxDownloadsPerPeer {
		key := fileDownloadKey{"room", "viewer", strconv.Itoa(i)}
		if !reserve(key) || reserve(key) {
			t.Fatal("duplicate admission")
		}
	}
	if reserve(fileDownloadKey{"room", "viewer", "extra"}) {
		t.Fatal("per-viewer limit bypassed")
	}
	for i := range fileDataMaxDownloads - fileDataMaxDownloadsPerPeer {
		if !reserve(fileDownloadKey{strconv.Itoa(i), "viewer", "0"}) {
			t.Fatal("an unrelated room shared a viewer's limit")
		}
	}
	next := fileDownloadKey{"room", "other", "0"}
	if reserve(next) {
		t.Fatal("server limit bypassed")
	}
	s.releaseFileDownload(fileDownloadKey{"room", "viewer", "0"})
	if !reserve(next) {
		t.Fatal("released slot was unavailable")
	}
}

func TestRTCDownloadFramesResumeAtRequestedOffset(t *testing.T) {
	const n = fileDataMaxChunkBytes
	payload := make([]byte, n+23)
	payload[n] = 42
	tail := 0
	err := streamFileDataFrames(t.Context(), bytes.NewReader(payload), "tr_test", n, int64(len(payload)), func(frame []byte) error {
		_, _, off, chunk, err := decodeFileDataFrame(frame)
		if err != nil || off != n || !bytes.Equal(chunk, payload[n:]) {
			t.Fatalf("bad resumed frame at %d: %v", off, err)
		}
		tail += len(chunk)
		return nil
	})
	if err != nil || tail != 23 {
		t.Fatalf("resumed transfer sent %d bytes: %v", tail, err)
	}
}

func TestRTCDownloadFramesRejectTruncationAndCancellation(t *testing.T) {
	const n = fileDataMaxChunkBytes
	payload := make([]byte, n+23)
	for _, length := range []int{n, n + 22} {
		count := 0
		err := streamFileDataFrames(t.Context(), bytes.NewReader(payload[:length]), "tr_test", 0, int64(len(payload)), func(frame []byte) error {
			count++
			return nil
		})
		if count != 1 || (!errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF)) {
			t.Fatalf("truncated stream sent %d frames, err = %v", count, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	count := 0
	err := streamFileDataFrames(ctx, bytes.NewReader(payload), "tr_test", 0, int64(len(payload)), func(frame []byte) error {
		cancel()
		count++
		return nil
	})
	if count != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled stream sent %d frames, err = %v", count, err)
	}
	if err := streamFileDataFrames(t.Context(), bytes.NewReader(payload), "tr_test", 0, 0, func([]byte) error {
		t.Fatal("empty file sent a chunk")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Arrange a 64 KiB frame that must wait for the pacer inside synctest.
func pacedFileTransfer(t *testing.T) (*Server, files.Transfer) {
	t.Helper()
	s := fileTestServer(t)
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{})
	if err != nil {
		t.Fatal(err)
	}
	p := approvedClipboardPeer(t, s, room, "Guest", false)
	tr, err := s.files.CreateOffer(files.Offer{RoomID: room.ID, SenderPeerID: p.ID, FileName: "upload", SizeBytes: fileDataMaxChunkBytes})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.files.Approve(tr.ID); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		s.transferPacer.NoteCongestion()
		time.Sleep(time.Second)
	}
	return s, tr
}

func TestRTCUploadRechecksApprovalAfterPacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tr := pacedFileTransfer(t)
		frame, err := newFileDataFrame(fileDataOpUploadChunk, tr.ID, fileDataMaxChunkBytes)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- s.handleRTCFileData(t.Context(), tr.RoomID, tr.SenderPeerID, frame) }()
		synctest.Wait()
		if _, err := s.manager.RevokeParticipant(tr.RoomID, protocol.RevokeParticipantRequest{ParticipantID: tr.SenderPeerID}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, files.ErrTransferNotAllowed) {
			t.Fatalf("revoked upload returned %v", err)
		}
		if got, err := s.files.GetTransfer(tr.ID); err != nil || got.BytesTransferred != 0 {
			t.Fatalf("revoked request wrote data: %d, %v", got.BytesTransferred, err)
		}
	})
}

func completedPacedTransfer(t *testing.T) (*Server, files.Transfer) {
	t.Helper()
	s, tr := pacedFileTransfer(t)
	if _, err := s.files.WriteChunk(tr.ID, 0, make([]byte, tr.SizeBytes)); err != nil {
		t.Fatal(err)
	}
	done, err := s.files.Finalize(tr.ID)
	if err != nil {
		t.Fatal(err)
	}
	return s, done
}

func TestRTCUploadCompletionAfterCommit(t *testing.T) {
	for _, tc := range []struct {
		name            string
		err             error
		delivery, audit bool
	}{
		{"channel_closed", context.Canceled, true, true},
		{"sender_revoked", files.ErrTransferNotAllowed, false, true},
		{"transfer_cancelled", files.ErrTransferNotAllowed, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, tr := completedPacedTransfer(t)
				store := storage.NewMemoryRepository()
				s.store = store
				s.files.SetDestinationDirs(files.DestinationDirs{Downloads: t.TempDir()})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				switch tc.name {
				case "channel_closed":
					cancel()
				case "sender_revoked":
					if _, err := s.manager.RevokeParticipant(tr.RoomID, protocol.RevokeParticipantRequest{ParticipantID: tr.SenderPeerID}); err != nil {
						t.Fatal(err)
					}
				case "transfer_cancelled":
					if _, err := s.files.Cancel(tr.ID); err != nil {
						t.Fatal(err)
					}
				}
				if err := s.finishRTCUpload(ctx, tr); !errors.Is(err, tc.err) {
					t.Fatalf("finishRTCUpload = %v, want %v", err, tc.err)
				}
				got, err := s.files.GetTransfer(tr.ID)
				if err != nil || (got.DeliveredPath != "") != tc.delivery || hasAudit(store, "file.completed") != tc.audit {
					t.Fatalf("unexpected completion: %+v, %v", got, err)
				}
				if tc.delivery {
					if info, err := os.Stat(got.DeliveredPath); err != nil || info.Size() != tr.SizeBytes {
						t.Fatalf("missing destination bytes after disconnect: %v", err)
					}
				}
				if tc.name == "sender_revoked" && got.DeliveryError == "" {
					t.Fatal("revocation silently skipped delivery")
				}
			})
		})
	}
}

func activeRTCDownloads(s *Server) int {
	s.fileDataMu.Lock()
	defer s.fileDataMu.Unlock()
	return len(s.fileDataDownloads)
}

func TestRTCDownloadReleasesSlotOnChannelCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tr := completedPacedTransfer(t)
		s.rtc = rtc.NewManager(rtc.ManagerConfig{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s.startRTCFileDownload(ctx, tr.RoomID, tr.SenderPeerID, fileDataControlMsg{ID: tr.ID})
		synctest.Wait()
		if activeRTCDownloads(s) != 1 {
			t.Fatal("expected download to hold a slot while waiting for the pacer")
		}
		cancel()
		synctest.Wait()
		if activeRTCDownloads(s) != 0 {
			t.Fatal("cancelled data channel retained a download worker")
		}
	})
}

func TestRTCDownloadCancellationMatchesOnlyCurrentAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tr := completedPacedTransfer(t)
		s.rtc = rtc.NewManager(rtc.ManagerConfig{})
		send := func(room, peer, kind, requestID string, active int) {
			t.Helper()
			data, err := json.Marshal(fileDataControlMsg{Kind: kind, ID: tr.ID, RequestID: requestID})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.handleRTCFileData(t.Context(), room, peer, data); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if got := activeRTCDownloads(s); got != active {
				t.Fatalf("%s %q from %s/%s left %d workers, want %d", kind, requestID, room, peer, got, active)
			}
		}
		room, peer := tr.RoomID, tr.SenderPeerID
		send(room, peer, "download_req", "first", 1)
		send(room, peer, "download_cancel", "first", 0)
		send(room, peer, "download_req", "second", 1)
		send(room, peer, "download_cancel", "first", 1)
		send(room, peer, "download_cancel", "", 1)
		send("other", peer, "download_cancel", "second", 1)
		send(room, rtc.PeerScreenPublisherPrefix+peer, "download_cancel", "second", 1)
		send(room, peer, "download_cancel", "second", 0)
	})
}

func TestRTCDownloadReleasesIdleWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tr := completedPacedTransfer(t)
		s.rtc = rtc.NewManager(rtc.ManagerConfig{})
		// Keep the shared pacer busy beyond the idle deadline.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _ = s.transferPacer.Wait(ctx, 128<<20) }()
		synctest.Wait()
		s.startRTCFileDownload(t.Context(), tr.RoomID, tr.SenderPeerID, fileDataControlMsg{ID: tr.ID})
		synctest.Wait()
		if activeRTCDownloads(s) != 1 {
			t.Fatal("missing stalled download")
		}
		time.Sleep(fileDataDownloadIdle + time.Millisecond)
		synctest.Wait()
		if activeRTCDownloads(s) != 0 {
			t.Fatal("idle stream retained its descriptor and worker")
		}
	})
}

func BenchmarkRTCDownloadFrames4MiB(b *testing.B) {
	const size = 4 << 20
	src := bytes.NewReader(make([]byte, size))
	b.SetBytes(size)
	b.ReportAllocs()
	for b.Loop() {
		total := 0
		err := streamFileDataFrames(b.Context(), src, "tr_0123456789abcdef", 0, size, func(frame []byte) error {
			total += len(frame) - 10 - int(frame[1])
			return nil
		})
		if err != nil || total != size {
			b.Fatalf("framed %d bytes: %v", total, err)
		}
	}
}
