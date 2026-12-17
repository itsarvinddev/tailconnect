package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/faststream"
)

type captureSink struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	gotCh  chan struct{}
	closed bool
}

func (s *captureSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	n, err := s.buf.Write(p)
	s.mu.Unlock()
	select {
	case s.gotCh <- struct{}{}:
	default:
	}
	return n, err
}

func (s *captureSink) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func (s *captureSink) Bytes() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.buf.Bytes()...)
}

func TestNativeViewerLoopbackSecurityAndTAWFPipeline(t *testing.T) {
	mgr := newNativeViewerManager(nil)
	defer func() { _ = mgr.Close() }()

	mux := http.NewServeMux()
	mgr.registerRoutes(mux)

	// 1. Non-loopback remote caller is rejected with 403.
	remoteReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7443/api/local/native-viewer/status", nil)
	remoteReq.RemoteAddr = "203.0.113.10:54321"
	remoteRec := httptest.NewRecorder()
	mux.ServeHTTP(remoteRec, remoteReq)
	if remoteRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback caller, got %d", remoteRec.Code)
	}

	// 2. Cross-origin POST is rejected with 403.
	csrfReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/local/native-viewer/stop", nil)
	csrfReq.RemoteAddr = "127.0.0.1:54321"
	csrfReq.Header.Set("Origin", "https://evil.example")
	csrfRec := httptest.NewRecorder()
	mux.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d", csrfRec.Code)
	}

	// 3. End-to-end encrypted LAN UDP FastStream -> nativeViewerManager -> TAWF sink.
	hub := faststream.NewHub()
	defer hub.Close()
	aeadKey := make([]byte, 32)
	_, _ = rand.Read(aeadKey)
	const sessionToken uint64 = 0x7788_99AA_BBCC_DD01
	const roomID = "rm_native_viewer"

	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	attached := make(chan struct{}, 1)
	ln, err := faststream.NewPacketListener(pc, hub, func(token uint64, _ net.Addr) (faststream.AuthResult, bool) {
		if token != sessionToken {
			return faststream.AuthResult{}, false
		}
		select {
		case attached <- struct{}{}:
		default:
		}
		return faststream.AuthResult{
			RoomID:  roomID,
			PeerID:  "p_desktop",
			AEADKey: aeadKey,
		}, true
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	sink := &captureSink{gotCh: make(chan struct{}, 8)}
	mgr.openSinkFn = func(context.Context) (io.WriteCloser, string, error) {
		return sink, "test-zero-copy-gpu", nil
	}

	startBody, _ := json.Marshal(nativeViewerStartRequest{
		Host:         "127.0.0.1",
		UDPPort:      ln.Port(),
		Transport:    "lan_udp",
		SessionToken: sessionToken,
		AEADKey:      base64.StdEncoding.EncodeToString(aeadKey),
	})
	startReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/local/native-viewer/start", bytes.NewReader(startBody))
	startReq.RemoteAddr = "127.0.0.1:51000"
	startReq.Header.Set("Origin", "http://127.0.0.1:7443")
	startRec := httptest.NewRecorder()
	mux.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start returned %d: %s", startRec.Code, startRec.Body.String())
	}

	// Wait for ViewerClient's KindHello to authenticate and attach to Hub.
	select {
	case <-attached:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ViewerClient KindHello handshake")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && hub.PeerCount(roomID) == 0 {
		time.Sleep(5 * time.Millisecond)
	}

	// Host pushes an H.265 HDR 4:4:4 keyframe into the FastStream hub.
	wantFrame := make([]byte, 10_240)
	for i := range wantFrame {
		wantFrame[i] = byte((i*7 + 3) & 0xFF)
	}
	hub.BroadcastVideoFrame(roomID, "h265_hdr", wantFrame, true, true, 1200*time.Microsecond)

	select {
	case <-sink.gotCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for TAWF frame in native viewer sink")
	}

	// Verify exact 16-byte TAWF header + payload written to the GPU viewer sink.
	raw := sink.Bytes()
	if len(raw) != 16+len(wantFrame) {
		t.Fatalf("TAWF sink bytes = %d, want %d", len(raw), 16+len(wantFrame))
	}
	if string(raw[:4]) != "TAWF" {
		t.Fatalf("unexpected TAWF magic %q", string(raw[:4]))
	}
	if raw[4] != 2 { // HEVC
		t.Fatalf("TAWF codec byte = %d, want 2 (HEVC)", raw[4])
	}
	if raw[5] != 0x07 { // keyframe(1) | hdr(2) | chroma444(4)
		t.Fatalf("TAWF flags = 0x%02x, want 0x07", raw[5])
	}
	if gotLen := binary.BigEndian.Uint32(raw[12:16]); int(gotLen) != len(wantFrame) {
		t.Fatalf("TAWF payload len = %d, want %d", gotLen, len(wantFrame))
	}
	if !bytes.Equal(raw[16:], wantFrame) {
		t.Fatal("TAWF payload bytes differ from source frame")
	}

	// Query status via loopback HTTP and confirm live stats.
	stReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7443/api/local/native-viewer/status", nil)
	stReq.RemoteAddr = "127.0.0.1:51000"
	stRec := httptest.NewRecorder()
	mux.ServeHTTP(stRec, stReq)
	var st nativeViewerStatusResponse
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Active || st.Backend != "test-zero-copy-gpu" || st.Codec != "h265_hdr" || !st.HDR || !st.Chroma444 || st.Frames != 1 {
		t.Fatalf("unexpected native viewer status: %+v", st)
	}

	// Stop cleans up sink and resets active=false.
	stopReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7443/api/local/native-viewer/stop", nil)
	stopReq.RemoteAddr = "127.0.0.1:51000"
	stopReq.Header.Set("Origin", "http://127.0.0.1:7443")
	stopRec := httptest.NewRecorder()
	mux.ServeHTTP(stopRec, stopReq)
	if stopRec.Code != http.StatusOK {
		t.Fatalf("stop returned %d", stopRec.Code)
	}
	if !sink.closed {
		t.Fatal("expected native TAWF sink to be closed on stop")
	}
}
