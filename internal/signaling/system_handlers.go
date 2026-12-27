package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/appname"
	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/notify"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
	"github.com/itsarvinddev/tailconnect/internal/telemetry"
	"github.com/itsarvinddev/tailconnect/internal/updater"
)

const captureCapsCacheTTL = 20 * time.Second

var (
	localMachineNameOnce sync.Once
	localMachineNameVal  string
)

func resolveLocalMachineName() string {
	localMachineNameOnce.Do(func() {
		if runtime.GOOS == "darwin" {
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			out, err := exec.CommandContext(ctx, "scutil", "--get", "ComputerName").Output()
			cancel()
			if err == nil {
				if name := strings.TrimSpace(string(out)); name != "" {
					localMachineNameVal = name
					return
				}
			}
		}
		if host, err := os.Hostname(); err == nil {
			host = strings.TrimSpace(strings.TrimSuffix(host, ".local"))
			if host != "" {
				localMachineNameVal = host
				return
			}
		}
		localMachineNameVal = "TailConnect"
	})
	return localMachineNameVal
}

func (s *Server) cachedCaptureCapabilities(ctx context.Context) (capture.CaptureCapabilities, bool) {
	if s.capturer == nil {
		return capture.CaptureCapabilities{}, false
	}
	s.captureMu.RLock()
	if s.captureCapsCached.MacDisplayState == "" && !s.captureCapsAt.IsZero() && time.Since(s.captureCapsAt) < captureCapsCacheTTL {
		caps := s.captureCapsCached
		s.captureMu.RUnlock()
		return caps, true
	}
	s.captureMu.RUnlock()

	caps := s.capturer.Capabilities(ctx)
	s.captureMu.Lock()
	s.captureCapsCached = caps
	s.captureCapsAt = time.Now()
	s.captureMu.Unlock()
	return caps, true
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	status := s.currentNodeStatus()
	inBackend, inReady, inHint := input.ProbeInjector(s.injector)
	inBackend, inReady, inHint = s.signIn.health(r.Context(), inBackend, inReady, inHint)

	var (
		captureReady         *bool
		audioReady           *bool
		screenRecordingReady *bool
		captureHint          string
	)
	if caps, ok := s.cachedCaptureCapabilities(r.Context()); ok {
		cr := caps.CaptureReady
		ar := caps.AudioReady
		captureReady = &cr
		audioReady = &ar
		captureHint = caps.PermissionsHint
	}
	if prober, ok := s.capturer.(capture.ScreenPermissionProber); ok {
		if sr, known := prober.ScreenRecordingReady(r.Context()); known {
			screenRecordingReady = &sr
		}
	}

	mode := status.Mode
	if tailcatp2p.IsTailcatRequest(r) {
		mode = "tailcat_direct"
	}

	resp := protocol.HealthResponse{
		Status:               "ok",
		Version:              s.version,
		Mode:                 mode,
		Hostname:             status.Hostname,
		MachineName:          resolveLocalMachineName(),
		HostOS:               runtime.GOOS + "/" + runtime.GOARCH,
		InputBackend:         inBackend,
		InputReady:           inReady,
		InputHint:            inHint,
		CaptureReady:         captureReady,
		AudioReady:           audioReady,
		ScreenRecordingReady: screenRecordingReady,
		CaptureHint:          captureHint,
		BackendState:         status.BackendState,
		TailnetReady:         status.Ready,
		FunnelActive:         status.FunnelActive,
		FunnelURL:            status.FunnelURL,
		MagicDNSName:         status.MagicDNSName,
		TailnetIPs:           status.TailnetIPs,
		AuthURL:              status.AuthURL,
		EmbeddedUI:           s.embeddedUI,
		ActiveRooms:          s.manager.ActiveRoomCount(),
		UptimeSec:            int64(time.Since(s.startedAt).Seconds()),
		LAN:                  localLANInterfaces(),
		Timestamp:            time.Now().UTC(),
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleRoomInputStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	room, peer, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok || !s.requireParticipantSession(w, r, room.ID, peer.ID) {
		return
	}
	grant := s.inputGuard.GrantDone(peer.ID)
	if grant == nil || !s.canDispatchInput(room.ID, peer.ID) {
		writeError(w, http.StatusForbidden, "control_required", "active control required")
		return
	}
	backend, ready, hint := input.ProbeInjector(s.injector)
	backend, ready, _ = s.signIn.health(r.Context(), backend, ready, hint)
	if s.inputGuard.GrantDone(peer.ID) != grant || !s.canDispatchInput(room.ID, peer.ID) {
		writeError(w, http.StatusForbidden, "control_required", "active control required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"input_backend": backend, "input_ready": ready})
}

func (s *Server) handleGuestHealth(w http.ResponseWriter, r *http.Request) {
	status := s.currentNodeStatus()
	_, inReady, _ := input.ProbeInjector(s.injector)

	mode := "guest_funnel"
	if tailcatp2p.IsTailcatRequest(r) {
		mode = "tailcat_guest"
	}

	resp := protocol.HealthResponse{
		Status:       "ok",
		Version:      s.version,
		Mode:         mode,
		Hostname:     status.Hostname,
		MachineName:  resolveLocalMachineName(),
		HostOS:       runtime.GOOS + "/" + runtime.GOARCH,
		InputReady:   inReady,
		TailnetReady: status.Ready,
		FunnelActive: status.FunnelActive,
		EmbeddedUI:   s.embeddedUI,
		UptimeSec:    int64(time.Since(s.startedAt).Seconds()),
		Timestamp:    time.Now().UTC(),
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) currentNodeStatus() tailnet.NodeStatus {
	if s.node != nil {
		return s.node.Status()
	}
	return tailnet.NodeStatus{
		Mode:         "dev-local",
		Hostname:     s.manager.hostName,
		BackendState: "LocalDev",
		Ready:        true,
	}
}

func (s *Server) resolveHostDisplayName() string {
	status := s.currentNodeStatus()
	if name := strings.TrimSpace(status.SelfDisplayName); name != "" {
		return name
	}
	if login := strings.TrimSpace(status.SelfLogin); login != "" {
		if localPart, _, ok := strings.Cut(login, "@"); ok && strings.TrimSpace(localPart) != "" {
			return strings.TrimSpace(localPart)
		}
		return login
	}
	host := strings.TrimSpace(s.manager.hostName)
	if host != "" && !strings.EqualFold(host, appname.Legacy) && !strings.EqualFold(host, appname.Current) {
		return host
	}
	if u, err := user.Current(); err == nil && u != nil {
		if name := strings.TrimSpace(u.Name); name != "" {
			return name
		}
		if uname := strings.TrimSpace(u.Username); uname != "" {
			return uname
		}
	}
	if host != "" {
		return host
	}
	return "Host"
}

func (s *Server) sendHostNotification(msg notify.Message) {
	if s.notifier == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.notifier.Notify(ctx, msg)
	}()
}

func (s *Server) handleSystemUpdateCheck(w http.ResponseWriter, r *http.Request) {
	checker := s.updater
	if checker == nil {
		checker = updater.NewChecker(updater.Config{
			CurrentVersion: s.version,
			Disabled:       true,
		})
	}
	force := r.URL.Query().Get("force") == "1" || strings.EqualFold(r.URL.Query().Get("force"), "true")
	res := checker.Check(r.Context(), force)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAuditLogs(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeJSON(w, http.StatusOK, protocol.AuditLogsResponse{Logs: []protocol.AuditLogEntry{}})
		return
	}
	limit := 25
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > 100 {
		limit = 100
	}
	records, err := s.store.RecentAuditLogs(r.Context(), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "audit_query_failed", err.Error())
		return
	}
	out := make([]protocol.AuditLogEntry, 0, len(records))
	for _, rec := range records {
		out = append(out, protocol.AuditLogEntry{
			ID:         rec.ID,
			SessionID:  rec.SessionID,
			ActorID:    rec.ActorID,
			Action:     rec.Action,
			DetailJSON: rec.DetailJSON,
			CreatedAt:  rec.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, protocol.AuditLogsResponse{Logs: out})
}

func (s *Server) recordAudit(ctx context.Context, sessionID, actorID, action string, detail map[string]any) {
	if s.store == nil {
		return
	}
	detailJSON := "{}"
	if detail != nil {
		if raw, err := json.Marshal(detail); err == nil {
			detailJSON = string(raw)
		}
	}
	_ = s.store.AppendAuditLog(ctx, storage.AuditLogRecord{
		SessionID:  sessionID,
		ActorID:    actorID,
		Action:     action,
		DetailJSON: detailJSON,
		CreatedAt:  time.Now().UTC(),
	})
}

func (s *Server) handleGetTelemetrySettings(w http.ResponseWriter, _ *http.Request) {
	if s.telemetry == nil {
		writeJSON(w, http.StatusOK, protocol.TelemetryStatus{
			Enabled: false,
			Backend: "noop",
		})
		return
	}
	writeJSON(w, http.StatusOK, toProtocolTelemetryStatus(s.telemetry.Status()))
}

func (s *Server) handleUpdateTelemetrySettings(w http.ResponseWriter, r *http.Request) {
	if s.telemetry == nil {
		writeError(w, http.StatusServiceUnavailable, "telemetry_unavailable", "telemetry subsystem is not initialized")
		return
	}
	var req protocol.UpdateTelemetryRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	st, err := s.telemetry.SetEnabled(req.Enabled)
	if err != nil {
		if errors.Is(err, telemetry.ErrLockedByEnv) {
			writeError(w, http.StatusConflict, "locked_by_env", "telemetry is locked off by "+st.LockReason)
			return
		}
		writeError(w, http.StatusInternalServerError, "persist_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, toProtocolTelemetryStatus(st))
}

const maxCrashReportBytes = 4096

func (s *Server) handleReportCrash(w http.ResponseWriter, r *http.Request) {
	var req protocol.ReportCrashRequest
	if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, maxCrashReportBytes), &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "crash report body is not valid JSON")
		return
	}
	kind := telemetry.CrashKind(req.Kind)
	if kind != telemetry.CrashKindJSError && kind != telemetry.CrashKindJSRejection {
		writeError(w, http.StatusBadRequest, "invalid_kind", "kind must be js_error or js_rejection")
		return
	}
	frames := telemetry.SanitizeJSFrames(req.Frames)
	if len(frames) == 0 {
		writeError(w, http.StatusBadRequest, "invalid_frames", "frames must hold at least one stack frame")
		return
	}
	accepted := false
	if s.telemetry != nil {
		accepted = s.telemetry.RecordCrash(telemetry.CrashReport{
			Component:  telemetry.ComponentWeb,
			Kind:       kind,
			ErrorClass: telemetry.JSErrorClass(req.ErrorClass),
			Frames:     frames,
		})
	}
	writeJSON(w, http.StatusAccepted, protocol.ReportCrashResponse{Accepted: accepted})
}

func telemetrySummaryFromRoom(summary RoomCloseSummary) telemetry.SessionSummary {
	mode := telemetry.SessionModeMeetGuest
	conn := telemetry.ConnectionFunnelFallback
	if summary.Mode == protocol.RoomModePrivateTailnet {
		mode = telemetry.SessionModeOwnDevice
		conn = telemetry.ConnectionP2PDirect
	}
	if summary.PeakApproved >= 3 {
		mode = telemetry.SessionModeGroupMeet
	}
	return telemetry.SessionSummary{
		Mode:         mode,
		Connection:   conn,
		Participants: summary.PeakApproved,
		Duration:     summary.Duration,
	}
}

func toProtocolTelemetryStatus(st telemetry.Status) protocol.TelemetryStatus {
	return protocol.TelemetryStatus{
		Enabled:            st.Enabled,
		LockedByEnv:        st.LockedByEnv,
		LockReason:         st.LockReason,
		Backend:            st.Backend,
		Endpoint:           st.Endpoint,
		InstallHashPreview: st.InstallHashPreview,
		CurrentMonth:       st.CurrentMonth,
		LastHeartbeatDay:   st.LastHeartbeatDay,
		SampleHeartbeat:    toProtocolTelemetryEvent(st.SampleHeartbeat),
		SampleSessionEnd:   toProtocolTelemetryEvent(st.SampleSessionEnd),
		SampleCrash:        toProtocolTelemetryEvent(st.SampleCrash),
	}
}

func toProtocolTelemetryEvent(ev telemetry.Event) protocol.TelemetryEvent {
	return protocol.TelemetryEvent{
		SchemaVersion:      ev.SchemaVersion,
		Type:               string(ev.Type),
		InstallHash:        ev.InstallHash,
		OS:                 ev.OS,
		Arch:               ev.Arch,
		AppVersion:         ev.AppVersion,
		Day:                ev.Day,
		Mode:               string(ev.Mode),
		Connection:         string(ev.Connection),
		ParticipantsBucket: string(ev.ParticipantsBucket),
		DurationBucket:     string(ev.DurationBucket),
		Component:          string(ev.Component),
		Kind:               string(ev.Kind),
		ErrorClass:         ev.ErrorClass,
		Fingerprint:        ev.Fingerprint,
		Frames:             ev.Frames,
	}
}
