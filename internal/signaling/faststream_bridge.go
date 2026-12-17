package signaling

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net"
	"net/http"
	"time"

	"github.com/tailscale/tailcat"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/faststream"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailcatp2p"
)

const (
	fastStreamGrantTTL     = 90 * time.Second
	maxFastStreamGrants    = 512
	tailcatUDPAuthDeadline = 5 * time.Second
)

type fastStreamGrant struct {
	roomID         string
	peerID         string
	aeadKey        []byte
	tailcatPeerKey string
	expiresAt      time.Time
}

// handleFastStreamNegotiate mints a short-lived authenticated UDP+RS FEC
// session token (and ChaCha20-Poly1305 key on non-WireGuard paths) for an
// approved desktop participant in room {id}.
func (s *Server) handleFastStreamNegotiate(w http.ResponseWriter, r *http.Request) {
	room, participant, ok := s.requireApprovedRoomParticipant(w, r)
	if !ok {
		return
	}
	if s.fastStream == nil {
		writeError(w, http.StatusServiceUnavailable, "faststream_unavailable", "fast-path UDP media hub is not initialized")
		return
	}

	token, err := faststream.NewSessionToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "token_failed", "could not mint faststream session token")
		return
	}

	isTailcat := tailcatp2p.IsTailcatRequest(r)
	var (
		transport      string
		udpPort        int
		tailcatUDPPort int
		aeadKey        []byte
		aeadKeyB64     string
		tailcatPeerKey string
	)

	if isTailcat {
		transport = "tailcat_udp"
		tailcatUDPPort = int(tailcatp2p.TailcatMediaUDPPort)
		tailcatPeerKey = tailcatp2p.PeerKey(r)
		// Tailcat already encrypts all traffic inside WireGuard; omit double AEAD.
	} else {
		port, lErr := s.ensureFastStreamUDPListener()
		if lErr != nil {
			writeError(w, http.StatusServiceUnavailable, "faststream_listen_failed", lErr.Error())
			return
		}
		aeadKey = make([]byte, 32)
		if _, rErr := rand.Read(aeadKey); rErr != nil {
			writeError(w, http.StatusInternalServerError, "key_failed", "could not mint faststream AEAD key")
			return
		}
		aeadKeyB64 = base64.StdEncoding.EncodeToString(aeadKey)
		transport = "lan_udp"
		udpPort = port
	}

	now := time.Now()
	s.fastStreamMu.Lock()
	if s.fastStreamGrants == nil {
		s.fastStreamGrants = make(map[uint64]fastStreamGrant)
	}
	// Sweep expired grants and supersede any unredeemed grant for the same peer.
	for tok, existing := range s.fastStreamGrants {
		if now.After(existing.expiresAt) || (existing.roomID == room.ID && existing.peerID == participant.ID) {
			delete(s.fastStreamGrants, tok)
		}
	}
	if len(s.fastStreamGrants) >= maxFastStreamGrants {
		s.fastStreamMu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "faststream_capacity", "too many pending faststream handshakes")
		return
	}
	s.fastStreamGrants[token] = fastStreamGrant{
		roomID:         room.ID,
		peerID:         participant.ID,
		aeadKey:        aeadKey,
		tailcatPeerKey: tailcatPeerKey,
		expiresAt:      now.Add(fastStreamGrantTTL),
	}
	s.fastStreamMu.Unlock()

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, protocol.FastStreamSessionResponse{
		Enabled:        true,
		Transport:      transport,
		UDPPort:        udpPort,
		TailcatUDPPort: tailcatUDPPort,
		SessionToken:   token,
		AEADKey:        aeadKeyB64,
		FECEnabled:     true,
	})
}

func (s *Server) ensureFastStreamUDPListener() (int, error) {
	s.fastStreamMu.Lock()
	defer s.fastStreamMu.Unlock()
	if s.fastStreamListener != nil {
		return s.fastStreamListener.Port(), nil
	}
	pc, err := net.ListenUDP("udp", &net.UDPAddr{Port: 0})
	if err != nil {
		return 0, err
	}
	// Raise OS socket buffers to absorb 4K60 IDR bursts without kernel drops.
	_ = pc.SetReadBuffer(4 * 1024 * 1024)
	_ = pc.SetWriteBuffer(4 * 1024 * 1024)
	ln, err := faststream.NewPacketListener(pc, s.fastStream, func(token uint64, remote net.Addr) (faststream.AuthResult, bool) {
		return s.authorizeFastStreamToken(token, remote, "")
	})
	if err != nil {
		_ = pc.Close()
		return 0, err
	}
	s.fastStreamListener = ln
	return ln.Port(), nil
}

func (s *Server) authorizeFastStreamToken(token uint64, _ net.Addr, tailcatPeerKey string) (faststream.AuthResult, bool) {
	if token == 0 {
		return faststream.AuthResult{}, false
	}
	now := time.Now()
	s.fastStreamMu.Lock()
	grant, ok := s.fastStreamGrants[token]
	if ok {
		delete(s.fastStreamGrants, token)
	}
	s.fastStreamMu.Unlock()

	if !ok || now.After(grant.expiresAt) {
		return faststream.AuthResult{}, false
	}
	if grant.tailcatPeerKey != "" && grant.tailcatPeerKey != tailcatPeerKey {
		return faststream.AuthResult{}, false
	}
	if grant.tailcatPeerKey == "" && tailcatPeerKey != "" {
		// A non-Tailcat grant cannot be redeemed over Tailcat UDP.
		return faststream.AuthResult{}, false
	}

	room, member, err := s.manager.lookupRoomMember(grant.roomID, grant.peerID)
	if err != nil || room.Closed || member.ApprovalState != protocol.ApprovalApproved {
		return faststream.AuthResult{}, false
	}

	roomID := grant.roomID
	peerID := grant.peerID
	// Trigger an immediate IDR keyframe once this fast-path peer attaches so the
	// viewer renders its first frame in <10 ms instead of waiting for the next GOP.
	s.requestFastStreamKeyframe()

	return faststream.AuthResult{
		RoomID:    roomID,
		PeerID:    peerID,
		AEADKey:   grant.aeadKey,
		MinParity: 1,
		OnInputFrame: func(raw []byte) {
			s.handleFastStreamBinaryInput(roomID, peerID, raw)
		},
		OnKeyframeRequest: func() {
			s.requestFastStreamKeyframe()
		},
	}, true
}

func (s *Server) handleTailcatMediaUDP(peerKey string, conn tailcat.ConnPacketConn) {
	if s.fastStream == nil || conn == nil {
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(tailcatUDPAuthDeadline))
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil || n < faststream.AEADPrefixSize {
		return
	}
	token, _, ok := faststream.PeekSessionToken(buf[:n])
	if !ok || token == 0 {
		return
	}
	res, ok := s.authorizeFastStreamToken(token, conn.RemoteAddr(), peerKey)
	if !ok {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	peer, err := faststream.NewPeer(conn, faststream.Config{
		SessionToken:      token,
		AEADKey:           res.AEADKey,
		MinParity:         res.MinParity,
		OnInputFrame:      res.OnInputFrame,
		OnKeyframeRequest: res.OnKeyframeRequest,
	})
	if err != nil {
		return
	}
	s.fastStream.Attach(res.RoomID, res.PeerID, peer)
	defer s.fastStream.Detach(res.RoomID, res.PeerID)

	// If the opening datagram itself carried a binary HID input or keyframe
	// request (rather than KindHello), dispatch it immediately so nothing is lost.
	if hdr, hErr := faststream.UnmarshalHeader(buf[:n]); hErr == nil {
		body := buf[faststream.HeaderSize:n]
		if int(hdr.PayloadLen) <= len(body) {
			body = body[:hdr.PayloadLen]
			switch hdr.Kind {
			case faststream.KindInputHID:
				if res.OnInputFrame != nil {
					res.OnInputFrame(body)
				}
			case faststream.KindKeyframeReq:
				if res.OnKeyframeRequest != nil {
					res.OnKeyframeRequest()
				}
			}
		}
	}

	<-peer.Done()
}

func (s *Server) handleFastStreamBinaryInput(roomID, peerID string, raw []byte) {
	if !protocol.IsBinaryInputFrame(raw) {
		return
	}
	ev, err := protocol.DecodeInputBinary(raw)
	if err != nil {
		return
	}
	_ = s.handleBidirectionalInput(context.Background(), roomID, peerID, ev, false)
}

func (s *Server) requestFastStreamKeyframe() {
	if kr, ok := s.capturer.(capture.KeyframeRequester); ok {
		_ = kr.RequestKeyframe()
	}
}

func (s *Server) revokeFastStreamPeer(roomID, peerID string) {
	s.fastStreamMu.Lock()
	for tok, g := range s.fastStreamGrants {
		if g.roomID == roomID && g.peerID == peerID {
			delete(s.fastStreamGrants, tok)
		}
	}
	s.fastStreamMu.Unlock()
	if s.fastStream != nil {
		s.fastStream.Detach(roomID, peerID)
	}
}

func (s *Server) revokeFastStreamRoom(roomID string) {
	s.fastStreamMu.Lock()
	for tok, g := range s.fastStreamGrants {
		if g.roomID == roomID {
			delete(s.fastStreamGrants, tok)
		}
	}
	s.fastStreamMu.Unlock()
	if s.fastStream != nil {
		s.fastStream.CloseRoom(roomID)
	}
}

func (s *Server) closeFastStream() {
	s.fastStreamMu.Lock()
	ln := s.fastStreamListener
	s.fastStreamListener = nil
	clear(s.fastStreamGrants)
	s.fastStreamMu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	if s.fastStream != nil {
		s.fastStream.Close()
	}
}
