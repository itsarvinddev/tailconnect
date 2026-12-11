package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/itsarvinddev/tailassist/internal/display"
)

func (s *Server) registerDisplayRoutes() {
	s.mux.HandleFunc("GET /api/displays/manage", s.handleManagedDisplays)
	s.mux.HandleFunc("POST /api/displays/virtual", s.handleCreateVirtualDisplay)
	s.mux.HandleFunc("DELETE /api/displays/virtual/{display_id}", s.handleRemoveVirtualDisplay)
	s.mux.HandleFunc("POST /api/displays/{display_id}/mode", s.handleSetDisplayMode)
	s.mux.HandleFunc("POST /api/displays/driver/install", s.handleInstallDisplayDriver)
}

func (s *Server) handleInstallDisplayDriver(w http.ResponseWriter, r *http.Request) {
	if !s.requireDisplayHost(w, r) || !requireLocalSystemAction(w, r) {
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "json_required", "driver installation requires application/json")
		return
	}
	var req struct {
		Approve bool `json:"approve"`
	}
	if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 1024), &req); err != nil || !req.Approve {
		writeError(w, http.StatusBadRequest, "approval_required", "approve must be true to request driver installation")
		return
	}
	if s.manager != nil && len(s.manager.ListRooms()) > 0 {
		writeError(w, http.StatusConflict, "active_sessions", "close all rooms before installing a display driver")
		return
	}
	if !s.displayDriverMu.TryLock() {
		writeError(w, http.StatusConflict, "install_in_progress", "display driver installation is already in progress")
		return
	}
	defer s.displayDriverMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	if err := display.InstallVirtualDriver(ctx); err != nil {
		writeDisplayError(w, err)
		return
	}
	s.invalidateCapturerDisplayCache()
	s.recordAudit(r.Context(), "", "host@loopback", "display.driver_installed", nil)
	status, err := s.displayManager.Status(r.Context())
	if err != nil {
		writeDisplayError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) requireDisplayHost(w http.ResponseWriter, r *http.Request) bool {
	if allowed, _ := s.isHostRequest(r); !allowed {
		writeError(w, http.StatusForbidden, "host_only", "display management is restricted to the TailAssist host")
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" && r.Method != "GET" {
		u, err := url.Parse(origin)
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		if err != nil || !strings.EqualFold(u.Host, r.Host) || u.Scheme != scheme || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
			writeError(w, http.StatusForbidden, "origin_rejected", "display changes require a same-origin request")
			return false
		}
	}
	if s.displayManager == nil {
		writeError(w, http.StatusServiceUnavailable, "display_unavailable", "display management is unavailable")
		return false
	}
	return true
}
func decodeDisplayMode(w http.ResponseWriter, r *http.Request) (display.Mode, error) {
	var mode display.Mode
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&mode); err != nil {
		return mode, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return mode, errors.New("only one JSON object is allowed")
		}
		return mode, err
	}
	return mode, mode.Validate()
}
func writeDisplayError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, display.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_display", err.Error())
	case errors.Is(err, display.ErrNotFound):
		writeError(w, http.StatusNotFound, "display_not_found", err.Error())
	case errors.Is(err, display.ErrUnsupported):
		writeError(w, http.StatusNotImplemented, "display_unsupported", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "display_failed", err.Error())
	}
}
func (s *Server) handleManagedDisplays(w http.ResponseWriter, r *http.Request) {
	if !s.requireDisplayHost(w, r) {
		return
	}
	status, err := s.displayManager.Status(r.Context())
	if err != nil {
		writeDisplayError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}
func (s *Server) handleCreateVirtualDisplay(w http.ResponseWriter, r *http.Request) {
	if !s.requireDisplayHost(w, r) {
		return
	}
	mode, err := decodeDisplayMode(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_display", err.Error())
		return
	}
	created, err := s.displayManager.Create(r.Context(), mode)
	if err != nil {
		writeDisplayError(w, err)
		return
	}
	s.invalidateCapturerDisplayCache()
	s.recordAudit(r.Context(), "", "host", "display.created", map[string]any{"display_id": created.ID, "mode": mode})
	writeJSON(w, http.StatusCreated, created)
}
func (s *Server) handleRemoveVirtualDisplay(w http.ResponseWriter, r *http.Request) {
	if !s.requireDisplayHost(w, r) {
		return
	}
	id := r.PathValue("display_id")
	if err := s.displayManager.Remove(r.Context(), id); err != nil {
		writeDisplayError(w, err)
		return
	}
	s.invalidateCapturerDisplayCache()
	s.recordAudit(r.Context(), "", "host", "display.removed", map[string]any{"display_id": id})
	writeJSON(w, http.StatusOK, map[string]bool{"removed": true})
}
func (s *Server) handleSetDisplayMode(w http.ResponseWriter, r *http.Request) {
	if !s.requireDisplayHost(w, r) {
		return
	}
	mode, err := decodeDisplayMode(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_display", err.Error())
		return
	}
	id := r.PathValue("display_id")
	if err := s.displayManager.SetMode(r.Context(), id, mode); err != nil {
		writeDisplayError(w, err)
		return
	}
	s.invalidateCapturerDisplayCache()
	s.recordAudit(r.Context(), "", "host", "display.mode_changed", map[string]any{"display_id": id, "mode": mode})
	writeJSON(w, http.StatusOK, map[string]bool{"applied": true})
}

func (s *Server) invalidateCapturerDisplayCache() {
	if c, ok := s.capturer.(interface{ InvalidateDisplayCache() }); ok {
		c.InvalidateDisplayCache()
	}
}
