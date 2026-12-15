package signaling

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

func TestRoomTransferStagingQuotaAndRetry(t *testing.T) {
	fm, err := files.NewManagerWithPolicy(t.TempDir(), 16, files.StagingPolicy{MaxBytes: 4, MaxTransfers: 2})
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(ServerConfig{Files: fm})
	defer s.Close()
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Mode: protocol.RoomModeGuestFunnel})
	if err != nil {
		t.Fatal(err)
	}
	peer := approvedClipboardPeer(t, s, room, "Sender", false)
	base := "/api/rooms/" + room.ID + "/transfers"
	query := "?token=" + room.Token + "&participant_id=" + peer.ID
	post := func(path, body string, want int, code string) protocol.TransferRecord {
		t.Helper()
		payload := strings.NewReader(body)
		req := httptest.NewRequest(http.MethodPost, base+path+query, payload)
		rec := httptest.NewRecorder()
		s.GuestHandler().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("POST %s: status %d, want %d (%s)", path, rec.Code, want, rec.Body.String())
		}
		if code == "staging_quota" && strings.HasSuffix(path, "/chunks") && payload.Len() != len(body) {
			t.Fatal("read the first chunk despite insufficient storage")
		}
		if code != "" {
			var response protocol.ErrorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || response.Code != code || response.Error == "" {
				t.Fatalf("POST %s: expected %s error, got %s", path, code, rec.Body.String())
			}
			return protocol.TransferRecord{}
		}
		var tr protocol.TransferRecord
		if err := json.Unmarshal(rec.Body.Bytes(), &tr); err != nil || tr.ID == "" {
			t.Fatalf("POST %s: invalid transfer %s", path, rec.Body.String())
		}
		return tr
	}
	post("", `{"file_name":"too-big","size_bytes":17}`, http.StatusRequestEntityTooLarge, "size_exceeded")
	post("", `{"file_name":"cannot-fit","size_bytes":5}`, http.StatusInsufficientStorage, "staging_quota")
	const offer = `{"file_name":"quota.txt","size_bytes":4}`
	first := post("", offer, http.StatusCreated, "")
	next := post("", offer, http.StatusCreated, "")
	post("", offer, http.StatusTooManyRequests, "transfer_limit")
	post("/"+first.ID+"/chunks", "a", http.StatusOK, "")
	post("/"+next.ID+"/chunks", "data", http.StatusInsufficientStorage, "staging_quota")
	if tr, err := fm.GetTransfer(next.ID); err != nil || tr.Status != files.StatusApproved || tr.BytesTransferred != 0 {
		t.Fatalf("quota refusal changed retry state: %+v, %v", tr, err)
	}
	post("/"+first.ID+"/cancel", "", http.StatusOK, "")
	done := post("/"+next.ID+"/chunks", "data", http.StatusOK, "")
	if done.Status != string(files.StatusCompleted) || done.ID != next.ID || done.BytesTransferred != 4 {
		t.Fatalf("retry failed: %+v", done)
	}
	post("", offer, http.StatusCreated, "")
	if usage := fm.Usage(); usage.Transfers != 2 || usage.ReservedBytes != 4 {
		t.Fatalf("usage after retry: %+v", usage)
	}
}

func TestRTCUploadQuotaErrors(t *testing.T) {
	tr := files.Transfer{ID: "tr_test", Status: files.StatusApproved}
	for code, err := range map[string]error{"staging_quota": files.ErrStagingQuota, "transfer_limit": files.ErrTransferLimit} {
		msg := rtcUploadError(tr, fmt.Errorf("private details: %w", err))
		if msg.Kind != "err" || msg.Code != code || msg.Error != err.Error() || msg.ID != tr.ID || msg.Status != string(tr.Status) || msg.Bytes != 0 {
			t.Errorf("unexpected %s control message: %+v", code, msg)
		}
	}
}

func TestRTCUploadProgressExpiresAndBoundsAbandonedTransfers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Server{}
		for i := range fileDataMaxProgressIDs * 2 {
			id := strconv.Itoa(i)
			if !s.shouldEmitFileDataProgress(id, 1) || s.shouldEmitFileDataProgress(id, 2) {
				t.Fatal("initial progress was suppressed or duplicate was sent")
			}
			if len(s.fileDataLastPush) > fileDataMaxProgressIDs {
				t.Fatal("abandoned transfer progress exceeded limit")
			}
		}
		time.Sleep(fileDataProgressInterval)
		if !s.shouldEmitFileDataProgress("new", 1) || len(s.fileDataLastPush) != 1 {
			t.Fatal("abandoned transfer progress was retained")
		}
		if !s.shouldEmitFileDataProgress("new", fileDataProgressBytes+1) {
			t.Fatal("byte-based progress was suppressed")
		}
		s.clearFileDataProgress("new")
		if len(s.fileDataLastPush) != 0 {
			t.Fatal("terminal update left progress metadata")
		}
	})
}
