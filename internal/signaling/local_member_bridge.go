package signaling

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"

	"github.com/itsarvinddev/tailassist/internal/capture"
	"github.com/itsarvinddev/tailassist/internal/clipboard"
	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/overlay"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
)

type localShareStartRequest struct {
	ProxyPrefix   string `json:"proxy_prefix,omitempty"`
	RoomID        string `json:"room_id"`
	ParticipantID string `json:"participant_id"`
	SessionToken  string `json:"session_token,omitempty"`
	Token         string `json:"token"`
	DisplayID     string `json:"display_id,omitempty"`
	TargetFPS     int    `json:"target_fps,omitempty"`
	BitrateKbps   int    `json:"bitrate_kbps,omitempty"`
	AudioEnabled  *bool  `json:"audio_enabled,omitempty"`
}

type localShareStatusResponse struct {
	Active        bool                   `json:"active"`
	RoomID        string                 `json:"room_id,omitempty"`
	ParticipantID string                 `json:"participant_id,omitempty"`
	DisplayID     string                 `json:"display_id,omitempty"`
	Codec         string                 `json:"codec,omitempty"`
	FramesSent    uint64                 `json:"frames_sent"`
	ICEState      string                 `json:"ice_state,omitempty"`
	Error         string                 `json:"error,omitempty"`
	InputReady    bool                   `json:"input_ready"`
	InputBackend  string                 `json:"input_backend,omitempty"`
	InputHint     string                 `json:"input_hint,omitempty"`
	CaptureReady  bool                   `json:"capture_ready"`
	Displays      []protocol.DisplayInfo `json:"displays,omitempty"`
}

// localScreenPublisher runs on a joined member's own local TailAssist Desktop
// daemon (127.0.0.1:7443). It captures the local OS display using native hardware
// capture (ScreenCaptureKit/VideoToolbox on macOS, PipeWire/ffmpeg on Linux,
// DXGI on Windows) and streams it over WebRTC into the remote room's HostMiniSFU
// under participant_id = "p_share_<participantID>".
type localScreenPublisher struct {
	roomID        string
	participantID string
	displayID     string
	codec         string

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	pc         *webrtc.PeerConnection
	ws         *websocket.Conn
	httpClient *http.Client
	transport  *http.Transport

	sampleMu          sync.Mutex
	videoTrack        *webrtc.TrackLocalStaticRTP
	videoPacketizer   rtp.Packetizer
	audioTrack        *webrtc.TrackLocalStaticRTP
	audioPacketizer   rtp.Packetizer
	lastVideoSampleAt time.Time
	lastPLIAt         time.Time

	framesSent atomic.Uint64
	stateMu    sync.RWMutex
	iceState   string
	lastErr    string
	closeOnce  sync.Once
}

func (p *localScreenPublisher) setICEState(state string) {
	p.stateMu.Lock()
	p.iceState = state
	p.stateMu.Unlock()
}

func (p *localScreenPublisher) setError(errStr string) {
	p.stateMu.Lock()
	p.lastErr = errStr
	p.stateMu.Unlock()
}

func (p *localScreenPublisher) status() (iceState, errStr string) {
	p.stateMu.RLock()
	defer p.stateMu.RUnlock()
	return p.iceState, p.lastErr
}

func (p *localScreenPublisher) writeVideoFrame(frame capture.VideoFrame) {
	p.sampleMu.Lock()
	track := p.videoTrack
	pktzr := p.videoPacketizer
	if track == nil || pktzr == nil {
		p.sampleMu.Unlock()
		return
	}
	now := time.Now()
	effectiveDur := frame.Duration
	if effectiveDur <= 0 {
		effectiveDur = 33 * time.Millisecond
	}
	if !p.lastVideoSampleAt.IsZero() {
		elapsed := now.Sub(p.lastVideoSampleAt)
		if elapsed < time.Millisecond {
			elapsed = time.Millisecond
		} else if elapsed > 500*time.Millisecond {
			elapsed = 500 * time.Millisecond
		}
		effectiveDur = elapsed
	}
	p.lastVideoSampleAt = now
	samples := uint32(effectiveDur.Seconds() * 90000)
	if samples == 0 {
		samples = 90
	}
	packets := pktzr.Packetize(frame.Data, samples)
	p.sampleMu.Unlock()

	for _, pkt := range packets {
		if err := track.WriteRTP(pkt); err != nil {
			return
		}
	}
	p.framesSent.Add(1)
}

func (p *localScreenPublisher) writeAudioFrame(frame capture.AudioFrame) {
	p.sampleMu.Lock()
	track := p.audioTrack
	pktzr := p.audioPacketizer
	if track == nil || pktzr == nil {
		p.sampleMu.Unlock()
		return
	}
	dur := frame.Duration
	if dur <= 0 {
		dur = 20 * time.Millisecond
	}
	samples := uint32(dur.Seconds() * 48000)
	if samples == 0 {
		samples = 960
	}
	packets := pktzr.Packetize(frame.Data, samples)
	p.sampleMu.Unlock()

	for _, pkt := range packets {
		if err := track.WriteRTP(pkt); err != nil {
			return
		}
	}
}

func (p *localScreenPublisher) close(capturer capture.Capturer) {
	p.closeOnce.Do(func() {
		if p.cancel != nil {
			p.cancel()
		}
		if capturer != nil && capturer.IsRunning() {
			_ = capturer.Stop()
		}
		if p.pc != nil {
			_ = p.pc.Close()
		}
		if p.ws != nil {
			_ = p.ws.Close(websocket.StatusNormalClosure, "share stopped")
		}
		if p.transport != nil {
			p.transport.CloseIdleConnections()
		}
		if p.done != nil {
			close(p.done)
		}
	})
}

func (s *Server) stopLocalScreenPublisher() {
	s.localShareMu.Lock()
	pub := s.localShare
	s.localShare = nil
	s.localShareMu.Unlock()
	if pub != nil {
		pub.close(s.capturer)
	}
	if s.guardedInput != nil {
		s.guardedInput.ClearDisplayMapping()
	}
}

// handleLocalInputWS accepts verified remote HID events forwarded from THIS
// machine's own Desktop App UI over loopback (127.0.0.1) when this member has
// explicitly granted remote control of their shared screen to another member.
//
// Security invariant: Strictly loopback-only and NEVER mounted on guestMux.
// Always calls ReleaseAll on disconnect to prevent stuck keys or mouse buttons.
type localInputEnvelope struct {
	protocol.InputEvent
	ActorID   string `json:"actor_id,omitempty"`
	ActorName string `json:"actor_name,omitempty"`
	Color     string `json:"color,omitempty"`
}

func (s *Server) handleLocalInputWS(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "loopback_only", "local input bridge is restricted to the local Desktop App")
		return
	}
	if !rejectCrossOriginLoopbackRequest(w, r) {
		return
	}
	if s.injector == nil {
		writeError(w, http.StatusServiceUnavailable, "input_unavailable", "OS input injector is not initialized")
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: []string{"127.0.0.1:*", "localhost:*", "[::1]:*"},
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(wsMaxReadBytes)
	defer func() {
		_ = s.injector.ReleaseAll(context.Background())
		s.closeInjectorIfIdle()
		if s.overlay != nil {
			s.overlay.ClearCursors()
		}
		_ = conn.Close(websocket.StatusNormalClosure, "closed")
	}()

	ctx := r.Context()
	for {
		var msg localInputEnvelope
		if err := wsjson.Read(ctx, conn, &msg); err != nil {
			return
		}
		ev := msg.InputEvent
		if err := ev.Validate(); err != nil {
			continue
		}
		if s.overlay != nil && s.overlay.IsPaused() {
			continue
		}
		dualMode := s.overlay != nil && s.overlay.IsLocalMouseActive()
		if ev.Kind == protocol.InputMouseMove || (ev.Kind == protocol.InputMouseButton && (ev.X > 0 || ev.Y > 0)) {
			actorID := strings.TrimSpace(msg.ActorID)
			if actorID == "" {
				actorID = "remote"
			}
			if dualMode && s.overlay != nil {
				actorName := strings.TrimSpace(msg.ActorName)
				if actorName == "" {
					actorName = "Remote User"
				}
				cursorEv := protocol.RemoteCursorEvent{
					ActorID:   actorID,
					ActorName: actorName,
					Color:     msg.Color,
					X:         ev.X,
					Y:         ev.Y,
					Clicking:  ev.Kind == protocol.InputMouseButton && ev.Pressed,
					DualMode:  true,
					Visible:   true,
					SentAt:    time.Now().UTC(),
				}
				s.overlay.UpdateCursor(cursorEv)
				_ = wsjson.Write(ctx, conn, cursorEv)
				if ev.Kind == protocol.InputMouseMove {
					continue
				}
			} else if s.overlay != nil && s.overlay.HideCursorIfActive(actorID) {
				_ = wsjson.Write(ctx, conn, protocol.RemoteCursorEvent{
					ActorID:  actorID,
					DualMode: false,
					Visible:  false,
					SentAt:   time.Now().UTC(),
				})
			}
		}
		if s.overlay != nil && (ev.Kind == protocol.InputMouseMove || ev.Kind == protocol.InputMouseButton) {
			if ev.X > 0 || ev.Y > 0 || ev.Kind == protocol.InputMouseMove {
				s.overlay.RecordRemotePointer(ev.X, ev.Y)
			}
			if ev.Kind == protocol.InputMouseButton && s.overlay.PrepareRemoteClick(ev.X, ev.Y) {
				time.Sleep(15 * time.Millisecond)
			}
		}
		if err := s.injectLocalMemberEvent(ctx, ev); err != nil {
			if errors.Is(err, input.ErrNotImplemented) {
				continue
			}
			s.inputErrMu.Lock()
			s.lastInputErr = err.Error()
			s.inputErrMu.Unlock()
		} else {
			s.inputInjected.Add(1)
		}
	}
}

func (s *Server) injectLocalMemberEvent(ctx context.Context, ev protocol.InputEvent) error {
	if s.guardedInput != nil {
		return s.guardedInput.InjectMapped(ctx, ev)
	}
	if s.injector == nil {
		return input.ErrNotImplemented
	}
	if ev.Kind == protocol.InputReleaseAll {
		return s.injector.ReleaseAll(ctx)
	}
	return s.injector.Inject(ctx, ev)
}

// handleLocalInputRelease immediately releases all held local virtual keys and
// mouse buttons (invoked when a sharing member clicks Stop Control or Stop Share).
func (s *Server) handleLocalInputRelease(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "loopback_only", "local input release is restricted to the local Desktop App")
		return
	}
	if !rejectCrossOriginLoopbackRequest(w, r) {
		return
	}
	if s.injector != nil {
		_ = s.injector.ReleaseAll(r.Context())
		s.closeInjectorIfIdle()
	}
	if s.overlay != nil {
		s.overlay.SetRemoteControl(false, nil, false)
	}
	writeJSON(w, http.StatusOK, map[string]any{"released": true})
}

// Loopback-only local OS clipboard & native overlay endpoints for joined Desktop
// App members so bidirectional auto-clipboard sync, live desktop laser/drawings,
// floating control indicator, and named virtual remote cursors work equally in
// BOTH directions (A <-> B).

func (s *Server) handleLocalClipboardRead(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "loopback_only", "local clipboard bridge is restricted to the local Desktop App")
		return
	}
	if !rejectCrossOriginLoopbackRequest(w, r) {
		return
	}
	if s.clipboardSyncer == nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": false, "poll_safe": false})
		return
	}
	if checker, ok := s.clipboardSyncer.(clipboard.BackgroundPollChecker); ok && !checker.CanPollInBackground() {
		writeJSON(w, http.StatusOK, map[string]any{"available": false, "poll_safe": false})
		return
	}
	readCtx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
	defer cancel()
	item, err := s.clipboardSyncer.Read(readCtx)
	if err != nil || item.Sensitive {
		writeJSON(w, http.StatusOK, map[string]any{"available": true, "poll_safe": true, "sensitive": item.Sensitive, "text": "", "sha256": ""})
		return
	}
	if err := clipboard.ValidateItem(item); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": false, "poll_safe": true, "error": err.Error()})
		return
	}
	mime, _ := clipboard.NormalizeMIME(item.MIMEType)
	text := ""
	if mime == "text/plain" || mime == "text/html" {
		text = string(item.Data)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"available":      true,
		"poll_safe":      true,
		"mime_type":      mime,
		"text":           text,
		"content_base64": base64.StdEncoding.EncodeToString(item.Data),
		"byte_size":      len(item.Data),
		"sha256":         clipboard.ComputeSHA256(item.Data),
	})
}

func (s *Server) handleLocalClipboardWrite(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "loopback_only", "local clipboard bridge is restricted to the local Desktop App")
		return
	}
	if !rejectCrossOriginLoopbackRequest(w, r) {
		return
	}
	if s.clipboardSyncer == nil {
		writeJSON(w, http.StatusOK, map[string]any{"written": false, "poll_safe": false})
		return
	}
	if checker, ok := s.clipboardSyncer.(clipboard.BackgroundPollChecker); ok && !checker.CanPollInBackground() {
		writeJSON(w, http.StatusOK, map[string]any{"written": false, "poll_safe": false})
		return
	}
	var req struct {
		Text          *string `json:"text,omitempty"`
		MIMEType      string  `json:"mime_type,omitempty"`
		ContentBase64 *string `json:"content_base64,omitempty"`
	}
	if err := decodeClipboardJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if req.Text != nil && req.ContentBase64 != nil {
		writeError(w, http.StatusBadRequest, "ambiguous_clipboard", "provide text or content_base64")
		return
	}
	mime, err := clipboard.NormalizeMIME(req.MIMEType)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_mime", err.Error())
		return
	}
	writeCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	var data []byte
	if req.ContentBase64 != nil {
		data, err = decodeClipboardContent(*req.ContentBase64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_base64", err.Error())
			return
		}
	} else if req.Text != nil {
		data = []byte(*req.Text)
	}
	item := clipboard.Item{MIMEType: mime, Data: data}
	if err := clipboard.ValidateItem(item); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, clipboard.ErrPayloadTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		writeError(w, status, "invalid_clipboard", err.Error())
		return
	}
	if s.clipboardGuard != nil {
		if _, err := s.clipboardGuard.CheckAndRecord(item); err != nil && !errors.Is(err, clipboard.ErrLoopSuppressed) {
			writeError(w, http.StatusBadRequest, "invalid_clipboard", err.Error())
			return
		}
	}
	s.clipboardMu.Lock()
	err = s.clipboardSyncer.Write(writeCtx, item)
	s.clipboardMu.Unlock()
	if err != nil {
		if s.clipboardGuard != nil {
			s.clipboardGuard.Forget(item)
		}
		writeJSON(w, http.StatusOK, map[string]any{"written": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"written": true,
		"sha256":  clipboard.ComputeSHA256(data),
	})
}

func (s *Server) handleLocalOverlayStatus(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "loopback_only", "local overlay bridge is restricted to the local Desktop App")
		return
	}
	if !rejectCrossOriginLoopbackRequest(w, r) {
		return
	}
	var hud overlay.HUDState
	localActive := false
	if s.overlay != nil {
		hud = s.overlay.HUD()
		localActive = s.overlay.IsLocalMouseActive()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"hud":                hud,
		"local_mouse_active": localActive,
	})
}

func (s *Server) handleLocalOverlayHUD(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "loopback_only", "local overlay bridge is restricted to the local Desktop App")
		return
	}
	if !rejectCrossOriginLoopbackRequest(w, r) {
		return
	}
	var req overlay.HUDState
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if s.overlay != nil {
		s.overlay.SetRemoteControl(req.Active, req.Controllers, req.DirectRemote)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleLocalOverlayAnnotation(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "loopback_only", "local overlay bridge is restricted to the local Desktop App")
		return
	}
	if !rejectCrossOriginLoopbackRequest(w, r) {
		return
	}
	var ev protocol.AnnotationEvent
	if err := decodeStrictJSON(r.Body, &ev); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if err := ev.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_annotation", err.Error())
		return
	}
	if s.overlay != nil {
		s.overlay.ApplyAnnotation(ev)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleLocalOverlayCursor(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "loopback_only", "local overlay bridge is restricted to the local Desktop App")
		return
	}
	if !rejectCrossOriginLoopbackRequest(w, r) {
		return
	}
	var ev protocol.RemoteCursorEvent
	if err := decodeStrictJSON(r.Body, &ev); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if s.overlay != nil {
		s.overlay.UpdateCursor(ev)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleLocalOverlayClear(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "loopback_only", "local overlay bridge is restricted to the local Desktop App")
		return
	}
	if !rejectCrossOriginLoopbackRequest(w, r) {
		return
	}
	if s.overlay != nil {
		s.overlay.ClearAll()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) buildLocalShareStatus(ctx context.Context) localShareStatusResponse {
	inBackend, inReady, inHint := input.ProbeInjector(s.injector)
	resp := localShareStatusResponse{
		InputReady:   inReady,
		InputBackend: inBackend,
		InputHint:    inHint,
		Displays:     []protocol.DisplayInfo{},
	}
	if s.capturer != nil {
		if caps, ok := s.cachedCaptureCapabilities(ctx); ok {
			resp.CaptureReady = caps.CaptureReady
		}
		if displays, err := s.capturer.ListDisplays(ctx); err == nil {
			for _, d := range displays {
				resp.Displays = append(resp.Displays, protocol.DisplayInfo{
					ID:      d.ID,
					Name:    d.Name,
					X:       d.X,
					Y:       d.Y,
					Width:   d.Width,
					Height:  d.Height,
					Scale:   d.Scale,
					Primary: d.Primary,
				})
			}
		}
	}

	s.localShareMu.Lock()
	pub := s.localShare
	s.localShareMu.Unlock()
	if pub != nil {
		iceState, errStr := pub.status()
		resp.Active = true
		resp.RoomID = pub.roomID
		resp.ParticipantID = pub.participantID
		resp.DisplayID = pub.displayID
		resp.Codec = pub.codec
		resp.FramesSent = pub.framesSent.Load()
		resp.ICEState = iceState
		resp.Error = errStr
	}
	return resp
}

func (s *Server) handleLocalShareStatus(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "loopback_only", "local share status is restricted to the local Desktop App")
		return
	}
	if !rejectCrossOriginLoopbackRequest(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, s.buildLocalShareStatus(r.Context()))
}

func (s *Server) handleLocalShareStop(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "loopback_only", "local share stop is restricted to the local Desktop App")
		return
	}
	if !rejectCrossOriginLoopbackRequest(w, r) {
		return
	}
	s.localShareOpMu.Lock()
	defer s.localShareOpMu.Unlock()
	s.stopLocalScreenPublisher()
	if s.injector != nil {
		_ = s.injector.ReleaseAll(r.Context())
		s.closeInjectorIfIdle()
	}
	if s.overlay != nil {
		s.overlay.ClearAll()
	}
	writeJSON(w, http.StatusOK, s.buildLocalShareStatus(r.Context()))
}

func parseRemoteProxyPrefix(proxyPrefix, fallbackHost string) (scheme, targetHost, hostOnly string, err error) {
	clean := strings.TrimSpace(proxyPrefix)
	if clean == "" {
		return validateRemoteTarget("http", fallbackHost)
	}
	const prefix = "/api/remote/"
	if !strings.HasPrefix(clean, prefix) {
		return "", "", "", errors.New("proxy_prefix must start with /api/remote/")
	}
	rest := strings.TrimPrefix(clean, prefix)
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) < 2 {
		return "", "", "", errors.New("invalid proxy_prefix format")
	}
	// Strip any trailing path segments beyond host[:port].
	hostPart := strings.SplitN(parts[1], "/", 2)[0]
	return validateRemoteTarget(parts[0], hostPart)
}

// handleLocalShareStart starts native OS capture on this machine and publishes
// the encoded H.264/VP8 + Opus stream directly into a remote TailAssist room's
// HostMiniSFU under participant_id = "p_share_<participantID>".
func (s *Server) handleLocalShareStart(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackCaller(r) || !isLoopbackHostHeader(r.Host) {
		writeError(w, http.StatusForbidden, "loopback_only", "local screen publisher is restricted to the local Desktop App")
		return
	}
	if !rejectCrossOriginLoopbackRequest(w, r) {
		return
	}
	if s.capturer == nil {
		writeError(w, http.StatusServiceUnavailable, "capture_unavailable", "local capture subsystem is not initialized")
		return
	}

	var req localShareStartRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	req.RoomID = strings.TrimSpace(req.RoomID)
	req.ParticipantID = strings.TrimSpace(req.ParticipantID)
	req.Token = strings.TrimSpace(req.Token)
	if req.RoomID == "" || req.ParticipantID == "" || req.Token == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "room_id, participant_id, and token are required")
		return
	}

	scheme, targetHost, hostOnly, err := parseRemoteProxyPrefix(req.ProxyPrefix, r.Host)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_remote_target", err.Error())
		return
	}

	// Serialize share lifecycle operations so concurrent starts cannot
	// interleave capturer/PeerConnection creation and orphan resources.
	s.localShareOpMu.Lock()
	defer s.localShareOpMu.Unlock()

	// Stop any previous local share cleanly before starting a new one.
	s.stopLocalScreenPublisher()

	displayID := strings.TrimSpace(req.DisplayID)
	if displayID == "" {
		displayID = "display-0"
	}
	fps := req.TargetFPS
	if fps <= 0 {
		fps = 30
	}
	audioEnabled := true
	if req.AudioEnabled != nil {
		audioEnabled = *req.AudioEnabled
	}

	baseTransport, useTsnet := s.remoteProxyTransport(context.Background(), targetHost, hostOnly)
	var rt http.RoundTripper = baseTransport
	if useTsnet && scheme == "https" {
		rt = &tsnetFallbackRoundTripper{
			server:   s,
			hostOnly: hostOnly,
			base:     baseTransport,
		}
	}
	httpClient := &http.Client{Transport: rt, Timeout: 12 * time.Second}

	// Fetch the remote room's ICE servers (STUN/TURN) so NAT traversal matches the room.
	iceServers := s.fetchRemoteICEServers(r.Context(), httpClient, scheme, targetHost, req.RoomID, req.Token)

	// Start native OS capture first and sniff the first video frame's codec
	// (e.g. "h264" from macOS ScreenCaptureKit VideoToolbox, "vp8" from Linux/Windows ffmpeg)
	// so the WebRTC SDP offer negotiates the exact codec on frame 0.
	pubCtx, pubCancel := context.WithCancel(context.Background())
	pub := &localScreenPublisher{
		roomID:        req.RoomID,
		participantID: req.ParticipantID,
		displayID:     displayID,
		ctx:           pubCtx,
		cancel:        pubCancel,
		done:          make(chan struct{}),
		httpClient:    httpClient,
		transport:     baseTransport,
		iceState:      "connecting",
	}

	firstCodecCh := make(chan string, 1)
	var (
		codecOnce   sync.Once
		preFramesMu sync.Mutex
		preFrames   []capture.VideoFrame
		readyForRTP atomic.Bool
	)

	caps := s.capturer.Capabilities(r.Context())
	allowTest := caps.DisplayServer == "headless"

	capErr := s.capturer.Start(context.Background(), capture.CaptureOptions{
		DisplayID:        displayID,
		TargetFPS:        fps,
		Codec:            "auto",
		BitrateKbps:      req.BitrateKbps,
		AllowTestPattern: allowTest,
		Audio: capture.AudioCaptureConfig{
			Enabled:          audioEnabled,
			ExcludeSelfAudio: true,
		},
		OnVideoFrame: func(frame capture.VideoFrame) {
			codec := frame.Codec
			if codec == "" {
				codec = "vp8"
			}
			codecOnce.Do(func() {
				firstCodecCh <- codec
			})
			if !readyForRTP.Load() {
				preFramesMu.Lock()
				if len(preFrames) < 4 {
					cp := append([]byte(nil), frame.Data...)
					preFrames = append(preFrames, capture.VideoFrame{
						Codec:    codec,
						Data:     cp,
						Duration: frame.Duration,
					})
				}
				preFramesMu.Unlock()
				return
			}
			pub.writeVideoFrame(frame)
		},
		OnAudioFrame: func(frame capture.AudioFrame) {
			if readyForRTP.Load() {
				pub.writeAudioFrame(frame)
			}
		},
	})
	if capErr != nil {
		pub.close(s.capturer)
		writeError(w, http.StatusBadRequest, "capture_start_failed", capErr.Error())
		return
	}

	// Wait briefly for the first captured video frame to determine exact codec.
	detectedCodec := "vp8"
	select {
	case detectedCodec = <-firstCodecCh:
	case <-time.After(1500 * time.Millisecond):
	case <-r.Context().Done():
		pub.close(s.capturer)
		writeError(w, http.StatusRequestTimeout, "capture_timeout", "timed out starting screen capture")
		return
	}
	pub.codec = detectedCodec

	// Create Pion WebRTC PeerConnection using TailAssist's full MediaEngine
	// (H.264 High/Baseline Level 5.2, H.265/HEVC, VP8, Opus) so native member
	// screen-share matches host capture codecs across Linux, macOS, and Windows.
	pionAPI, err := rtc.NewPionAPI(false)
	if err != nil {
		pub.close(s.capturer)
		writeError(w, http.StatusInternalServerError, "rtc_init_failed", err.Error())
		return
	}
	pc, err := pionAPI.NewPeerConnection(webrtc.Configuration{ICEServers: iceServers})
	if err != nil {
		pub.close(s.capturer)
		writeError(w, http.StatusInternalServerError, "rtc_init_failed", err.Error())
		return
	}
	pub.pc = pc

	streamID := "screen-" + req.ParticipantID
	videoTrack, videoPktzr, err := rtc.NewScreenTrackForCodec(detectedCodec, "screen-video", streamID)
	if err != nil {
		pub.close(s.capturer)
		writeError(w, http.StatusInternalServerError, "track_init_failed", err.Error())
		return
	}
	videoSender, err := pc.AddTrack(videoTrack)
	if err != nil {
		pub.close(s.capturer)
		writeError(w, http.StatusInternalServerError, "track_add_failed", err.Error())
		return
	}

	audioTrack, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus},
		"screen-audio",
		streamID,
	)
	if err != nil {
		pub.close(s.capturer)
		writeError(w, http.StatusInternalServerError, "audio_track_failed", err.Error())
		return
	}
	audioSender, err := pc.AddTrack(audioTrack)
	if err != nil {
		pub.close(s.capturer)
		writeError(w, http.StatusInternalServerError, "audio_track_add_failed", err.Error())
		return
	}

	pub.sampleMu.Lock()
	pub.videoTrack = videoTrack
	pub.videoPacketizer = videoPktzr
	pub.audioTrack = audioTrack
	pub.audioPacketizer = rtp.NewPacketizer(1200, 111, 0, &codecs.OpusPayloader{}, rtp.NewRandomSequencer(), 48000)
	pub.sampleMu.Unlock()

	requestLocalKeyframe := func() {
		kr, ok := s.capturer.(capture.KeyframeRequester)
		if !ok {
			return
		}
		pub.sampleMu.Lock()
		if time.Since(pub.lastPLIAt) < 350*time.Millisecond {
			pub.sampleMu.Unlock()
			return
		}
		pub.lastPLIAt = time.Now()
		pub.sampleMu.Unlock()
		_ = kr.RequestKeyframe()
	}

	// Drain RTCP on video sender and trigger immediate hardware IDR keyframes on PLI.
	go func() {
		for {
			pkts, _, rErr := videoSender.ReadRTCP()
			if rErr != nil {
				return
			}
			for _, pkt := range pkts {
				switch pkt.(type) {
				case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
					go requestLocalKeyframe()
				}
			}
		}
	}()
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, _, rErr := audioSender.Read(buf); rErr != nil {
				return
			}
		}
	}()

	// Dial the remote room's signaling WebSocket as p_share_<participantID>.
	pubPeerID := rtc.PeerScreenPublisherPrefix + req.ParticipantID
	wsConn, dialErr := s.dialRemoteShareWS(r.Context(), httpClient, scheme, targetHost, hostOnly, useTsnet, req.RoomID, pubPeerID, req.Token, req.SessionToken)
	if dialErr != nil {
		pub.close(s.capturer)
		writeError(w, http.StatusBadGateway, "remote_ws_failed", fmt.Sprintf("unable to connect screen publisher to room: %v", dialErr))
		return
	}
	pub.ws = wsConn

	var wsWriteMu sync.Mutex
	sendEnvelope := func(env protocol.SignalEnvelope) error {
		wsWriteMu.Lock()
		defer wsWriteMu.Unlock()
		wCtx, cancel := context.WithTimeout(pubCtx, 5*time.Second)
		defer cancel()
		return wsjson.Write(wCtx, wsConn, env)
	}

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		raw, mErr := json.Marshal(c.ToJSON())
		if mErr != nil {
			return
		}
		_ = sendEnvelope(protocol.SignalEnvelope{
			Version:  protocol.Version,
			Type:     protocol.SignalICECandidate,
			RoomID:   req.RoomID,
			SenderID: pubPeerID,
			TargetID: hostParticipantID,
			SentAt:   time.Now().UTC(),
			Payload:  raw,
		})
	})

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		pub.setICEState(state.String())
		if state == webrtc.PeerConnectionStateConnected {
			go requestLocalKeyframe()
			go func() {
				time.Sleep(450 * time.Millisecond)
				requestLocalKeyframe()
			}()
		} else if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
			pub.setError("screen share connection " + state.String())
		}
	})

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		pub.close(s.capturer)
		writeError(w, http.StatusInternalServerError, "offer_failed", err.Error())
		return
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		pub.close(s.capturer)
		writeError(w, http.StatusInternalServerError, "local_desc_failed", err.Error())
		return
	}
	offerPayload, _ := json.Marshal(sdpPayload{SDP: offer.SDP})
	if err := sendEnvelope(protocol.SignalEnvelope{
		Version:  protocol.Version,
		Type:     protocol.SignalSDPOffer,
		RoomID:   req.RoomID,
		SenderID: pubPeerID,
		TargetID: hostParticipantID,
		SentAt:   time.Now().UTC(),
		Payload:  offerPayload,
	}); err != nil {
		pub.close(s.capturer)
		writeError(w, http.StatusBadGateway, "offer_send_failed", err.Error())
		return
	}

	// Register active publisher and flush buffered initial frames + enable live RTP writing.
	s.localShareMu.Lock()
	s.localShare = pub
	s.localShareMu.Unlock()

	s.updateInputDisplayMapping(context.Background(), displayID)

	preFramesMu.Lock()
	buffered := preFrames
	preFrames = nil
	preFramesMu.Unlock()
	for _, f := range buffered {
		pub.writeVideoFrame(f)
	}
	readyForRTP.Store(true)

	// Background signaling reader for sdp_answer and remote ICE candidates.
	go func() {
		defer func() {
			s.localShareMu.Lock()
			if s.localShare == pub {
				s.localShare = nil
			}
			s.localShareMu.Unlock()
			pub.close(s.capturer)
		}()

		var (
			remoteDescSet bool
			pendingICE    []webrtc.ICECandidateInit
		)
		for {
			var env protocol.SignalEnvelope
			if err := wsjson.Read(pubCtx, wsConn, &env); err != nil {
				return
			}
			switch env.Type {
			case protocol.SignalSDPAnswer:
				var ans sdpPayload
				if json.Unmarshal(env.Payload, &ans) == nil && strings.TrimSpace(ans.SDP) != "" {
					if err := pc.SetRemoteDescription(webrtc.SessionDescription{
						Type: webrtc.SDPTypeAnswer,
						SDP:  ans.SDP,
					}); err != nil {
						pub.setError(err.Error())
						return
					}
					remoteDescSet = true
					for _, cand := range pendingICE {
						_ = pc.AddICECandidate(cand)
					}
					pendingICE = nil
				}
			case protocol.SignalICECandidate:
				var cand webrtc.ICECandidateInit
				if json.Unmarshal(env.Payload, &cand) == nil && cand.Candidate != "" {
					if !remoteDescSet {
						pendingICE = append(pendingICE, cand)
					} else {
						_ = pc.AddICECandidate(cand)
					}
				}
			case protocol.SignalError:
				var ep protocol.ErrorResponse
				if json.Unmarshal(env.Payload, &ep) == nil && ep.Error != "" {
					pub.setError(ep.Error)
				}
			}
		}
	}()

	writeJSON(w, http.StatusOK, s.buildLocalShareStatus(r.Context()))
}

func (s *Server) fetchRemoteICEServers(ctx context.Context, client *http.Client, scheme, targetHost, roomID, token string) []webrtc.ICEServer {
	defaultServers := []webrtc.ICEServer{{URLs: []string{"stun:stun.l.google.com:19302"}}}
	q := url.Values{}
	q.Set("room", roomID)
	q.Set("token", token)
	iceURL := fmt.Sprintf("%s://%s/api/ice?%s", scheme, targetHost, q.Encode())

	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, iceURL, nil)
	if err != nil {
		return defaultServers
	}
	resp, err := client.Do(req)
	if err != nil {
		return defaultServers
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return defaultServers
	}
	var body protocol.ICEServersResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return defaultServers
	}
	servers := make([]webrtc.ICEServer, 0, len(body.ICEServers))
	for _, srv := range body.ICEServers {
		if len(srv.URLs) == 0 {
			continue
		}
		entry := webrtc.ICEServer{URLs: srv.URLs}
		if srv.Username != "" {
			entry.Username = srv.Username
		}
		if srv.Credential != "" {
			entry.Credential = srv.Credential
			entry.CredentialType = webrtc.ICECredentialTypePassword
		}
		servers = append(servers, entry)
	}
	return servers
}

func (s *Server) dialRemoteShareWS(
	ctx context.Context,
	client *http.Client,
	scheme, targetHost, hostOnly string,
	useTsnet bool,
	roomID, pubPeerID, token, sessionToken string,
) (*websocket.Conn, error) {
	dialOne := func(sScheme, host string) (*websocket.Conn, error) {
		wsScheme := "ws"
		if sScheme == "https" {
			wsScheme = "wss"
		}
		q := url.Values{}
		q.Set("participant_id", pubPeerID)
		if sessionToken != "" {
			q.Set("session_token", sessionToken)
		}
		q.Set("token", token)
		wsURL := fmt.Sprintf("%s://%s/api/rooms/%s/ws?%s", wsScheme, host, url.PathEscape(roomID), q.Encode())

		dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
			HTTPClient: client,
			HTTPHeader: http.Header{
				"Origin": {fmt.Sprintf("%s://%s", sScheme, host)},
			},
		})
		return conn, err
	}

	if useTsnet && scheme == "https" && canFallbackPortToPlain(targetHost) && s.shouldUseTsnetPlainFallback(hostOnly) {
		return dialOne("http", stripPort443(targetHost))
	}
	conn, err := dialOne(scheme, targetHost)
	if err == nil {
		return conn, nil
	}
	if useTsnet && scheme == "https" && canFallbackPortToPlain(targetHost) {
		if fallbackConn, fbErr := dialOne("http", stripPort443(targetHost)); fbErr == nil {
			s.markTsnetPlainFallback(hostOnly, 30*time.Second)
			return fallbackConn, nil
		}
	}
	return nil, err
}

func stripPort443(host string) string {
	if h, port, err := net.SplitHostPort(host); err == nil && port == "443" {
		return formatHostWithoutPort(h)
	}
	return host
}
