package updater

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/testutil/releasefeed"
)

func TestUnsignedOrChangedManifestStopsBeforePackageFetch(t *testing.T) {
	const original = `{"schema_version":1,"version":"3.0.0","artifacts":{"tailconnect_3.0.0_linux_amd64.deb":{"sha256":"` +
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + `"}}}`
	source := releasefeed.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, original)
	}))
	defer source.Close()
	fetch := func(path string) string {
		resp, err := source.Client().Get(source.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	fetch("/manifest.json")
	sig := fetch("/manifest.json.asc")
	for _, tc := range []struct{ name, key, body, signature string }{
		{"unsigned", source.PublicKey, original, ""},
		{"malformed", source.PublicKey, original, "not a signature"},
		{"oversized", source.PublicKey, original, strings.Repeat("x", maxSignatureBytes+1)},
		{"modified", source.PublicKey, original + "\n", sig},
		{"wrong publisher", "", original, sig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var artifacts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.RequestURI() {
				case "/feed.json?channel=test":
					_, _ = io.WriteString(w, tc.body)
				case "/feed.json.asc?channel=test":
					if tc.signature == "" {
						http.NotFound(w, r)
						return
					}
					_, _ = io.WriteString(w, tc.signature)
				default:
					artifacts.Add(1)
				}
			}))
			defer server.Close()
			checker := NewChecker(Config{CurrentVersion: "1.0.0", GOOS: "linux", GOARCH: "amd64", ManifestURL: server.URL + "/feed.json?channel=test", ManifestPublicKey: tc.key})
			ctx := context.Background()
			result := checker.Check(ctx, true)
			if !strings.Contains(result.Error, "signature") || result.ArtifactName != "" || result.UpdateAvailable || result.LatestVersion != "" {
				t.Fatalf("update should be unavailable: %+v", result)
			}
			if _, err := checker.PrepareInstallDownload(ctx); err == nil || !strings.Contains(err.Error(), "signature") {
				t.Fatalf("portable update result: %v", err)
			}
			if artifacts.Load() != 0 {
				t.Fatal("package was requested without an authenticated manifest")
			}
		})
	}
}

// An operator can exercise the production trust anchor against the actual signed
// package set before distributing it, without installing any executable.
func TestSignedLinuxRelease(t *testing.T) {
	dir := os.Getenv("TAILCONNECT_TEST_SIGNED_RELEASE")
	if dir == "" {
		t.Skip("provide a locally finalized release directory")
	}
	server := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer server.Close()
	for _, arch := range []string{"amd64", "arm64"} {
		checker := NewChecker(Config{GOOS: "linux", GOARCH: arch, ManifestURL: server.URL + "/update-manifest.json"})
		result, err := checker.Download(context.Background(), io.Discard)
		if err != nil || !strings.HasSuffix(result.ArtifactName, "_linux_"+arch+".deb") {
			t.Fatalf("installer: %+v %v", result, err)
		}
		portable, err := checker.PrepareInstallDownload(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		_ = portable.Close()
		if !strings.HasSuffix(portable.Name, "_linux_"+arch+".tar.gz") {
			t.Fatal(portable.Name)
		}
	}
}
