package signaling

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/itsarvinddev/tailassist/internal/files"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
	"github.com/pion/webrtc/v4"
)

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
	fm, err := files.NewManager(t.TempDir(), 64*1024*1024)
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
	if srv.setPeerRoom != nil {
		srv.setPeerRoom(viewer.ID, room.ID)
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
	payload := make([]byte, 320*1024+123) // >5 chunks of 64 KiB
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

	// Now download the exact same file back over Direct P2P WebRTC!
	reqRaw, _ := json.Marshal(fileDataControlMsg{
		Kind:   "download_req",
		ID:     tr.ID,
		Offset: 0,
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
			if done.Kind != "download_done" {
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
