package signaling

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/display"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

var displayMatchRestoreDelay = 3 * time.Second

const (
	displayMatchTimeout         = 10 * time.Second
	displayMatchShutdownTimeout = 5 * time.Second
)

var errSharedDisplayAmbiguous = errors.New("shared display is ambiguous")

type displayMatchStore struct {
	mu      sync.Mutex
	records map[string]*displayMatchRecord
}

func (d *displayMatchStore) withLock(fn func(records map[string]*displayMatchRecord)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.records == nil {
		d.records = make(map[string]*displayMatchRecord)
	}
	fn(d.records)
}

type displayMatchRecord struct {
	displayID string
	roomID    string
	rooms     map[string]struct{}
	original  display.Mode
	applied   display.Mode
	gen       uint64
	timer     *time.Timer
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
	if matched, ok := s.matchManagedDisplayByCapturedSize(ctx, captureID, status.Displays); ok {
		return matched, status, nil
	}
	return display.Display{}, status, errSharedDisplayAmbiguous
}

func (s *Server) matchManagedDisplayByCapturedSize(ctx context.Context, captureID string, displays []display.Display) (display.Display, bool) {
	if captureID == "" || s.capturer == nil {
		return display.Display{}, false
	}
	outputs, err := s.capturer.ListDisplays(ctx)
	if err != nil {
		return display.Display{}, false
	}
	for _, out := range outputs {
		if out.ID != captureID {
			continue
		}
		var found []display.Display
		for _, d := range displays {
			if d.Current.Width == out.Width && d.Current.Height == out.Height {
				found = append(found, d)
			}
		}
		if len(found) == 1 {
			return found[0], true
		}
	}
	return display.Display{}, false
}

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

	var out protocol.DisplayMatchResult
	s.displayMatches.withLock(func(records map[string]*displayMatchRecord) {
		d, status, err := s.sharedManagedDisplayStatus(ctx)
		if errors.Is(err, errSharedDisplayAmbiguous) {
			out = protocol.DisplayMatchResult{Status: "unsupported", Message: "The host could not tell which display is being shared."}
			return
		}
		if err != nil {
			out = protocol.DisplayMatchResult{Status: "unsupported", Message: "This host cannot change display modes."}
			return
		}
		if !status.CanSetMode {
			out = protocol.DisplayMatchResult{Status: "unsupported", CanCreateVirtual: status.CanCreate, Message: "This host cannot change display modes."}
			return
		}
		mode, ok := exactDisplayMode(d, req)
		if !ok {
			res := displayMatchResult("no_exact_mode", display.Mode{Width: req.Width, Height: req.Height, Scale: req.Scale}, "The shared host display has no mode that exactly matches your screen.")
			res.CanCreateVirtual = status.CanCreate
			out = res
			return
		}

		rec := records[d.ID]
		if rec != nil {
			rec.gen++
			if rec.timer != nil {
				rec.timer.Stop()
				rec.timer = nil
			}
			if !sameDisplayMode(d.Current, rec.applied) {
				rec.original = d.Current
			}
		}
		if sameDisplayMode(d.Current, mode) {
			if rec != nil {
				rec.hold(roomID)
			}
			res := displayMatchResult("already_matched", mode, "")
			res.Restorable = rec != nil
			out = res
			return
		}
		if err := s.displayManager.SetMode(ctx, d.ID, mode); err != nil {
			out = protocol.DisplayMatchResult{Status: "failed", Message: "The host could not apply the display mode."}
			return
		}
		if rec == nil {
			rec = &displayMatchRecord{displayID: d.ID, original: d.Current}
			records[d.ID] = rec
		}
		rec.roomID = roomID
		rec.hold(roomID)
		rec.applied = mode
		s.invalidateCapturerDisplayCache()
		s.recordAudit(ctx, roomID, canonicalActorID(peerID), "display.matched", map[string]any{"display_id": d.ID, "mode": mode})
		res := displayMatchResult("applied", mode, "")
		res.Restorable = true
		out = res
	})
	return out
}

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

	result := protocol.DisplayMatchResult{Status: "nothing_to_restore"}
	s.displayMatches.withLock(func(records map[string]*displayMatchRecord) {
		for _, rec := range records {
			if !rec.holds(roomID) {
				continue
			}
			switch outcome := s.restoreDisplayMatch(ctx, records, rec, canonicalActorID(peerID)); outcome {
			case "restored":
				result = displayMatchResult("restored", rec.original, "")
			case "changed_elsewhere":
				if result.Status != "restored" {
					result = protocol.DisplayMatchResult{Status: outcome, Message: "The host display was changed since the match, so it was left as is."}
				}
			case "failed":
				result = protocol.DisplayMatchResult{Status: outcome, Message: "The host could not restore the display mode."}
				return
			}
		}
	})
	return result
}

func (s *Server) restoreDisplayMatch(ctx context.Context, records map[string]*displayMatchRecord, rec *displayMatchRecord, actor string) string {
	if records[rec.displayID] == rec {
		delete(records, rec.displayID)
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

func (s *Server) scheduleDisplayMatchRestore(roomID string) {
	if roomID == "" || s.roomHasApprovedViewers(roomID) {
		return
	}
	s.displayMatches.withLock(func(records map[string]*displayMatchRecord) {
		for id, rec := range records {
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
	})
}

func (s *Server) fireDisplayMatchRestore(displayID string, gen uint64) {
	if !s.displayDriverMu.TryRLock() {
		s.displayMatches.withLock(func(records map[string]*displayMatchRecord) {
			if rec := records[displayID]; rec != nil && rec.gen == gen {
				rec.timer = time.AfterFunc(time.Second, func() { s.fireDisplayMatchRestore(displayID, gen) })
			}
		})
		return
	}
	defer s.displayDriverMu.RUnlock()
	s.displayMatches.withLock(func(records map[string]*displayMatchRecord) {
		rec := records[displayID]
		if rec == nil || rec.gen != gen {
			return
		}
		rec.timer = nil
		for roomID := range rec.rooms {
			if !s.roomHasApprovedViewers(roomID) {
				delete(rec.rooms, roomID)
			}
		}
		if len(rec.rooms) > 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), displayMatchTimeout)
		defer cancel()
		s.restoreDisplayMatch(ctx, records, rec, "host")
	})
}

func (s *Server) restoreDisplayMatchesOnShutdown() {
	s.displayMatches.withLock(func(records map[string]*displayMatchRecord) {
		if len(records) == 0 {
			return
		}
		pending := make([]*displayMatchRecord, 0, len(records))
		for _, rec := range records {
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
			s.restoreDisplayMatch(ctx, records, rec, "host")
		}
	})
}
