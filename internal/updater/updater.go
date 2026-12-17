// Package updater verifies TailConnect release update manifests
// (update-manifest.json signed by apps/release-sign) and picks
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
	"net/url"
	"os"
	"path"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/releasesign"
)

// DefaultManifestURL points at the update manifest of the latest release in the
// public releases repository. The source repository is private, so the app
// cannot download from its releases without credentials.
const DefaultManifestURL = "https://github.com/itsarvinddev/tailconnect-releases/releases/latest/download/update-manifest.json"

const (
	maxSignatureBytes = 16 * 1024
	maxManifestBytes  = 256 * 1024
	defaultCacheTTL   = 15 * time.Minute
)

// ArtifactInfo holds the verified SHA-256 digest for one release artifact.
type ArtifactInfo struct {
	SHA256 string `json:"sha256"`
}

// Manifest mirrors the update-manifest.json schema produced by apps/release-sign.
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
	CurrentVersion    string
	ManifestURL       string
	ManifestPublicKey string // Compiled trust anchor. Empty selects the embedded publisher key.
	HTTPClient        *http.Client
	Disabled          bool
	CacheTTL          time.Duration
	GOOS              string
	GOARCH            string
	MaxArtifactBytes  int64 // May lower the 512 MiB hard limit for managed deployments.
	DownloadTimeout   time.Duration
}

// Checker fetches, validates, and caches TailConnect release update manifests.
type Checker struct {
	currentVersion    string
	manifestURL       string
	manifestPublicKey string
	client            *http.Client
	disabled          bool
	cacheTTL          time.Duration
	goos              string
	goarch            string
	maxArtifactBytes  int64
	downloadTimeout   time.Duration
	downloadSlot      chan struct{}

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
	if cfg.ManifestPublicKey == "" {
		cfg.ManifestPublicKey = releasesign.PublicKey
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
	if cfg.MaxArtifactBytes <= 0 || cfg.MaxArtifactBytes > maxArtifactBytes {
		cfg.MaxArtifactBytes = maxArtifactBytes
	}
	if cfg.DownloadTimeout <= 0 {
		cfg.DownloadTimeout = 5 * time.Minute
	}
	disabled := cfg.Disabled || os.Getenv("TAILASSIST_NO_UPDATE_CHECK") == "1"
	return &Checker{
		currentVersion:    cfg.CurrentVersion,
		manifestURL:       cfg.ManifestURL,
		manifestPublicKey: cfg.ManifestPublicKey,
		client:            cfg.HTTPClient,
		disabled:          disabled,
		cacheTTL:          cfg.CacheTTL,
		goos:              cfg.GOOS,
		goarch:            cfg.GOARCH,
		maxArtifactBytes:  cfg.MaxArtifactBytes,
		downloadTimeout:   cfg.DownloadTimeout,
		downloadSlot:      make(chan struct{}, 1),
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
	return c.fetchArtifact(ctx, now, false)
}

func (c *Checker) fetchArtifact(ctx context.Context, now time.Time, portable bool) CheckResult {
	res := CheckResult{
		CurrentVersion: c.currentVersion,
		CheckedAt:      now,
	}

	if err := validateSourceURL(c.manifestURL, c.manifestURL); err != nil {
		res.Error = err.Error()
		return res
	}
	body, err := c.readMetadata(ctx, c.manifestURL, "manifest", "application/json", maxManifestBytes)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	sigURL, _ := url.Parse(c.manifestURL) // validated above
	sigURL.Path += ".asc"
	sigURL.RawPath = ""
	signature, err := c.readMetadata(ctx, sigURL.String(), "signature", "application/octet-stream", maxSignatureBytes)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if err := releasesign.Verify(c.manifestPublicKey, body, signature); err != nil {
		res.Error = "update manifest signature verification failed"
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

	artifacts := manifest.Artifacts
	if portable {
		artifacts = make(map[string]ArtifactInfo)
		for name, info := range manifest.Artifacts {
			if c.goos == "windows" && strings.HasSuffix(name, ".zip") || c.goos != "windows" && strings.HasSuffix(name, ".tar.gz") {
				artifacts[name] = info
			}
		}
	}
	if artName, sha := SelectArtifact(artifacts, c.goos, c.goarch); artName != "" {
		res.ArtifactName = artName
		res.ArtifactSHA256 = sha
		res.DownloadURL = deriveDownloadURL(c.manifestURL, artName)
	}
	return res
}

func (c *Checker) readMetadata(ctx context.Context, source, kind, accept string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "TailConnect/"+c.currentVersion)
	resp, err := c.sourceClient(false).Do(req)
	if err != nil {
		return nil, fmt.Errorf("update check offline: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("update %s returned HTTP %d", kind, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("update %s exceeds size limit", kind)
	}
	return body, nil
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
	if _, valid := parseSemver(m.Version); !valid {
		return Manifest{}, errors.New("update manifest has invalid semantic version")
	}
	for name, info := range m.Artifacts {
		if !validArtifactName(name) {
			return Manifest{}, fmt.Errorf("invalid artifact name %q", name)
		}
		if !isValidSHA256Hex(info.SHA256) {
			return Manifest{}, fmt.Errorf("invalid sha256 digest for artifact %q", name)
		}
	}
	return m, nil
}

// SelectArtifact chooses the best release artifact for (goos, goarch).
func SelectArtifact(artifacts map[string]ArtifactInfo, goos, goarch string) (name, sha256 string) {
	var suffixes []string
	switch goos {
	case "linux":
		suffixes = []string{".deb", ".tar.gz"}
	case "darwin":
		suffixes = []string{".dmg", ".app.tar.gz", ".tar.gz"}
	case "windows":
		suffixes = []string{"-setup.exe", ".zip"}
	default:
		return "", ""
	}
	architectures := []string{goarch}
	if goos == "darwin" && (goarch == "arm64" || goarch == "amd64") {
		architectures = append(architectures, "universal")
	}
	names := make([]string, 0, len(artifacts))
	for candidate := range artifacts {
		if validArtifactName(candidate) {
			names = append(names, candidate)
		}
	}
	sort.Strings(names)
	for _, arch := range architectures {
		needle := "_" + goos + "_" + arch
		for _, suffix := range suffixes {
			for _, candidate := range names {
				// Anchor architecture to the archive suffix rather than matching arm64
				// inside arm64e or amd64 inside amd64-debug from another release target.
				if strings.HasSuffix(candidate, needle+suffix) {
					return candidate, artifacts[candidate].SHA256
				}
			}
		}
	}
	return "", ""
}

// CompareSemver compares two semantic versions (with optional leading "v" and
// prerelease suffix such as "-dev" or "-rc.1"), returning -1 if a < b, 0 if
// equal, and +1 if a > b.
func CompareSemver(a, b string) int {
	pa, va := parseSemver(a)
	pb, vb := parseSemver(b)
	if !va || !vb {
		if va {
			return 1
		}
		if vb {
			return -1
		}
		return strings.Compare(a, b)
	}
	for i := range pa.nums {
		if result := compareNumericIdentifier(pa.nums[i], pb.nums[i]); result != 0 {
			return result
		}
	}
	if len(pa.prerelease) == 0 && len(pb.prerelease) > 0 {
		return 1
	}
	if len(pb.prerelease) == 0 && len(pa.prerelease) > 0 {
		return -1
	}
	for i := 0; i < len(pa.prerelease) && i < len(pb.prerelease); i++ {
		left, right := pa.prerelease[i], pb.prerelease[i]
		ln, rn := numericIdentifier(left), numericIdentifier(right)
		result := 0
		switch {
		case ln && rn:
			result = compareNumericIdentifier(left, right)
		case ln:
			result = -1
		case rn:
			result = 1
		default:
			result = strings.Compare(left, right)
		}
		if result != 0 {
			return result
		}
	}
	if len(pa.prerelease) < len(pb.prerelease) {
		return -1
	}
	if len(pa.prerelease) > len(pb.prerelease) {
		return 1
	}
	return 0
}

type semver struct {
	nums       [3]string
	prerelease []string
}

func numericIdentifier(value string) bool {
	if value == "" {
		return false
	}
	for _, c := range value {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func compareNumericIdentifier(a, b string) int {
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return strings.Compare(a, b)
}

func validVersionIdentifiers(value string, rejectLeadingZero bool) bool {
	for _, part := range strings.Split(value, ".") {
		if part == "" {
			return false
		}
		for _, c := range part {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-') {
				return false
			}
		}
		if rejectLeadingZero && numericIdentifier(part) && len(part) > 1 && part[0] == '0' {
			return false
		}
	}
	return true
}

func parseSemver(raw string) (semver, bool) {
	var out semver
	value := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if core, build, ok := strings.Cut(value, "+"); ok {
		if !validVersionIdentifiers(build, false) {
			return out, false
		}
		value = core
	}
	if core, prerelease, ok := strings.Cut(value, "-"); ok {
		if !validVersionIdentifiers(prerelease, true) {
			return out, false
		}
		out.prerelease = strings.Split(prerelease, ".")
		value = core
	}
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, part := range parts {
		if !numericIdentifier(part) || (len(part) > 1 && part[0] == '0') {
			return out, false
		}
		out.nums[i] = part
	}
	return out, true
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
	if !validArtifactName(artifactName) {
		return ""
	}
	base, err := url.Parse(manifestURL)
	if err != nil {
		return ""
	}
	base.Path = path.Join(path.Dir(base.Path), artifactName)
	base.RawPath, base.RawQuery, base.Fragment = "", "", ""
	return base.String()
}
