// Package signaling implements TailConnect's room lifecycle, cryptographic room
// tokens, 6-digit PIN verification, and the Host Approval Gate state machine
// along with HTTP/WS signaling endpoints.
package signaling

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

var (
	ErrRoomNotFound        = errors.New("room not found")
	ErrRoomClosed          = errors.New("room is closed")
	ErrRoomExpired         = errors.New("room has expired")
	ErrInvalidToken        = errors.New("invalid room token")
	ErrInvalidPIN          = errors.New("invalid room PIN")
	ErrTooManyPINAttempts  = errors.New("too many invalid PIN attempts; try again later")
	ErrParticipantNotFound = errors.New("participant not found")
)

const (
	maxFailedPINAttempts = 5
	pinLockoutWindow     = 5 * time.Minute
)

// ManagerConfig configures the in-memory signaling room manager.
type ManagerConfig struct {
	HostName   string
	DefaultTTL time.Duration
	Now        func() time.Time
}

type roomRecord struct {
	room           protocol.Room
	participants   map[string]*protocol.Participant
	peakApproved   int
	failedPINCount int
	pinLockedUntil time.Time
}

// RoomCloseSummary captures anonymized session metrics at room close time.
type RoomCloseSummary struct {
	AlreadyClosed bool
	Mode          protocol.RoomMode
	PeakApproved  int
	Duration      time.Duration
}

// Manager maintains active rooms and enforces the Host Approval Gate.
type Manager struct {
	mu         sync.RWMutex
	hostName   string
	defaultTTL time.Duration
	now        func() time.Time
	rooms      map[string]*roomRecord
	open       map[string]*roomRecord // omits closed history from periodic scans
}

// NewManager constructs a ready-to-use signaling Manager.
func NewManager(cfg ManagerConfig) *Manager {
	if cfg.HostName == "" {
		cfg.HostName = "tailassist"
	}
	if cfg.DefaultTTL <= 0 {
		cfg.DefaultTTL = 4 * time.Hour
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Manager{
		hostName:   cfg.HostName,
		defaultTTL: cfg.DefaultTTL,
		now:        cfg.Now,
		rooms:      make(map[string]*roomRecord),
		open:       make(map[string]*roomRecord),
	}
}

// CreateRoom provisions a new room with a random 128-bit token and 6-digit PIN.
func (m *Manager) CreateRoom(req protocol.CreateRoomRequest) (protocol.Room, error) {
	if err := req.Validate(); err != nil {
		return protocol.Room{}, err
	}

	roomID, err := randomPrefixedID("rm_", 8)
	if err != nil {
		return protocol.Room{}, fmt.Errorf("generate room id: %w", err)
	}
	token, err := randomURLToken(16)
	if err != nil {
		return protocol.Room{}, fmt.Errorf("generate room token: %w", err)
	}
	pin, err := randomSixDigitPIN()
	if err != nil {
		return protocol.Room{}, fmt.Errorf("generate room PIN: %w", err)
	}

	mode := req.Mode
	if mode == "" {
		mode = protocol.RoomModeGuestFunnel
	}
	hostDisplay := strings.TrimSpace(req.HostDisplayName)
	if hostDisplay == "" {
		hostDisplay = m.hostName
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = fmt.Sprintf("%s Meeting", hostDisplay)
	}

	requirePIN := true
	if req.RequirePIN != nil {
		requirePIN = *req.RequirePIN
	}

	ttl := m.defaultTTL
	if req.TTLMinutes > 0 {
		ttl = time.Duration(req.TTLMinutes) * time.Minute
	}

	now := m.now()
	hostParticipant := &protocol.Participant{
		ID:            "p_host",
		DisplayName:   hostDisplay,
		Role:          protocol.RoleHost,
		ApprovalState: protocol.ApprovalApproved,
		InputGranted:  true,
		JoinedAt:      now,
		UpdatedAt:     now,
	}

	rec := &roomRecord{
		room: protocol.Room{
			ID:           roomID,
			Title:        title,
			Mode:         mode,
			HostName:     hostDisplay,
			Token:        token,
			PIN:          pin,
			RequirePIN:   requirePIN,
			DirectRemote: req.DirectRemote,
			SharePath:    fmt.Sprintf("/?room=%s&token=%s", roomID, token),
			CreatedAt:    now,
			ExpiresAt:    now.Add(ttl),
			Closed:       false,
		},
		participants: map[string]*protocol.Participant{
			hostParticipant.ID: hostParticipant,
		},
		peakApproved: 1,
	}

	m.mu.Lock()
	m.rooms[roomID] = rec
	m.open[roomID] = rec
	snap := m.snapshotLocked(rec)
	m.mu.Unlock()

	return snap, nil
}

// ListRooms returns all active (non-closed, non-expired) rooms ordered newest first.
func (m *Manager) ListRooms() []protocol.Room {
	m.mu.RLock()
	now := m.now()
	out := make([]protocol.Room, 0, len(m.open))
	for _, rec := range m.open {
		if rec.room.Closed || !now.Before(rec.room.ExpiresAt) {
			continue
		}
		out = append(out, m.snapshotLocked(rec))
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

// ActiveRoomCount returns the count of active rooms.
func (m *Manager) ActiveRoomCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := m.now()
	n := 0
	for _, rec := range m.open {
		if !rec.room.Closed && now.Before(rec.room.ExpiresAt) {
			n++
		}
	}
	return n
}

// activeRoomIDs skips roster construction for background work.
func (m *Manager) activeRoomIDs() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := m.now()
	ids := make([]string, 0, len(m.open))
	for id, rec := range m.open {
		if now.Before(rec.room.ExpiresAt) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (m *Manager) expiredRoomIDs() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := m.now()
	var expired []string
	for id, rec := range m.open {
		if !now.Before(rec.room.ExpiresAt) {
			expired = append(expired, id)
		}
	}
	return expired
}

// SetRoomRequirePIN toggles whether new participants must enter the 6-digit
// join code (PIN) when joining roomID.
func (m *Manager) SetRoomRequirePIN(roomID string, requirePIN bool) (protocol.Room, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, err := m.getOpenRoomLocked(roomID)
	if err != nil {
		return protocol.Room{}, err
	}
	rec.room.RequirePIN = requirePIN
	if !requirePIN {
		rec.failedPINCount = 0
		rec.pinLockedUntil = time.Time{}
	}
	return m.snapshotLocked(rec), nil
}

// GetRoom returns the current snapshot of a room by ID.
func (m *Manager) GetRoom(roomID string) (protocol.Room, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	rec, ok := m.rooms[roomID]
	if !ok {
		return protocol.Room{}, ErrRoomNotFound
	}
	return m.snapshotLocked(rec), nil
}

// lookupRoomMember copies open-room metadata (no roster or counts) and one
// member under the same lock. A missing member has an empty ID so callers can
// authenticate the room token before revealing whether the member exists.
func (m *Manager) lookupRoomMember(roomID, participantID string) (protocol.Room, protocol.Participant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec, err := m.getOpenRoomLocked(roomID)
	if err != nil {
		return protocol.Room{}, protocol.Participant{}, err
	}
	if p := rec.participants[participantID]; p != nil {
		return rec.room, *p, nil
	}
	return rec.room, protocol.Participant{}, nil
}

func (m *Manager) isApproved(roomID, peerID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec, err := m.getOpenRoomLocked(roomID)
	if err != nil {
		return false
	}
	p := rec.participants[canonicalActorID(peerID)]
	return p != nil && p.ApprovalState == protocol.ApprovalApproved
}

// approvedGrants returns only approved actor IDs and their host input grants.
// Absence and a view-only grant are distinct.
func (m *Manager) approvedGrants(roomID string) map[string]bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec, err := m.getOpenRoomLocked(roomID)
	if err != nil {
		return nil
	}
	grants := make(map[string]bool, len(rec.participants))
	for id, p := range rec.participants {
		if p.ApprovalState == protocol.ApprovalApproved {
			grants[id] = p.InputGranted
		}
	}
	return grants
}

// FindRoomByPIN finds the newest active (non-closed, non-expired) room matching
// the provided 6-digit PIN using constant-time comparison. DirectRemote rooms
// and rooms that do not require a PIN are never discoverable by PIN; when
// funnelOnly is true, only guest_funnel rooms match.
func (m *Manager) FindRoomByPIN(pin string, funnelOnly bool) (protocol.Room, error) {
	cleanPIN := strings.TrimSpace(pin)
	if len(cleanPIN) != 6 {
		return protocol.Room{}, ErrInvalidPIN
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	now := m.now()
	var matched *roomRecord
	for _, rec := range m.open {
		if rec.room.Closed || !now.Before(rec.room.ExpiresAt) || rec.room.DirectRemote || !rec.room.RequirePIN {
			continue
		}
		if funnelOnly && rec.room.Mode != protocol.RoomModeGuestFunnel {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(rec.room.PIN), []byte(cleanPIN)) == 1 {
			if matched == nil || rec.room.CreatedAt.After(matched.room.CreatedAt) {
				matched = rec
			}
		}
	}
	if matched == nil {
		return protocol.Room{}, ErrInvalidPIN
	}
	return m.snapshotLocked(matched), nil
}

// SetRoomMode updates the room's mode (e.g. upgrading private_tailnet to
// guest_funnel when the host explicitly enables Public Funnel for that room).
func (m *Manager) SetRoomMode(roomID string, mode protocol.RoomMode) (protocol.Room, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, err := m.getOpenRoomLocked(roomID)
	if err != nil {
		return protocol.Room{}, err
	}
	if rec.room.DirectRemote || rec.room.Mode == protocol.RoomModeDirectNetwork || rec.room.Mode == protocol.RoomModeTailcat {
		return m.snapshotLocked(rec), nil
	}
	rec.room.Mode = mode
	return m.snapshotLocked(rec), nil
}

// CloseRoom terminates a room and revokes all non-host participants.
func (m *Manager) CloseRoom(roomID string) (protocol.Room, error) {
	room, _, err := m.CloseRoomWithSummary(roomID)
	return room, err
}

// CloseRoomWithSummary terminates a room and returns anonymized session summary
// metrics captured atomically under the manager lock.
func (m *Manager) CloseRoomWithSummary(roomID string) (protocol.Room, RoomCloseSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.rooms[roomID]
	if !ok {
		return protocol.Room{}, RoomCloseSummary{}, ErrRoomNotFound
	}
	room, summary := m.closeRoomLocked(rec)
	return room, summary, nil
}

// A direct room can be shared by several own-device sessions. Check and
// close under the RequestJoin lock, counting a join still awaiting approval.
func (m *Manager) closeDirectRoomIfEmpty(roomID string) (protocol.Room, RoomCloseSummary, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.open[roomID]
	if rec == nil || !rec.room.DirectRemote {
		return protocol.Room{}, RoomCloseSummary{}, false
	}
	for _, p := range rec.participants {
		if p.Role != protocol.RoleHost && p.ApprovalState != protocol.ApprovalRevoked {
			return protocol.Room{}, RoomCloseSummary{}, false
		}
	}
	room, summary := m.closeRoomLocked(rec)
	return room, summary, true
}

func (m *Manager) closeRoomLocked(rec *roomRecord) (protocol.Room, RoomCloseSummary) {
	now := m.now()
	summary := RoomCloseSummary{
		AlreadyClosed: rec.room.Closed,
		Mode:          rec.room.Mode,
		PeakApproved:  rec.peakApproved,
		Duration:      now.Sub(rec.room.CreatedAt),
	}
	if summary.Duration < 0 {
		summary.Duration = 0
	}
	rec.room.Closed = true
	delete(m.open, rec.room.ID)
	for _, p := range rec.participants {
		if p.Role != protocol.RoleHost {
			p.ApprovalState = protocol.ApprovalRevoked
			p.InputGranted = false
			p.UpdatedAt = now
		}
	}
	return m.snapshotLocked(rec), summary
}

// RequestJoin validates the room token and 6-digit PIN and enters a participant
// into the Host Approval Gate (pending_approval).
func (m *Manager) RequestJoin(roomID string, req protocol.JoinRoomRequest, tailnetLogin string) (protocol.Participant, error) {
	if err := req.Validate(); err != nil {
		return protocol.Participant{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	rec, err := m.getOpenRoomLocked(roomID)
	if err != nil {
		return protocol.Participant{}, err
	}

	if subtle.ConstantTimeCompare([]byte(req.Token), []byte(rec.room.Token)) != 1 {
		return protocol.Participant{}, ErrInvalidToken
	}

	now := m.now()
	if rec.room.RequirePIN {
		if !rec.pinLockedUntil.IsZero() && now.Before(rec.pinLockedUntil) {
			return protocol.Participant{}, ErrTooManyPINAttempts
		}
		if !rec.pinLockedUntil.IsZero() && !now.Before(rec.pinLockedUntil) {
			rec.failedPINCount = 0
			rec.pinLockedUntil = time.Time{}
		}

		cleanPIN := strings.TrimSpace(req.PIN)
		if len(cleanPIN) != 6 || subtle.ConstantTimeCompare([]byte(cleanPIN), []byte(rec.room.PIN)) != 1 {
			rec.failedPINCount++
			if rec.failedPINCount >= maxFailedPINAttempts {
				rec.pinLockedUntil = now.Add(pinLockoutWindow)
				return protocol.Participant{}, ErrTooManyPINAttempts
			}
			return protocol.Participant{}, ErrInvalidPIN
		}
		rec.failedPINCount = 0
		rec.pinLockedUntil = time.Time{}
	}

	pendingCount := 0
	for _, existing := range rec.participants {
		if existing.ApprovalState == protocol.ApprovalPending {
			pendingCount++
		}
	}
	if pendingCount >= 64 {
		return protocol.Participant{}, errors.New("room pending approval queue is full")
	}

	pid, err := randomPrefixedID("p_", 6)
	if err != nil {
		return protocol.Participant{}, fmt.Errorf("generate participant id: %w", err)
	}

	role := req.Role
	if role == "" {
		if tailnetLogin != "" {
			role = protocol.RolePeer
		} else {
			role = protocol.RoleGuest
		}
	}

	p := &protocol.Participant{
		ID:            pid,
		DisplayName:   strings.TrimSpace(req.DisplayName),
		Role:          role,
		ApprovalState: protocol.ApprovalPending,
		TailnetLogin:  tailnetLogin,
		InputGranted:  false, // View-only by default
		JoinedAt:      now,
		UpdatedAt:     now,
	}
	rec.participants[pid] = p
	return *p, nil
}

// ApproveParticipant transitions a participant to approved in the Host Approval Gate.
func (m *Manager) ApproveParticipant(roomID string, req protocol.ApproveParticipantRequest) (protocol.Participant, error) {
	return m.approveParticipant(roomID, req, nil)
}

// Apply guard mutations under the roster lock. The callback may only
// update in-memory permissions, never do IPC or reenter the manager.
func (m *Manager) approveParticipant(roomID string, req protocol.ApproveParticipantRequest, apply func(string)) (protocol.Participant, error) {
	if err := req.Validate(); err != nil {
		return protocol.Participant{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, err := m.getOpenRoomLocked(roomID)
	if err != nil {
		return protocol.Participant{}, err
	}
	p, ok := rec.participants[req.ParticipantID]
	if !ok {
		return protocol.Participant{}, ErrParticipantNotFound
	}
	p.ApprovalState = protocol.ApprovalApproved
	p.InputGranted = req.GrantInput
	if apply != nil {
		apply(p.ID)
	}
	p.UpdatedAt = m.now()
	approved := 0
	for _, member := range rec.participants {
		if member.ApprovalState == protocol.ApprovalApproved {
			approved++
		}
	}
	if approved > rec.peakApproved {
		rec.peakApproved = approved
	}
	return *p, nil
}

// RevokeParticipant denies or kicks a participant and immediately revokes input.
func (m *Manager) RevokeParticipant(roomID string, req protocol.RevokeParticipantRequest) (protocol.Participant, error) {
	p, _, err := m.revokeParticipant(roomID, req, nil)
	return p, err
}

// Observe prior membership atomically so a denied join never generates
// a room-wide departure notification.
func (m *Manager) revokeParticipant(roomID string, req protocol.RevokeParticipantRequest, apply func(string)) (protocol.Participant, bool, error) {
	if err := req.Validate(); err != nil {
		return protocol.Participant{}, false, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.rooms[roomID]
	if !ok {
		return protocol.Participant{}, false, ErrRoomNotFound
	}
	p, ok := rec.participants[req.ParticipantID]
	if !ok {
		return protocol.Participant{}, false, ErrParticipantNotFound
	}
	wasApproved := p.ApprovalState == protocol.ApprovalApproved
	p.ApprovalState = protocol.ApprovalRevoked
	p.InputGranted = false
	if apply != nil {
		apply(p.ID)
	}
	p.UpdatedAt = m.now()
	return *p, wasApproved, nil
}

// SetParticipantInputGrant updates an approved participant's remote input control
// permission live without disconnecting their session.
func (m *Manager) SetParticipantInputGrant(roomID, participantID string, grant bool) (protocol.Participant, error) {
	return m.setParticipantInputGrant(roomID, participantID, grant, nil)
}

func (m *Manager) setParticipantInputGrant(roomID, participantID string, grant bool, apply func(string)) (protocol.Participant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, err := m.getOpenRoomLocked(roomID)
	if err != nil {
		return protocol.Participant{}, err
	}
	p, ok := rec.participants[participantID]
	if !ok {
		return protocol.Participant{}, ErrParticipantNotFound
	}
	if p.ApprovalState != protocol.ApprovalApproved {
		return protocol.Participant{}, errors.New("cannot grant input to unapproved participant")
	}
	p.InputGranted = grant
	if apply != nil {
		apply(p.ID)
	}
	p.UpdatedAt = m.now()
	return *p, nil
}

// LeaveParticipant removes a departed non-host participant from roomID so active
// member lists, Meet avatar grids, and counts update immediately.
func (m *Manager) LeaveParticipant(roomID, participantID string) (protocol.Participant, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.rooms[roomID]
	if !ok {
		return protocol.Participant{}, false
	}
	p, ok := rec.participants[participantID]
	if !ok || p.Role == protocol.RoleHost {
		return protocol.Participant{}, false
	}
	cp := *p
	delete(rec.participants, participantID)
	return cp, true
}

// RevokeAllInputGrants clears remote input control for all non-host participants
// across every room and returns how many active grants were cleared.
func (m *Manager) RevokeAllInputGrants() int {
	return m.revokeAllInputGrants(nil)
}

func (m *Manager) revokeAllInputGrants(clearGuard func()) int {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	revoked := 0
	for _, rec := range m.open {
		for _, p := range rec.participants {
			if p.Role != protocol.RoleHost && p.InputGranted {
				p.InputGranted = false
				p.UpdatedAt = now
				revoked++
			}
		}
	}
	if clearGuard != nil {
		clearGuard()
	}
	return revoked
}

func (m *Manager) getOpenRoomLocked(roomID string) (*roomRecord, error) {
	rec, ok := m.rooms[roomID]
	if !ok {
		return nil, ErrRoomNotFound
	}
	if rec.room.Closed {
		return nil, ErrRoomClosed
	}
	if !m.now().Before(rec.room.ExpiresAt) {
		return nil, ErrRoomExpired
	}
	return rec, nil
}

func (m *Manager) snapshotLocked(rec *roomRecord) protocol.Room {
	snap := rec.room
	participants := make([]protocol.Participant, 0, len(rec.participants))
	pending := 0
	approved := 0
	for _, p := range rec.participants {
		participants = append(participants, *p)
		switch p.ApprovalState {
		case protocol.ApprovalPending:
			pending++
		case protocol.ApprovalApproved:
			approved++
		}
	}
	sort.Slice(participants, func(i, j int) bool {
		if (participants[i].Role == protocol.RoleHost) != (participants[j].Role == protocol.RoleHost) {
			return participants[i].Role == protocol.RoleHost
		}
		if participants[i].JoinedAt.Equal(participants[j].JoinedAt) {
			return participants[i].ID < participants[j].ID
		}
		return participants[i].JoinedAt.Before(participants[j].JoinedAt)
	})
	snap.Participants = participants
	snap.PendingCount = pending
	snap.ApprovedCount = approved
	return snap
}

func randomURLToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func randomPrefixedID(prefix string, numBytes int) (string, error) {
	tok, err := randomURLToken(numBytes)
	if err != nil {
		return "", err
	}
	return prefix + tok, nil
}

func randomSixDigitPIN() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}
