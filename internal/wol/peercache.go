package wol

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// PeerInfo is the wake-relevant slice of a tailnet peer: everything needed to
// resolve a name to a MAC and decide whether this host or a relay peer can
// reach the device's LAN segment.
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

// PeerCache resolves a tailnet peer name to a wake target.
//
// A tailnet peer list never carries MAC addresses — Tailscale has no reason to
// know them — so the MAC has to come from somewhere the operator controls.
// NewPeerCache keeps it in memory only; OpenPeerCache additionally persists it
// so a machine that went to sleep before a restart can still be woken.
type PeerCache struct {
	mu    sync.RWMutex
	peers map[string]PeerInfo
	store *peerStore
}

// NewPeerCache returns an empty cache.
func NewPeerCache() *PeerCache {
	return &PeerCache{peers: make(map[string]PeerInfo)}
}

// Upsert inserts or replaces a peer. Entries with no usable identity are
// dropped rather than stored under an empty key, which would make every
// subsequent lookup ambiguous.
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
	// Merge rather than clobber: an update that only refreshes liveness must
	// not erase the MAC the operator configured earlier.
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

// Get returns the entry stored under an exact peer id, case-insensitively.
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

// Find resolves query to a peer, trying the most specific match first: MAC,
// then peer id, then display name, then MagicDNS name, then the first DNS
// label, and only then a case-insensitive substring.
//
// The ordering matters because several of these can collide — a device named
// "nas" may also be the first label of its own DNS name and a substring of
// another device's name — and an exact identifier must never lose to a fuzzy
// match. Returns ok=false for an empty query.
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

// List returns every cached peer ordered by id, so callers that render a table
// get a stable row order.
func (c *PeerCache) List() []PeerInfo {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.sortedLocked()
}

// Len reports how many peers are cached.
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

// peerKey picks the most stable identity available. A MAC beats an id because
// a device's tailnet id can change when it is re-registered, while the MAC the
// operator entered does not.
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
