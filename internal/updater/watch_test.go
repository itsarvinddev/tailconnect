package updater

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/testutil/releasefeed"
)

func TestWatchAnnouncesEachNewVersionOnce(t *testing.T) {
	sha := strings.Repeat("b", 64)
	var version atomic.Value
	version.Store("v0.6.0")
	var hits atomic.Int32
	srv := releasefeed.New(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		v := version.Load().(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schema_version": 1, "version": "` + v + `", "published_at": "2026-12-10T00:00:00Z",
			"artifacts": {"tailconnect_` + v + `_linux_amd64.deb": {"sha256": "` + sha + `"}}}`))
	}))
	defer srv.Close()
	checker := NewChecker(Config{
		CurrentVersion:    "0.5.0",
		ManifestPublicKey: srv.PublicKey,
		ManifestURL:       srv.URL + "/releases/latest/download/update-manifest.json",
		HTTPClient:        srv.Client(),
		CacheTTL:          time.Nanosecond,
		GOOS:              "linux",
		GOARCH:            "amd64",
	})

	var mu sync.Mutex
	var seen []string
	announced := make(chan struct{}, 8)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		checker.Watch(ctx, 0, 5*time.Millisecond, func(res CheckResult) {
			mu.Lock()
			seen = append(seen, res.LatestVersion)
			mu.Unlock()
			announced <- struct{}{}
		})
	}()

	waitFor := func(what string) {
		t.Helper()
		select {
		case <-announced:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", what)
		}
	}
	waitFor("first announcement")
	// Several more checks see the same version and must stay quiet.
	for start := hits.Load(); hits.Load() < start+3; {
		time.Sleep(time.Millisecond)
	}
	version.Store("v0.7.0")
	waitFor("second announcement")
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0] != "v0.6.0" || seen[1] != "v0.7.0" {
		t.Fatalf("announcements = %v, want [v0.6.0 v0.7.0]", seen)
	}
}

func TestWatchReturnsWhenDisabled(t *testing.T) {
	checker := NewChecker(Config{CurrentVersion: "0.5.0", Disabled: true})
	done := make(chan struct{})
	go func() {
		checker.Watch(context.Background(), 0, time.Millisecond, func(CheckResult) { t.Error("disabled checker announced an update") })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Watch kept running with update checks disabled")
	}
}
