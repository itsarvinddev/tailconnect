// Package updater verifies TailAssist release update manifests
// (update-manifest.json produced by .github/workflows/release.yml) and picks
// the matching OS/architecture package + SHA-256 digest without auto-executing
// unverified code.
package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultManifestURL points at the latest GitHub Release update manifest.
const DefaultManifestURL = "https://github.com/itsarvinddev/tailassist/releases/latest/download/update-manifest.json"

const (
	maxManifestBytes = 256 * 1024
	defaultCacheTTL  = 15 * time.Minute
)

// ArtifactInfo holds the verified SHA-256 digest for one release artifact.
type ArtifactInfo struct {
	SHA256 string `json:"sha256"`
}

// Manifest mirrors the update-manifest.json schema produced by release.yml.
type Manifest struct {
	SchemaVersion int                     `json:"schema_version"`
	Version       string                  `json:"version"`
	PublishedAt   string                  `json:"published_at"`
	Artifacts     map[string]ArtifactInfo `json:"artifacts"`
}

// CheckResult is returned by GET /api/system/update and DesktopApp.CheckForUpdates.
type CheckResult struct {
	CurrentVersion  string    `json:"current_version"`
	LatestVersion   string    `json:"latest_version,omitempty"`
	UpdateAvailable bool      `json:"update_available"`
	ArtifactName    string    `json:"artifact_name,omitempty"`
	ArtifactSHA256  string    `json:"artifact_sha256,omitempty"`
	DownloadURL     string    `json:"download_url,omitempty"`
	PublishedAt     string    `json:"published_at,omitempty"`
	Disabled        bool      `json:"disabled"`
	CheckedAt       time.Time `json:"checked_at"`
	Error           string    `json:"error,omitempty"`
}

// Config configures an update manifest Checker.
type Config struct {
	CurrentVersion string
	ManifestURL    string
	HTTPClient     *http.Client
	Disabled       bool
	CacheTTL       time.Duration
	GOOS           string
	GOARCH         string
}

// Checker fetches, validates, and caches TailAssist release update manifests.
type Checker struct {
	currentVersion string
	manifestURL    string
	client         *http.Client
	disabled       bool
	cacheTTL       time.Duration
	goos           string
	goarch         string

	mu     sync.Mutex
	cached *CheckResult
}

// NewChecker creates an update Checker honoring TAILASSIST_NO_UPDATE_CHECK=1.
func NewChecker(cfg Config) *Checker {
	if cfg.CurrentVersion == "" {
		cfg.CurrentVersion = "0.1.0-dev"
	}
	if cfg.ManifestURL == "" {
		cfg.ManifestURL = strings.TrimSpace(os.Getenv("TAILASSIST_UPDATE_MANIFEST_URL"))
		if cfg.ManifestURL == "" {
			cfg.ManifestURL = DefaultManifestURL
		}
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 4 * time.Second}
	}
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = defaultCacheTTL
	}
	if cfg.GOOS == "" {
		cfg.GOOS = runtime.GOOS
	}
	if cfg.GOARCH == "" {
		cfg.GOARCH = runtime.GOARCH
	}
	disabled := cfg.Disabled || os.Getenv("TAILASSIST_NO_UPDATE_CHECK") == "1"
	return &Checker{
		currentVersion: cfg.CurrentVersion,
		manifestURL:    cfg.ManifestURL,
		client:         cfg.HTTPClient,
		disabled:       disabled,
		cacheTTL:       cfg.CacheTTL,
		goos:           cfg.GOOS,
		goarch:         cfg.GOARCH,
	}
}

// Check returns the latest update status, using the in-memory cache unless force is true.
func (c *Checker) Check(ctx context.Context, force bool) CheckResult {
	now := time.Now().UTC()
	if c.disabled {
		return CheckResult{
			CurrentVersion: c.currentVersion,
			Disabled:       true,
			CheckedAt:      now,
		}
	}

	c.mu.Lock()
	if !force && c.cached != nil && now.Sub(c.cached.CheckedAt) < c.cacheTTL {
		res := *c.cached
		c.mu.Unlock()
		return res
	}
	c.mu.Unlock()

	res := c.fetchOnce(ctx, now)
	c.mu.Lock()
	c.cached = &res
	c.mu.Unlock()
	return res
}

func (c *Checker) fetchOnce(ctx context.Context, now time.Time) CheckResult {
	res := CheckResult{
		CurrentVersion: c.currentVersion,
		CheckedAt:      now,
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.manifestURL, nil)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "TailAssist/"+c.currentVersion)

	resp, err := c.client.Do(req)
	if err != nil {
		res.Error = fmt.Sprintf("update check offline: %v", err)
		return res
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		res.Error = fmt.Sprintf("update manifest returned HTTP %d", resp.StatusCode)
		return res
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if len(body) > maxManifestBytes {
		res.Error = "update manifest exceeds size limit"
		return res
	}

	manifest, err := ParseManifest(body)
	if err != nil {
		res.Error = err.Error()
		return res
	}

	res.LatestVersion = manifest.Version
	res.PublishedAt = manifest.PublishedAt
	res.UpdateAvailable = CompareSemver(c.currentVersion, manifest.Version) < 0

	if artName, sha := SelectArtifact(manifest.Artifacts, c.goos, c.goarch); artName != "" {
		res.ArtifactName = artName
		res.ArtifactSHA256 = sha
		res.DownloadURL = deriveDownloadURL(c.manifestURL, artName)
	}
	return res
}

// ParseManifest decodes and strictly validates an update-manifest.json payload.
func ParseManifest(raw []byte) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, fmt.Errorf("invalid update manifest JSON: %w", err)
	}
	if m.SchemaVersion != 1 {
		return Manifest{}, fmt.Errorf("unsupported update manifest schema_version=%d", m.SchemaVersion)
	}
	if strings.TrimSpace(m.Version) == "" {
		return Manifest{}, errors.New("update manifest missing version")
	}
	for name, info := range m.Artifacts {
		if !isValidSHA256Hex(info.SHA256) {
			return Manifest{}, fmt.Errorf("invalid sha256 digest for artifact %q", name)
		}
	}
	return m, nil
}

// SelectArtifact chooses the best release artifact for (goos, goarch).
func SelectArtifact(artifacts map[string]ArtifactInfo, goos, goarch string) (name, sha256 string) {
	if len(artifacts) == 0 {
		return "", ""
	}
	needle := "_" + goos + "_" + goarch
	var preferredSuffixes []string
	switch goos {
	case "linux":
		preferredSuffixes = []string{".deb", ".tar.gz"}
	case "darwin":
		preferredSuffixes = []string{".dmg", ".app.tar.gz", ".tar.gz"}
	case "windows":
		preferredSuffixes = []string{"-setup.exe", ".zip"}
	default:
		preferredSuffixes = []string{".tar.gz", ".zip"}
	}
	for _, suffix := range preferredSuffixes {
		for candidate, info := range artifacts {
			if strings.Contains(candidate, needle) && strings.HasSuffix(candidate, suffix) {
				return candidate, info.SHA256
			}
		}
	}
	return "", ""
}

// CompareSemver compares two semantic versions (with optional leading "v" and
// prerelease suffix such as "-dev" or "-rc.1"), returning -1 if a < b, 0 if
// equal, and +1 if a > b.
func CompareSemver(a, b string) int {
	pa := parseSemver(a)
	pb := parseSemver(b)
	for i := 0; i < 3; i++ {
		if pa.nums[i] < pb.nums[i] {
			return -1
		}
		if pa.nums[i] > pb.nums[i] {
			return 1
		}
	}
	// Release > prerelease for identical major.minor.patch (e.g. 0.5.0 > 0.5.0-dev).
	switch {
	case pa.prerelease == "" && pb.prerelease != "":
		return 1
	case pa.prerelease != "" && pb.prerelease == "":
		return -1
	default:
		return strings.Compare(pa.prerelease, pb.prerelease)
	}
}

type semver struct {
	nums       [3]int
	prerelease string
}

func parseSemver(raw string) semver {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var out semver
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		out.prerelease = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	for i := 0; i < 3 && i < len(parts); i++ {
		n, _ := strconv.Atoi(parts[i])
		out.nums[i] = n
	}
	return out
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func deriveDownloadURL(manifestURL, artifactName string) string {
	idx := strings.LastIndex(manifestURL, "/")
	if idx < 0 {
		return ""
	}
	return manifestURL[:idx+1] + artifactName
}
