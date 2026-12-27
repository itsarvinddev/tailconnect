package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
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

const DefaultManifestURL = "https://github.com/itsarvinddev/tailconnect/releases/latest/download/update-manifest.json"

const (
	maxSignatureBytes = 16 << 10
	maxManifestBytes  = 256 << 10
	defaultCacheTTL   = 15 * time.Minute
)

type ArtifactInfo struct {
	SHA256 string `json:"sha256"`
}

type Manifest struct {
	SchemaVersion int                     `json:"schema_version"`
	Version       string                  `json:"version"`
	PublishedAt   string                  `json:"published_at"`
	Artifacts     map[string]ArtifactInfo `json:"artifacts"`
}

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
	ErrorCode       string    `json:"error_code,omitempty"`
	ErrorDetail     string    `json:"error_detail,omitempty"`
}

func (r *CheckResult) fail(f *Failure) {
	r.Error, r.ErrorCode, r.ErrorDetail = f.Message(), f.Code, f.Detail
}

func (r CheckResult) failure() *Failure {
	if r.Error == "" {
		return nil
	}
	return &Failure{Code: r.ErrorCode, Detail: r.ErrorDetail}
}

type Config struct {
	CurrentVersion    string
	ManifestURL       string
	ManifestPublicKey string
	HTTPClient        *http.Client
	Disabled          bool
	CacheTTL          time.Duration
	GOOS              string
	GOARCH            string
	LinuxPackage      string
	MaxArtifactBytes  int64
	DownloadTimeout   time.Duration
	CheckTimeout      time.Duration
	AttemptTimeout    time.Duration
	StallTimeout      time.Duration
	RetryDelays       []time.Duration
}

type Checker struct {
	currentVersion    string
	manifestURL       string
	manifestPublicKey string
	client            *http.Client
	disabled          bool
	cacheTTL          time.Duration
	goos              string
	goarch            string
	linuxPackage      string
	maxArtifactBytes  int64
	downloadTimeout   time.Duration
	checkTimeout      time.Duration
	attemptTimeout    time.Duration
	stallTimeout      time.Duration
	retryDelays       []time.Duration
	downloadSlot      chan struct{}

	mu     sync.Mutex
	cached *CheckResult
}

func NewChecker(cfg Config) *Checker {
	if cfg.CurrentVersion == "" {
		cfg.CurrentVersion = "0.1.0-dev"
	}
	if cfg.ManifestURL == "" {
		cfg.ManifestURL = strings.TrimSpace(os.Getenv("TAILCONNECT_UPDATE_MANIFEST_URL"))
		if cfg.ManifestURL == "" {
			cfg.ManifestURL = DefaultManifestURL
		}
	}
	if cfg.ManifestPublicKey == "" {
		cfg.ManifestPublicKey = releasesign.PublicKey
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = newHTTPClient()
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
	if cfg.GOOS == "linux" && cfg.LinuxPackage == "" {
		if executable, err := os.Executable(); err == nil {
			cfg.LinuxPackage = DetectLinuxPackage(executable, os.Getenv("APPIMAGE"), os.Getenv("APPDIR"), os.ReadFile)
		}
	}
	if cfg.MaxArtifactBytes <= 0 || cfg.MaxArtifactBytes > maxArtifactBytes {
		cfg.MaxArtifactBytes = maxArtifactBytes
	}
	if cfg.DownloadTimeout <= 0 {
		cfg.DownloadTimeout = defaultDownloadTimeout
	}
	if cfg.CheckTimeout <= 0 {
		cfg.CheckTimeout = defaultCheckTimeout
	}
	if cfg.AttemptTimeout <= 0 {
		cfg.AttemptTimeout = defaultAttemptTimeout
	}
	if cfg.StallTimeout <= 0 {
		cfg.StallTimeout = defaultStallTimeout
	}
	if cfg.RetryDelays == nil {
		cfg.RetryDelays = defaultRetryDelays
	}
	disabled := cfg.Disabled || os.Getenv("TAILCONNECT_NO_UPDATE_CHECK") == "1"
	return &Checker{
		currentVersion:    cfg.CurrentVersion,
		manifestURL:       cfg.ManifestURL,
		manifestPublicKey: cfg.ManifestPublicKey,
		client:            cfg.HTTPClient,
		disabled:          disabled,
		cacheTTL:          cfg.CacheTTL,
		goos:              cfg.GOOS,
		goarch:            cfg.GOARCH,
		linuxPackage:      cfg.LinuxPackage,
		maxArtifactBytes:  cfg.MaxArtifactBytes,
		downloadTimeout:   cfg.DownloadTimeout,
		checkTimeout:      cfg.CheckTimeout,
		attemptTimeout:    cfg.AttemptTimeout,
		stallTimeout:      cfg.StallTimeout,
		retryDelays:       cfg.RetryDelays,
		downloadSlot:      make(chan struct{}, 1),
	}
}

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
	if !force && c.cached != nil && now.Sub(c.cached.CheckedAt) < c.ttl(*c.cached) {
		res := *c.cached
		c.mu.Unlock()
		return res
	}
	c.mu.Unlock()

	res := c.fetchOnce(ctx, now)
	if res.ErrorCode != FailureCanceled {
		c.mu.Lock()
		c.cached = &res
		c.mu.Unlock()
	}
	return res
}

func (c *Checker) ttl(res CheckResult) time.Duration {
	if res.Error != "" {
		return min(c.cacheTTL, failureCacheTTL)
	}
	return c.cacheTTL
}

func (c *Checker) fetchOnce(ctx context.Context, now time.Time) CheckResult {
	return c.fetchArtifact(ctx, now, false)
}

func (c *Checker) fetchArtifact(ctx context.Context, now time.Time, portable bool) CheckResult {
	res := CheckResult{
		CurrentVersion: c.currentVersion,
		CheckedAt:      now,
	}

	ctx, cancel := context.WithTimeout(ctx, c.checkTimeout)
	defer cancel()
	manifestURL, err := parseSourceURL(c.manifestURL, c.manifestURL)
	if err != nil {
		res.fail(newFailure(FailureSource, "", err))
		return res
	}
	body, failure := c.readMetadata(ctx, c.manifestURL, "manifest", "application/json", maxManifestBytes)
	if failure != nil {
		res.fail(failure)
		return res
	}
	sigURL := *manifestURL
	sigURL.Path += ".asc"
	sigURL.RawPath = ""
	signature, failure := c.readMetadata(ctx, sigURL.String(), "signature", "application/octet-stream", maxSignatureBytes)
	if failure != nil {
		if failure.Code == FailureNotFound {
			failure = newFailure(FailureSignature, failure.Detail, nil)
		}
		res.fail(failure)
		return res
	}
	if err := releasesign.Verify(c.manifestPublicKey, body, signature); err != nil {
		res.fail(newFailure(FailureSignature, "", err))
		return res
	}

	manifest, err := ParseManifest(body)
	if err != nil {
		res.fail(newFailure(FailureManifest, err.Error(), err))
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
	if artName, sha := SelectPackageArtifact(artifacts, c.goos, c.goarch, c.linuxPackage); artName != "" {
		res.ArtifactName = artName
		res.ArtifactSHA256 = sha
		res.DownloadURL = deriveDownloadURL(c.manifestURL, artName)
	}
	return res
}

func (c *Checker) readMetadata(ctx context.Context, source, kind, accept string, limit int64) ([]byte, *Failure) {
	var body []byte
	failure := c.retry(ctx, func() (bool, *Failure) {
		attempt, cancel := context.WithTimeout(ctx, c.attemptTimeout)
		defer cancel()
		req, err := http.NewRequestWithContext(attempt, http.MethodGet, source, nil)
		if err != nil {
			return false, newFailure(FailureSource, "", err)
		}
		req.Header.Set("Accept", accept)
		req.Header.Set("User-Agent", "TailConnect/"+c.currentVersion)
		resp, err := c.sourceClient().Do(req)
		if err != nil {
			f := classifyTransport(err)
			return retryableFailure(f), f
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return retryableStatus(resp.StatusCode), httpFailure(kind, resp.StatusCode)
		}
		body, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil {
			f := classifyTransport(err)
			return retryableFailure(f), f
		}
		if int64(len(body)) > limit {
			code := FailureManifest
			if kind == "signature" {
				code = FailureSignature
			}
			return false, newFailure(code, kind+" exceeds size limit", nil)
		}
		return false, nil
	})
	if failure != nil {
		log.Printf("[Updater] reading update %s failed: %s %s", kind, failure.Code, failure.Detail)
		return nil, failure
	}
	return body, nil
}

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

const (
	LinuxPackageDeb      = "deb"
	LinuxPackageRPM      = "rpm"
	LinuxPackageAppImage = "AppImage"
	LinuxPackagePacman   = "pacman"
	LinuxPackagePortable = "portable"
	LinuxPackageMarker   = "/usr/lib/tailconnect/package-format"
	legacyPackageMarker  = "/usr/lib/tailassist/package-format"
	dpkgStatusFile       = "/var/lib/dpkg/status"
)

func DetectLinuxPackage(executable, appImage, appDir string, readFile func(string) ([]byte, error)) string {
	if appImage != "" && path.IsAbs(appDir) && strings.HasPrefix(path.Clean(executable), path.Clean(appDir)+"/") {
		return LinuxPackageAppImage
	}
	if path.Dir(executable) != "/usr/bin" {
		return LinuxPackagePortable
	}
	for _, file := range []string{LinuxPackageMarker, legacyPackageMarker} {
		if marker, err := readFile(file); err == nil {
			switch format := strings.TrimSpace(string(marker)); format {
			case LinuxPackageDeb, LinuxPackageRPM, LinuxPackagePacman:
				return format
			}
		}
	}
	// Debian packages released before the format marker existed are recognised by dpkg's own database.
	if _, err := readFile(dpkgStatusFile); err == nil {
		return LinuxPackageDeb
	}
	return LinuxPackagePortable
}

func SelectArtifact(artifacts map[string]ArtifactInfo, goos, goarch string) (name, sha256 string) {
	return SelectPackageArtifact(artifacts, goos, goarch, "")
}

func SelectPackageArtifact(artifacts map[string]ArtifactInfo, goos, goarch, linuxPackage string) (name, sha256 string) {
	var suffixes []string
	switch goos {
	case "linux":
		switch linuxPackage {
		case LinuxPackageRPM:
			suffixes = []string{".rpm", ".tar.gz"}
		case LinuxPackageAppImage:
			suffixes = []string{".AppImage", ".tar.gz"}
		case LinuxPackagePacman:
			suffixes = []string{".pkg.tar.zst", ".tar.gz"}
		case LinuxPackageDeb:
			suffixes = []string{".deb", ".tar.gz"}
		default:
			suffixes = []string{".tar.gz"}
		}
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
				if strings.HasSuffix(candidate, needle+suffix) {
					return candidate, artifacts[candidate].SHA256
				}
			}
		}
	}
	return "", ""
}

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
