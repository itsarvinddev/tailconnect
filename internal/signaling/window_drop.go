package signaling

import (
	"context"
	"errors"
	"math"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/clipboard"
	"github.com/itsarvinddev/tailconnect/internal/files"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/windowdrop"
)

const (
	windowDropPasteDelay = 60 * time.Millisecond
	windowDropMaxFiles   = 64
	// hidKeyV is the USB HID usage for the V key.
	hidKeyV = 25
)

// windowDropState holds the window-drop dependencies. Unset hooks take their
// platform defaults on first use, so tests can replace them beforehand.
type windowDropState struct {
	once    sync.Once
	dropMu  sync.Mutex
	limiter *windowdrop.RateLimiter
	prober  windowdrop.Prober
	// console reports an unlocked, ordinary desktop on the host console.
	console func(context.Context) bool
	// sharing reports that the host is sharing its own screen.
	sharing  func() bool
	pasteMod string
	sleep    func(context.Context, time.Duration) error
}

func (s *Server) windowDropDeps() *windowDropState {
	d := &s.windowDrop
	d.once.Do(func() {
		if d.limiter == nil {
			d.limiter = windowdrop.NewRateLimiter(10, 3)
		}
		if d.prober == nil {
			d.prober = windowdrop.NewPlatformProber()
		}
		if d.console == nil {
			d.console = func(ctx context.Context) bool {
				if !windowdrop.ConsoleUnlocked() {
					return false
				}
				// Without the macOS console monitor the lock state is unknown.
				if _, monitored := s.secureDesktop.(explicitControlController); runtime.GOOS == "darwin" && !monitored {
					return false
				}
				return s.desktopCursorAllowed(ctx)
			}
		}
		if d.sharing == nil {
			d.sharing = func() bool { return s.capturer != nil && s.capturer.IsRunning() }
		}
		if d.pasteMod == "" {
			d.pasteMod = "ctrl"
			if runtime.GOOS == "darwin" {
				d.pasteMod = "meta"
			}
		}
		if d.sleep == nil {
			d.sleep = func(ctx context.Context, wait time.Duration) error {
				t := time.NewTimer(wait)
				defer t.Stop()
				select {
				case <-t.C:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
	})
	return d
}

// windowDropZoneEnabled reports whether this host can paste into windows at
// all: the window and clipboard zones are enabled, files can be put on the
// clipboard, and the platform can probe windows.
func (s *Server) windowDropZoneEnabled() bool {
	if s.files == nil || s.files.DestinationDirs().Window == "" {
		return false
	}
	if _, ok := s.clipboardSyncer.(clipboard.FileSyncer); !ok {
		return false
	}
	return s.windowDropDeps().prober != nil
}

// windowDropAllowed requires an approved participant who holds input control
// of the host's own shared screen, on an unlocked ordinary desktop.
func (s *Server) windowDropAllowed(ctx context.Context, roomID, actor string) bool {
	actor = canonicalActorID(actor)
	if roomID == "" || actor == "" || actor == hostParticipantID {
		return false
	}
	_, p, err := s.manager.lookupRoomMember(roomID, actor)
	if err != nil || p.ApprovalState != protocol.ApprovalApproved || p.Role == protocol.RoleHost ||
		!p.InputGranted || !s.inputGuard.CanInject(actor) {
		return false
	}
	s.roomCtrlMu.RLock()
	st := s.roomCtrl[roomID]
	peerShare := st != nil && st.activeSharerID != "" && st.activeSharerID != hostParticipantID
	s.roomCtrlMu.RUnlock()
	if peerShare {
		return false
	}
	if s.overlay != nil && s.overlay.IsPaused() {
		return false
	}
	d := s.windowDropDeps()
	return d.sharing() && d.console(ctx)
}

func writeWindowDropRefusal(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, "control_required", "host control permission is required for clipboard delivery")
}

func validDropPoint(x, y float64) bool {
	return !math.IsNaN(x) && !math.IsNaN(y) && x >= 0 && x <= 1 && y >= 0 && y <= 1
}

func (s *Server) windowDropPoint(x, y float64) windowdrop.Point {
	mapped := s.guardedInput.MapEvent(protocol.InputEvent{Kind: protocol.InputMouseMove, X: x, Y: y})
	s.captureMu.RLock()
	captureID := s.activeDisplay
	s.captureMu.RUnlock()
	return windowdrop.Point{X: x, Y: y, VX: mapped.X, VY: mapped.Y, CaptureID: captureID}
}

func (s *Server) probeWindow(ctx context.Context, x, y float64) windowdrop.Result {
	prober := s.windowDropDeps().prober
	if prober == nil {
		return windowdrop.None()
	}
	res, err := prober.Probe(ctx, s.windowDropPoint(x, y))
	if err != nil {
		return windowdrop.None()
	}
	return windowdrop.Normalize(res)
}

func (s *Server) handleRoomWindowProbe(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	var req protocol.WindowProbeRequest
	if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 1024), &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid probe request")
		return
	}
	if !validDropPoint(req.X, req.Y) {
		writeError(w, http.StatusBadRequest, "invalid_request", "coordinates must be normalized in [0, 1]")
		return
	}
	d := s.windowDropDeps()
	if !d.limiter.Allow(room.ID+"\x00"+participant.ID, time.Now()) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many window probes")
		return
	}
	if !s.windowDropAllowed(r.Context(), room.ID, participant.ID) {
		writeWindowDropRefusal(w)
		return
	}
	res := windowdrop.None()
	if s.windowDropZoneEnabled() {
		res = s.probeWindow(r.Context(), req.X, req.Y)
	}
	writeJSON(w, http.StatusOK, protocol.WindowProbeResponse{Kind: string(res.Kind), Label: res.Label})
}

var (
	errWindowDropStaging = errors.New("window drop files are not staged")
	errWindowDropTarget  = errors.New("no window at the drop point")
	errWindowDropControl = errors.New("control ended before the paste")
)

func (s *Server) handleRoomWindowDrop(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	var req protocol.WindowDropRequest
	if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 16*1024), &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid window drop request")
		return
	}
	if !validDropPoint(req.X, req.Y) || len(req.TransferIDs) == 0 || len(req.TransferIDs) > windowDropMaxFiles {
		writeError(w, http.StatusBadRequest, "invalid_request", "a drop needs 1 to 64 transfers and normalized coordinates")
		return
	}
	if !s.windowDropAllowed(r.Context(), room.ID, participant.ID) {
		writeWindowDropRefusal(w)
		return
	}
	if !s.windowDropZoneEnabled() {
		writeError(w, http.StatusForbidden, "window_drop_unavailable", "window drops are not available on this host")
		return
	}
	n, err := s.pasteIntoWindow(r.Context(), room.ID, participant.ID, req)
	switch {
	case errors.Is(err, errWindowDropControl):
		writeWindowDropRefusal(w)
		return
	case errors.Is(err, errWindowDropStaging):
		writeError(w, http.StatusConflict, "transfer_not_ready", err.Error())
		return
	case errors.Is(err, errWindowDropTarget):
		writeError(w, http.StatusConflict, "window_unavailable", err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "window_drop_failed", "the files could not be pasted; they are still available to download")
		return
	}
	s.recordAudit(r.Context(), room.ID, participant.ID, "file.window_drop", map[string]any{"files": n})
	writeJSON(w, http.StatusOK, protocol.WindowDropResponse{Pasted: n})
}

// pasteIntoWindow puts the staged files on the host clipboard, clicks once at
// the drop point to focus the window there, and sends the paste shortcut.
func (s *Server) pasteIntoWindow(ctx context.Context, roomID, actor string, req protocol.WindowDropRequest) (int, error) {
	d := s.windowDropDeps()
	d.dropMu.Lock()
	defer d.dropMu.Unlock()

	grant := s.inputGuard.GrantDone(actor)
	paths := make([]string, 0, len(req.TransferIDs))
	seen := make(map[string]bool, len(req.TransferIDs))
	for _, id := range req.TransferIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return 0, errWindowDropStaging
		}
		seen[id] = true
		tr, err := s.files.GetTransfer(id)
		if err != nil || tr.RoomID != roomID || canonicalActorID(tr.SenderPeerID) != canonicalActorID(actor) ||
			tr.Destination != string(files.DestinationWindow) || tr.Status != files.StatusCompleted ||
			tr.DeliveredPath == "" || tr.DeliveryError != "" || !s.files.IsCompleted(id) {
			return 0, errWindowDropStaging
		}
		paths = append(paths, tr.DeliveredPath)
	}
	if s.probeWindow(ctx, req.X, req.Y).Kind != windowdrop.KindApp {
		return 0, errWindowDropTarget
	}
	writer, ok := s.clipboardSyncer.(clipboard.FileSyncer)
	if !ok {
		return 0, errWindowDropStaging
	}
	// Staging and the window/console probes can block. Do not replace
	// the clipboard on the authority of a grant that ended meanwhile.
	if grant == nil || !s.windowDropAllowed(ctx, roomID, actor) || s.inputGuard.GrantDone(actor) != grant {
		return 0, errWindowDropControl
	}
	// Mark BEFORE writing so the clipboard watcher never echoes these files.
	for _, p := range paths {
		s.markDeliveredClipboardPath(p)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	err := writer.WriteFiles(writeCtx, paths)
	cancel()
	if err != nil {
		return 0, err
	}

	if !s.windowDropAllowed(ctx, roomID, actor) || s.inputGuard.GrantDone(actor) != grant {
		return 0, errWindowDropControl
	}
	for _, ev := range []protocol.InputEvent{
		{Kind: protocol.InputMouseMove, X: req.X, Y: req.Y},
		{Kind: protocol.InputMouseButton, X: req.X, Y: req.Y, Button: protocol.MouseLeft, Pressed: true},
		{Kind: protocol.InputMouseButton, X: req.X, Y: req.Y, Button: protocol.MouseLeft},
	} {
		if err := s.guardedInput.InjectForPeer(ctx, actor, ev); err != nil {
			s.releaseWindowDropInput(ctx, actor)
			return 0, err
		}
	}
	if err := d.sleep(ctx, windowDropPasteDelay); err != nil {
		return 0, err
	}
	if !s.windowDropAllowed(ctx, roomID, actor) || s.inputGuard.GrantDone(actor) != grant {
		return 0, errWindowDropControl
	}
	mods := []string{d.pasteMod}
	if err := s.guardedInput.InjectForPeer(ctx, actor, protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: hidKeyV, Modifiers: mods}); err != nil {
		s.releaseWindowDropInput(ctx, actor)
		return 0, err
	}
	if err := s.guardedInput.InjectForPeer(ctx, actor, protocol.InputEvent{Kind: protocol.InputKeyUp, HIDCode: hidKeyV, Modifiers: mods}); err != nil {
		s.releaseWindowDropInput(ctx, actor)
		return 0, err
	}
	return len(paths), nil
}

func (s *Server) releaseWindowDropInput(ctx context.Context, actor string) {
	_ = s.guardedInput.InjectForPeer(context.WithoutCancel(ctx), actor, protocol.InputEvent{Kind: protocol.InputReleaseAll})
}
