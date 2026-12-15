package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/display"
)

type managedDisplays interface {
	Status(context.Context) (display.Status, error)
	Create(context.Context, display.Mode) (display.Display, error)
	Remove(context.Context, string) error
	SetMode(context.Context, string, display.Mode) error
	Close() error
}

func (s *Server) registerDisplayRoutes() {
	s.mux.HandleFunc("POST /api/displays/recover", s.withHostJSON(s.temporaryDisplayHandler(recoverDisplay)))
	s.mux.HandleFunc("POST /api/displays/prepare", s.withHostJSON(s.temporaryDisplayHandler(prepareDisplay)))
	s.mux.HandleFunc("GET /api/displays/manage", s.withHost(s.handleManagedDisplays))
	s.mux.HandleFunc("POST /api/displays/virtual", s.withHost(s.withDisplayChange(s.handleCreateVirtualDisplay)))
	s.mux.HandleFunc("DELETE /api/displays/virtual/{display_id}", s.withHost(s.withDisplayChange(s.handleRemoveVirtualDisplay)))
	s.mux.HandleFunc("POST /api/displays/{display_id}/mode", s.withHost(s.withDisplayChange(s.handleSetDisplayMode)))
	s.mux.HandleFunc("POST /api/displays/driver/install", s.withLocalAdmin(true, s.handleInstallDisplayDriver))
}

// Recovery verifies ownership across multiple calls to the display manager.
// Exclude concurrent changes and capture startups until verification finishes.
func (s *Server) withDisplayChange(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.displayDriverMu.TryRLock() {
			writeError(w, http.StatusConflict, "display_busy", "Another display operation is in progress.")
			return
		}
		defer s.displayDriverMu.RUnlock()
		next(w, r)
	}
}

func (s *Server) handleInstallDisplayDriver(w http.ResponseWriter, r *http.Request) {
	if !s.requireLocalAdmin(w, r, true) {
		return
	}
	if s.displayManager == nil {
		writeError(w, http.StatusServiceUnavailable, "display_unavailable", "display management is unavailable")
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
	if !s.requireHostAccess(w, r) {
		return false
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
	status, err := s.managedDisplayStatus(r.Context(), false)
	if err != nil {
		writeDisplayError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

// The normal "extend desktop" endpoint must not provide a second way to
// recover a missing display without consent and output verification.
func (s *Server) managedDisplayStatus(ctx context.Context, refresh bool) (display.Status, error) {
	status, err := s.displayManager.Status(ctx)
	if err != nil || status.Backend != "coregraphics" {
		return status, err
	}
	supported := status.CanCreate
	status.CanCreate, status.CanRecover, status.CanPrepare = false, false, false
	if s.capturer == nil {
		return status, nil
	}
	if refresh {
		s.invalidateCapturerDisplayCache()
	}
	caps := s.capturer.Capabilities(ctx)
	status.CaptureHint = caps.PermissionsHint
	status.CanRecover = supported && caps.MacDisplayState == capture.MacNoDisplay && !caps.CaptureReady && !s.capturer.IsRunning()
	status.CanCreate = supported && caps.MacDisplayState == "ready" && caps.CaptureReady
	status.CanPrepare = status.CanCreate && !capture.HasSession(s.capturer)
	for _, d := range status.Displays {
		if d.Virtual {
			status.CanPrepare = false
			break
		}
	}
	return status, nil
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
	status, err := s.managedDisplayStatus(r.Context(), true)
	if err != nil {
		writeDisplayError(w, err)
		return
	}
	if status.Backend == "coregraphics" && !status.CanCreate {
		writeError(w, http.StatusConflict, "display_unavailable", "Refresh display settings and approve recovery if no display is available.")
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
	s.invalidateHostRefresh()
	s.captureMu.Lock()
	s.captureCapsAt = time.Time{}
	s.captureMu.Unlock()
	if c, ok := s.capturer.(interface{ InvalidateDisplayCache() }); ok {
		c.InvalidateDisplayCache()
	}
}
