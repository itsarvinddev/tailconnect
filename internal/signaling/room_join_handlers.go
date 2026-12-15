package signaling

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/directnet"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/notify"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

type pinRateEntry struct {
	failures    int
	lockedUntil time.Time
}

func (s *Server) handleJoinRoom(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var req protocol.JoinRoomRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	var who tailnet.WhoIsIdentity
	if s.node != nil {
		if resolved, err := s.node.WhoIs(r.Context(), r.RemoteAddr); err == nil {
			who = resolved
		}
	}

	participant, err := s.manager.RequestJoin(roomID, req, who.LoginName)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	sessionToken, sessionOK := s.prepareParticipantSession(w, r, roomID, participant.ID)
	if !sessionOK {
		return
	}

	// Unattended own-device / trusted tailnet peer auto-approval.
	// Security invariant: ONLY applies when Tailscale WhoIs cryptographically
	// verified a non-empty tailnet_login AND the caller is not a public guest.
	autoApproved := false
	var existingStored storage.PeerRecord
	hasStored := false
	if who.LoginName != "" {
		existingStored, hasStored = s.findStoredPeerByLogin(r.Context(), who.LoginName)
		if hasStored && existingStored.Trusted && participant.Role != protocol.RoleGuest {
			if approved, appErr := s.manager.approveParticipant(roomID, protocol.ApproveParticipantRequest{
				ParticipantID: participant.ID,
				GrantInput:    existingStored.AllowInputDefault,
			}, s.automaticControlChange(existingStored.AllowInputDefault)); appErr == nil {
				participant = approved
				autoApproved = true
			}
		}
	}

	s.notifyApprovalChange(roomID, participant, "")
	if autoApproved {
		s.syncHostOverlayHUD()
		s.broadcastRoomShareState(r.Context(), roomID)
		s.sendHostNotification(notify.Message{
			Title:   "TailConnect — Trusted Peer Connected",
			Body:    participant.DisplayName + " connected automatically (" + who.LoginName + ").",
			Urgency: notify.UrgencyNormal,
			Key:     "trusted:" + roomID + ":" + participant.ID,
		})
	} else if participant.ApprovalState == protocol.ApprovalPending {
		s.sendHostNotification(notify.Message{
			Title:   "TailConnect — Join Request",
			Body:    participant.DisplayName + " wants to join your session.",
			Urgency: notify.UrgencyNormal,
			Key:     "knock:" + roomID + ":" + participant.ID,
		})
	}
	if s.store != nil {
		peerID := participant.ID
		createdAt := participant.JoinedAt
		trusted := false
		allowInputDefault := false
		if who.LoginName != "" {
			peerID = canonicalTailnetPeerID(who.LoginName)
			if hasStored {
				peerID = existingStored.ID
				trusted = existingStored.Trusted
				allowInputDefault = existingStored.AllowInputDefault
				if !existingStored.CreatedAt.IsZero() {
					createdAt = existingStored.CreatedAt
				}
			}
		}
		_ = s.store.UpsertPeer(r.Context(), storage.PeerRecord{
			ID:                peerID,
			NodeStableID:      who.NodeStableID,
			DisplayName:       participant.DisplayName,
			TailnetLogin:      participant.TailnetLogin,
			Trusted:           trusted,
			AllowInputDefault: allowInputDefault,
			LastSeenAt:        participant.JoinedAt,
			CreatedAt:         createdAt,
		})
		action := "room.join_requested"
		if autoApproved {
			action = "room.participant_auto_approved"
		}
		s.recordAudit(r.Context(), roomID, participant.ID, action, map[string]any{
			"display_name":  participant.DisplayName,
			"role":          participant.Role,
			"tailnet_login": participant.TailnetLogin,
			"grant_input":   participant.InputGranted,
		})
	}
	statusCode := http.StatusAccepted
	if autoApproved {
		statusCode = http.StatusOK
	}
	s.writeParticipantJoinResponse(w, r, statusCode, protocol.JoinRoomResponse{
		SessionToken: sessionToken,
		RoomID:       roomID,
		Participant:  participant,
	})
}

func (s *Server) checkJoinByPINRateLimit(remoteIP string) bool {
	s.pinAttemptsMu.Lock()
	defer s.pinAttemptsMu.Unlock()
	now := time.Now()
	for _, key := range []string{"global", remoteIP} {
		if entry, ok := s.pinAttempts[key]; ok && !entry.lockedUntil.IsZero() && now.Before(entry.lockedUntil) {
			return false
		}
	}
	return true
}

func (s *Server) recordJoinByPINFailure(remoteIP string) bool {
	s.pinAttemptsMu.Lock()
	defer s.pinAttemptsMu.Unlock()
	if s.pinAttempts == nil {
		s.pinAttempts = make(map[string]pinRateEntry)
	}
	now := time.Now()
	if len(s.pinAttempts) > 1024 {
		for k, v := range s.pinAttempts {
			if k != "global" && now.After(v.lockedUntil) {
				delete(s.pinAttempts, k)
			}
		}
	}
	locked := false
	for _, item := range []struct {
		key   string
		limit int
	}{
		{remoteIP, maxFailedPINAttempts},
		{"global", maxFailedPINAttempts * 4},
	} {
		entry := s.pinAttempts[item.key]
		if !entry.lockedUntil.IsZero() && !now.Before(entry.lockedUntil) {
			entry = pinRateEntry{}
		}
		entry.failures++
		if entry.failures >= item.limit {
			entry.lockedUntil = now.Add(pinLockoutWindow)
			locked = true
		}
		s.pinAttempts[item.key] = entry
	}
	return locked
}

func (s *Server) clearJoinByPINFailures(remoteIP string) {
	s.pinAttemptsMu.Lock()
	defer s.pinAttemptsMu.Unlock()
	delete(s.pinAttempts, remoteIP)
	delete(s.pinAttempts, "global")
}

// handleJoinByPIN allows TeamViewer-style joining using only a 6-digit Session
// PIN (without needing to copy-paste a full room_id + token invite URL).
func (s *Server) handleJoinByPIN(w http.ResponseWriter, r *http.Request) {
	var req protocol.JoinByPINRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	cleanPIN := strings.TrimSpace(req.PIN)
	if len(cleanPIN) != 6 {
		writeError(w, http.StatusBadRequest, "invalid_pin", "pin must be a 6-digit code")
		return
	}
	remoteIP := remoteHost(r.RemoteAddr)
	if !s.checkJoinByPINRateLimit(remoteIP) {
		writeError(w, http.StatusTooManyRequests, "pin_locked", ErrTooManyPINAttempts.Error())
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = "Remote User"
	}

	var who tailnet.WhoIsIdentity
	if s.node != nil {
		if resolved, wErr := s.node.WhoIs(r.Context(), r.RemoteAddr); wErr == nil {
			who = resolved
		}
	}
	// Unauthenticated internet/Funnel callers may only discover guest_funnel rooms
	// via 6-digit PIN; private_tailnet and DirectRemote rooms are never exposed.
	isTailnetOrHost, _ := s.isHostRequest(r)
	if !isTailnetOrHost && who.LoginName != "" {
		isTailnetOrHost = true
	}
	room, err := s.manager.FindRoomByPIN(cleanPIN, !isTailnetOrHost)
	if err != nil {
		if s.recordJoinByPINFailure(remoteIP) {
			writeError(w, http.StatusTooManyRequests, "pin_locked", ErrTooManyPINAttempts.Error())
			return
		}
		writeError(w, http.StatusUnauthorized, "invalid_pin", "no active session matches that 6-digit PIN")
		return
	}
	s.clearJoinByPINFailures(remoteIP)

	role := req.Role
	if role == "" {
		if who.LoginName != "" {
			role = protocol.RolePeer
		} else {
			role = protocol.RoleGuest
		}
	}

	participant, err := s.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         cleanPIN,
		DisplayName: displayName,
		Role:        role,
	}, who.LoginName)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	sessionToken, sessionOK := s.prepareParticipantSession(w, r, room.ID, participant.ID)
	if !sessionOK {
		return
	}

	autoApproved := s.maybeAutoApproveTrustedPeer(r.Context(), room.ID, &participant, who)
	s.finalizeJoinNotificationAndAudit(r.Context(), room.ID, participant, who, autoApproved)

	statusCode := http.StatusAccepted
	if autoApproved {
		statusCode = http.StatusOK
	}
	s.writeParticipantJoinResponse(w, r, statusCode, protocol.JoinRoomResponse{
		SessionToken: sessionToken,
		RoomID:       room.ID,
		Token:        room.Token,
		PIN:          room.PIN,
		Participant:  participant,
	})
}

// handleDirectConnectRequest enables TeamViewer-style 1-click "Connect" between
// Desktop Apps on the same Tailscale tailnet. Strictly verifies Tailscale WhoIs
// (or local loopback in dev-local) — public Funnel guests are always rejected.
// Reuses the host's active room or automatically opens a private_tailnet room
// and notifies the host to approve Remote Control or View Only.
func (s *Server) handleDirectConnectRequest(w http.ResponseWriter, r *http.Request) {
	var req protocol.DirectConnectRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	unlock, ok := s.lockDirectCreation(w, r)
	if !ok {
		return
	}
	defer unlock()

	var who tailnet.WhoIsIdentity
	if s.node != nil && !directnet.IsDirectRequest(r) && !tailcatp2p.IsTailcatRequest(r) {
		if resolved, wErr := s.node.WhoIs(r.Context(), r.RemoteAddr); wErr == nil {
			who = resolved
		}
	}

	hostIP := net.ParseIP(remoteHost(r.RemoteAddr))
	isLoopback := hostIP != nil && hostIP.IsLoopback()
	isSelfIP := hostIP != nil && s.node != nil && s.isSelfTailnetIP(hostIP)
	if who.LoginName == "" && !isLoopback && !isSelfIP && !directnet.Authenticated(r) && !tailcatp2p.Authenticated(r) {
		writeError(w, http.StatusForbidden, "tailnet_identity_required", "direct connect requires a verified Tailscale tailnet peer; guests must join using a 6-digit PIN")
		return
	}

	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		if who.DisplayName != "" {
			displayName = who.DisplayName
		} else if who.NodeName != "" {
			displayName = who.NodeName
		} else if who.LoginName != "" {
			displayName = who.LoginName
		} else if tailcatp2p.Authenticated(r) {
			displayName = "Tailcat Peer"
		} else {
			displayName = "Tailnet Peer"
		}
	}

	mode := protocol.RoomModePrivateTailnet
	if directnet.Authenticated(r) {
		mode = protocol.RoomModeDirectNetwork
	} else if tailcatp2p.Authenticated(r) {
		mode = protocol.RoomModeTailcat
	}
	// Reuse the newest active non-direct room or automatically open a private_tailnet room.
	rooms := s.manager.ListRooms()
	var room protocol.Room
	for _, candidate := range rooms {
		if !candidate.DirectRemote && candidate.Mode == mode {
			room = candidate
			break
		}
	}
	if room.ID == "" {
		hostLabel := s.resolveHostDisplayName()
		var createErr error
		room, createErr = s.manager.CreateRoom(protocol.CreateRoomRequest{
			Title:           hostLabel + " Meeting",
			Mode:            mode,
			HostDisplayName: hostLabel,
		})
		if createErr != nil {
			writeManagerError(w, createErr)
			return
		}
		s.recordAudit(r.Context(), room.ID, "p_host", "room.created", map[string]any{
			"title":   room.Title,
			"mode":    room.Mode,
			"trigger": "direct_connect_request",
		})
	}

	role := protocol.RolePeer
	if tailcatp2p.IsTailcatRequest(r) && tailcatp2p.RequireApproval(r) {
		role = protocol.RoleGuest
	}

	participant, err := s.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: displayName,
		Role:        role,
	}, who.LoginName)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	sessionToken, sessionOK := s.prepareParticipantSession(w, r, room.ID, participant.ID)
	if !sessionOK {
		return
	}

	autoApproved := s.maybeAutoApproveTrustedPeer(r.Context(), room.ID, &participant, who)
	s.finalizeJoinNotificationAndAudit(r.Context(), room.ID, participant, who, autoApproved)

	statusCode := http.StatusAccepted
	if autoApproved {
		statusCode = http.StatusOK
	}
	s.writeParticipantJoinResponse(w, r, statusCode, protocol.JoinRoomResponse{
		SessionToken: sessionToken,
		RoomID:       room.ID,
		Token:        room.Token,
		PIN:          room.PIN,
		Participant:  participant,
	})
}

// handleDirectRemoteAccess allows the SAME Tailscale account owner (verified
// cryptographically via Tailscale WhoIs, never public Funnel) to take immediate
// direct remote access of their own device without creating or joining a meeting.
// Automatically starts screen capture, grants input, and shows the native OS
// floating & hideable Remote Control indicator on the controlled display.
func (s *Server) handleDirectRemoteAccess(w http.ResponseWriter, r *http.Request) {
	var req protocol.DirectConnectRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	unlock, ok := s.lockDirectCreation(w, r)
	if !ok {
		return
	}
	creationLocked := true
	defer func() {
		if creationLocked {
			unlock()
		}
	}()

	var who tailnet.WhoIsIdentity
	if s.node != nil && !directnet.IsDirectRequest(r) && !tailcatp2p.IsTailcatRequest(r) {
		if resolved, wErr := s.node.WhoIs(r.Context(), r.RemoteAddr); wErr == nil {
			who = resolved
		}
	}

	hostIP := net.ParseIP(remoteHost(r.RemoteAddr))
	isLoopback := hostIP != nil && hostIP.IsLoopback()
	isSelfIP := hostIP != nil && s.node != nil && s.isSelfTailnetIP(hostIP)
	isOwnLogin := who.LoginName != "" && s.isAllowedHostLogin(who.LoginName)
	tailcatUnattended := tailcatp2p.Authenticated(r) && !tailcatp2p.RequireApproval(r)
	if tailcatp2p.IsTailcatRequest(r) && tailcatp2p.RequireApproval(r) {
		writeError(w, http.StatusForbidden, "approval_required", "this Tailcat host requires approval; send a connection request instead")
		return
	}
	if !isOwnLogin && !isLoopback && !isSelfIP && !directnet.Authenticated(r) && !tailcatUnattended {
		writeError(w, http.StatusForbidden, "own_device_required", "direct remote access is restricted to your own Tailscale account devices")
		return
	}

	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		if strings.TrimSpace(who.DisplayName) != "" {
			displayName = strings.TrimSpace(who.DisplayName)
		} else if strings.TrimSpace(who.NodeName) != "" {
			displayName = strings.TrimSpace(who.NodeName)
		} else {
			displayName = s.resolveHostDisplayName()
		}
	}

	mode := protocol.RoomModePrivateTailnet
	if directnet.Authenticated(r) {
		mode = protocol.RoomModeDirectNetwork
	} else if tailcatp2p.Authenticated(r) {
		mode = protocol.RoomModeTailcat
	}
	// Reuse an open DirectRemote room or create a fresh one without requiring a PIN.
	var room protocol.Room
	for _, existing := range s.manager.ListRooms() {
		if existing.DirectRemote && existing.Mode == mode {
			room = existing
			break
		}
	}
	if s.captureBusy(room.ID) && !s.hostCaptureFor(room.ID) {
		writeError(w, 409, "different_share", "the display is already shared in another window")
		return
	}
	if room.ID == "" {
		hostLabel := s.resolveHostDisplayName()
		requirePIN := false
		var createErr error
		room, createErr = s.manager.CreateRoom(protocol.CreateRoomRequest{
			Title:           hostLabel + " — Direct Remote Access",
			Mode:            mode,
			RequirePIN:      &requirePIN,
			HostDisplayName: hostLabel,
			DirectRemote:    true,
		})
		if createErr != nil {
			writeManagerError(w, createErr)
			return
		}
		s.recordAudit(r.Context(), room.ID, "p_host", "direct_remote.started", map[string]any{
			"caller":        displayName,
			"tailnet_login": who.LoginName,
		})
	}

	role := protocol.RolePeer
	if tailcatp2p.IsTailcatRequest(r) && tailcatp2p.RequireApproval(r) {
		role = protocol.RoleGuest
	}

	participant, err := s.manager.RequestJoin(room.ID, protocol.JoinRoomRequest{
		Token:       room.Token,
		PIN:         room.PIN,
		DisplayName: displayName,
		Role:        role,
	}, who.LoginName)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	sessionToken, sessionOK := s.prepareParticipantSession(w, r, room.ID, participant.ID)
	if !sessionOK {
		return
	}

	// Only a fresh WhoIs-verified request from the host's own login is an
	// "own device". Loopback, the node's own address, Direct Network and
	// Tailcat admissions keep ordinary desktop control only.
	ownDevice := isOwnLogin && s.isSelfLogin(who.LoginName) && !isLoopback && !isSelfIP &&
		!directnet.IsDirectRequest(r) && !tailcatp2p.IsTailcatRequest(r)
	grant := s.inputGuard.GrantDesktopOnly
	if ownDevice {
		s.prepareUnlockAuthorization()
		grant = s.inputGuard.GrantOwnDevice
	}
	approved, err := s.manager.approveParticipant(room.ID, protocol.ApproveParticipantRequest{
		ParticipantID: participant.ID,
		GrantInput:    true,
	}, grant)
	if err != nil {
		writeManagerError(w, err)
		return
	}
	participant = approved
	unlock()
	creationLocked = false

	// With Remote unlock on, take the full lease now rather than on the next
	// tick: it also allows the GUI bridge to capture an already locked
	// session before the capture readiness check below.
	unlocking := ownDevice && s.inputGuard.RemoteUnlockEnabled() && s.leaseMode() == lockModeFull
	if unlocking {
		s.renewUnlockAuthorization()
		s.invalidateCapturerDisplayCache()
	}
	// An admission whose viewer never connects must not stay on the roster:
	// it would keep its control grant, and it would count as someone
	// watching. A connected viewer is removed when its connection ends.
	abandonedRoom, abandonedPeer := room.ID, participant.ID
	time.AfterFunc(unlockConnectGrace, func() {
		s.removeDepartedParticipant(context.Background(), abandonedRoom, abandonedPeer, "disconnected")
		s.refreshSecureDesktopLease()
	})

	// Automatically start native screen capture so the controlled display streams immediately.
	_, inReady, _ := input.ProbeInjector(s.injector)
	retrying := false
	if s.capturer != nil && !s.capturer.IsRunning() {
		started := s.startDirectCapture(r.Context(), room.ID)
		// A locked Mac usually has a sleeping display. The lease above woke
		// it; give it a moment to come back before deciding there is
		// nothing to capture, or the viewer gets a session with no screen.
		deadline := time.Now().Add(unlockDisplayWait)
		for unlocking && !started && time.Now().Before(deadline) && r.Context().Err() == nil {
			time.Sleep(unlockDisplayPoll)
			s.invalidateCapturerDisplayCache()
			started = s.startDirectCapture(r.Context(), room.ID)
		}
		if unlocking && !started && !capture.HasSession(s.capturer) {
			// Answer now and keep trying: the display can take longer.
			retrying = true
			go s.retryUnlockCapture(room.ID, participant.ID)
		}
	}

	if directnet.IsDirectRequest(r) && !directnet.Authenticated(r) {
		s.localShareOpMu.Lock()
		if s.hostCaptureFor(room.ID) && s.manager.ActiveRoomCount() == 0 {
			_ = s.capturer.Stop()
		}
		s.localShareOpMu.Unlock()
		writeError(w, 403, "direct_access_revoked", "the Direct Network session was revoked")
		return
	}
	if tailcatp2p.IsTailcatRequest(r) && !tailcatp2p.Authenticated(r) {
		s.localShareOpMu.Lock()
		if s.hostCaptureFor(room.ID) && s.manager.ActiveRoomCount() == 0 {
			_ = s.capturer.Stop()
		}
		s.localShareOpMu.Unlock()
		writeError(w, 403, "tailcat_access_revoked", "the Tailcat P2P session was revoked or rotated")
		return
	}
	if currentRoom, roomErr := s.manager.GetRoom(room.ID); roomErr != nil || currentRoom.Closed {
		writeError(w, http.StatusGone, "room_closed", "the Direct Remote session was closed")
		return
	}
	// A stream that is recovering (a display waking up, a locked session)
	// is still this room's share. Reporting it as stopped would take every
	// controller's grant away.
	streaming := s.hostCaptureFor(room.ID)
	if streaming || !retrying {
		s.setRoomScreenShare(r.Context(), room.ID, hostParticipantID, streaming, streaming && inReady)
	}
	s.syncHostOverlayHUD()
	s.notifyApprovalChange(room.ID, participant, "")

	s.sendHostNotification(notify.Message{
		Title:   "TailConnect — Direct Remote Access Active",
		Body:    displayName + " is now remotely controlling this computer.",
		Urgency: notify.UrgencyNormal,
		Key:     "direct_remote:" + room.ID,
	})

	s.writeParticipantJoinResponse(w, r, http.StatusOK, protocol.JoinRoomResponse{
		SessionToken: sessionToken,
		RoomID:       room.ID,
		Token:        room.Token,
		PIN:          room.PIN,
		DirectRemote: true,
		Participant:  participant,
	})
}

// How long a Remote unlock admission waits for a sleeping display before it
// answers, how long it keeps trying afterwards, and how long any direct
// admission may stay unconnected before it is removed.
var (
	unlockDisplayWait  = 6 * time.Second
	unlockDisplayPoll  = 300 * time.Millisecond
	unlockCaptureRetry = 30 * time.Second
	unlockConnectGrace = 45 * time.Second
)

// startDirectCapture starts the automatic share of a direct remote session
// if the display can be captured now.
func (s *Server) startDirectCapture(ctx context.Context, roomID string) bool {
	caps := s.capturer.Capabilities(ctx)
	if !caps.CaptureReady && caps.DisplayServer != "headless" {
		return false
	}
	audioEnabled := true
	excludeSelf := true
	displayID := "display-0"
	if caps.MacDisplayState != "" {
		s.captureMu.RLock()
		if s.activeDisplay != "" {
			displayID = s.activeDisplay
		}
		s.captureMu.RUnlock()
	}
	return s.startCapture(protocol.StartCaptureRequest{
		RoomID:           roomID,
		DisplayID:        displayID,
		TargetFPS:        60,
		BitrateKbps:      20000,
		Codec:            "auto",
		AudioEnabled:     &audioEnabled,
		ExcludeSelfAudio: &excludeSelf,
		AllowTestPattern: caps.DisplayServer == "headless",
	}, caps.DisplayServer == "headless") == nil
}

// retryUnlockCapture keeps trying to start the share for a Remote unlock
// admission whose display was still asleep when the admission was answered.
// It stops as soon as the peer may no longer unlock or the room is gone.
func (s *Server) retryUnlockCapture(roomID, peerID string) {
	deadline := time.Now().Add(unlockCaptureRetry)
	for time.Now().Before(deadline) {
		time.Sleep(unlockDisplayPoll)
		room, err := s.manager.GetRoom(roomID)
		if err != nil || room.Closed || s.capturer == nil || !s.inputGuard.CanUnlock(peerID) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		started := s.hostCaptureFor(roomID)
		if !started {
			if waker, ok := s.secureDesktop.(interface{ wake(context.Context) }); ok {
				waker.wake(ctx)
			}
			s.invalidateCapturerDisplayCache()
			started = s.startDirectCapture(ctx, roomID)
		}
		if started {
			_, inReady, _ := input.ProbeInjector(s.injector)
			s.setRoomScreenShare(ctx, roomID, hostParticipantID, true, inReady)
			cancel()
			return
		}
		cancel()
	}
}

func (s *Server) maybeAutoApproveTrustedPeer(ctx context.Context, roomID string, participant *protocol.Participant, who tailnet.WhoIsIdentity) bool {
	if who.LoginName == "" || participant.Role == protocol.RoleGuest {
		return false
	}
	existingStored, hasStored := s.findStoredPeerByLogin(ctx, who.LoginName)
	if !hasStored || !existingStored.Trusted {
		return false
	}
	approved, err := s.manager.approveParticipant(roomID, protocol.ApproveParticipantRequest{
		ParticipantID: participant.ID,
		GrantInput:    existingStored.AllowInputDefault,
	}, s.automaticControlChange(existingStored.AllowInputDefault))
	if err != nil {
		return false
	}
	*participant = approved

	return true
}

func (s *Server) finalizeJoinNotificationAndAudit(ctx context.Context, roomID string, participant protocol.Participant, who tailnet.WhoIsIdentity, autoApproved bool) {
	s.notifyApprovalChange(roomID, participant, "")
	if autoApproved {
		s.syncHostOverlayHUD()
		s.broadcastRoomShareState(ctx, roomID)
	}
	if autoApproved {
		s.sendHostNotification(notify.Message{
			Title:   "TailConnect — Trusted Peer Connected",
			Body:    participant.DisplayName + " connected automatically (" + who.LoginName + ").",
			Urgency: notify.UrgencyNormal,
			Key:     "trusted:" + roomID + ":" + participant.ID,
		})
	} else if participant.ApprovalState == protocol.ApprovalPending {
		s.sendHostNotification(notify.Message{
			Title:   "TailConnect — Incoming Remote Assist Request",
			Body:    participant.DisplayName + " wants to connect to your computer.",
			Urgency: notify.UrgencyNormal,
			Key:     "knock:" + roomID + ":" + participant.ID,
		})
	}
	if s.store != nil {
		peerID := participant.ID
		createdAt := participant.JoinedAt
		trusted := false
		allowInputDefault := false
		if who.LoginName != "" {
			peerID = canonicalTailnetPeerID(who.LoginName)
			if existingStored, hasStored := s.findStoredPeerByLogin(ctx, who.LoginName); hasStored {
				peerID = existingStored.ID
				trusted = existingStored.Trusted
				allowInputDefault = existingStored.AllowInputDefault
				if !existingStored.CreatedAt.IsZero() {
					createdAt = existingStored.CreatedAt
				}
			}
		}
		_ = s.store.UpsertPeer(ctx, storage.PeerRecord{
			ID:                peerID,
			NodeStableID:      who.NodeStableID,
			DisplayName:       participant.DisplayName,
			TailnetLogin:      participant.TailnetLogin,
			Trusted:           trusted,
			AllowInputDefault: allowInputDefault,
			LastSeenAt:        participant.JoinedAt,
			CreatedAt:         createdAt,
		})
		action := "room.join_requested"
		if autoApproved {
			action = "room.participant_auto_approved"
		}
		s.recordAudit(ctx, roomID, participant.ID, action, map[string]any{
			"display_name":  participant.DisplayName,
			"role":          participant.Role,
			"tailnet_login": participant.TailnetLogin,
			"grant_input":   participant.InputGranted,
		})
	}
}
