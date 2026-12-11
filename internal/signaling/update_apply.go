package signaling

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/itsarvinddev/tailassist/internal/updater"
)

// Installing is an explicit host action bound to the exact version reviewed in
// the update check. Neither installation paths nor commands come from the API.
func (s *Server) handleSystemUpdateApply(w http.ResponseWriter, r *http.Request) {
	if host, _ := s.isHostRequest(r); !host {
		writeError(w, http.StatusForbidden, "host_required", "only the host may install updates")
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method == http.MethodGet {
		status := updater.ApplyStatus{State: "unavailable", Reason: "automatic installation is not configured"}
		if s.updateApplier != nil {
			status = s.updateApplier.Status()
		}
		if s.onUpdateReady == nil {
			status.Available = false
			status.Reason = "this process cannot restart automatically; use the package installer"
		}
		writeJSON(w, http.StatusOK, status)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET or POST")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "json_required", "update installation requires application/json")
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		parsed, err := url.Parse(origin)
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		if err != nil || parsed.Scheme != scheme || !strings.EqualFold(parsed.Host, r.Host) || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != "" {
			writeError(w, http.StatusForbidden, "origin_not_allowed", "update installation requires the same origin")
			return
		}
	}
	if s.updateApplier == nil || s.onUpdateReady == nil {
		writeError(w, http.StatusServiceUnavailable, "update_install_unavailable", "automatic installation is unavailable; use the package installer")
		return
	}
	if s.hasUpdateSessions() {
		writeError(w, http.StatusConflict, "active_sessions", "close active rooms before installing an update")
		return
	}
	var request struct {
		ExpectedVersion string `json:"expected_version"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_update_request", "a reviewed expected_version is required")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) || request.ExpectedVersion == "" {
		writeError(w, http.StatusBadRequest, "invalid_update_request", "a single reviewed expected_version is required")
		return
	}
	status, err := s.updateApplier.StageAndSchedule(r.Context(), request.ExpectedVersion)
	if err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, updater.ErrApplyUnavailable) || errors.Is(err, updater.ErrDisabled) {
			code = http.StatusServiceUnavailable
		}
		if errors.Is(err, updater.ErrVersionChanged) || errors.Is(err, updater.ErrApplyBusy) {
			code = http.StatusConflict
		}
		writeError(w, code, "update_install_failed", err.Error())
		return
	}
	// Downloads and preflight can take minutes. A room opened in that interval
	// cancels the still-waiting helper before any replacement is authorized.
	shutdownSeq, ok := s.beginUpdateShutdown()
	if !ok {
		_ = s.updateApplier.CancelScheduled()
		writeError(w, http.StatusConflict, "active_sessions", "a room opened while preparing the update; installation was cancelled")
		return
	}
	writeJSON(w, http.StatusAccepted, status)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	go func(seq uint64) {
		defer func() {
			if recover() != nil {
				_ = s.cancelPendingUpdateIfSeq(seq)
			}
		}()
		time.Sleep(250 * time.Millisecond)
		if !s.claimUpdateShutdown(seq) {
			_ = s.cancelPendingUpdateIfSeq(seq)
			return
		}
		s.onUpdateReady()
	}(shutdownSeq)
}
