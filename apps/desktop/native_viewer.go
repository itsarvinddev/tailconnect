package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/appname"
	"github.com/itsarvinddev/tailconnect/internal/faststream"
	"github.com/itsarvinddev/tailconnect/internal/signaling"
)

const (
	nativeViewerTransportLANUDP     = "lan_udp"
	nativeViewerTransportTailnetUDP = "tailnet_udp"
	nativeViewerTransportTailcatUDP = "tailcat_udp"
)

type nativeViewerStartRequest struct {
	Host         string `json:"host,omitempty"`
	UDPPort      int    `json:"udp_port,omitempty"`
	Transport    string `json:"transport"`
	SessionToken uint64 `json:"session_token"`
	AEADKey      string `json:"aead_key,omitempty"`
}

type nativeViewerStatusResponse struct {
	Available       bool   `json:"available"`
	Backend         string `json:"backend,omitempty"`
	Active          bool   `json:"active"`
	Transport       string `json:"transport,omitempty"`
	Codec           string `json:"codec,omitempty"`
	HDR             bool   `json:"hdr,omitempty"`
	Chroma444       bool   `json:"chroma_444,omitempty"`
	Frames          uint64 `json:"frames"`
	FECRecovered    uint64 `json:"fec_recovered"`
	EncodeLatencyUs uint32 `json:"encode_latency_us,omitempty"`
}

type nativeViewerSinkOpener func(ctx context.Context) (io.WriteCloser, string, error)

type nativeViewerManager struct {
	api        *signaling.Server
	openSinkFn nativeViewerSinkOpener

	mu      sync.Mutex
	active  *faststream.ViewerClient
	backend string
}

func newNativeViewerManager(api *signaling.Server) *nativeViewerManager {
	return &nativeViewerManager{
		api:        api,
		openSinkFn: openPlatformNativeViewerSink,
	}
}

func (m *nativeViewerManager) Status() nativeViewerStatusResponse {
	backend, avail := probePlatformNativeViewer()
	m.mu.Lock()
	vc := m.active
	activeBackend := m.backend
	m.mu.Unlock()
	if activeBackend != "" {
		backend = activeBackend
		avail = true
	}
	resp := nativeViewerStatusResponse{
		Available: avail,
		Backend:   backend,
	}
	if vc != nil {
		st := vc.Status()
		resp.Active = st.Active
		resp.Transport = st.Transport
		resp.Codec = st.Codec
		resp.HDR = st.HDR
		resp.Chroma444 = st.Chroma444
		resp.Frames = st.Frames
		resp.FECRecovered = st.FECRecovered
		resp.EncodeLatencyUs = st.EncodeLatencyUs
	}
	return resp
}

func (m *nativeViewerManager) Start(ctx context.Context, req nativeViewerStartRequest) (nativeViewerStatusResponse, error) {
	if req.SessionToken == 0 {
		return nativeViewerStatusResponse{}, errors.New("session_token is required")
	}
	var aeadKey []byte
	if rawKey := strings.TrimSpace(req.AEADKey); rawKey != "" {
		decoded, err := base64.StdEncoding.DecodeString(rawKey)
		if err != nil || len(decoded) != 32 {
			return nativeViewerStatusResponse{}, errors.New("aead_key must be a base64-encoded 32-byte key")
		}
		aeadKey = decoded
	}

	var (
		conn      net.Conn
		transport string
		err       error
	)
	switch strings.ToLower(strings.TrimSpace(req.Transport)) {
	case nativeViewerTransportTailcatUDP:
		if m.api == nil {
			return nativeViewerStatusResponse{}, errors.New("tailcat client unavailable")
		}
		conn, err = m.api.DialTailcatMediaUDP(ctx)
		if err != nil {
			return nativeViewerStatusResponse{}, fmt.Errorf("dial tailcat direct UDP: %w", err)
		}
		transport = "tailcat-udp"
	case nativeViewerTransportLANUDP, nativeViewerTransportTailnetUDP:
		host := strings.TrimSpace(req.Host)
		if host == "" || req.UDPPort < 1 || req.UDPPort > 65535 {
			return nativeViewerStatusResponse{}, errors.New("host and valid udp_port are required")
		}
		if len(aeadKey) != 32 && req.Transport == nativeViewerTransportLANUDP {
			return nativeViewerStatusResponse{}, errors.New("lan_udp requires a 32-byte aead_key")
		}
		dialer := net.Dialer{Timeout: 5 * time.Second}
		conn, err = dialer.DialContext(ctx, "udp", net.JoinHostPort(host, strconv.Itoa(req.UDPPort)))
		if err != nil {
			return nativeViewerStatusResponse{}, fmt.Errorf("dial faststream UDP %s:%d: %w", host, req.UDPPort, err)
		}
		if req.Transport == nativeViewerTransportTailnetUDP {
			transport = "tsnet-udp"
		} else {
			transport = "udp-fec"
		}
	default:
		return nativeViewerStatusResponse{}, fmt.Errorf("unsupported faststream transport %q", req.Transport)
	}

	sink, backend, sinkErr := m.openSinkFn(ctx)
	if sinkErr != nil {
		_ = conn.Close()
		return nativeViewerStatusResponse{}, sinkErr
	}

	vc, err := faststream.NewViewerClient(conn, faststream.ViewerClientConfig{
		SessionToken: req.SessionToken,
		AEADKey:      aeadKey,
		Transport:    transport,
		Sink:         sink,
	})
	if err != nil {
		_ = sink.Close()
		_ = conn.Close()
		return nativeViewerStatusResponse{}, err
	}

	m.mu.Lock()
	prev := m.active
	m.active = vc
	m.backend = backend
	m.mu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}

	return m.Status(), nil
}

func (m *nativeViewerManager) Stop() error {
	m.mu.Lock()
	prev := m.active
	m.active = nil
	m.backend = ""
	m.mu.Unlock()
	if prev != nil {
		return prev.Close()
	}
	return nil
}

func (m *nativeViewerManager) Close() error {
	return m.Stop()
}

func (m *nativeViewerManager) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/local/native-viewer/status", m.withLoopbackOnly(false, m.handleStatus))
	mux.HandleFunc("POST /api/local/native-viewer/start", m.withLoopbackOnly(true, m.handleStart))
	mux.HandleFunc("POST /api/local/native-viewer/stop", m.withLoopbackOnly(true, m.handleStop))
}

func (m *nativeViewerManager) withLoopbackOnly(requireSameOrigin bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isNativeViewerLoopbackRequest(r, requireSameOrigin) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "local native viewer endpoint requires a loopback desktop session",
				"code":  "loopback_required",
			})
			return
		}
		next(w, r)
	}
}

func isNativeViewerLoopbackRequest(r *http.Request, requireSameOrigin bool) bool {
	if r == nil {
		return false
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	reqHost := r.Host
	if h, _, sErr := net.SplitHostPort(reqHost); sErr == nil {
		reqHost = h
	}
	reqHost = strings.ToLower(strings.Trim(strings.TrimSpace(reqHost), "[]"))
	if reqHost != "127.0.0.1" && reqHost != "localhost" && reqHost != "::1" {
		return false
	}
	if requireSameOrigin {
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			u, uErr := url.Parse(origin)
			if uErr != nil || !strings.EqualFold(u.Host, r.Host) {
				return false
			}
		}
	}
	return true
}

func (m *nativeViewerManager) handleStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(m.Status())
}

func (m *nativeViewerManager) handleStart(w http.ResponseWriter, r *http.Request) {
	var req nativeViewerStartRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error(), "code": "invalid_json"})
		return
	}
	st, err := m.Start(r.Context(), req)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error(), "code": "native_viewer_failed"})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(st)
}

func (m *nativeViewerManager) handleStop(w http.ResponseWriter, _ *http.Request) {
	_ = m.Stop()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(m.Status())
}

func probePlatformNativeViewer() (backend string, available bool) {
	switch runtime.GOOS {
	case "darwin":
		if p := resolveDarwinViewerSock(); p != "" {
			return "darwin-metal-videotoolbox", true
		}
		return "darwin-metal-videotoolbox", false
	case "windows":
		if p := resolveAdjacentViewerBinary("TAILCONNECT_WIN_VIEWER_BIN", "tailconnect-win-viewer.exe"); p != "" {
			return "windows-d3d11-dxva", true
		}
		return "windows-d3d11-dxva", false
	case "linux":
		if p := resolveAdjacentViewerBinary("TAILCONNECT_LINUX_VIEWER_BIN", "tailconnect-linux-viewer"); p != "" {
			return "linux-vaapi-dmabuf", true
		}
		return "linux-vaapi-dmabuf", false
	default:
		return "", false
	}
}

func openPlatformNativeViewerSink(ctx context.Context) (io.WriteCloser, string, error) {
	switch runtime.GOOS {
	case "darwin":
		sock := resolveDarwinViewerSock()
		if sock == "" {
			return nil, "", errors.New("macOS Metal viewer socket is not available (run inside TailConnect.app)")
		}
		dialer := net.Dialer{Timeout: 2 * time.Second}
		conn, err := dialer.DialContext(ctx, "unix", sock)
		if err != nil {
			return nil, "", fmt.Errorf("connect macOS Metal viewer socket: %w", err)
		}
		return conn, "darwin-metal-videotoolbox", nil
	case "windows":
		bin := resolveAdjacentViewerBinary("TAILCONNECT_WIN_VIEWER_BIN", "tailconnect-win-viewer.exe")
		if bin == "" {
			return nil, "", errors.New("tailconnect-win-viewer.exe not found beside tailconnect-desktop.exe")
		}
		return spawnHelperTAWFSink(bin, "--stdin", "windows-d3d11-dxva")
	case "linux":
		bin := resolveAdjacentViewerBinary("TAILCONNECT_LINUX_VIEWER_BIN", "tailconnect-linux-viewer")
		if bin == "" {
			return nil, "", errors.New("tailconnect-linux-viewer not found beside tailconnect-desktop")
		}
		return spawnHelperTAWFSink(bin, "--stdin", "linux-vaapi-dmabuf")
	default:
		return nil, "", fmt.Errorf("native GPU viewer plane unsupported on %s", runtime.GOOS)
	}
}

func resolveDarwinViewerSock() string {
	if p := strings.TrimSpace(os.Getenv("TAILCONNECT_DARWIN_VIEWER_SOCK")); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cand := filepath.Join(home, "Library", "Caches", "TailConnect", "viewer.sock")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

func resolveAdjacentViewerBinary(envName, binaryName string) string {
	if p := strings.TrimSpace(os.Getenv(envName)); p != "" {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
		return ""
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return ""
	}
	dirs := []string{filepath.Dir(exe)}
	if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && filepath.Dir(resolved) != dirs[0] {
		dirs = append(dirs, filepath.Dir(resolved))
	}
	for _, dir := range dirs {
		cand := appname.InstalledPath(dir, binaryName)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand
		}
	}
	return ""
}

type helperPipeSink struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	once  sync.Once
}

func spawnHelperTAWFSink(bin, flagArg, backend string) (io.WriteCloser, string, error) {
	cmd := exec.Command(bin, flagArg)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, "", err
	}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, "", err
	}
	return &helperPipeSink{cmd: cmd, stdin: stdin}, backend, nil
}

func (s *helperPipeSink) Write(p []byte) (int, error) {
	return s.stdin.Write(p)
}

func (s *helperPipeSink) Close() error {
	var err error
	s.once.Do(func() {
		err = s.stdin.Close()
		if s.cmd != nil && s.cmd.Process != nil {
			done := make(chan struct{})
			go func() {
				_ = s.cmd.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(500 * time.Millisecond):
				_ = s.cmd.Process.Kill()
				<-done
			}
		}
	})
	return err
}
