package signaling

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/display"
)

type temporaryDisplayPurpose uint8

const (
	recoverDisplay temporaryDisplayPurpose = iota
	prepareDisplay
)

// A host explicitly requests one process-owned output. This operation cannot
// begin sharing, create an input lease, grant permissions or change lid policy.
func (s *Server) temporaryDisplayHandler(purpose temporaryDisplayPurpose) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.requireDisplayHost(w, r) {
			return
		}
		var req struct {
			Approve bool `json:"approve"`
		}
		if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 1024), &req); err != nil || !req.Approve {
			writeError(w, http.StatusBadRequest, "approval_required", "Approve creation of a temporary virtual display.")
			return
		}
		if !s.displayDriverMu.TryLock() {
			writeError(w, http.StatusConflict, "display_busy", "Another display operation is in progress.")
			return
		}
		defer s.displayDriverMu.Unlock()
		ctx, cancel := context.WithTimeout(r.Context(), 14*time.Second)
		defer cancel()
		created, err := s.provisionMacDisplay(ctx, purpose)
		if err != nil {
			writeError(w, http.StatusConflict, "display_recovery_failed", err.Error())
			return
		}
		action := "display.recovered"
		if purpose == prepareDisplay {
			action = "display.prepared"
		}
		s.recordAudit(r.Context(), "", "host", action, map[string]any{"display_id": created.ID})
		writeJSON(w, http.StatusCreated, created)
	}
}

func (s *Server) provisionMacDisplay(ctx context.Context, purpose temporaryDisplayPurpose) (result display.Display, resultErr error) {
	var none display.Display
	if s.capturer == nil || s.capturer.IsRunning() {
		return none, errors.New("Stop screen sharing before recovering a display.")
	}
	status, err := s.managedDisplayStatus(ctx, true)
	if err != nil || status.Backend != "coregraphics" {
		return none, errors.New("This host cannot create a macOS virtual display.")
	}
	if purpose == prepareDisplay {
		if !status.CanPrepare {
			return none, errors.New("Preparation requires an unlocked, idle desktop with Screen Recording permission and no existing TailConnect virtual display.")
		}
	} else if !status.CanRecover {
		return none, errors.New("Recovery requires an unlocked desktop, Screen Recording permission and no available display. Refresh displays.")
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	mode := display.Mode{Width: 1280, Height: 720, Scale: 1, RefreshHz: 60}
	d, err := s.displayManager.Create(display.Transient(ctx), mode)
	if err != nil {
		return none, err
	}
	keep := false
	defer func() {
		if !keep && d.Virtual && d.ID != "" {
			cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := s.displayManager.Remove(cleanup, d.ID); err != nil {
				resultErr = errors.Join(resultErr, errors.New("Could not confirm cleanup. Check Display management before retrying."))
			}
			s.invalidateCapturerDisplayCache()
		}
	}()
	if !d.Virtual || !capture.MacDisplayMatches(d.CaptureID, d.ID) {
		return none, errors.New("macOS did not confirm a private, unmirrored temporary display.")
	}

	// WindowServer publication is asynchronous. Only the matching active,
	// shareable output can complete recovery, even if the lid opens meanwhile.
	wait, stop := context.WithTimeout(ctx, 4*time.Second)
	defer stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		s.invalidateCapturerDisplayCache()
		caps := s.capturer.Capabilities(wait)
		switch caps.MacDisplayState {
		case "ready":
			displays, err := s.capturer.ListDisplays(wait)
			if err != nil || !caps.CaptureReady {
				return none, errors.New("Cannot verify the new virtual display.")
			}
			for _, target := range displays {
				if !capture.MacDisplayMatches(target.ID, d.ID) {
					continue
				}
				if target.ID != d.CaptureID || target.Width != mode.Width || target.Height != mode.Height || target.Scale != mode.Scale {
					return none, errors.New("The virtual display identity or mode changed. Refresh displays.")
				}

				if wait.Err() != nil || s.capturer.IsRunning() || (purpose == prepareDisplay && capture.HasSession(s.capturer)) {
					return none, errors.New("Display recovery interrupted.")
				}
				// Retire retries for the now-unavailable selection. The
				// host must explicitly start the next share.
				if capture.HasSession(s.capturer) {
					s.clearHostShare(ctx)
					if err := s.capturer.Stop(); err != nil {
						return none, err
					}
					s.stopLocalScreenPublisher()
				}
				s.captureMu.Lock()
				s.activeDisplay = target.ID
				s.captureMu.Unlock()
				keep = true
				return d, nil
			}
			// During preparation ScreenCaptureKit may still list only the
			// physical panel. Wait for the verified new identity, never
			// select another existing display.
			if purpose != prepareDisplay {
				return none, errors.New("The active display changed. Refresh and select the intended display.")
			}
		case capture.MacNoDisplay:
			// Wait briefly for ScreenCaptureKit to see the new output.
		default:
			return none, errors.New("Display recovery interrupted. Check the signed-in session and Screen Recording permission.")
		}
		select {
		case <-wait.Done():
			return none, errors.New("ScreenCaptureKit did not publish the virtual display. Open the lid or connect a monitor and retry.")
		case <-ticker.C:
		}
	}
}
