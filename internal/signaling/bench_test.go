package signaling

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

func benchmarkRoom(b *testing.B, m *Manager, guests int) (protocol.Room, protocol.Participant) {
	b.Helper()
	room, err := m.CreateRoom(protocol.CreateRoomRequest{})
	if err != nil {
		b.Fatal(err)
	}
	var peer protocol.Participant
	for range guests {
		peer, err = m.RequestJoin(room.ID, protocol.JoinRoomRequest{
			Token: room.Token, PIN: room.PIN, DisplayName: "Guest",
		}, "")
		if err != nil {
			b.Fatal(err)
		}
		peer, err = m.ApproveParticipant(room.ID, protocol.ApproveParticipantRequest{ParticipantID: peer.ID, GrantInput: true})
		if err != nil {
			b.Fatal(err)
		}
	}
	return room, peer
}

func BenchmarkRoomHotPaths(b *testing.B) {
	for _, n := range []int{5, 64} {
		m := NewManager(ManagerConfig{})
		room, peer := benchmarkRoom(b, m, n)
		s := &Server{manager: m, inputGuard: input.NewPermissionGuard()}
		s.inputGuard.Grant(peer.ID)
		for range maxClipboardHistory {
			s.clipboardHistory = append(s.clipboardHistory, protocol.ClipboardEvent{
				RoomID: room.ID, OriginPeerID: hostParticipantID, AuthorizedRecipients: []string{peer.ID},
			})
		}
		req := httptest.NewRequest(http.MethodGet, "/?token="+room.Token+"&participant_id="+peer.ID, nil)
		req.SetPathValue("id", room.ID)
		w := httptest.NewRecorder()
		b.Run(fmt.Sprintf("%d_guests", n), func(b *testing.B) {
			b.Run("cursor_name", func(b *testing.B) {
				for range b.N {
					if s.resolveParticipantDisplayName(room.ID, peer.ID) != peer.DisplayName {
						b.Fatal("missing display name")
					}
				}
			})
			b.Run("authorize", func(b *testing.B) {
				for range b.N {
					if _, _, ok := s.requireApprovedRoomParticipant(w, req); !ok {
						b.Fatal("expected approved participant")
					}
				}
			})
			b.Run("clipboard_history", func(b *testing.B) {
				for range b.N {
					if len(s.roomClipboardEvents(room.ID, peer.ID)) != maxClipboardHistory {
						b.Fatal("missing clipboard history")
					}
				}
			})
		})
	}
}

func BenchmarkActiveRoomCount(b *testing.B) {
	m := NewManager(ManagerConfig{})
	for range 64 {
		benchmarkRoom(b, m, 5)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if m.ActiveRoomCount() != 64 {
			b.Fatal("incorrect active room count")
		}
	}
}

func BenchmarkHTTPChunkUpload(b *testing.B) {
	m, err := files.NewManager(b.TempDir(), 0)
	if err != nil {
		b.Fatal(err)
	}
	s := NewServer(ServerConfig{Files: m})
	b.Cleanup(func() { _ = s.Close(); _ = m.Close() })
	chunk := make([]byte, 256*1024)
	b.SetBytes(int64(len(chunk)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		tr, err := m.CreateOffer(files.Offer{FileName: "chunk", SizeBytes: int64(len(chunk) * 2)})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := m.Approve(tr.ID); err != nil {
			b.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(chunk))
		req.SetPathValue("id", tr.ID)
		w := httptest.NewRecorder()
		s.handleUploadTransferChunk(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("upload: %d %s", w.Code, w.Body.String())
		}
		if _, err := m.Cancel(tr.ID); err != nil {
			b.Fatal(err)
		}
	}
}
