package signaling

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

func TestUpdateAdmissionRejectsCreatorsUntilCancellation(t *testing.T) {
	s := NewServer(ServerConfig{})
	defer s.Close()
	if _, ok := s.beginUpdateShutdown(); !ok {
		t.Fatal("idle server cannot update")
	}
	for _, path := range []string{"/api/rooms", "/api/b2b/rooms"} {
		r := httptest.NewRequest("POST", "http://localhost"+path, strings.NewReader(`{}`))
		r.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 503 || !strings.Contains(w.Body.String(), "update_restarting") {
			t.Fatalf("late creator accepted %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	if err := s.CancelPendingUpdate(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "http://localhost/api/rooms", strings.NewReader(`{}`))
	r.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 201 {
		t.Fatalf("cancelled update retained admission barrier: %d %s", w.Code, w.Body.String())
	}
}

func TestUpdateAdmissionDrainsAlreadyAdmittedCreator(t *testing.T) {
	s := NewServer(ServerConfig{})
	defer s.Close()
	r := httptest.NewRequest("POST", "http://localhost/api/rooms", nil)
	unlock, ok := s.lockDirectCreation(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("creator denied")
	}
	started, done := make(chan struct{}), make(chan bool, 1)
	go func() { close(started); _, ok := s.beginUpdateShutdown(); done <- ok }()
	<-started
	if _, err := s.manager.CreateRoom(protocol.CreateRoomRequest{}); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()
	select {
	case started := <-done:
		if started {
			t.Fatal("update interrupted an admitted session")
		}
	case <-time.After(time.Second):
		t.Fatal("update admission deadlocked")
	}
}

func TestUpdateProtectsConnectedBrowserToBrowserSession(t *testing.T) {
	s := NewServer(ServerConfig{})
	defer s.Close()
	s.b2b.rooms["active"] = &b2bRoom{ExpiresAt: time.Now().Add(time.Hour), HostConn: &b2bWSConn{}}
	if _, ok := s.beginUpdateShutdown(); ok {
		delete(s.b2b.rooms, "active")
		t.Fatal("update interrupted connected B2B host")
	}
	delete(s.b2b.rooms, "active")
	// An abandoned create request with no live browsers must not block updates for four hours.
	s.b2b.rooms["abandoned"] = &b2bRoom{ExpiresAt: time.Now().Add(time.Hour)}
	seq1, ok := s.beginUpdateShutdown()
	if !ok {
		t.Fatal("abandoned B2B invitation blocked updates")
	}
	// Cancel and start a second shutdown generation; stale seq1 must not cancel seq2.
	if err := s.CancelPendingUpdate(); err != nil {
		t.Fatal(err)
	}
	seq2, ok := s.beginUpdateShutdown()
	if !ok || seq2 == seq1 {
		t.Fatalf("second shutdown failed or reused sequence: seq1=%d seq2=%d ok=%v", seq1, seq2, ok)
	}
	if err := s.cancelPendingUpdateIfSeq(seq1); err != nil {
		t.Fatal(err)
	}
	if !s.claimUpdateShutdown(seq2) {
		t.Fatal("stale sequence cancelled active second update shutdown")
	}
	if s.claimUpdateShutdown(seq1) {
		t.Fatal("stale sequence was allowed to claim active update shutdown")
	}
}
