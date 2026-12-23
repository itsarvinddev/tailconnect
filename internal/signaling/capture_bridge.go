package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/overlay"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/rtc"
)

type localShareOp struct {
	s *Server
}

func (s *Server) withLocalShareOp(fn func(op *localShareOp)) {
	s.localShareOpMu.Lock()
	defer s.localShareOpMu.Unlock()
	fn(&localShareOp{s: s})
}

func isCoreGraphicsDisplayID(displayID string) bool {
	return strings.HasPrefix(displayID, "cg-")
}

func replayableCaptureRequest(req protocol.StartCaptureRequest) protocol.StartCaptureRequest {
	req.ResetPortalToken = false
	return req
}

func (s *Server) hostCaptureRoom() string {
	s.captureMu.RLock()
	defer s.captureMu.RUnlock()
	return s.captureReq.RoomID
}

func (s *Server) hostCaptureFor(roomID string) bool {
	if s.localShareCount.Load() > 0 || !capture.HasSession(s.capturer) {
		return false
	}
	owner := s.hostCaptureRoom()
	return owner == "" || owner == roomID
}

func (s *Server) captureBusy(roomID string) bool {
	return s.localShareCount.Load() > 0 || (capture.HasSession(s.capturer) && s.hostCaptureRoom() != roomID)
}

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

	var statusCode int
	var errCode, errMsg string
	s.withLocalShareOp(func(op *localShareOp) {
		if req.RoomID != "" {
			room, err := s.manager.GetRoom(req.RoomID)
			if err != nil || room.Closed {
				statusCode, errCode, errMsg = 409, "room_closed", "this meeting has ended"
				return
			}
		}
		if s.captureBusy(req.RoomID) {
			statusCode, errCode, errMsg = 409, "different_share", "the display is already shared in another window"
			return
		}
		if err := op.startCapture(req, allowTest); err != nil {
			statusCode, errCode, errMsg = http.StatusBadRequest, "capture_start_failed", err.Error()
		}
	})
	if statusCode != 0 {
		writeError(w, statusCode, errCode, errMsg)
		return
	}

	s.captureMu.RLock()
	displayID := s.activeDisplay
	s.captureMu.RUnlock()
	s.recordAudit(r.Context(), "", "p_host", "capture.started", map[string]any{
		"display_id":         displayID,
		"target_fps":         fps,
		"exclude_self_audio": excludeSelf,
	})

	_, inReady, _ := input.ProbeInjector(s.injector)
	for _, rm := range s.manager.ListRooms() {
		if req.RoomID == "" || req.RoomID == rm.ID {
			s.setRoomScreenShare(r.Context(), rm.ID, hostParticipantID, true, inReady)
		}
	}

	writeJSON(w, http.StatusOK, s.buildCaptureStatus(r.Context()))
}

func (s *Server) handleCaptureStop(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RoomID string `json:"room_id"`
	}
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, 400, "invalid_json", err.Error())
		return
	}
	s.localShareOpMu.Lock()
	defer s.localShareOpMu.Unlock()
	if s.localShareCount.Load() > 0 || (req.RoomID != "" && req.RoomID != s.hostCaptureRoom()) {
		writeError(w, 409, "different_share", "another window owns this display")
		return
	}
	owner := s.hostCaptureRoom()
	if capture.HasSession(s.capturer) {
		_ = s.capturer.Stop()
		s.recordAudit(r.Context(), "", "p_host", "capture.stopped", nil)
	}
	s.clearHostShareForRoom(r.Context(), owner)
	writeJSON(w, http.StatusOK, s.buildCaptureStatus(r.Context()))
}

func (s *Server) stopAbandonedHostCapture(roomID string) {
	if roomID == "" || roomID != s.hostCaptureRoom() {
		return
	}
	s.localShareOpMu.Lock()
	defer s.localShareOpMu.Unlock()
	if roomID != s.hostCaptureRoom() || !s.hostCaptureFor(roomID) || s.hub.HasParticipant(roomID, rtc.HostMeetPeerID) {
		return
	}
	room, err := s.manager.GetRoom(roomID)
	if err != nil || room.Closed || room.DirectRemote {
		return
	}
	_ = s.capturer.Stop()
	s.clearHostShareForRoom(context.Background(), roomID)
}

func (s *Server) clearHostShare(ctx context.Context) {
	s.clearHostShareForRoom(ctx, "")
}

func (s *Server) clearHostShareForRoom(ctx context.Context, owner string) {
	if s.guardedInput != nil {
		s.guardedInput.ClearDisplayMapping()
	}
	if s.overlay != nil {
		s.overlay.ApplyAnnotation(protocol.AnnotationEvent{Kind: protocol.AnnotationClear})
		s.overlay.ClearCursors()
	}
	if s.manager != nil {
		for _, rm := range s.manager.ListRooms() {
			if owner == "" || rm.ID == owner {
				s.setRoomScreenShare(ctx, rm.ID, hostParticipantID, false, false)
			}
		}
	}
}

func (s *Server) endFailedHostCapture(run uint64, roomID, reason string) {
	s.withLocalShareOp(func(_ *localShareOp) {
		s.captureMu.RLock()
		current := s.captureRun == run
		s.captureMu.RUnlock()
		if !current || s.localShareCount.Load() > 0 {
			return
		}
		_ = s.capturer.Stop()
		s.clearHostShareForRoom(context.Background(), roomID)
		payload, _ := json.Marshal(protocol.ErrorResponse{Error: reason, Code: "capture_failed"})
		for _, room := range s.manager.ListRooms() {
			if roomID == "" || room.ID == roomID {
				s.hub.BroadcastRoom(room.ID, "", protocol.SignalEnvelope{
					Version: protocol.Version, Type: protocol.SignalError, RoomID: room.ID,
					SenderID: hostParticipantID, SentAt: time.Now().UTC(), Payload: payload,
				})
			}
		}
	})
}

func (s *Server) buildCaptureStatus(ctx context.Context) protocol.CaptureStatusResponse {
	if s.capturer == nil {
		return protocol.CaptureStatusResponse{
			Backend:          "disabled",
			DisplayServer:    "none",
			HardwareEncoders: []string{},
			CursorShape:      s.currentCursorShapeName(),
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
	owner := s.captureReq.RoomID
	fps, kbps := s.captureReq.TargetFPS, s.captureReq.BitrateKbps
	activeDisp := s.activeDisplay
	activeCodec := s.activeCodec
	activeHDR := s.activeHDR
	s.captureMu.RUnlock()
	if activeDisp == "" && len(protoDisplays) > 0 {
		if caps.MacDisplayState == "" || protoDisplays[0].Primary {
			activeDisp = protoDisplays[0].ID
		}
	}

	host := s.localShareCount.Load() == 0
	streaming := host && s.capturer.IsRunning()
	if !host || !capture.HasSession(s.capturer) {
		owner = ""
		fps, kbps = 0, 0
	}
	return protocol.CaptureStatusResponse{
		TargetFPS: fps, BitrateKbps: kbps,
		RoomID:             owner,
		Backend:            caps.Backend,
		DisplayServer:      caps.DisplayServer,
		HardwareEncoders:   caps.HardwareEncoders,
		AudioBackend:       caps.AudioBackend,
		AudioReady:         caps.AudioReady,
		AudioExclusionMode: caps.AudioExclusionMode,
		ExcludedPID:        caps.ExcludedPID,
		CaptureReady:       caps.CaptureReady,
		Streaming:          streaming,
		Recovering:         host && !streaming && capture.HasSession(s.capturer),
		ActiveDisplayID:    activeDisp,
		ActiveCodec:        activeCodec,
		ActiveHDR:          activeHDR,
		HEVCSupported:      caps.HEVCSupported,
		HDRSupported:       caps.HDRSupported,
		AV1Supported:       caps.AV1Supported,
		Chroma444Supported: caps.Chroma444Supported,
		FramesSent:         s.captureFrames.Load(),
		PermissionsHint:    caps.PermissionsHint,
		CursorShape:        s.currentCursorShapeName(),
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
	var hostHEVC, hostHDR, hostAV1, hostChroma444 bool
	if s.capturer != nil {
		caps := s.capturer.Capabilities(ctx)
		hostHEVC = caps.HEVCSupported
		hostHDR = caps.HDRSupported
		hostAV1 = caps.AV1Supported
		hostChroma444 = caps.Chroma444Supported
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
	wantChroma444 := s.streamWantChroma444
	s.captureMu.RUnlock()
	return protocol.ControlMessage{
		Kind: "stream_prefs",
		StreamPrefs: &protocol.StreamPreferences{
			NativeResolution:      &nativeRes,
			PreferredCodec:        prefCodec,
			HDR:                   &wantHDR,
			Chroma444:             &wantChroma444,
			ActiveCodec:           activeCodec,
			ActiveHDR:             &activeHDR,
			HostSupportsHEVC:      &hostHEVC,
			HostSupportsHDR:       &hostHDR,
			HostSupportsAV1:       &hostAV1,
			HostSupportsChroma444: &hostChroma444,
		},
		SentAt: time.Now().UTC(),
	}
}

func (s *Server) reconcileStreamPreferences(roomID string, prefs *protocol.StreamPreferences) {
	if s.capturer == nil || s.rtc == nil {
		return
	}
	s.streamReconcileMu.Lock()
	defer s.streamReconcileMu.Unlock()
	s.withLocalShareOp(func(op *localShareOp) {
		if !s.hostCaptureFor(roomID) || !s.capturer.IsRunning() {
			return
		}
		if prefs != nil {
			s.captureMu.Lock()
			if prefs.NativeResolution != nil {
				v := *prefs.NativeResolution
				s.streamNativeRes = &v
			}
			if c := strings.ToLower(strings.TrimSpace(prefs.PreferredCodec)); c == "auto" || c == "av1" || c == "h265" || c == "h264" {
				s.streamPrefCodec = c
			}
			if prefs.HDR != nil {
				s.streamWantHDR = *prefs.HDR
			}
			if prefs.Chroma444 != nil {
				s.streamWantChroma444 = *prefs.Chroma444
			}
			s.captureMu.Unlock()
		}
		owner := s.hostCaptureRoom()
		ctx := context.Background()
		caps := s.capturer.Capabilities(ctx)
		commonCaps, hasViewers := s.rtc.CommonViewerCodecCapsForRoom(owner)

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
		wantChroma444 := s.streamWantChroma444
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
		targetChroma444 := wantChroma444 && caps.Chroma444Supported
		switch {
		case prefCodec == "av1" && caps.AV1Supported && hasViewers && commonCaps.AV1:
			targetCodec = "av1"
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

		codecChanged := targetCodec != curCodec || targetHDR != curHDR || targetChroma444 != req.Chroma444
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
			nextReq.Chroma444 = targetChroma444
			nextReq.MaxWidth = targetMaxW
			nextReq.MaxHeight = targetMaxH
			if targetCodec == "h264" && !targetChroma444 || op.startCapture(nextReq, allowTest) != nil {
				nextReq.Codec = "h264"
				nextReq.HDR = false
				nextReq.Chroma444 = false
				op.restartCaptureAtProfile(req, nextReq, allowTest, "")
			}
		}

		msg := s.currentStreamPrefsMessage(ctx)
		if raw, err := json.Marshal(msg); err == nil {
			if owner == "" {
				s.rtc.BroadcastAll(ctx, rtc.ChannelControl, raw)
			} else {
				s.rtc.BroadcastRoom(ctx, owner, "", rtc.ChannelControl, raw)
			}
		}
	})
}

func (op *localShareOp) restartCaptureAtProfile(previous, next protocol.StartCaptureRequest, allowTest bool, profile string) {
	s := op.s
	if err := op.startCapture(next, allowTest); err == nil {
		return
	}
	if capture.HasSession(s.capturer) {
		return
	}
	if err := op.startCapture(previous, allowTest); err != nil {
		s.clearHostShareForRoom(context.Background(), previous.RoomID)
		return
	}
	s.captureMu.Lock()
	s.rejectedCaptureProfile = profile
	s.captureMu.Unlock()
}

func (s *Server) selectedCaptureDisplay(requested string) string {
	if requested != "" {
		return requested
	}
	s.captureMu.RLock()
	defer s.captureMu.RUnlock()
	if isCoreGraphicsDisplayID(s.activeDisplay) {
		return s.activeDisplay
	}
	return "display-0"
}

func (s *Server) startCapture(req protocol.StartCaptureRequest, allowTest bool) error {
	var err error
	s.withLocalShareOp(func(op *localShareOp) {
		err = op.startCapture(req, allowTest)
	})
	return err
}

func (op *localShareOp) startCapture(req protocol.StartCaptureRequest, allowTest bool) error {
	s := op.s
	if s.captureBusy(req.RoomID) {
		return errors.New("the display is already shared in another window")
	}
	if s.capturer == nil {
		return errors.New("capture subsystem is not initialized")
	}
	if !s.displayDriverMu.TryRLock() {
		return errors.New("display operation in progress, retry capture shortly")
	}
	defer s.displayDriverMu.RUnlock()
	if s.macViewerBusy() {
		return errors.New("close the Mac sign-in viewer before sharing")
	}

	displayID := s.selectedCaptureDisplay(req.DisplayID)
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

	if !allowTest {
		id, err := capture.ResolveDisplayID(context.Background(), s.capturer, displayID)
		if err != nil {
			return err
		}
		if id != displayID || isCoreGraphicsDisplayID(id) {
			displayID, req.DisplayID = id, id
		}
	}
	if capture.HasSession(s.capturer) {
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
	s.captureMu.Lock()
	s.captureRun++
	run := s.captureRun
	s.captureMu.Unlock()
	err := s.capturer.Start(context.Background(), capture.CaptureOptions{
		OnCaptureFailed:    func(reason string) { go s.endFailedHostCapture(run, req.RoomID, reason) },
		DisplayID:          displayID,
		TargetFPS:          fps,
		MaxWidth:           maxW,
		MaxHeight:          maxH,
		Codec:              req.Codec,
		HDR:                req.HDR,
		Chroma444:          req.Chroma444,
		BitrateKbps:        req.BitrateKbps,
		AllowTestPattern:   allowTest,
		RequireFreshFrames: s.signIn != nil && s.inputGuard.RemoteUnlockEnabled(),
		ResetPortalToken:   req.ResetPortalToken,
		ShowCursor:         &showCursor,
		Audio: capture.AudioCaptureConfig{
			Enabled:          audioEnabled,
			ExcludeSelfAudio: excludeSelf,
		},
		OnVideoFrame: func(frame capture.VideoFrame) {
			if !s.signIn.allowFrame(req.RoomID, allowTest, frame.SignInSource) {
				return
			}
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
				s.rtc.BroadcastCapturedFrameForRoom(req.RoomID, frameCodec, frame.Data, frame.Duration, frame.KeyFrame,
					rtc.FrameTiming{ReadAt: frame.Timestamp, EncodeLatency: frame.EncodeLatency})
			}
			if s.fastStream != nil {
				s.fastStream.BroadcastVideoFrame(req.RoomID, frameCodec, frame.Data, frame.KeyFrame, frame.Chroma444, frame.EncodeLatency)
			}
		},
		OnAudioFrame: func(frame capture.AudioFrame) {
			if s.rtc != nil {
				s.rtc.BroadcastAudioSampleForRoom(req.RoomID, frame.Data, frame.Duration)
			}
			if s.fastStream != nil {
				s.fastStream.BroadcastAudio(req.RoomID, frame.Data)
			}
		},
	})
	if err != nil {
		return err
	}

	savedReq := replayableCaptureRequest(req)
	s.captureMu.Lock()
	s.activeDisplay = displayID
	if req.Codec == "av1" || req.Codec == "h265_hdr" || req.Codec == "h265" || req.Codec == "h264" || req.Codec == "vp8" {
		s.activeCodec = req.Codec
		s.activeHDR = req.Codec == "h265_hdr" || req.HDR
	}
	s.captureReq = savedReq
	s.captureAllowTest = allowTest
	s.rejectedCaptureProfile = ""
	s.captureMu.Unlock()
	if s.rtc != nil {
		s.rtc.ClearScreenPublisherForRoom(req.RoomID)
		if req.Codec == "av1" || req.Codec == "h265_hdr" || req.Codec == "h265" || req.Codec == "h264" || req.Codec == "vp8" {
			s.rtc.SetPreferredVideoCodec(req.Codec)
		}
	}
	s.updateInputDisplayMapping(context.Background(), displayID)
	return nil
}

func (s *Server) updateInputDisplayMapping(ctx context.Context, displayID string) {
	if s.guardedInput == nil || s.capturer == nil {
		return
	}
	displays, err := s.capturer.ListDisplays(ctx)
	target, ok := capture.FindDisplayByID(displays, displayID)
	if isCoreGraphicsDisplayID(displayID) && (err != nil || !ok || target.ID != displayID) {
		return
	}
	if err != nil || !ok {
		s.guardedInput.ClearDisplayMapping()
		return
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
