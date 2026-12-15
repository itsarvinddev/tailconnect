package signaling

import (
	"net/http"

	"github.com/itsarvinddev/tailconnect/internal/audiomodels"
)

func (s *Server) ensureAudioModels() *audiomodels.Manager {
	if s.audioModels != nil {
		return s.audioModels
	}
	return nil
}

func (s *Server) handleAudioModelStatus(w http.ResponseWriter, _ *http.Request) {
	mgr := s.ensureAudioModels()
	if mgr == nil {
		writeError(w, http.StatusServiceUnavailable, "audio_models_unavailable", "audio model manager not configured")
		return
	}
	writeJSON(w, http.StatusOK, mgr.Status())
}

func (s *Server) handleAudioModelInstall(w http.ResponseWriter, r *http.Request) {
	mgr := s.ensureAudioModels()
	if mgr == nil {
		writeError(w, http.StatusServiceUnavailable, "audio_models_unavailable", "audio model manager not configured")
		return
	}
	status, err := mgr.Install(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, status)
		return
	}
	s.recordAudit(r.Context(), "", "host", "audio_model_installed", map[string]any{
		"pack_id": status.ID,
		"version": status.Version,
	})
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleAudioModelRemove(w http.ResponseWriter, r *http.Request) {
	mgr := s.ensureAudioModels()
	if mgr == nil {
		writeError(w, http.StatusServiceUnavailable, "audio_models_unavailable", "audio model manager not configured")
		return
	}
	status, err := mgr.Remove()
	if err != nil {
		writeError(w, http.StatusConflict, "audio_model_busy", err.Error())
		return
	}
	s.recordAudit(r.Context(), "", "host", "audio_model_removed", map[string]any{
		"pack_id": status.ID,
	})
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleAudioModelAsset(w http.ResponseWriter, r *http.Request) {
	mgr := s.ensureAudioModels()
	if mgr == nil {
		http.NotFound(w, r)
		return
	}
	mgr.ServeAsset(w, r, r.PathValue("file"))
}
