package wol

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	// PeerCacheFileName is the file under the engine data directory that
	// holds learned wake targets.
	PeerCacheFileName = "wake-peers.json"

	maxCachedPeers   = 128
	peerCacheMaxAge  = 180 * 24 * time.Hour
	peerSaveDebounce = 2 * time.Second
	// A refresh that only moves UpdatedAt forward is written at most this
	// often; it matters for eviction order and expiry, not for waking.
	peerSeenResolution = time.Hour
)

// PeerCachePath returns where OpenPeerCache keeps learned targets under the
// engine data directory.
func PeerCachePath(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, PeerCacheFileName)
}

type peerCacheFile struct {
	Version int        `json:"version"`
	Peers   []PeerInfo `json:"peers"`
}

// peerStore writes a PeerCache to disk, coalescing bursts of updates.
type peerStore struct {
	path string

	mu      sync.Mutex
	timer   *time.Timer
	writeMu sync.Mutex
}

// OpenPeerCache returns a cache backed by the JSON file at path. A missing,
// unreadable or corrupt file yields an empty cache: losing learned targets is
// preferable to refusing to start. Entries older than 180 days are dropped.
func OpenPeerCache(path string) *PeerCache {
	c := NewPeerCache()
	if path == "" {
		return c
	}
	c.store = &peerStore{path: path}

	raw, err := os.ReadFile(path)
	if err != nil {
		return c
	}
	var file peerCacheFile
	if json.Unmarshal(raw, &file) != nil {
		return c
	}
	c.mu.Lock()
	for _, p := range file.Peers {
		key := peerKey(p)
		if key == "" || p.UpdatedAt.IsZero() {
			continue
		}
		if existing, ok := c.peers[key]; ok && existing.UpdatedAt.After(p.UpdatedAt) {
			continue
		}
		c.peers[key] = p
	}
	c.enforceLimitsLocked(time.Now().UTC())
	c.mu.Unlock()
	return c
}

// Flush writes any pending change immediately. It is a no-op for an
// in-memory cache.
func (c *PeerCache) Flush() error {
	if c == nil || c.store == nil {
		return nil
	}
	c.store.mu.Lock()
	if c.store.timer != nil {
		c.store.timer.Stop()
		c.store.timer = nil
	}
	c.store.mu.Unlock()
	return c.store.write(c)
}

// enforceLimitsLocked drops expired entries and, past the cap, the least
// recently seen ones. It reports whether anything was removed.
func (c *PeerCache) enforceLimitsLocked(now time.Time) bool {
	removed := false
	cutoff := now.Add(-peerCacheMaxAge)
	for key, p := range c.peers {
		if p.UpdatedAt.Before(cutoff) {
			delete(c.peers, key)
			removed = true
		}
	}
	if len(c.peers) <= maxCachedPeers {
		return removed
	}
	type aged struct {
		key  string
		seen time.Time
	}
	all := make([]aged, 0, len(c.peers))
	for key, p := range c.peers {
		all = append(all, aged{key, p.UpdatedAt})
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].seen.Equal(all[j].seen) {
			return all[i].seen.Before(all[j].seen)
		}
		return all[i].key < all[j].key
	})
	for _, entry := range all[:len(all)-maxCachedPeers] {
		delete(c.peers, entry.key)
	}
	return true
}

func persistedFieldsChanged(old, updated PeerInfo) bool {
	if old.ID != updated.ID || old.Name != updated.Name || old.DNS != updated.DNS ||
		old.MAC != updated.MAC || old.IP != updated.IP ||
		old.Broadcast != updated.Broadcast || old.Subnet != updated.Subnet {
		return true
	}
	return updated.UpdatedAt.Sub(old.UpdatedAt) >= peerSeenResolution
}

func (s *peerStore) schedule(c *PeerCache) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timer != nil {
		return
	}
	s.timer = time.AfterFunc(peerSaveDebounce, func() {
		s.mu.Lock()
		s.timer = nil
		s.mu.Unlock()
		_ = s.write(c)
	})
}

func (s *peerStore) write(c *PeerCache) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	c.mu.RLock()
	file := peerCacheFile{Version: 1, Peers: c.sortedLocked()}
	c.mu.RUnlock()

	data, err := json.Marshal(file)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(s.path)+".*")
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
	return os.Rename(tmp.Name(), s.path)
}
