package signaling

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/display"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

// displayMatchRestoreDelay is how long a matched display keeps the viewer's
// mode after the last viewer of the matching room leaves. Tests shorten it.
var displayMatchRestoreDelay = 3 * time.Second

const displayMatchTimeout = 10 * time.Second

var errSharedDisplayAmbiguous = errors.New("shared display is ambiguous")

// displayMatchShutdownTimeout bounds the restore that runs while the engine
// stops, so a stuck display driver cannot hold the exit.
const displayMatchShutdownTimeout = 5 * time.Second

// displayMatchRecord remembers the mode a display had before the first
// "Match my screen", and the mode that match applied. Every room that asked
// for the applied mode holds the record: the display goes back only when the
// last of them has no viewers left, or when one of them restores it by hand.
type displayMatchRecord struct {
	displayID string
	// roomID is the room that last changed the mode; it labels the audit entry.
	roomID   string
	rooms    map[string]struct{}
	original display.Mode
	applied  display.Mode
	gen      uint64
	timer    *time.Timer
}

func (r *displayMatchRecord) holds(roomID string) bool {
	_, ok := r.rooms[roomID]
	return ok
}

func (r *displayMatchRecord) hold(roomID string) {
	if r.rooms == nil {
		r.rooms = make(map[string]struct{})
	}
	r.rooms[roomID] = struct{}{}
}

// canMatchHostDisplay limits "Match my screen" to a remote participant who
// currently holds input control of the host's shared screen in this room. Such
// a viewer could already change the resolution by hand.
func (s *Server) canMatchHostDisplay(roomID, peerID string) bool {
	actor := canonicalActorID(peerID)
	if roomID == "" || actor == "" || actor == hostParticipantID || s.manager == nil || s.inputGuard == nil {
		return false
	}
	s.roomCtrlMu.RLock()
	st := s.roomCtrl[roomID]
	peerShare := st != nil && st.activeSharerID != "" && st.activeSharerID != hostParticipantID
	s.roomCtrlMu.RUnlock()
	if peerShare {
		return false
	}
	_, p, err := s.manager.lookupRoomMember(roomID, actor)
	return err == nil && p.ID != "" && p.Role != protocol.RoleHost &&
		p.ApprovalState == protocol.ApprovalApproved && p.InputGranted && s.inputGuard.CanInject(actor)
}

// sharedManagedDisplay resolves the display-manager entry for the display the
// host is currently capturing.
func (s *Server) sharedManagedDisplay(ctx context.Context) (display.Display, error) {
	d, _, err := s.sharedManagedDisplayStatus(ctx)
	return d, err
}

func (s *Server) sharedManagedDisplayStatus(ctx context.Context) (display.Display, display.Status, error) {
	status, err := s.managedDisplayStatus(ctx, false)
	if err != nil {
		return display.Display{}, status, err
	}
	if len(status.Displays) == 0 {
		return display.Display{}, status, display.ErrUnsupported
	}
	s.captureMu.RLock()
	captureID := s.captureReq.DisplayID
	if captureID == "" {
		captureID = s.activeDisplay
	}
	s.captureMu.RUnlock()
	if captureID != "" {
		for _, d := range status.Displays {
			if d.ID == captureID || (d.CaptureID != "" && d.CaptureID == captureID) || capture.MacDisplayMatches(captureID, d.ID) {
				return d, status, nil
			}
		}
	}
	if len(status.Displays) == 1 {
		return status.Displays[0], status, nil
	}
	// Capture and display-manager IDs differ on Windows and Linux. Fall back to
	// the one managed display whose current size equals the captured output.
	if captureID != "" && s.capturer != nil {
		if outputs, err := s.capturer.ListDisplays(ctx); err == nil {
			for _, out := range outputs {
				if out.ID != captureID {
					continue
				}
				var found []display.Display
				for _, d := range status.Displays {
					if d.Current.Width == out.Width && d.Current.Height == out.Height {
						found = append(found, d)
					}
				}
				if len(found) == 1 {
					return found[0], status, nil
				}
			}
		}
	}
	return display.Display{}, status, errSharedDisplayAmbiguous
}

// exactDisplayMode returns an advertised mode with exactly the requested size
// and scale, preferring the display's current refresh rate and otherwise the
// highest one. It never approximates.
func exactDisplayMode(d display.Display, req protocol.DisplayMatchRequest) (display.Mode, bool) {
	var best display.Mode
	found := false
	for _, m := range d.Modes {
		if m.Width != req.Width || m.Height != req.Height || m.Scale != req.Scale {
			continue
		}
		if math.Abs(m.RefreshHz-d.Current.RefreshHz) < 0.1 {
			return m, true
		}
		if !found || m.RefreshHz > best.RefreshHz {
			best, found = m, true
		}
	}
	return best, found
}

func sameDisplayMode(a, b display.Mode) bool {
	return a.Width == b.Width && a.Height == b.Height && a.Scale == b.Scale && math.Abs(a.RefreshHz-b.RefreshHz) < 0.1
}

func displayMatchResult(status string, m display.Mode, message string) protocol.DisplayMatchResult {
	return protocol.DisplayMatchResult{
		Status:    status,
		Width:     m.Width,
		Height:    m.Height,
		Scale:     m.Scale,
		RefreshHz: m.RefreshHz,
		Message:   message,
	}
}

// matchHostDisplay sets the shared host display to the viewer's screen size
// when the display advertises that exact mode.
func (s *Server) matchHostDisplay(ctx context.Context, roomID, peerID string, req protocol.DisplayMatchRequest) protocol.DisplayMatchResult {
	if !s.canMatchHostDisplay(roomID, peerID) {
		return protocol.DisplayMatchResult{Status: "refused", Message: "Only a participant who is controlling the host screen can change its display."}
	}
	want := display.Mode{Width: req.Width, Height: req.Height, Scale: req.Scale, RefreshHz: 60}
	if err := want.Validate(); err != nil {
		return protocol.DisplayMatchResult{Status: "invalid", Message: "Your screen size cannot be used as a host display mode."}
	}
	if s.displayManager == nil {
		return protocol.DisplayMatchResult{Status: "unsupported", Message: "This host cannot change display modes."}
	}
	if !s.displayDriverMu.TryRLock() {
		return protocol.DisplayMatchResult{Status: "busy", Message: "Another display operation is in progress."}
	}
	defer s.displayDriverMu.RUnlock()
	ctx, cancel := context.WithTimeout(ctx, displayMatchTimeout)
	defer cancel()

	s.displayMatchMu.Lock()
	defer s.displayMatchMu.Unlock()

	d, status, err := s.sharedManagedDisplayStatus(ctx)
	if errors.Is(err, errSharedDisplayAmbiguous) {
		return protocol.DisplayMatchResult{Status: "unsupported", Message: "The host could not tell which display is being shared."}
	}
	if err != nil {
		return protocol.DisplayMatchResult{Status: "unsupported", Message: "This host cannot change display modes."}
	}
	if !status.CanSetMode {
		return protocol.DisplayMatchResult{Status: "unsupported", CanCreateVirtual: status.CanCreate, Message: "This host cannot change display modes."}
	}
	mode, ok := exactDisplayMode(d, req)
	if !ok {
		res := displayMatchResult("no_exact_mode", display.Mode{Width: req.Width, Height: req.Height, Scale: req.Scale}, "The shared host display has no mode that exactly matches your screen.")
		res.CanCreateVirtual = status.CanCreate
		return res
	}

	rec := s.displayMatches[d.ID]
	if rec != nil {
		// A new match supersedes any pending restore.
		rec.gen++
		if rec.timer != nil {
			rec.timer.Stop()
			rec.timer = nil
		}
		// Someone changed the mode by other means since the last match; that
		// mode is what a later restore should return to.
		if !sameDisplayMode(d.Current, rec.applied) {
			rec.original = d.Current
		}
	}
	if sameDisplayMode(d.Current, mode) {
		if rec != nil {
			// This room now relies on the mode too. The room that changed the
			// display keeps its own hold, so either can still restore it.
			rec.hold(roomID)
		}
		res := displayMatchResult("already_matched", mode, "")
		res.Restorable = rec != nil
		return res
	}
	if err := s.displayManager.SetMode(ctx, d.ID, mode); err != nil {
		return protocol.DisplayMatchResult{Status: "failed", Message: "The host could not apply the display mode."}
	}
	if rec == nil {
		rec = &displayMatchRecord{displayID: d.ID, original: d.Current}
		if s.displayMatches == nil {
			s.displayMatches = make(map[string]*displayMatchRecord)
		}
		s.displayMatches[d.ID] = rec
	}
	rec.roomID = roomID
	rec.hold(roomID)
	rec.applied = mode
	s.invalidateCapturerDisplayCache()
	s.recordAudit(ctx, roomID, canonicalActorID(peerID), "display.matched", map[string]any{"display_id": d.ID, "mode": mode})
	res := displayMatchResult("applied", mode, "")
	res.Restorable = true
	return res
}

// restoreHostDisplayForRoom immediately restores every display matched from
// this room. It uses the same authorization as matching.
func (s *Server) restoreHostDisplayForRoom(ctx context.Context, roomID, peerID string) protocol.DisplayMatchResult {
	if !s.canMatchHostDisplay(roomID, peerID) {
		return protocol.DisplayMatchResult{Status: "refused", Message: "Only a participant who is controlling the host screen can change its display."}
	}
	if s.displayManager == nil {
		return protocol.DisplayMatchResult{Status: "nothing_to_restore"}
	}
	if !s.displayDriverMu.TryRLock() {
		return protocol.DisplayMatchResult{Status: "busy", Message: "Another display operation is in progress."}
	}
	defer s.displayDriverMu.RUnlock()
	ctx, cancel := context.WithTimeout(ctx, displayMatchTimeout)
	defer cancel()

	s.displayMatchMu.Lock()
	defer s.displayMatchMu.Unlock()
	result := protocol.DisplayMatchResult{Status: "nothing_to_restore"}
	for _, rec := range s.displayMatches {
		if !rec.holds(roomID) {
			continue
		}
		switch outcome := s.restoreDisplayMatchLocked(ctx, rec, canonicalActorID(peerID)); outcome {
		case "restored":
			result = displayMatchResult("restored", rec.original, "")
		case "changed_elsewhere":
			if result.Status != "restored" {
				result = protocol.DisplayMatchResult{Status: outcome, Message: "The host display was changed since the match, so it was left as is."}
			}
		case "failed":
			return protocol.DisplayMatchResult{Status: outcome, Message: "The host could not restore the display mode."}
		}
	}
	return result
}

// restoreDisplayMatchLocked puts a matched display back to its original mode,
// unless its mode was changed by other means after the match. The record is
// dropped either way. Callers hold displayMatchMu.
func (s *Server) restoreDisplayMatchLocked(ctx context.Context, rec *displayMatchRecord, actor string) string {
	if s.displayMatches[rec.displayID] == rec {
		delete(s.displayMatches, rec.displayID)
	}
	rec.gen++
	if rec.timer != nil {
		rec.timer.Stop()
		rec.timer = nil
	}
	status, err := s.displayManager.Status(ctx)
	if err != nil {
		return "failed"
	}
	for _, d := range status.Displays {
		if d.ID != rec.displayID {
			continue
		}
		if !sameDisplayMode(d.Current, rec.applied) {
			return "changed_elsewhere"
		}
		if sameDisplayMode(d.Current, rec.original) {
			return "restored"
		}
		if err := s.displayManager.SetMode(ctx, rec.displayID, rec.original); err != nil {
			return "failed"
		}
		s.invalidateCapturerDisplayCache()
		s.recordAudit(ctx, rec.roomID, actor, "display.match_restored", map[string]any{"display_id": rec.displayID, "mode": rec.original})
		return "restored"
	}
	return "nothing_to_restore"
}

// roomHasApprovedViewers reports whether any non-host participant is still
// approved in an open room.
func (s *Server) roomHasApprovedViewers(roomID string) bool {
	if s.manager == nil {
		return false
	}
	room, err := s.manager.GetRoom(roomID)
	if err != nil || room.Closed {
		return false
	}
	for _, p := range room.Participants {
		if p.Role != protocol.RoleHost && p.ApprovalState == protocol.ApprovalApproved {
			return true
		}
	}
	return false
}

// scheduleDisplayMatchRestore arms a delayed restore for displays matched from
// roomID once the room has no viewers left. Each call supersedes earlier timers.
// The timer decides: a room keeps its hold until the delay has passed, so a
// viewer who drops and rejoins within it keeps the matched mode.
func (s *Server) scheduleDisplayMatchRestore(roomID string) {
	if roomID == "" || s.roomHasApprovedViewers(roomID) {
		return
	}
	s.displayMatchMu.Lock()
	defer s.displayMatchMu.Unlock()
	for id, rec := range s.displayMatches {
		if !rec.holds(roomID) {
			continue
		}
		rec.gen++
		if rec.timer != nil {
			rec.timer.Stop()
		}
		displayID, gen := id, rec.gen
		rec.timer = time.AfterFunc(displayMatchRestoreDelay, func() {
			s.fireDisplayMatchRestore(displayID, gen)
		})
	}
}

func (s *Server) fireDisplayMatchRestore(displayID string, gen uint64) {
	if !s.displayDriverMu.TryRLock() {
		// A display operation is running; try again shortly.
		s.displayMatchMu.Lock()
		if rec := s.displayMatches[displayID]; rec != nil && rec.gen == gen {
			rec.timer = time.AfterFunc(time.Second, func() { s.fireDisplayMatchRestore(displayID, gen) })
		}
		s.displayMatchMu.Unlock()
		return
	}
	defer s.displayDriverMu.RUnlock()
	s.displayMatchMu.Lock()
	defer s.displayMatchMu.Unlock()
	rec := s.displayMatches[displayID]
	if rec == nil || rec.gen != gen {
		return
	}
	rec.timer = nil
	// Rooms whose viewers have all left give up their hold. The display goes
	// back only when no room is left that still relies on the matched mode.
	for roomID := range rec.rooms {
		if !s.roomHasApprovedViewers(roomID) {
			delete(rec.rooms, roomID)
		}
	}
	if len(rec.rooms) > 0 {
		// A viewer rejoined, or another room still uses the mode; the next
		// departure arms a new timer.
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), displayMatchTimeout)
	defer cancel()
	s.restoreDisplayMatchLocked(ctx, rec, "host")
}

// restoreDisplayMatchesOnShutdown puts every matched display back before the
// engine stops. A pending delayed restore would otherwise be lost with the
// process and leave the host's monitor in a viewer's mode. It runs before the
// display manager closes and never waits longer than its own timeout.
func (s *Server) restoreDisplayMatchesOnShutdown() {
	s.displayMatchMu.Lock()
	defer s.displayMatchMu.Unlock()
	if len(s.displayMatches) == 0 {
		return
	}
	pending := make([]*displayMatchRecord, 0, len(s.displayMatches))
	for _, rec := range s.displayMatches {
		pending = append(pending, rec)
	}
	if s.displayManager == nil {
		for _, rec := range pending {
			rec.gen++
			if rec.timer != nil {
				rec.timer.Stop()
				rec.timer = nil
			}
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), displayMatchShutdownTimeout)
	defer cancel()
	for _, rec := range pending {
		// Stops the record's timer, drops the record, and leaves a mode the
		// user changed by other means alone.
		s.restoreDisplayMatchLocked(ctx, rec, "host")
	}
}
