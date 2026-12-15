package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const maxArtifactBytes int64 = 512 * 1024 * 1024

var (
	ErrDisabled         = errors.New("update downloads are disabled")
	ErrNoArtifact       = errors.New("no update artifact matches this platform")
	ErrArtifactTooLarge = errors.New("update artifact exceeds size limit")
	ErrDigestMismatch   = errors.New("update artifact SHA-256 verification failed")
)

// VerifiedArtifact owns a private temporary file containing only verified
// release bytes. Close removes it and releases the checker's download slot.
// The SHA-256 is authenticated by the configured HTTPS manifest source; the
// manifest is not a detached release signature.
type VerifiedArtifact struct {
	File    *os.File
	Name    string
	Size    int64
	Result  CheckResult
	once    sync.Once
	release func()
}

func (a *VerifiedArtifact) Close() error {
	var closeErr error
	a.once.Do(func() {
		closeErr = a.File.Close()
		_ = os.Remove(a.File.Name())
		a.release()
	})
	return closeErr
}

// Download emits no bytes until the entire platform artifact has passed its
// manifest checksum. Network, size and digest failures therefore leave dst
// untouched. A destination write failure can still yield a partial local copy.
func (c *Checker) Download(ctx context.Context, dst io.Writer) (CheckResult, error) {
	if dst == nil {
		return CheckResult{}, errors.New("update destination is required")
	}
	artifact, err := c.PrepareDownload(ctx)
	if err != nil {
		return CheckResult{}, err
	}
	defer artifact.Close()
	_, err = io.Copy(dst, &contextReader{ctx: ctx, reader: artifact.File})
	return artifact.Result, err
}

// PrepareDownload keeps verification before any HTTP response headers or body
// are sent. One outstanding file per checker bounds temporary disk usage.
func (c *Checker) PrepareDownload(ctx context.Context) (_ *VerifiedArtifact, err error) {
	return c.prepareDownload(ctx, false, "")
}

// PrepareInstallDownload always refreshes the manifest and selects the portable
// archive, rather than executing a deb, dmg, or interactive Windows installer.
func (c *Checker) PrepareInstallDownload(ctx context.Context) (*VerifiedArtifact, error) {
	return c.prepareDownload(ctx, true, "")
}

func (c *Checker) prepareInstallDownloadForVersion(ctx context.Context, expectedVersion string) (*VerifiedArtifact, error) {
	return c.prepareDownload(ctx, true, expectedVersion)
}

func (c *Checker) prepareDownload(ctx context.Context, portable bool, expectedVersion string) (_ *VerifiedArtifact, err error) {
	if c.disabled {
		return nil, ErrDisabled
	}
	select {
	case c.downloadSlot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	keepSlot := false
	defer func() {
		if !keepSlot {
			<-c.downloadSlot
		}
	}()
	var result CheckResult
	if portable {
		result = c.fetchArtifact(ctx, time.Now().UTC(), true)
	} else {
		result = c.Check(ctx, false)
	}
	if result.Error != "" {
		return nil, fmt.Errorf("update manifest unavailable: %s", result.Error)
	}
	if expectedVersion != "" && (!result.UpdateAvailable || result.LatestVersion != expectedVersion) {
		return nil, ErrVersionChanged
	}
	if result.ArtifactName == "" || !isValidSHA256Hex(result.ArtifactSHA256) {
		return nil, ErrNoArtifact
	}
	if err := validateSourceURL(result.DownloadURL, c.manifestURL); err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, result.DownloadURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/octet-stream")
	request.Header.Set("User-Agent", "TailConnect/"+c.currentVersion)
	response, err := c.sourceClient(true).Do(request)
	if err != nil {
		return nil, fmt.Errorf("update download failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("update artifact returned HTTP %d", response.StatusCode)
	}
	if response.ContentLength > c.maxArtifactBytes {
		return nil, ErrArtifactTooLarge
	}
	file, err := os.CreateTemp("", "tailassist-update-*")
	if err != nil {
		return nil, err
	}
	keepFile := false
	defer func() {
		if !keepFile {
			_ = file.Close()
			_ = os.Remove(file.Name())
		}
	}()
	digest := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, digest), io.LimitReader(response.Body, c.maxArtifactBytes+1))
	if err != nil {
		return nil, fmt.Errorf("update artifact interrupted: %w", err)
	}
	if size > c.maxArtifactBytes {
		return nil, ErrArtifactTooLarge
	}
	if !strings.EqualFold(hex.EncodeToString(digest.Sum(nil)), result.ArtifactSHA256) {
		return nil, ErrDigestMismatch
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keepFile, keepSlot = true, true
	return &VerifiedArtifact{File: file, Name: result.ArtifactName, Size: size, Result: result, release: func() { <-c.downloadSlot }}, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func validArtifactName(name string) bool {
	if name == "" || len(name) > 240 || name == "." || name == ".." {
		return false
	}
	for i, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || (i > 0 && (c == '.' || c == '-' || c == '_'))) {
			return false
		}
	}
	return true
}

// Plain HTTP is accepted only for a deliberately configured numeric loopback
// manifest, and redirects must remain on that same local origin. Releases use
// HTTPS throughout, including GitHub's redirect to its artifact CDN.
func validateSourceURL(raw, manifest string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" || u.User != nil || u.Fragment != "" {
		return errors.New("invalid update source URL")
	}
	if u.Scheme == "https" {
		return nil
	}
	base, err := url.Parse(manifest)
	if err == nil && u.Scheme == "http" && base.Scheme == "http" && strings.EqualFold(base.Host, u.Host) {
		if ip := net.ParseIP(base.Hostname()); ip != nil && ip.IsLoopback() {
			return nil
		}
	}
	return errors.New("update sources require HTTPS (HTTP is allowed only on the configured loopback origin)")
}

func (c *Checker) sourceClient(download bool) *http.Client {
	client := *c.client
	previousRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many update redirects")
		}
		if err := validateSourceURL(req.URL.String(), c.manifestURL); err != nil {
			return err
		}
		if previousRedirect != nil {
			return previousRedirect(req, via)
		}
		return nil
	}
	if download {
		client.Timeout = c.downloadTimeout
	}
	return &client
}
