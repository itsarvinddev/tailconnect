package wol

import (
	"fmt"
	"sync"
	"testing"
)

func TestPeerCacheFindPrecedence(t *testing.T) {
	cache := NewPeerCache()

	// Each pair below is built so a lower-precedence field of one entry
	// collides with a higher-precedence field of the other; the assertion is
	// that the higher-precedence match wins.
	macVsID := []PeerInfo{
		{ID: "dup", Name: "one", MAC: "aa:bb:cc:dd:ee:10"},
		{ID: "aa:bb:cc:dd:ee:10", Name: "two", MAC: "aa:bb:cc:dd:ee:20"},
	}
	idVsName := []PeerInfo{
		{ID: "x", Name: "alpha", MAC: "aa:bb:cc:dd:ee:30"},
		{ID: "alpha", Name: "beta", MAC: "aa:bb:cc:dd:ee:31"},
	}
	nameVsDNS := []PeerInfo{
		{ID: "n1", Name: "gamma", DNS: "gamma-other.ts.net", MAC: "aa:bb:cc:dd:ee:40"},
		{ID: "n2", Name: "delta", DNS: "gamma", MAC: "aa:bb:cc:dd:ee:41"},
	}
	dnsVsLabel := []PeerInfo{
		{ID: "d1", Name: "eps", DNS: "host.ts.net", MAC: "aa:bb:cc:dd:ee:50"},
		{ID: "d2", Name: "zeta", DNS: "host", MAC: "aa:bb:cc:dd:ee:51"},
	}
	labelVsSubstring := []PeerInfo{
		{ID: "l1", Name: "eta", DNS: "solo.tailnet.ts.net", MAC: "aa:bb:cc:dd:ee:60"},
		{ID: "l2", Name: "the-solo-box", DNS: "box.tailnet.ts.net", MAC: "aa:bb:cc:dd:ee:61"},
	}

	for _, group := range [][]PeerInfo{macVsID, idVsName, nameVsDNS, dnsVsLabel, labelVsSubstring} {
		for _, entry := range group {
			cache.Upsert(entry)
		}
	}

	cases := []struct {
		name   string
		query  string
		wantID string
	}{
		{"mac beats id", "aa:bb:cc:dd:ee:10", "dup"},
		{"id beats name", "alpha", "alpha"},
		{"name beats dns", "gamma", "n1"},
		{"dns beats first label", "host", "d2"},
		{"first label beats substring", "solo", "l1"},
		{"substring fallback", "solo-box", "l2"},
		{"substring is case insensitive", "SOLO-BOX", "l2"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := cache.Find(tc.query)
			if !ok {
				t.Fatalf("Find(%q) found nothing", tc.query)
			}
			if got.ID != tc.wantID {
				t.Fatalf("Find(%q) = %q, want %q", tc.query, got.ID, tc.wantID)
			}
		})
	}

	if _, ok := cache.Find(""); ok {
		t.Fatal("Find(\"\") must not match")
	}
	if _, ok := cache.Find("no-such-device"); ok {
		t.Fatal("Find of an unknown query must not match")
	}
}

func TestPeerCacheGetIsCaseInsensitive(t *testing.T) {
	cache := NewPeerCache()
	cache.Upsert(PeerInfo{ID: "Node-ABC", Name: "nas", MAC: "aa:bb:cc:dd:ee:ff"})

	got, ok := cache.Get("node-abc")
	if !ok {
		t.Fatal("Get(node-abc) found nothing")
	}
	if got.Name != "nas" {
		t.Fatalf("Get returned %+v, want the nas entry", got)
	}
	if _, ok := cache.Get(""); ok {
		t.Fatal("Get(\"\") must not match")
	}
}

func TestPeerCacheUpsertMergesInsteadOfClobbering(t *testing.T) {
	cache := NewPeerCache()
	cache.Upsert(PeerInfo{
		ID:        "nas",
		Name:      "NAS",
		MAC:       "aa:bb:cc:dd:ee:ff",
		Broadcast: "192.168.1.255",
		Subnet:    "192.168.1.0/24",
	})
	// A liveness refresh that omits the MAC must not erase the configured one.
	cache.Upsert(PeerInfo{ID: "nas", DNS: "nas.tailnet.ts.net"})

	got, ok := cache.Get("nas")
	if !ok {
		t.Fatal("entry disappeared")
	}
	if got.MAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("MAC = %q, want it preserved", got.MAC)
	}
	if got.Subnet != "192.168.1.0/24" {
		t.Fatalf("Subnet = %q, want it preserved", got.Subnet)
	}
	if got.DNS != "nas.tailnet.ts.net" {
		t.Fatalf("DNS = %q, want the update applied", got.DNS)
	}
	if got.UpdatedAt.IsZero() {
		t.Fatal("UpdatedAt was not stamped")
	}
}

func TestPeerCacheIgnoresIdentitylessEntries(t *testing.T) {
	cache := NewPeerCache()
	cache.Upsert(PeerInfo{})
	cache.Upsert(PeerInfo{MAC: "not-a-mac"})
	if cache.Len() != 0 {
		t.Fatalf("cache holds %d entries, want 0", cache.Len())
	}
}

func TestPeerCacheListIsOrdered(t *testing.T) {
	cache := NewPeerCache()
	for i, id := range []string{"c", "a", "b"} {
		cache.Upsert(PeerInfo{ID: id, Name: id, MAC: fmt.Sprintf("aa:bb:cc:dd:ee:0%d", i+1)})
	}

	list := cache.List()
	if len(list) != 3 {
		t.Fatalf("List returned %d entries, want 3", len(list))
	}
	for i, want := range []string{"a", "b", "c"} {
		if list[i].ID != want {
			t.Fatalf("List[%d].ID = %q, want %q", i, list[i].ID, want)
		}
	}
}

func TestPeerCacheIsConcurrencySafe(t *testing.T) {
	cache := NewPeerCache()
	var wg sync.WaitGroup

	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("node-%02d", i)
			cache.Upsert(PeerInfo{
				ID:     id,
				Name:   id,
				DNS:    id + ".tailnet.ts.net",
				MAC:    fmt.Sprintf("aa:bb:cc:dd:ee:%02x", i),
				Subnet: "192.168.1.0/24",
			})
			cache.Find(id)
			cache.List()
			cache.Get(id)
		}(i)
	}
	wg.Wait()

	if cache.Len() != 16 {
		t.Fatalf("cache holds %d entries, want 16", cache.Len())
	}
}

func TestPeerCacheNilReceiverIsSafe(t *testing.T) {
	var cache *PeerCache
	cache.Upsert(PeerInfo{ID: "x", MAC: "aa:bb:cc:dd:ee:ff"})
	if _, ok := cache.Find("x"); ok {
		t.Fatal("nil cache must not match")
	}
	if cache.Len() != 0 {
		t.Fatal("nil cache must report zero entries")
	}
	if cache.List() != nil {
		t.Fatal("nil cache must list nothing")
	}
}
