package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailassist/internal/capture"
	"github.com/itsarvinddev/tailassist/internal/input"
	"github.com/itsarvinddev/tailassist/internal/overlay"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"github.com/itsarvinddev/tailassist/internal/rtc"
)

func (s *Server) handleCaptureStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.buildCaptureStatus(r.Context()))
}

func (s *Server) handleCaptureStart(w http.ResponseWriter, r *http.Request) {
	if s.capturer == nil {
		writeError(w, http.StatusServiceUnavailable, "capture_unavailable", "capture subsystem is not initialized")
		return
	}
	var req protocol.StartCaptureRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	displayID := req.DisplayID
	if displayID == "" {
		displayID = "display-0"
	}
	fps := req.TargetFPS
	if fps <= 0 {
		fps = 30
	}
	excludeSelf := true
	if req.ExcludeSelfAudio != nil {
		excludeSelf = *req.ExcludeSelfAudio
	}

	caps := s.capturer.Capabilities(r.Context())
	allowTest := req.AllowTestPattern || caps.DisplayServer == "headless"

	if err := s.startCapture(req, allowTest); err != nil {
		writeError(w, http.StatusBadRequest, "capture_start_failed", err.Error())
		return
	}

	s.recordAudit(r.Context(), "", "p_host", "capture.started", map[string]any{
		"display_id":         displayID,
		"target_fps":         fps,
		"exclude_self_audio": excludeSelf,
	})

	_, inReady, _ := input.ProbeInjector(s.injector)
	for _, rm := range s.manager.ListRooms() {
		s.setRoomScreenShare(r.Context(), rm.ID, hostParticipantID, true, inReady)
	}

	writeJSON(w, http.StatusOK, s.buildCaptureStatus(r.Context()))
}

func (s *Server) handleCaptureStop(w http.ResponseWriter, r *http.Request) {
	if s.capturer != nil && s.capturer.IsRunning() {
		_ = s.capturer.Stop()
		s.recordAudit(r.Context(), "", "p_host", "capture.stopped", nil)
	}
	if s.guardedInput != nil {
		s.guardedInput.ClearDisplayMapping()
	}
	if s.overlay != nil {
		s.overlay.ApplyAnnotation(protocol.AnnotationEvent{Kind: protocol.AnnotationClear})
		s.overlay.ClearCursors()
	}
	for _, rm := range s.manager.ListRooms() {
		s.setRoomScreenShare(r.Context(), rm.ID, hostParticipantID, false, false)
	}
	writeJSON(w, http.StatusOK, s.buildCaptureStatus(r.Context()))
}

func (s *Server) buildCaptureStatus(ctx context.Context) protocol.CaptureStatusResponse {
	if s.capturer == nil {
		return protocol.CaptureStatusResponse{
			Backend:          "disabled",
			DisplayServer:    "none",
			HardwareEncoders: []string{},
			Displays:         []protocol.DisplayInfo{},
		}
	}
	caps := s.capturer.Capabilities(ctx)
	displays, _ := s.capturer.ListDisplays(ctx)
	protoDisplays := make([]protocol.DisplayInfo, 0, len(displays))
	for _, d := range displays {
		protoDisplays = append(protoDisplays, protocol.DisplayInfo{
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
	plan := s.capturer.BuildAudioExclusion(ctx, capture.AudioCaptureConfig{
		Enabled:          true,
		ExcludeSelfAudio: true,
	})
	s.captureMu.RLock()
	activeDisp := s.activeDisplay
	activeCodec := s.activeCodec
	activeHDR := s.activeHDR
	s.captureMu.RUnlock()
	if activeDisp == "" && len(protoDisplays) > 0 {
		activeDisp = protoDisplays[0].ID
	}

	return protocol.CaptureStatusResponse{
		Backend:            caps.Backend,
		DisplayServer:      caps.DisplayServer,
		HardwareEncoders:   caps.HardwareEncoders,
		AudioBackend:       caps.AudioBackend,
		AudioReady:         caps.AudioReady,
		AudioExclusionMode: caps.AudioExclusionMode,
		ExcludedPID:        caps.ExcludedPID,
		CaptureReady:       caps.CaptureReady,
		Streaming:          s.capturer.IsRunning(),
		ActiveDisplayID:    activeDisp,
		ActiveCodec:        activeCodec,
		ActiveHDR:          activeHDR,
		HEVCSupported:      caps.HEVCSupported,
		HDRSupported:       caps.HDRSupported,
		FramesSent:         s.captureFrames.Load(),
		PermissionsHint:    caps.PermissionsHint,
		Displays:           protoDisplays,
		AudioExclusion: protocol.AudioExclusionPlan{
			Mode:            plan.Mode,
			ExcludedPIDs:    plan.ExcludedPIDs,
			ExcludedNodeIDs: plan.ExcludedNodeIDs,
			ExcludedBundles: plan.ExcludedBundles,
		},
	}
}

func (s *Server) desiredNativeResolution() bool {
	s.captureMu.RLock()
	pref := s.streamNativeRes
	s.captureMu.RUnlock()
	if pref == nil {
		return true
	}
	return *pref
}

func (s *Server) currentStreamPrefsMessage(ctx context.Context) protocol.ControlMessage {
	var hostHEVC, hostHDR bool
	if s.capturer != nil {
		caps := s.capturer.Capabilities(ctx)
		hostHEVC = caps.HEVCSupported
		hostHDR = caps.HDRSupported
	}
	s.captureMu.RLock()
	activeCodec := s.activeCodec
	activeHDR := s.activeHDR
	nativeRes := true
	if s.streamNativeRes != nil {
		nativeRes = *s.streamNativeRes
	}
	prefCodec := s.streamPrefCodec
	if prefCodec == "" {
		prefCodec = "auto"
	}
	wantHDR := s.streamWantHDR
	s.captureMu.RUnlock()
	return protocol.ControlMessage{
		Kind: "stream_prefs",
		StreamPrefs: &protocol.StreamPreferences{
			NativeResolution: &nativeRes,
			PreferredCodec:   prefCodec,
			HDR:              &wantHDR,
			ActiveCodec:      activeCodec,
			ActiveHDR:        &activeHDR,
			HostSupportsHEVC: &hostHEVC,
			HostSupportsHDR:  &hostHDR,
		},
		SentAt: time.Now().UTC(),
	}
}

// reconcileStreamPreferences evaluates host hardware capabilities, connected
// viewer SDP capabilities, and viewer stream quality preferences (Native 4K,
// Auto/HEVC/H.264 High, 10-bit HDR) and upgrades or safely falls back the live
// capture encoder without ever leaving an incompatible browser with a black screen.
func (s *Server) reconcileStreamPreferences() {
	if s.capturer == nil || s.rtc == nil {
		return
	}
	s.streamReconcileMu.Lock()
	defer s.streamReconcileMu.Unlock()

	if !s.capturer.IsRunning() {
		return
	}
	ctx := context.Background()
	caps := s.capturer.Capabilities(ctx)
	commonCaps, hasViewers := s.rtc.CommonViewerCodecCaps()

	s.captureMu.RLock()
	req := s.captureReq
	allowTest := s.captureAllowTest
	curCodec := s.activeCodec
	curHDR := s.activeHDR
	nativeRes := true
	if s.streamNativeRes != nil {
		nativeRes = *s.streamNativeRes
	}
	prefCodec := strings.ToLower(strings.TrimSpace(s.streamPrefCodec))
	wantHDR := s.streamWantHDR
	s.captureMu.RUnlock()

	if allowTest || (req.DisplayID == "" && req.TargetFPS == 0 && req.BitrateKbps == 0) {
		return
	}

	targetMaxW, targetMaxH := req.MaxWidth, req.MaxHeight
	if targetMaxW <= 0 || targetMaxH <= 0 {
		targetMaxW, targetMaxH = 3840, 2160
	}
	if !nativeRes && (targetMaxW > 1920 || targetMaxH > 1080) {
		targetMaxW, targetMaxH = 1920, 1080
	} else if nativeRes && targetMaxW == 1920 && targetMaxH == 1080 && req.TargetFPS >= 60 {
		targetMaxW, targetMaxH = 3840, 2160
	}

	targetCodec := "h264"
	targetHDR := false
	switch {
	case wantHDR && prefCodec != "h264" && caps.HDRSupported && hasViewers && commonCaps.H265Main10:
		targetCodec = "h265_hdr"
		targetHDR = true
	case (prefCodec == "" || prefCodec == "auto" || prefCodec == "h265") && caps.HEVCSupported && hasViewers && commonCaps.H265:
		targetCodec = "h265"
	case hasViewers && !commonCaps.H264 && commonCaps.VP8:
		targetCodec = "vp8"
	default:
		targetCodec = "h264"
	}

	codecChanged := targetCodec != curCodec || targetHDR != curHDR
	resChanged := targetMaxW != req.MaxWidth || targetMaxH != req.MaxHeight

	if !codecChanged && resChanged {
		if rt, ok := s.capturer.(capture.ResolutionTuner); ok {
			fps := req.TargetFPS
			if fps <= 0 {
				fps = 60
			}
			br := req.BitrateKbps
			if br <= 0 {
				br = 20000
			}
			if err := rt.TuneWithResolution(fps, br, targetMaxW, targetMaxH); err == nil {
				s.captureMu.Lock()
				s.captureReq.MaxWidth = targetMaxW
				s.captureReq.MaxHeight = targetMaxH
				s.captureMu.Unlock()
				resChanged = false
			}
		}
	}

	if codecChanged || resChanged {
		nextReq := req
		nextReq.Codec = targetCodec
		nextReq.HDR = targetHDR
		nextReq.MaxWidth = targetMaxW
		nextReq.MaxHeight = targetMaxH
		if err := s.startCapture(nextReq, allowTest); err != nil && targetCodec != "h264" {
			// Hardware HEVC/HDR failed to initialize on this GPU; fall back seamlessly to H.264 High.
			nextReq.Codec = "h264"
			nextReq.HDR = false
			_ = s.startCapture(nextReq, allowTest)
		}
	}

	msg := s.currentStreamPrefsMessage(ctx)
	if raw, err := json.Marshal(msg); err == nil {
		s.rtc.BroadcastAll(ctx, rtc.ChannelControl, raw)
	}
}

// startCapture (re)starts native capture with the given request. It is shared by
// POST /api/capture/start and the adaptive ladder, which restarts the encoder
// when the selected rung changes.
func (s *Server) startCapture(req protocol.StartCaptureRequest, allowTest bool) error {
	if s.capturer == nil {
		return errors.New("capture subsystem is not initialized")
	}

	displayID := req.DisplayID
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
	excludeSelf := true
	if req.ExcludeSelfAudio != nil {
		excludeSelf = *req.ExcludeSelfAudio
	}

	// Stop existing stream first if switching displays/settings.
	if s.capturer.IsRunning() {
		_ = s.capturer.Stop()
	}

	showCursor := s.desiredHostShowCursor()
	maxW, maxH := req.MaxWidth, req.MaxHeight
	if maxW <= 0 || maxH <= 0 {
		if s.desiredNativeResolution() {
			maxW, maxH = 3840, 2160
		} else {
			maxW, maxH = 1920, 1080
		}
	}
	req.MaxWidth = maxW
	req.MaxHeight = maxH
	err := s.capturer.Start(context.Background(), capture.CaptureOptions{
		DisplayID:        displayID,
		TargetFPS:        fps,
		MaxWidth:         maxW,
		MaxHeight:        maxH,
		Codec:            req.Codec,
		HDR:              req.HDR,
		BitrateKbps:      req.BitrateKbps,
		AllowTestPattern: allowTest,
		ResetPortalToken: req.ResetPortalToken,
		ShowCursor:       &showCursor,
		Audio: capture.AudioCaptureConfig{
			Enabled:          audioEnabled,
			ExcludeSelfAudio: excludeSelf,
		},
		OnVideoFrame: func(frame capture.VideoFrame) {
			s.captureFrames.Add(1)
			frameCodec := frame.Codec
			if frameCodec == "" {
				frameCodec = "vp8"
			}
			s.captureMu.Lock()
			codecChanged := s.activeCodec != frameCodec
			if codecChanged {
				s.activeCodec = frameCodec
				s.activeHDR = frameCodec == "h265_hdr"
			}
			s.captureMu.Unlock()
			if s.rtc != nil {
				if codecChanged {
					s.rtc.SetPreferredVideoCodec(frameCodec)
				}
				s.rtc.BroadcastVideoFrame(frameCodec, frame.Data, frame.Duration)
			}
		},
		OnAudioFrame: func(frame capture.AudioFrame) {
			if s.rtc != nil {
				s.rtc.BroadcastAudioSample(frame.Data, frame.Duration)
			}
		},
	})
	if err != nil {
		return err
	}

	// Clear one-shot ResetPortalToken on saved req so adaptive FPS/bitrate
	// restarts reuse the newly approved Wayland ScreenCast restore token silently.
	savedReq := req
	savedReq.ResetPortalToken = false
	s.captureMu.Lock()
	s.activeDisplay = displayID
	if req.Codec == "h265_hdr" || req.Codec == "h265" || req.Codec == "h264" || req.Codec == "vp8" {
		s.activeCodec = req.Codec
		s.activeHDR = req.Codec == "h265_hdr" || req.HDR
	}
	s.captureReq = savedReq
	s.captureAllowTest = allowTest
	s.captureMu.Unlock()
	if s.rtc != nil {
		// Ensure native OS capture frames are never blocked by a stale browser publisher.
		s.rtc.ClearScreenPublisher()
		if req.Codec == "h265_hdr" || req.Codec == "h265" || req.Codec == "h264" || req.Codec == "vp8" {
			s.rtc.SetPreferredVideoCodec(req.Codec)
		}
	}
	s.updateInputDisplayMapping(context.Background(), displayID)
	return nil
}

// updateInputDisplayMapping computes the host's virtual desktop bounding box
// and locks remote pointer injection onto the actively captured display so
// clicks on secondary monitors land at exact pixel coordinates.
func (s *Server) updateInputDisplayMapping(ctx context.Context, displayID string) {
	if s.guardedInput == nil || s.capturer == nil {
		return
	}
	displays, err := s.capturer.ListDisplays(ctx)
	if err != nil || len(displays) == 0 {
		s.guardedInput.ClearDisplayMapping()
		return
	}
	target, ok := capture.FindDisplayByID(displays, displayID)
	if !ok {
		target = displays[0]
	}
	if s.overlay != nil && target.Width > 0 && target.Height > 0 {
		s.overlay.SetDisplayBounds(overlay.DisplayRect{
			X:      target.X,
			Y:      target.Y,
			Width:  target.Width,
			Height: target.Height,
		})
	}
	if len(displays) <= 1 {
		s.guardedInput.ClearDisplayMapping()
		return
	}
	minX, minY := displays[0].X, displays[0].Y
	maxX, maxY := displays[0].X+displays[0].Width, displays[0].Y+displays[0].Height
	for _, d := range displays[1:] {
		if d.X < minX {
			minX = d.X
		}
		if d.Y < minY {
			minY = d.Y
		}
		if right := d.X + d.Width; right > maxX {
			maxX = right
		}
		if bottom := d.Y + d.Height; bottom > maxY {
			maxY = bottom
		}
	}
	s.guardedInput.SetDisplayMapping(input.DisplayMapping{
		VirtualX: minX,
		VirtualY: minY,
		VirtualW: maxX - minX,
		VirtualH: maxY - minY,
		TargetX:  target.X,
		TargetY:  target.Y,
		TargetW:  target.Width,
		TargetH:  target.Height,
	})
}
