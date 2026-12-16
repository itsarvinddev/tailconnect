package updater

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/testutil/releasefeed"
)

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.1.0-dev", "v0.5.0", -1},
		{"v0.5.0-rc.1", "v0.5.0", -1},
		{"v0.5.0", "v0.5.0", 0},
		{"v0.5.1", "v0.5.0", 1},
		{"v1.0.0", "v0.9.9", 1},
	}
	for _, tc := range cases {
		if got := CompareSemver(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCheckerFetchesValidatesCachesAndSelectsArtifact(t *testing.T) {
	var hits atomic.Int32
	sha := strings.Repeat("a", 64)
	srv := releasefeed.New(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"schema_version": 1,
			"version": "v0.6.0",
			"published_at": "2026-12-10T00:00:00Z",
			"artifacts": {
				"tailconnect_v0.6.0_linux_amd64.tar.gz": {"sha256": "` + sha + `"},
				"tailconnect_v0.6.0_linux_amd64.deb": {"sha256": "` + sha + `"},
				"tailconnect_v0.6.0_darwin_arm64.app.tar.gz": {"sha256": "` + sha + `"},
				"tailconnect_v0.6.0_windows_amd64.zip": {"sha256": "` + sha + `"}
			}
		}`))
	}))
	defer srv.Close()

	checker := NewChecker(Config{
		CurrentVersion:    "0.1.0-dev",
		ManifestPublicKey: srv.PublicKey, ManifestURL: srv.URL + "/releases/latest/download/update-manifest.json",
		HTTPClient: srv.Client(),
		CacheTTL:   time.Minute,
		GOOS:       "linux",
		GOARCH:     "amd64",
	})

	res := checker.Check(context.Background(), false)
	if res.Error != "" || !res.UpdateAvailable || res.LatestVersion != "v0.6.0" {
		t.Fatalf("unexpected update result: %+v", res)
	}
	if res.ArtifactName != "tailconnect_v0.6.0_linux_amd64.deb" || res.ArtifactSHA256 != sha {
		t.Fatalf("expected .deb selected on linux/amd64, got %+v", res)
	}
	if !strings.HasSuffix(res.DownloadURL, "/releases/latest/download/tailconnect_v0.6.0_linux_amd64.deb") {
		t.Fatalf("unexpected download URL: %q", res.DownloadURL)
	}

	// Second call hits cache (no extra HTTP request).
	_ = checker.Check(context.Background(), false)
	if hits.Load() != 1 {
		t.Fatalf("expected cached check, got %d HTTP hits", hits.Load())
	}

	// Force refreshes from server.
	_ = checker.Check(context.Background(), true)
	if hits.Load() != 2 {
		t.Fatalf("expected forced refresh, got %d HTTP hits", hits.Load())
	}
}

func TestParseManifestRejectsBadSHAAndSchema(t *testing.T) {
	if _, err := ParseManifest([]byte(`{"schema_version": 2, "version": "v1.0.0"}`)); err == nil {
		t.Fatal("expected error for unsupported schema_version")
	}
	if _, err := ParseManifest([]byte(`{"schema_version": 1, "version": "v1.0.0", "artifacts": {"a.deb": {"sha256": "not-a-sha"}}}`)); err == nil {
		t.Fatal("expected error for malformed sha256")
	}
}
