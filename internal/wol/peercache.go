package wol

import (
	"sort"
	"strings"
	"sync"
	"time"
)

type PeerInfo struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	DNS       string    `json:"dns,omitempty"`
	MAC       string    `json:"mac,omitempty"`
	IP        string    `json:"ip,omitempty"`
	Broadcast string    `json:"broadcast,omitempty"`
	Subnet    string    `json:"subnet,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

type PeerCache struct {
	mu    sync.RWMutex
	peers map[string]PeerInfo
	store *peerStore
}

func NewPeerCache() *PeerCache {
	return &PeerCache{peers: make(map[string]PeerInfo)}
}

func (c *PeerCache) Upsert(p PeerInfo) {
	if c == nil {
		return
	}
	key := peerKey(p)
	if key == "" {
		return
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = time.Now().UTC()
	}

	c.mu.Lock()
	if c.peers == nil {
		c.peers = make(map[string]PeerInfo)
	}
	existing, had := c.peers[key]
	if had {
		p = mergePeer(existing, p)
	}
	c.peers[key] = p
	evicted := c.enforceLimitsLocked(time.Now().UTC())
	changed := !had || evicted || persistedFieldsChanged(existing, p)
	c.mu.Unlock()

	if changed {
		c.store.schedule(c)
	}
}

func (c *PeerCache) Get(id string) (PeerInfo, bool) {
	if c == nil {
		return PeerInfo{}, false
	}
	key := strings.ToLower(strings.TrimSpace(id))
	if key == "" {
		return PeerInfo{}, false
	}

	c.mu.RLock()
	defer c.mu.RUnlock()
	p, ok := c.peers[key]
	return p, ok
}

func (c *PeerCache) Find(query string) (PeerInfo, bool) {
	if c == nil {
		return PeerInfo{}, false
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return PeerInfo{}, false
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	entries := c.sortedLocked()

	if norm := normalizeMAC(q); norm != "" {
		for _, p := range entries {
			if normalizeMAC(p.MAC) == norm {
				return p, true
			}
		}
	}

	lower := strings.ToLower(q)
	for _, p := range entries {
		if strings.ToLower(strings.TrimSpace(p.ID)) == lower {
			return p, true
		}
	}
	for _, p := range entries {
		if strings.ToLower(strings.TrimSpace(p.Name)) == lower {
			return p, true
		}
	}
	for _, p := range entries {
		if strings.ToLower(strings.TrimSpace(p.DNS)) == lower {
			return p, true
		}
	}
	for _, p := range entries {
		if firstDNSLabel(p.DNS) == lower {
			return p, true
		}
	}
	for _, p := range entries {
		if peerContains(p, lower) {
			return p, true
		}
	}
	return PeerInfo{}, false
}

func (c *PeerCache) List() []PeerInfo {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.sortedLocked()
}

func (c *PeerCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.peers)
}

func (c *PeerCache) sortedLocked() []PeerInfo {
	out := make([]PeerInfo, 0, len(c.peers))
	for _, p := range c.peers {
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func peerKey(p PeerInfo) string {
	if id := strings.ToLower(strings.TrimSpace(p.ID)); id != "" {
		return id
	}
	if mac := normalizeMAC(p.MAC); mac != "" {
		return "mac:" + mac
	}
	if name := strings.ToLower(strings.TrimSpace(p.Name)); name != "" {
		return "name:" + name
	}
	if dns := strings.ToLower(strings.TrimSpace(p.DNS)); dns != "" {
		return "dns:" + dns
	}
	return ""
}

func mergePeer(existing, update PeerInfo) PeerInfo {
	if strings.TrimSpace(update.Name) == "" {
		update.Name = existing.Name
	}
	if strings.TrimSpace(update.DNS) == "" {
		update.DNS = existing.DNS
	}
	if strings.TrimSpace(update.MAC) == "" {
		update.MAC = existing.MAC
	}
	if strings.TrimSpace(update.IP) == "" {
		update.IP = existing.IP
	}
	if strings.TrimSpace(update.Broadcast) == "" {
		update.Broadcast = existing.Broadcast
	}
	if strings.TrimSpace(update.Subnet) == "" {
		update.Subnet = existing.Subnet
	}
	return update
}

func firstDNSLabel(dns string) string {
	trimmed := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(dns), "."))
	if trimmed == "" {
		return ""
	}
	if idx := strings.Index(trimmed, "."); idx > 0 {
		return trimmed[:idx]
	}
	return trimmed
}

func peerContains(p PeerInfo, lowerQuery string) bool {
	for _, field := range []string{p.ID, p.Name, p.DNS, p.MAC} {
		if field == "" {
			continue
		}
		if strings.Contains(strings.ToLower(field), lowerQuery) {
			return true
		}
	}
	return false
}
