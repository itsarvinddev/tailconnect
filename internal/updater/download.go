package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	maxArtifactBytes     int64 = 512 << 20
	maxArtifactNameBytes       = 240
	maxUpdateRedirects         = 10
)

var (
	ErrDisabled         = errors.New("update downloads are disabled")
	ErrNoArtifact       = errors.New("no update artifact matches this platform")
	ErrArtifactTooLarge = errors.New("update artifact exceeds size limit")
	ErrDigestMismatch   = errors.New("update artifact SHA-256 verification failed")
)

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

func (c *Checker) PrepareDownload(ctx context.Context) (_ *VerifiedArtifact, err error) {
	return c.prepareDownload(ctx, false, "")
}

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
	} else if result = c.Check(ctx, false); result.Error != "" {
		result = c.Check(ctx, true)
	}
	if failure := result.failure(); failure != nil {
		return nil, failure
	}
	if expectedVersion != "" && (!result.UpdateAvailable || result.LatestVersion != expectedVersion) {
		return nil, ErrVersionChanged
	}
	if result.ArtifactName == "" || !isValidSHA256Hex(result.ArtifactSHA256) {
		return nil, ErrNoArtifact
	}
	if err := validateSourceURL(result.DownloadURL, c.manifestURL); err != nil {
		return nil, newFailure(FailureSource, "", err)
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
	size, err := c.fetchPackage(ctx, result, file)
	if err != nil {
		return nil, err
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

func (c *Checker) fetchPackage(ctx context.Context, result CheckResult, file *os.File) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, c.downloadTimeout)
	defer cancel()
	var size int64
	var tooLarge, mismatch bool
	failure := c.retry(ctx, func() (bool, *Failure) {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return false, newFailure(FailureUnknown, err.Error(), err)
		}
		if err := file.Truncate(0); err != nil {
			return false, newFailure(FailureUnknown, err.Error(), err)
		}
		attempt, stop := context.WithCancelCause(ctx)
		defer stop(nil)
		stall := time.AfterFunc(c.stallTimeout, func() { stop(context.DeadlineExceeded) })
		defer stall.Stop()
		transport := func(err error) (bool, *Failure) {
			if cause := context.Cause(attempt); cause != nil && ctx.Err() == nil {
				err = cause
			}
			f := classifyTransport(err)
			return retryableFailure(f), f
		}
		request, err := http.NewRequestWithContext(attempt, http.MethodGet, result.DownloadURL, nil)
		if err != nil {
			return false, newFailure(FailureSource, "", err)
		}
		request.Header.Set("Accept", "application/octet-stream")
		request.Header.Set("User-Agent", "TailConnect/"+c.currentVersion)
		response, err := c.sourceClient().Do(request)
		if err != nil {
			return transport(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return retryableStatus(response.StatusCode), httpFailure("package", response.StatusCode)
		}
		if response.ContentLength > c.maxArtifactBytes {
			tooLarge = true
			return false, newFailure(FailureDownload, "package exceeds size limit", ErrArtifactTooLarge)
		}
		digest := sha256.New()
		body := &progressReader{reader: response.Body, progress: func() { stall.Reset(c.stallTimeout) }}
		size, err = io.Copy(io.MultiWriter(file, digest), io.LimitReader(body, c.maxArtifactBytes+1))
		if err != nil {
			return transport(err)
		}
		tooLarge = size > c.maxArtifactBytes
		mismatch = !tooLarge && !strings.EqualFold(hex.EncodeToString(digest.Sum(nil)), result.ArtifactSHA256)
		return false, nil
	})
	switch {
	case tooLarge:
		return 0, ErrArtifactTooLarge
	case mismatch:
		return 0, ErrDigestMismatch
	case failure != nil:
		log.Printf("[Updater] downloading update package failed: %s %s", failure.Code, failure.Detail)
		return 0, failure
	}
	return size, nil
}

type progressReader struct {
	reader   io.Reader
	progress func()
}

func (r *progressReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		r.progress()
	}
	return n, err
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
	if name == "" || len(name) > maxArtifactNameBytes || name == "." || name == ".." {
		return false
	}
	for i, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || (i > 0 && (c == '.' || c == '-' || c == '_'))) {
			return false
		}
	}
	return true
}

func parseSourceURL(raw, manifest string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("invalid update source URL")
	}
	if u.Scheme == "https" {
		return u, nil
	}
	base, err := url.Parse(manifest)
	if err == nil && u.Scheme == "http" && base.Scheme == "http" && strings.EqualFold(base.Host, u.Host) {
		if ip := net.ParseIP(base.Hostname()); ip != nil && ip.IsLoopback() {
			return u, nil
		}
	}
	return nil, errors.New("update sources require HTTPS (HTTP is allowed only on the configured loopback origin)")
}

func validateSourceURL(raw, manifest string) error {
	_, err := parseSourceURL(raw, manifest)
	return err
}

func (c *Checker) sourceClient() *http.Client {
	client := *c.client
	previousRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxUpdateRedirects {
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
	return &client
}
