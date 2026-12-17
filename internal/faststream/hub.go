package faststream

import (
	"crypto/rand"
	"encoding/binary"
	"sync"
	"sync/atomic"
	"time"
)

type Hub struct {
	mu     sync.RWMutex
	rooms  map[string]map[string]*Peer
	snap   atomic.Pointer[[]hubTarget]
	closed atomic.Bool
}

type hubTarget struct {
	roomID string
	peerID string
	peer   *Peer
}

func NewHub() *Hub {
	return &Hub{
		rooms: make(map[string]map[string]*Peer),
	}
}

func NewSessionToken() (uint64, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	tok := binary.BigEndian.Uint64(b[:])
	if tok == 0 {
		tok = 1
	}
	return tok, nil
}

func (h *Hub) Attach(roomID, peerID string, peer *Peer) {
	if h == nil || peer == nil || roomID == "" || peerID == "" || h.closed.Load() {
		return
	}
	h.mu.Lock()
	peers := h.rooms[roomID]
	if peers == nil {
		peers = make(map[string]*Peer)
		h.rooms[roomID] = peers
	}
	old := peers[peerID]
	peers[peerID] = peer
	h.rebuildSnapLocked()
	h.mu.Unlock()
	if old != nil && old != peer {
		_ = old.Close()
	}
}

func (h *Hub) Detach(roomID, peerID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	var old *Peer
	if peers := h.rooms[roomID]; peers != nil {
		old = peers[peerID]
		delete(peers, peerID)
		if len(peers) == 0 {
			delete(h.rooms, roomID)
		}
		h.rebuildSnapLocked()
	}
	h.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
}

func (h *Hub) CloseRoom(roomID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	peers := h.rooms[roomID]
	delete(h.rooms, roomID)
	h.rebuildSnapLocked()
	h.mu.Unlock()
	for _, p := range peers {
		_ = p.Close()
	}
}

func (h *Hub) Close() {
	if h == nil || !h.closed.CompareAndSwap(false, true) {
		return
	}
	h.mu.Lock()
	all := h.rooms
	h.rooms = nil
	empty := []hubTarget{}
	h.snap.Store(&empty)
	h.mu.Unlock()
	for _, peers := range all {
		for _, p := range peers {
			_ = p.Close()
		}
	}
}

func (h *Hub) PeerCount(roomID string) int {
	if h == nil {
		return 0
	}
	targets := h.targets()
	if roomID == "" {
		return len(targets)
	}
	n := 0
	for _, t := range targets {
		if t.roomID == roomID {
			n++
		}
	}
	return n
}

func (h *Hub) BroadcastVideoFrame(roomID, codec string, data []byte, keyFrame, chroma444 bool, encodeLatency time.Duration) {
	if h == nil || len(data) == 0 {
		return
	}
	targets := h.targets()
	if len(targets) == 0 {
		return
	}
	cid := CodecIDFromString(codec)
	hdr := cid == CodecH265HDR
	for _, t := range targets {
		if roomID != "" && t.roomID != roomID {
			continue
		}
		_ = t.peer.SendVideoFrame(cid, data, keyFrame, hdr, chroma444, encodeLatency)
	}
}

func (h *Hub) BroadcastAudio(roomID string, opus []byte) {
	if h == nil || len(opus) == 0 {
		return
	}
	targets := h.targets()
	for _, t := range targets {
		if roomID != "" && t.roomID != roomID {
			continue
		}
		_ = t.peer.SendAudio(opus)
	}
}

func (h *Hub) targets() []hubTarget {
	if s := h.snap.Load(); s != nil {
		return *s
	}
	return nil
}

func (h *Hub) rebuildSnapLocked() {
	out := make([]hubTarget, 0, len(h.rooms))
	for rid, peers := range h.rooms {
		for pid, p := range peers {
			out = append(out, hubTarget{roomID: rid, peerID: pid, peer: p})
		}
	}
	h.snap.Store(&out)
}
