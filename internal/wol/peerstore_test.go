package wol

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestPeerCachePersistenceRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), PeerCacheFileName)
	seen := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)

	cache := OpenPeerCache(path)
	cache.Upsert(PeerInfo{ID: "node-1", Name: "nas", DNS: "nas.ts.net", MAC: "aa:bb:cc:dd:ee:01",
		IP: "192.168.1.10", Broadcast: "192.168.1.255", Subnet: "192.168.1.0/24", UpdatedAt: seen})
	if err := cache.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("file mode = %o, want 600", mode)
		}
	}

	reloaded := OpenPeerCache(path)
	got, ok := reloaded.Get("node-1")
	if !ok {
		t.Fatal("entry missing after reload")
	}
	if got.MAC != "aa:bb:cc:dd:ee:01" || got.Subnet != "192.168.1.0/24" || got.Broadcast != "192.168.1.255" ||
		got.Name != "nas" || !got.UpdatedAt.Equal(seen) {
		t.Fatalf("reloaded entry = %+v", got)
	}
}

func TestPeerCacheDebouncedSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), PeerCacheFileName)
	cache := OpenPeerCache(path)
	cache.Upsert(PeerInfo{ID: "node-1", MAC: "aa:bb:cc:dd:ee:01"})

	deadline := time.Now().Add(5 * peerSaveDebounce)
	for time.Now().Before(deadline) {
		if _, ok := OpenPeerCache(path).Get("node-1"); ok {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("debounced save never reached disk")
}

func TestPeerCacheCapEvictsLeastRecentlySeen(t *testing.T) {
	path := filepath.Join(t.TempDir(), PeerCacheFileName)
	cache := OpenPeerCache(path)
	base := time.Now().UTC().Add(-24 * time.Hour)
	for i := range maxCachedPeers + 5 {
		cache.Upsert(PeerInfo{
			ID:        fmt.Sprintf("node-%03d", i),
			MAC:       fmt.Sprintf("aa:bb:cc:dd:%02x:%02x", i/256, i%256),
			UpdatedAt: base.Add(time.Duration(i) * time.Minute),
		})
	}
	if got := cache.Len(); got != maxCachedPeers {
		t.Fatalf("Len = %d, want %d", got, maxCachedPeers)
	}
	for i := range 5 {
		if _, ok := cache.Get(fmt.Sprintf("node-%03d", i)); ok {
			t.Fatalf("oldest entry node-%03d should have been evicted", i)
		}
	}
	if _, ok := cache.Get(fmt.Sprintf("node-%03d", maxCachedPeers+4)); !ok {
		t.Fatal("newest entry was evicted")
	}
	if err := cache.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if got := OpenPeerCache(path).Len(); got != maxCachedPeers {
		t.Fatalf("reloaded Len = %d, want %d", got, maxCachedPeers)
	}
}

func TestPeerCacheDropsExpiredEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), PeerCacheFileName)
	cache := OpenPeerCache(path)
	now := time.Now().UTC()
	cache.Upsert(PeerInfo{ID: "fresh", MAC: "aa:bb:cc:dd:ee:01", UpdatedAt: now.Add(-179 * 24 * time.Hour)})
	cache.Upsert(PeerInfo{ID: "stale", MAC: "aa:bb:cc:dd:ee:02", UpdatedAt: now.Add(-181 * 24 * time.Hour)})
	if _, ok := cache.Get("stale"); ok {
		t.Fatal("entry older than 180 days was kept")
	}

	// An entry that ages out while the engine is stopped is dropped at load.
	data := fmt.Sprintf(`{"version":1,"peers":[{"id":"old","mac":"aa:bb:cc:dd:ee:03","updated_at":%q},{"id":"new","mac":"aa:bb:cc:dd:ee:04","updated_at":%q}]}`,
		now.Add(-200*24*time.Hour).Format(time.RFC3339), now.Add(-time.Hour).Format(time.RFC3339))
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	reloaded := OpenPeerCache(path)
	if _, ok := reloaded.Get("old"); ok {
		t.Fatal("expired entry survived load")
	}
	if _, ok := reloaded.Get("new"); !ok {
		t.Fatal("recent entry missing after load")
	}
}

func TestPeerCacheCorruptFileStartsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), PeerCacheFileName)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := OpenPeerCache(path)
	if cache.Len() != 0 {
		t.Fatalf("Len = %d, want 0", cache.Len())
	}
	cache.Upsert(PeerInfo{ID: "node-1", MAC: "aa:bb:cc:dd:ee:01"})
	if err := cache.Flush(); err != nil {
		t.Fatalf("Flush over corrupt file: %v", err)
	}
	if _, ok := OpenPeerCache(path).Get("node-1"); !ok {
		t.Fatal("cache did not recover after a corrupt file")
	}
}

func TestInMemoryPeerCacheFlushIsNoop(t *testing.T) {
	cache := NewPeerCache()
	cache.Upsert(PeerInfo{ID: "node-1", MAC: "aa:bb:cc:dd:ee:01"})
	if err := cache.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
}
