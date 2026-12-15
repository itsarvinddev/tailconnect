package signaling

import (
	"errors"
	"mime"
	"net/http"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/updater"
)

// handleSystemUpdateDownload serves a platform package only after its entire
// body matches the checked manifest digest. Installing the verified package
// remains an explicit OS installer action, preserving application signatures.
func (s *Server) handleSystemUpdateDownload(w http.ResponseWriter, r *http.Request) {
	if host, _ := s.isHostRequest(r); !host {
		writeError(w, http.StatusForbidden, "host_required", "only the host may download updates")
		return
	}
	if s.updater == nil {
		writeError(w, http.StatusServiceUnavailable, "updates_disabled", "update downloads are disabled")
		return
	}
	artifact, err := s.updater.PrepareDownload(r.Context())
	if err != nil {
		status, code := http.StatusBadGateway, "update_verification_failed"
		if errors.Is(err, updater.ErrDisabled) {
			status, code = http.StatusServiceUnavailable, "updates_disabled"
		}
		if errors.Is(err, updater.ErrNoArtifact) {
			status, code = http.StatusNotFound, "update_artifact_unavailable"
		}
		writeError(w, status, code, err.Error())
		return
	}
	defer artifact.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": artifact.Name}))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("ETag", `"sha256-`+artifact.Result.ArtifactSHA256+`"`)
	modified, _ := time.Parse(time.RFC3339, artifact.Result.PublishedAt)
	http.ServeContent(w, r, artifact.Name, modified, artifact.File)
}
