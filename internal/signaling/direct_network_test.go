package signaling

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

func TestDirectNetworkCreatesLANRoomAndDoesNotExposeLinkManagement(t *testing.T) {
	s := NewServer(ServerConfig{Manager: NewManager(ManagerConfig{HostName: "Host"}), EnableRTC: true})
	defer s.Close()
	root := http.NewServeMux()
	root.Handle("/api/", s)
	root.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	if err := s.ConfigureDirectNetwork(t.TempDir(), root, "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	st := s.directNetwork.Status()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, Jar: jar}
	resp, err := client.Get(st.URLs[0])
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	resp, err = client.Post("https://"+st.Address+"/api/rooms", "application/json", bytes.NewBufferString(`{"title":"LAN session","mode":"private_tailnet"}`))
	if err != nil {
		t.Fatal(err)
	}
	var result protocol.CreateRoomResponse
	if err = json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 || result.Room.Mode != protocol.RoomModeDirectNetwork {
		t.Fatalf("room creation: %d %+v", resp.StatusCode, result)
	}
	s.applyRoomTransportPolicy(result.Room.ID)
	if s.rtc.RoomTailnetOnly(result.Room.ID) {
		t.Fatal("LAN candidates filtered")
	}
	resp, err = client.Get("https://" + st.Address + "/api/network/direct")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatal("network share credentials leaked")
	}
	req := httptest.NewRequest("POST", "http://localhost/api/network/direct", bytes.NewBufferString(`{"enabled":false}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:12345"
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("disable failed: %s", rec.Body.String())
	}
	room, err := s.manager.GetRoom(result.Room.ID)
	if err != nil || !room.Closed {
		t.Fatal("direct rooms survive disabled listener")
	}
}

func TestDisableSweepsRoomCreatedByInFlightRequest(t *testing.T) {
	s := NewServer(ServerConfig{Manager: NewManager(ManagerConfig{HostName: "Host"})})
	defer s.Close()
	if err := s.ConfigureDirectNetwork(t.TempDir(), s, "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	// An authenticated creator has entered its short critical section.
	s.directCreationGate.RLock()
	locked := true
	defer func() {
		if locked {
			s.directCreationGate.RUnlock()
		}
	}()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest("POST", "http://localhost/api/network/direct", bytes.NewBufferString(`{"enabled":false}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "127.0.0.1:12345"
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		done <- rec
	}()
	deadline := time.After(2 * time.Second)
	for s.directNetwork.Status().Enabled {
		select {
		case <-deadline:
			t.Fatal("listener did not close before creator drain")
		case <-time.After(time.Millisecond):
		}
	}
	room, err := s.manager.CreateRoom(protocol.CreateRoomRequest{Mode: protocol.RoomModeDirectNetwork})
	if err != nil {
		t.Fatal(err)
	}
	s.directCreationGate.RUnlock()
	locked = false
	select {
	case result := <-done:
		if result.Code != 200 {
			t.Fatalf("disable failed: %s", result.Body.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("disable did not finish")
	}
	closed, err := s.manager.GetRoom(room.ID)
	if err != nil || !closed.Closed {
		t.Fatal("late room escaped revocation sweep")
	}
}
