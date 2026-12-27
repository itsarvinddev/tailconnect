package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/testutil/releasefeed"
)

const testArtifact = "tailconnect_v2.0.0_linux_amd64.deb"

func downloadTestChecker(t *testing.T, data []byte, digest string, maxBytes int64, chunked bool) *Checker {
	t.Helper()
	if digest == "" {
		sum := sha256.Sum256(data)
		digest = hex.EncodeToString(sum[:])
	}
	server := releasefeed.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "manifest.json") {
			_ = json.NewEncoder(w).Encode(Manifest{SchemaVersion: 1, Version: "v2.0.0", Artifacts: map[string]ArtifactInfo{testArtifact: {SHA256: digest}}})
			return
		}
		if chunked {
			w.(http.Flusher).Flush()
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	return NewChecker(Config{CurrentVersion: "1.0.0", ManifestPublicKey: server.PublicKey, ManifestURL: server.URL + "/manifest.json", GOOS: "linux", LinuxPackage: LinuxPackageDeb, GOARCH: "amd64", MaxArtifactBytes: maxBytes})
}

func TestVerifiedDownloadNeverReleasesCorruptOrOversizeBytes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		data    []byte
		digest  string
		cap     int64
		chunked bool
		want    error
	}{
		{"valid", []byte("verified package"), "", 64, false, nil},
		{"wrong_digest", []byte("CORRUPTED executable"), strings.Repeat("a", 64), 64, false, ErrDigestMismatch},
		{"content_length_limit", bytes.Repeat([]byte("a"), 65), "", 64, false, ErrArtifactTooLarge},
		{"chunked_limit", bytes.Repeat([]byte("b"), 65), "", 64, true, ErrArtifactTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checker := downloadTestChecker(t, tc.data, tc.digest, tc.cap, tc.chunked)
			var received bytes.Buffer
			result, err := checker.Download(context.Background(), &received)
			if !errors.Is(err, tc.want) {
				t.Fatalf("download error %v, want %v", err, tc.want)
			}
			if err != nil && received.Len() != 0 {
				t.Fatalf("released %d unverified bytes", received.Len())
			}
			if err == nil && (!bytes.Equal(received.Bytes(), tc.data) || result.ArtifactName != testArtifact) {
				t.Fatalf("wrong verified download: %+v %q", result, received.Bytes())
			}
		})
	}
}

func TestVerifiedArtifactCleanupAndDownloadCancellation(t *testing.T) {
	checker := downloadTestChecker(t, []byte("valid"), "", 64, false)
	artifact, err := checker.PrepareDownload(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	path := artifact.File.Name()
	if stat, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && stat.Mode().Perm() != 0600) {
		t.Fatalf("temporary file permissions: %v %v", stat, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := checker.PrepareDownload(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("concurrent download did not obey cancellation: %v", err)
	}
	if err := artifact.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("verified temporary file was not removed: %v", err)
	}
	if _, err := checker.Download(context.Background(), &bytes.Buffer{}); err != nil {
		t.Fatalf("download slot not released: %v", err)
	}
}

func TestUpdateSourcePolicyAndRedirectDowngrade(t *testing.T) {
	for _, raw := range []string{"http://example.com/manifest.json", "file:///etc/passwd", "https://user:pass@example.com/manifest.json", "https://example.com/manifest.json#secret"} {
		if err := validateSourceURL(raw, raw); err == nil {
			t.Fatalf("unsafe source accepted: %s", raw)
		}
	}
	for _, tc := range []struct{ raw, source string }{
		{"https://example.com/artifact", DefaultManifestURL},
		{"http://127.0.0.1:123/artifact", "http://127.0.0.1:123/manifest.json"},
	} {
		if err := validateSourceURL(tc.raw, tc.source); err != nil {
			t.Fatal(err)
		}
	}
	checker := NewChecker(Config{ManifestURL: DefaultManifestURL})
	client := checker.sourceClient()
	request, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:123/payload", nil)
	if err := client.CheckRedirect(request, nil); err == nil {
		t.Fatal("HTTPS download accepted a cleartext redirect")
	}
	request, _ = http.NewRequest(http.MethodGet, "https://objects.githubusercontent.com/payload", nil)
	if err := client.CheckRedirect(request, nil); err != nil {
		t.Fatalf("GitHub CDN redirect rejected: %v", err)
	}
}

func TestManifestRejectsArtifactPathInjectionAndInvalidVersion(t *testing.T) {
	for _, name := range []string{"../payload.deb", "https://evil.example/payload.deb", "payload%2fnext.deb", "payload?redirect.deb", ".hidden.deb"} {
		data, _ := json.Marshal(Manifest{SchemaVersion: 1, Version: "1.0.0", Artifacts: map[string]ArtifactInfo{name: {SHA256: strings.Repeat("a", 64)}}})
		if _, err := ParseManifest(data); err == nil {
			t.Fatalf("unsafe artifact name accepted: %q", name)
		}
	}
	if _, err := ParseManifest([]byte(`{"schema_version":1,"version":"not-a-version"}`)); err == nil {
		t.Fatal("invalid version accepted")
	}
}

func TestUniversalArtifactFallbackAndDeterministicSelection(t *testing.T) {
	artifacts := map[string]ArtifactInfo{
		"tailconnect_v2_darwin_universal.dmg": {SHA256: "universal"},
		"tailassist_a_linux_amd64.tar.gz":     {SHA256: "first"},
		"tailassist_z_linux_amd64.tar.gz":     {SHA256: "last"},
		"tailconnect_v2_linux_amd64e.tar.gz":  {SHA256: "wrong arch"},
	}
	for i := 0; i < 20; i++ {
		if _, digest := SelectArtifact(artifacts, "linux", "amd64"); digest != "first" {
			t.Fatal("artifact selection is not deterministic")
		}
	}
	for _, arch := range []string{"arm64", "amd64"} {
		if _, digest := SelectArtifact(artifacts, "darwin", arch); digest != "universal" {
			t.Fatalf("no universal fallback for %s", arch)
		}
	}
}

func TestSemanticVersionNumericPrereleaseOrdering(t *testing.T) {
	ordered := []string{"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0"}
	for i := 1; i < len(ordered); i++ {
		if CompareSemver(ordered[i-1], ordered[i]) != -1 {
			t.Fatalf("semver order broken: %s", fmt.Sprint(ordered[i-1:i+1]))
		}
	}
	if CompareSemver("1.0.0-rc.9", "1.0.0-rc.10") != -1 {
		t.Fatal("numeric rc ordering is lexicographic")
	}
	if CompareSemver("1.0.0+build.1", "v1.0.0+build.2") != 0 {
		t.Fatal("build metadata affected precedence")
	}
	if CompareSemver("999999999999999999999.0.0", "2.0.0") != 1 {
		t.Fatal("large major version overflowed")
	}
}

func TestLinuxUpdateOffersTheInstalledPackageFormat(t *testing.T) {
	markers := map[string]string{}
	read := func(name string) ([]byte, error) {
		if v, ok := markers[name]; ok {
			return []byte(v), nil
		}
		return nil, os.ErrNotExist
	}
	for _, tc := range []struct {
		executable, appImage, appDir, marker, dpkg, want string
	}{
		{"/usr/bin/tailassist-desktop", "", "", "deb\n", "", LinuxPackageDeb},
		{"/usr/bin/tailassist-desktop", "", "", "", "Package: dpkg\n", LinuxPackageDeb},
		{"/usr/bin/tailassist-desktop", "", "", "", "", LinuxPackagePortable},
		{"/usr/bin/tailassist-desktop", "", "", "rpm\n", "", LinuxPackageRPM},
		{"/usr/bin/tailassist-desktop", "", "", "pacman\n", "", LinuxPackagePacman},
		{"/usr/bin/tailassist-desktop", "", "", "pacman\n", "Package: dpkg\n", LinuxPackagePacman},
		{"/tmp/.mount_TailCoX/usr/bin/tailassist-desktop", "/home/u/TailConnect.AppImage", "/tmp/.mount_TailCoX", "", "", LinuxPackageAppImage},
		{"/home/u/tailconnect/tailassist-desktop", "/home/u/Other.AppImage", "/tmp/.mount_Other", "", "", LinuxPackagePortable},
		{"/home/u/tailconnect/tailassist-desktop", "", "", "rpm", "Package: dpkg\n", LinuxPackagePortable},
		{"/home/u/.local/lib/tailconnect/tailassist-desktop", "", "", "", "Package: dpkg\n", LinuxPackagePortable},
	} {
		clear(markers)
		if tc.marker != "" {
			markers[LinuxPackageMarker] = tc.marker
		}
		if tc.dpkg != "" {
			markers[dpkgStatusFile] = tc.dpkg
		}
		if got := DetectLinuxPackage(tc.executable, tc.appImage, tc.appDir, read); got != tc.want {
			t.Fatalf("DetectLinuxPackage(%q, marker %q, dpkg %v) = %q, want %q", tc.executable, tc.marker, tc.dpkg != "", got, tc.want)
		}
	}

	legacyOnly := func(name string) ([]byte, error) {
		if name == "/usr/lib/tailassist/package-format" {
			return []byte("rpm\n"), nil
		}
		return nil, os.ErrNotExist
	}
	if got := DetectLinuxPackage("/usr/bin/tailassist-desktop", "", "", legacyOnly); got != LinuxPackageRPM {
		t.Fatalf("a package installed under the old name was detected as %q", got)
	}

	artifacts := map[string]ArtifactInfo{}
	for _, suffix := range []string{".deb", ".rpm", ".AppImage", ".pkg.tar.zst", ".tar.gz"} {
		artifacts["tailconnect_v2_linux_arm64"+suffix] = ArtifactInfo{SHA256: suffix}
	}
	for pkg, want := range map[string]string{
		"":                   ".tar.gz",
		LinuxPackagePortable: ".tar.gz",
		LinuxPackageDeb:      ".deb",
		LinuxPackageRPM:      ".rpm",
		LinuxPackageAppImage: ".AppImage",
		LinuxPackagePacman:   ".pkg.tar.zst",
	} {
		if _, got := SelectPackageArtifact(artifacts, "linux", "arm64", pkg); got != want {
			t.Fatalf("package %q selected %q, want %q", pkg, got, want)
		}
	}
	for _, pkg := range []string{"", LinuxPackagePortable, LinuxPackageRPM, LinuxPackageAppImage, LinuxPackagePacman} {
		only := map[string]ArtifactInfo{"tailconnect_v2_linux_arm64.deb": {SHA256: ".deb"}}
		if name, _ := SelectPackageArtifact(only, "linux", "arm64", pkg); name != "" {
			t.Fatalf("package %q was offered %q, which only dpkg can install", pkg, name)
		}
	}
	delete(artifacts, "tailconnect_v2_linux_arm64.rpm")
	if _, got := SelectPackageArtifact(artifacts, "linux", "arm64", LinuxPackageRPM); got != ".tar.gz" {
		t.Fatalf("RPM install without an RPM artifact selected %q", got)
	}
}
