package signaling

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const maxParticipantSessions = 4096

type participantSession struct {
	digest    [32]byte
	expiresAt time.Time
}

func participantSessionKey(roomID, participantID string) string {
	return roomID + "\x00" + canonicalActorID(participantID)
}

// issueParticipantSession returns a secret only to the HTTP caller that just
// joined. Shared room tokens and publicly visible participant IDs are not
// sufficient to impersonate that participant afterward.
func (s *Server) issueParticipantSession(roomID, participantID string) (string, error) {
	actor := canonicalActorID(participantID)
	room, member, err := s.manager.lookupRoomMember(roomID, actor)
	if err != nil {
		return "", err
	}
	if actor == "" || actor == hostParticipantID {
		return "", errors.New("session credentials require a non-host participant")
	}
	if member.ID == "" {
		return "", ErrParticipantNotFound
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(random[:])
	entry := participantSession{digest: sha256.Sum256([]byte(token)), expiresAt: room.ExpiresAt}
	s.participantSessionMu.Lock()
	defer s.participantSessionMu.Unlock()
	if s.participantSessions == nil {
		s.participantSessions = make(map[string]participantSession)
	}
	if len(s.participantSessions) >= maxParticipantSessions {
		now := time.Now()
		for key, existing := range s.participantSessions {
			if !now.Before(existing.expiresAt) {
				delete(s.participantSessions, key)
			}
		}
	}
	key := participantSessionKey(roomID, actor)
	if _, exists := s.participantSessions[key]; !exists && len(s.participantSessions) >= maxParticipantSessions {
		return "", errors.New("participant session capacity reached")
	}
	s.participantSessions[key] = entry
	return token, nil
}

func (s *Server) requireParticipantSession(w http.ResponseWriter, r *http.Request, roomID, participantID string) bool {
	return s.checkParticipantSession(w, r, roomID, participantID, true)
}

// Non-host transports can outlive the approval they connected under. Even
// host callers must prove the identity that may receive a later grant.
func (s *Server) checkParticipantSession(w http.ResponseWriter, r *http.Request, roomID, participantID string, transport bool) bool {
	s.participantSessionMu.RLock()
	entry, issued := s.participantSessions[participantSessionKey(roomID, participantID)]
	s.participantSessionMu.RUnlock()
	// Internal Manager-only participants have no HTTP-issued credential. This
	// preserves trusted local integrations and fixtures; every HTTP join binds
	// its participant before the caller receives a successful response.
	if !transport && !issued {
		return true
	}
	if !transport {
		if trusted, _ := s.isHostRequest(r); trusted {
			// A host administrator needs no participant credential, except to
			// act as a participant who may unlock this computer: that takes the
			// participant's own credential or the owner.
			if !s.inputGuard.HoldsUnlockGrant(canonicalActorID(participantID)) || s.isOwnerRequest(r) {
				return true
			}
		}
	}
	token := strings.TrimSpace(r.URL.Query().Get("session_token"))
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("X-Participant-Session"))
	}
	digest := sha256.Sum256([]byte(token))
	if len(token) != 43 || !time.Now().Before(entry.expiresAt) || subtle.ConstantTimeCompare(digest[:], entry.digest[:]) != 1 {
		writeError(w, http.StatusForbidden, "invalid_session_token", "the participant session credential is required")
		return false
	}
	return true
}

func (s *Server) forgetParticipantSession(roomID, participantID string) {
	s.participantSessionMu.Lock()
	delete(s.participantSessions, participantSessionKey(roomID, participantID))
	s.participantSessionMu.Unlock()
}

func (s *Server) forgetRoomParticipantSessions(roomID string) {
	s.participantSessionMu.Lock()
	defer s.participantSessionMu.Unlock()
	for key := range s.participantSessions {
		if strings.HasPrefix(key, roomID+"\x00") {
			delete(s.participantSessions, key)
		}
	}
}

func (s *Server) writeParticipantJoinResponse(w http.ResponseWriter, r *http.Request, status int, response protocol.JoinRoomResponse) {
	if response.SessionToken == "" {
		token, ok := s.prepareParticipantSession(w, r, response.RoomID, response.Participant.ID)
		if !ok {
			return
		}
		response.SessionToken = token
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, response)
}

// Bind before approval notifications reveal the participant ID to the room.
func (s *Server) prepareParticipantSession(w http.ResponseWriter, r *http.Request, roomID, participantID string) (string, bool) {
	token, err := s.issueParticipantSession(roomID, participantID)
	if err == nil {
		return token, true
	}
	// Remove only the newly created unissued participant; never tear down an
	// already-active room (such as DirectRemote) on session capacity failure.
	_, _ = s.manager.LeaveParticipant(roomID, participantID)
	writeError(w, http.StatusServiceUnavailable, "session_credential_unavailable", "could not create participant session credential")
	return "", false
}
