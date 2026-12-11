package signaling

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	b2bMaxRooms        = 512
	b2bRoomTTL         = 4 * time.Hour
	b2bMaxGuestsPerRm  = 8
	b2bWSMaxReadBytes  = 64 * 1024
	b2bWSWriteTimeout  = 5 * time.Second
	b2bWSSendQueueSize = 64
)

// b2bSignalMsg is the lightweight JSON envelope relayed strictly for WebRTC
// peer discovery & ICE/SDP negotiation in Browser-to-Browser mode. Media,
// chat, files, clipboard, and annotations NEVER touch the relay server.
type b2bSignalMsg struct {
	Type        string          `json:"type"`
	RoomID      string          `json:"room_id,omitempty"`
	From        string          `json:"from,omitempty"`
	To          string          `json:"to,omitempty"`
	DisplayName string          `json:"display_name,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	SentAt      string          `json:"sent_at,omitempty"`
}

type b2bWSConn struct {
	peerID        string
	isHost        bool
	conn          *websocket.Conn
	send          chan b2bSignalMsg
	closed        chan struct{}
	closeSendOnce sync.Once
	once          sync.Once
}

func (c *b2bWSConn) enqueue(msg b2bSignalMsg) bool {
	select {
	case <-c.closed:
		return false
	default:
	}
	select {
	case <-c.closed:
		return false
	case c.send <- msg:
		return true
	default:
		return false
	}
}

func (c *b2bWSConn) closeSend() {
	c.closeSendOnce.Do(func() {
		close(c.closed)
	})
}

func (c *b2bWSConn) close(code websocket.StatusCode, reason string) {
	c.closeSend()
	c.once.Do(func() {
		_ = c.conn.Close(code, reason)
	})
}

type b2bGuest struct {
	PeerID      string
	DisplayName string
	Approved    bool
	Conn        *b2bWSConn
}

type b2bRoom struct {
	ID         string
	Title      string
	HostName   string
	HostToken  string
	GuestToken string
	PIN        string
	CreatedAt  time.Time
	ExpiresAt  time.Time

	HostConn *b2bWSConn
	Guests   map[string]*b2bGuest
}

type b2bRelay struct {
	mu    sync.Mutex
	rooms map[string]*b2bRoom
}

func newB2BRelay() *b2bRelay {
	return &b2bRelay{
		rooms: make(map[string]*b2bRoom),
	}
}

func (r *b2bRelay) closeAll() {
	r.mu.Lock()
	rooms := r.rooms
	r.rooms = make(map[string]*b2bRoom)
	r.mu.Unlock()

	for _, rm := range rooms {
		if rm.HostConn != nil {
			rm.HostConn.close(websocket.StatusGoingAway, "server shutting down")
		}
		for _, g := range rm.Guests {
			if g.Conn != nil {
				g.Conn.close(websocket.StatusGoingAway, "server shutting down")
			}
		}
	}
}

func (r *b2bRelay) pruneExpiredLocked(now time.Time) {
	for id, rm := range r.rooms {
		if now.After(rm.ExpiresAt) {
			if rm.HostConn != nil {
				rm.HostConn.close(websocket.StatusNormalClosure, "room expired")
			}
			for _, g := range rm.Guests {
				if g.Conn != nil {
					g.Conn.close(websocket.StatusNormalClosure, "room expired")
				}
			}
			delete(r.rooms, id)
		}
	}
}

func b2bRandomToken(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func b2bRandomPIN() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "000000"
	}
	s := n.String()
	for len(s) < 6 {
		s = "0" + s
	}
	return s
}

func setB2BCORSHeaders(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
}

func (s *Server) handleB2BOptions(w http.ResponseWriter, _ *http.Request) {
	setB2BCORSHeaders(w)
	if s.disableB2BRelay {
		writeError(w, http.StatusServiceUnavailable, "b2b_disabled", "browser-to-browser relay is disabled")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleB2BCreateRoom creates an ephemeral RAM-only Browser-to-Browser WebRTC
// signaling room so any two browsers can negotiate direct P2P media/data channels.
func (s *Server) handleB2BCreateRoom(w http.ResponseWriter, r *http.Request) {
	setB2BCORSHeaders(w)
	if s.disableB2BRelay {
		writeError(w, http.StatusServiceUnavailable, "b2b_disabled", "browser-to-browser relay is disabled")
		return
	}
	if s.b2b == nil {
		writeError(w, http.StatusServiceUnavailable, "b2b_unavailable", "browser-to-browser relay unavailable")
		return
	}

	var req struct {
		HostName string `json:"host_name"`
		Title    string `json:"title"`
	}
	if r.Body != nil {
		_ = decodeStrictJSON(r.Body, &req)
	}
	hostName := strings.TrimSpace(req.HostName)
	if hostName == "" {
		hostName = "Browser Host"
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = hostName + " · Browser P2P"
	}

	now := time.Now().UTC()
	unlock, ok := s.lockDirectCreation(w, r)
	if !ok {
		return
	}
	defer unlock()
	s.b2b.mu.Lock()
	s.b2b.pruneExpiredLocked(now)
	if len(s.b2b.rooms) >= b2bMaxRooms {
		s.b2b.mu.Unlock()
		writeError(w, http.StatusTooManyRequests, "b2b_room_limit", "too many active browser-to-browser rooms")
		return
	}
	rm := &b2bRoom{
		ID:         "b2b_" + b2bRandomToken(8),
		Title:      title,
		HostName:   hostName,
		HostToken:  b2bRandomToken(18),
		GuestToken: b2bRandomToken(18),
		PIN:        b2bRandomPIN(),
		CreatedAt:  now,
		ExpiresAt:  now.Add(b2bRoomTTL),
		Guests:     make(map[string]*b2bGuest),
	}
	s.b2b.rooms[rm.ID] = rm
	s.b2b.mu.Unlock()

	writeJSON(w, http.StatusCreated, map[string]any{
		"room_id":     rm.ID,
		"title":       rm.Title,
		"host_name":   rm.HostName,
		"host_token":  rm.HostToken,
		"guest_token": rm.GuestToken,
		"pin":         rm.PIN,
		"expires_at":  rm.ExpiresAt.Format(time.RFC3339),
	})
}

// handleB2BJoinRoom validates the invite token + 6-digit PIN and registers a
// guest peer ID waiting for Browser Host approval.
func (s *Server) handleB2BJoinRoom(w http.ResponseWriter, r *http.Request) {
	setB2BCORSHeaders(w)
	if s.disableB2BRelay {
		writeError(w, http.StatusServiceUnavailable, "b2b_disabled", "browser-to-browser relay is disabled")
		return
	}
	if s.b2b == nil {
		writeError(w, http.StatusServiceUnavailable, "b2b_unavailable", "browser-to-browser relay unavailable")
		return
	}
	roomID := strings.TrimSpace(r.PathValue("id"))
	var req struct {
		Token       string `json:"token"`
		PIN         string `json:"pin"`
		DisplayName string `json:"display_name"`
	}
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	now := time.Now().UTC()
	s.b2b.mu.Lock()
	s.b2b.pruneExpiredLocked(now)
	rm, ok := s.b2b.rooms[roomID]
	if !ok {
		s.b2b.mu.Unlock()
		writeError(w, http.StatusNotFound, "room_not_found", "browser-to-browser room not found or expired")
		return
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(req.Token)), []byte(rm.GuestToken)) != 1 {
		s.b2b.mu.Unlock()
		writeError(w, http.StatusForbidden, "invalid_token", "invalid room invite token")
		return
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(req.PIN)), []byte(rm.PIN)) != 1 {
		s.b2b.mu.Unlock()
		writeError(w, http.StatusForbidden, "invalid_pin", "incorrect 6-digit PIN")
		return
	}
	if len(rm.Guests) >= b2bMaxGuestsPerRm {
		s.b2b.mu.Unlock()
		writeError(w, http.StatusTooManyRequests, "room_full", "maximum participants reached")
		return
	}

	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = "Browser Guest"
	}
	peerID := "bp_" + b2bRandomToken(6)
	guest := &b2bGuest{
		PeerID:      peerID,
		DisplayName: displayName,
	}
	rm.Guests[peerID] = guest
	hostConn := rm.HostConn
	title := rm.Title
	hostName := rm.HostName
	s.b2b.mu.Unlock()

	if hostConn != nil {
		hostConn.enqueue(b2bSignalMsg{
			Type:        "b2b_knock",
			RoomID:      roomID,
			From:        peerID,
			DisplayName: displayName,
			SentAt:      now.Format(time.RFC3339),
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"room_id":      roomID,
		"title":        title,
		"host_name":    hostName,
		"peer_id":      peerID,
		"display_name": displayName,
		"status":       "pending_approval",
	})
}

// handleB2BWS relays WebRTC signaling envelopes between the Browser Host and
// its Browser Guests. Zero media, files, chat, or clipboard traverse this WS.
func (s *Server) handleB2BWS(w http.ResponseWriter, r *http.Request) {
	if s.disableB2BRelay {
		writeError(w, http.StatusServiceUnavailable, "b2b_disabled", "browser-to-browser relay is disabled")
		return
	}
	if s.b2b == nil {
		writeError(w, http.StatusServiceUnavailable, "b2b_unavailable", "browser-to-browser relay unavailable")
		return
	}
	roomID := strings.TrimSpace(r.PathValue("id"))
	role := strings.TrimSpace(r.URL.Query().Get("role"))
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	peerID := strings.TrimSpace(r.URL.Query().Get("peer_id"))

	now := time.Now().UTC()
	s.b2b.mu.Lock()
	s.b2b.pruneExpiredLocked(now)
	rm, ok := s.b2b.rooms[roomID]
	if !ok {
		s.b2b.mu.Unlock()
		writeError(w, http.StatusNotFound, "room_not_found", "browser-to-browser room not found")
		return
	}

	var isHost bool
	switch role {
	case "host":
		if subtle.ConstantTimeCompare([]byte(token), []byte(rm.HostToken)) != 1 {
			s.b2b.mu.Unlock()
			writeError(w, http.StatusForbidden, "invalid_host_token", "invalid host token")
			return
		}
		isHost = true
		peerID = "b2b_host"
	case "guest":
		if subtle.ConstantTimeCompare([]byte(token), []byte(rm.GuestToken)) != 1 {
			s.b2b.mu.Unlock()
			writeError(w, http.StatusForbidden, "invalid_guest_token", "invalid guest token")
			return
		}
		if _, exists := rm.Guests[peerID]; !exists {
			s.b2b.mu.Unlock()
			writeError(w, http.StatusForbidden, "unknown_peer", "peer_id is not registered in room")
			return
		}
	default:
		s.b2b.mu.Unlock()
		writeError(w, http.StatusBadRequest, "invalid_role", "role must be host or guest")
		return
	}
	s.b2b.mu.Unlock()

	admissionUnlock, admitted := s.lockDirectCreation(w, r)
	if !admitted {
		return
	}
	admissionHeld := true
	defer func() {
		if admissionHeld {
			admissionUnlock()
		}
	}()

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // Allow cross-origin static web clients signaling via this relay.
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(b2bWSMaxReadBytes)

	client := &b2bWSConn{
		peerID: peerID,
		isHost: isHost,
		conn:   conn,
		send:   make(chan b2bSignalMsg, b2bWSSendQueueSize),
		closed: make(chan struct{}),
	}

	// Register socket and replay pending knocks if host reconnected.
	var pendingKnocks []b2bSignalMsg
	var hostToNotify *b2bWSConn
	var guestDisplay string
	s.b2b.mu.Lock()
	rm, ok = s.b2b.rooms[roomID]
	if !ok {
		s.b2b.mu.Unlock()
		client.close(websocket.StatusNormalClosure, "room closed")
		return
	}
	if isHost {
		if rm.HostConn != nil {
			rm.HostConn.close(websocket.StatusNormalClosure, "replaced")
		}
		rm.HostConn = client
		for _, g := range rm.Guests {
			if !g.Approved {
				pendingKnocks = append(pendingKnocks, b2bSignalMsg{
					Type:        "b2b_knock",
					RoomID:      roomID,
					From:        g.PeerID,
					DisplayName: g.DisplayName,
					SentAt:      time.Now().UTC().Format(time.RFC3339),
				})
			}
		}
	} else {
		g := rm.Guests[peerID]
		if g == nil {
			s.b2b.mu.Unlock()
			client.close(websocket.StatusPolicyViolation, "guest removed")
			return
		}
		if g.Conn != nil {
			g.Conn.close(websocket.StatusNormalClosure, "replaced")
		}
		g.Conn = client
		guestDisplay = g.DisplayName
		if g.Approved {
			client.enqueue(b2bSignalMsg{
				Type:   "b2b_approved",
				RoomID: roomID,
				From:   "b2b_host",
				To:     peerID,
				SentAt: time.Now().UTC().Format(time.RFC3339),
			})
		} else if rm.HostConn != nil {
			hostToNotify = rm.HostConn
		}
	}
	s.b2b.mu.Unlock()
	admissionUnlock()
	admissionHeld = false

	for _, knock := range pendingKnocks {
		client.enqueue(knock)
	}
	if hostToNotify != nil {
		hostToNotify.enqueue(b2bSignalMsg{
			Type:        "b2b_knock",
			RoomID:      roomID,
			From:        peerID,
			DisplayName: guestDisplay,
			SentAt:      time.Now().UTC().Format(time.RFC3339),
		})
	}

	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		for {
			select {
			case <-client.closed:
				return
			case msg := <-client.send:
				wCtx, cancel := context.WithTimeout(context.Background(), b2bWSWriteTimeout)
				err := wsjson.Write(wCtx, client.conn, msg)
				cancel()
				if err != nil {
					client.close(websocket.StatusGoingAway, "write failed")
					return
				}
			}
		}
	}()

	defer func() {
		s.b2b.mu.Lock()
		if rm, exists := s.b2b.rooms[roomID]; exists {
			if isHost && rm.HostConn == client {
				rm.HostConn = nil
				for _, g := range rm.Guests {
					if g.Conn != nil {
						g.Conn.enqueue(b2bSignalMsg{
							Type:   "b2b_room_closed",
							RoomID: roomID,
							From:   "b2b_host",
						})
					}
				}
				delete(s.b2b.rooms, roomID)
			} else if !isHost {
				if g, ok := rm.Guests[peerID]; ok && g.Conn == client {
					g.Conn = nil
					if rm.HostConn != nil {
						rm.HostConn.enqueue(b2bSignalMsg{
							Type:   "b2b_peer_left",
							RoomID: roomID,
							From:   peerID,
						})
					}
				}
			}
		}
		s.b2b.mu.Unlock()
		client.closeSend()
		<-writeDone
		client.close(websocket.StatusNormalClosure, "closed")
	}()

	for {
		var msg b2bSignalMsg
		if err := wsjson.Read(r.Context(), conn, &msg); err != nil {
			return
		}
		msg.RoomID = roomID
		msg.From = peerID
		msg.SentAt = time.Now().UTC().Format(time.RFC3339)

		s.b2b.mu.Lock()
		rm, exists := s.b2b.rooms[roomID]
		if !exists {
			s.b2b.mu.Unlock()
			return
		}
		if isHost {
			target := rm.Guests[msg.To]
			if target != nil {
				if msg.Type == "b2b_approved" {
					target.Approved = true
				} else if msg.Type == "b2b_rejected" {
					delete(rm.Guests, msg.To)
				}
				if target.Conn != nil {
					target.Conn.enqueue(msg)
				}
			}
		} else {
			g := rm.Guests[peerID]
			// Guests may only forward SDP/ICE to host after approval (knocks handled by /join).
			if g != nil && g.Approved && rm.HostConn != nil {
				msg.To = "b2b_host"
				rm.HostConn.enqueue(msg)
			}
		}
		s.b2b.mu.Unlock()
	}
}
