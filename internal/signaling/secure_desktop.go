package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

type secureDesktopStatus struct {
	LockedPointerOnly     bool   `json:"locked_pointer_only,omitempty"`
	RemoteUnlockSupported bool   `json:"remote_unlock_supported"`
	RemoteUnlockEnabled   bool   `json:"remote_unlock_enabled"`
	LockedControl         string `json:"locked_control"`
	ConsoleSession        string `json:"console_session,omitempty"`
	Platform              string `json:"platform"`
	Supported             bool   `json:"supported"`
	Installed             bool   `json:"installed"`
	Ready                 bool   `json:"ready"`
	Active                bool   `json:"active"`
	ApprovalRequired      bool   `json:"approval_required"`
	Hint                  string `json:"hint,omitempty"`
}

type secureDesktopController interface {
	status(context.Context) secureDesktopStatus
	configure(context.Context, string) error
	acquire(context.Context, string) error
	revoke(context.Context) error
	wrapInjector(input.Injector) input.Injector
	wrapCapturer(capture.Capturer) capture.Capturer
	close() error
}

type explicitControlController interface{ requiresExplicitControl() }

func (s *Server) dropLockedGrantOnTransportEnd(participantID string) bool {
	if _, protected := s.secureDesktop.(explicitControlController); !protected {
		return false
	}
	return s.inputGuard.DropLockedGrant(participantID)
}

func (s *Server) desktopCursorAllowed(ctx context.Context) bool {
	if _, protected := s.secureDesktop.(explicitControlController); !protected {
		return true
	}
	policy, ok := s.secureDesktop.(interface{ desktopCursorAllowed(context.Context) bool })
	return ok && policy.desktopCursorAllowed(ctx)
}

type secureDesktopTopologyProvider interface{ topology(context.Context) string }

func (s *Server) handleSecureDesktop(w http.ResponseWriter, r *http.Request) {
	if !s.requireLocalAdmin(w, r, true) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPost {
		var req struct {
			Action string `json:"action"`
		}
		if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 1024), &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		switch req.Action {
		case "install", "remove", "settings", "unlock_on", "unlock_off":
		default:
			writeError(w, http.StatusBadRequest, "invalid_action", "action must be install, remove, settings, unlock_on, or unlock_off")
			return
		}
		if !requireLoopbackOwner(w, r) {
			return
		}
		if s.secureDesktop == nil {
			writeError(w, http.StatusNotImplemented, "secure_desktop_unsupported", "secure desktop services are unavailable on this platform")
			return
		}
		if req.Action == "unlock_on" || req.Action == "unlock_off" {
			if _, protected := s.secureDesktop.(explicitControlController); !protected {
				writeError(w, http.StatusNotImplemented, "remote_unlock_unsupported", "remote unlock is not available on this host")
				return
			}
			if req.Action == "unlock_on" {
				if _, native := s.secureDesktop.(nativeSignIn); native {
					if !s.secureConfigMu.TryLock() {
						writeError(w, http.StatusConflict, "setup_in_progress", "Finish system service setup first.")
						return
					}
					defer s.secureConfigMu.Unlock()
					checkCtx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
					st := s.secureDesktop.status(checkCtx)
					cancel()
					if !st.Ready || (st.Platform == "windows" && !st.Installed) || st.ConsoleSession != consoleDesktop {
						writeError(w, http.StatusConflict, "remote_unlock_not_ready", "Check input permissions and enable Remote unlock from the unlocked local desktop.")
						return
					}
				}
			}
			auditCtx := context.WithoutCancel(r.Context())
			if err := s.setRemoteUnlock(req.Action == "unlock_on"); err != nil {
				if req.Action == "unlock_off" {
					s.recordAudit(auditCtx, "", "host@loopback", "secure_desktop.unlock_off", map[string]any{"saved": false})
				}
				writeError(w, http.StatusInternalServerError, "persist_failed", "the remote unlock setting could not be saved")
				return
			}
			s.recordAudit(auditCtx, "", "host@loopback", "secure_desktop."+req.Action, nil)
			s.notifySecureDesktopChange(r.Context())
			s.writeSecureDesktopStatus(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		s.secureConfigMu.Lock()
		var err error
		if _, windows := s.secureDesktop.(secureAttentionSender); windows && req.Action == "remove" && s.inputGuard.RemoteUnlockEnabled() {
			err = s.setRemoteUnlock(false)
		}
		if err == nil {
			err = s.secureDesktop.configure(ctx, req.Action)
		}
		s.secureConfigMu.Unlock()
		s.notifySecureDesktopChange(r.Context())
		if err != nil {
			writeError(w, http.StatusConflict, "secure_desktop_setup_failed", err.Error())
			return
		}
		s.recordAudit(r.Context(), "", "host@loopback", "secure_desktop."+req.Action, nil)
	}
	s.writeSecureDesktopStatus(w, r)
}

func (s *Server) writeSecureDesktopStatus(w http.ResponseWriter, r *http.Request) {
	status := secureDesktopStatus{Platform: runtime.GOOS, Hint: "Secure desktop services are unavailable on this platform."}
	if s.secureDesktop != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		status = s.secureDesktop.status(ctx)
	}
	_, status.RemoteUnlockSupported = s.secureDesktop.(explicitControlController)
	status.RemoteUnlockEnabled = s.inputGuard.RemoteUnlockEnabled()
	if s.signIn != nil && status.ConsoleSession == consoleLocked && status.LockedControl == lockModeFull {
		_, peer := s.privateViewer()
		if !s.signIn.live(s.inputGuard.GrantDone(peer)) {
			status.Ready = false
			status.LockedControl = "none"
			status.Hint = "Waiting for live sign-in video. Keyboard input is paused."
		}
	}
	switch status.LockedControl {
	case lockModePointer, lockModeFull:
	default:
		status.LockedControl = "none"
	}
	writeJSON(w, http.StatusOK, status)
}

const (
	lockModePointer         = "pointer"
	lockModeFull            = "full"
	remoteUnlockFile        = "remote_unlock.json"
	secureDesktopIPCTimeout = 2 * time.Second
)

type remoteUnlockSetting struct {
	RemoteUnlockEnabled bool `json:"remote_unlock_enabled"`
}

func (s *Server) loadRemoteUnlockSetting() {
	if s.settingsDir == "" {
		return
	}
	raw, err := os.ReadFile(filepath.Join(s.settingsDir, remoteUnlockFile))
	if err != nil {
		return
	}
	var setting remoteUnlockSetting
	if json.Unmarshal(raw, &setting) == nil {
		s.inputGuard.SetRemoteUnlock(setting.RemoteUnlockEnabled)
	}
}

func (s *Server) persistRemoteUnlock(enabled bool) error {
	if s.settingsDir == "" {
		return nil
	}
	if err := os.MkdirAll(s.settingsDir, 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(remoteUnlockSetting{RemoteUnlockEnabled: enabled})
	tmp, err := os.CreateTemp(s.settingsDir, remoteUnlockFile+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o600)
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(s.settingsDir, remoteUnlockFile))
}

func (s *Server) setRemoteUnlock(enabled bool) error {
	s.remoteUnlockMu.Lock()
	defer s.remoteUnlockMu.Unlock()
	if !enabled {
		s.inputGuard.SetRemoteUnlock(false)
		s.revokeSecureDesktop()
		if err := s.persistRemoteUnlock(false); err != nil {
			s.refreshSecureDesktopLease()
			return err
		}
		s.refreshSecureDesktopLease()
		return nil
	}
	if err := s.persistRemoteUnlock(true); err != nil {
		return err
	}
	s.inputGuard.SetRemoteUnlock(true)
	s.refreshSecureDesktopLease()
	return nil
}

func (s *Server) leaseMode() string {
	if _, protected := s.secureDesktop.(explicitControlController); protected && s.inputGuard.RemoteUnlockEnabled() {
		return lockModeFull
	}
	return lockModePointer
}

func (s *Server) startSecureDesktop() {
	if s.secureDesktop == nil {
		return
	}
	s.secureStop, s.secureDone = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(s.secureDone)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-s.secureStop:
				return
			case <-ticker.C:
				s.refreshSecureDesktopLease()
			}
		}
	}()
}

type lockedCaptureBlocker interface {
	blockLockedCapture(context.Context, bool)
}

func applyLockedSessionLease(ctx context.Context, ctrl secureDesktopController, acquire bool, mode string, onlookers bool) {
	blocker, _ := ctrl.(lockedCaptureBlocker)
	if acquire {
		if blocker != nil {
			blocker.blockLockedCapture(ctx, onlookers)
		}
		_ = ctrl.acquire(ctx, mode)
		return
	}
	_ = ctrl.revoke(ctx)
	if blocker != nil {
		blocker.blockLockedCapture(ctx, onlookers)
	}
}

func (s *Server) refreshSecureDesktopLease() {
	if s.secureDesktop == nil {
		return
	}
	s.secureLeaseMu.Lock()
	defer s.secureLeaseMu.Unlock()
	if s.secureStop != nil {
		select {
		case <-s.secureStop:
			return
		default:
		}
	}
	_, explicitOnly := s.secureDesktop.(explicitControlController)
	if _, native := s.secureDesktop.(nativeSignIn); native {
		ctx, cancel := context.WithTimeout(context.Background(), secureDesktopIPCTimeout)
		defer cancel()
		if s.signIn != nil {
			s.signIn.invalidateFrame(true)
		}
		if _, peer := s.privateViewer(); peer != "" {
			if err := s.secureDesktop.acquire(ctx, lockModeFull); err == nil {
				return
			}
		}
		s.withdrawSignIn(ctx)
		return
	}
	mode := s.leaseMode()
	allowed, controlling, onlookers := false, false, false
	for _, room := range s.manager.ListRooms() {
		if room.Closed {
			continue
		}
		for _, p := range room.Participants {
			if p.Role != protocol.RoleHost && p.ApprovalState == protocol.ApprovalApproved && !s.inputGuard.CanUnlock(p.ID) {
				onlookers = true
			}
		}
	}
	for _, room := range s.manager.ListRooms() {
		if room.Closed {
			continue
		}
		for _, p := range room.Participants {
			if p.Role != protocol.RoleHost && p.ApprovalState == protocol.ApprovalApproved && p.InputGranted && s.inputGuard.CanInject(p.ID) {
				controlling = true
				if !explicitOnly {
					allowed = true
					continue
				}
				eligible := s.inputGuard.CanInjectLocked(p.ID)
				if mode == lockModeFull {
					eligible = s.inputGuard.CanUnlock(p.ID)
				}
				if eligible {
					allowed = true
					break
				}
			}
		}
		if allowed && (explicitOnly || mode == lockModeFull) {
			break
		}
	}
	if s.hub != nil && s.hub.nonOwnerHostConnected() {
		onlookers = true
	}
	if s.localShareCount.Load() > 0 {
		onlookers = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), secureDesktopIPCTimeout)
	defer cancel()
	applyLockedSessionLease(ctx, s.secureDesktop, allowed, mode, onlookers)
	if controlling {
		if provider, ok := s.secureDesktop.(secureDesktopTopologyProvider); ok {
			fingerprint := provider.topology(ctx)
			if fingerprint != s.secureTopology {
				s.secureTopology = fingerprint
				s.captureMu.Lock()
				displayID := s.activeDisplay
				s.captureCapsAt = time.Time{}
				s.captureMu.Unlock()
				if invalidator, ok := s.capturer.(interface{ InvalidateDisplayCache() }); ok {
					invalidator.InvalidateDisplayCache()
				}
				s.updateInputDisplayMapping(ctx, displayID)
			}
		}
	}
}

func (s *Server) prepareUnlockAuthorization() {
	lost, ok := s.secureDesktop.(interface{ leaseLost() bool })
	if !ok {
		return
	}
	s.secureLeaseMu.Lock()
	defer s.secureLeaseMu.Unlock()
	if lost.leaseLost() {
		ctx, cancel := context.WithTimeout(context.Background(), secureDesktopIPCTimeout)
		defer cancel()
		_ = s.secureDesktop.revoke(ctx)
	}
}

func (s *Server) renewUnlockAuthorization() {
	s.refreshSecureDesktopLease()
	if waker, ok := s.secureDesktop.(interface{ wake(context.Context) }); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		waker.wake(ctx)
		cancel()
	}
}

func (s *Server) withdrawSignIn(ctx context.Context) {
	_ = s.secureDesktop.revoke(ctx)
	if s.signIn != nil {
		s.signIn.clearFrame()
	}
}

func (s *Server) revokeSecureDesktop() {
	if s.secureDesktop == nil {
		return
	}
	s.secureLeaseMu.Lock()
	defer s.secureLeaseMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s.withdrawSignIn(ctx)
}

func (s *Server) closeSecureDesktop() {
	s.secureClose.Do(func() {
		if s.secureStop != nil {
			close(s.secureStop)
			<-s.secureDone
		}
		s.revokeSecureDesktop()
		if s.secureDesktop != nil {
			_ = s.secureDesktop.close()
		}
	})
}

var errUnsupportedSecureAction = errors.New("this native setup action is unavailable")

func (s *Server) PanicCut(ctx context.Context) error {
	_, _, err := s.executePanicRevoke(ctx, "desktop_panic_cut")
	return err
}

type secureAttentionSender interface {
	sendSecureAttention(context.Context) error
}

var errSecureAttentionUnavailable = errors.New("Ctrl+Alt+Del is available only on Windows hosts with the remote unlock service")

func (s *Server) handleSecureAttention(ctx context.Context, roomID, peerID string, ev protocol.InputEvent) error {
	if err := ev.Validate(); err != nil {
		return err
	}
	sender, ok := s.secureDesktop.(secureAttentionSender)
	err := errSecureAttentionUnavailable
	if ok {
		err = input.ErrPermissionDenied
		if grant := s.inputGuard.GrantDone(peerID); grant != nil && s.inputGuard.CanUnlock(peerID) {
			s.refreshSecureDesktopLease()
			s.secureLeaseMu.Lock()
			visible := true
			if s.signIn != nil && s.signIn.controller.consoleState(ctx, true) != consoleDesktop {
				visible = s.signIn.controller.fullLease() && s.signIn.live(grant) &&
					roomID == s.hostCaptureRoom() && s.hostCaptureFor(roomID)
			}
			room, viewer := s.privateViewer()
			if visible && room == roomID && viewer == peerID && ctx.Err() == nil &&
				s.canDispatchInput(roomID, peerID) && s.inputGuard.CanUnlock(peerID) && s.inputGuard.GrantDone(peerID) == grant {
				err = sender.sendSecureAttention(ctx)
			}
			s.secureLeaseMu.Unlock()
		}
	}
	s.recordAudit(context.WithoutCancel(ctx), roomID, peerID, "input.secure_attention", map[string]any{"sent": err == nil})
	if err != nil {
		granted := s.inputGuard.CanInject(peerID)
		s.sendControlToPeer(ctx, roomID, peerID, protocol.ControlMessage{
			Kind:         "input_denied",
			InputGranted: &granted,
			Reason:       "secure_attention_unavailable",
			SentAt:       time.Now().UTC(),
		})
		return err
	}
	return nil
}

type secureAttentionCache struct {
	mu    sync.Mutex
	at    time.Time
	ready bool
}

const secureAttentionCacheTTL = 10 * time.Second

func (s *Server) notifySecureDesktopChange(ctx context.Context) {
	if _, ok := s.secureDesktop.(secureAttentionSender); !ok {
		return
	}
	s.secureAttention.mu.Lock()
	s.secureAttention.at = time.Time{}
	s.secureAttention.mu.Unlock()
	for _, room := range s.manager.ListRooms() {
		s.broadcastRoomShareState(ctx, room.ID)
	}
}

func (s *Server) secureAttentionReady(roomID string) bool {
	if _, ok := s.secureDesktop.(secureAttentionSender); !ok || !s.inputGuard.RemoteUnlockEnabled() {
		return false
	}
	if room, peer := s.privateViewer(); peer == "" || room != roomID {
		return false
	}
	c := &s.secureAttention
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && time.Since(c.at) < secureAttentionCacheTTL {
		return c.ready
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	st := s.secureDesktop.status(ctx)
	c.ready, c.at = st.Installed && st.Ready, time.Now()
	return c.ready
}
