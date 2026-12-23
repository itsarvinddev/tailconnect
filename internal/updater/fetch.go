package updater

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	dialTimeout           = 10 * time.Second
	tlsHandshakeTimeout   = 10 * time.Second
	responseHeaderTimeout = 20 * time.Second

	defaultAttemptTimeout  = 30 * time.Second
	defaultCheckTimeout    = 60 * time.Second
	defaultDownloadTimeout = 30 * time.Minute
	defaultStallTimeout    = 60 * time.Second
	failureCacheTTL        = 30 * time.Second

	maxDetailBytes = 120
)

var defaultRetryDelays = []time.Duration{500 * time.Millisecond, 1500 * time.Millisecond}

const (
	FailureOffline     = "offline"
	FailureTimeout     = "timeout"
	FailureSecureLink  = "secure_connection"
	FailureNotFound    = "not_found"
	FailureRateLimited = "rate_limited"
	FailureServer      = "server_error"
	FailureSignature   = "bad_signature"
	FailureManifest    = "bad_manifest"
	FailureSource      = "bad_source"
	FailureDownload    = "bad_download"
	FailureNoArtifact  = "no_artifact"
	FailureCanceled    = "canceled"
	FailureDisabled    = "disabled"
	FailureUnknown     = "unknown"
)

var failureMessages = map[string]string{
	FailureOffline:     "Couldn't reach the update server. Check the internet connection and try again.",
	FailureTimeout:     "The update server took too long to answer. Try again.",
	FailureSecureLink:  "Couldn't make a secure connection to the update server. Check this computer's date and time, and whether the network needs a sign-in.",
	FailureNotFound:    "No published release was found. Try again later.",
	FailureRateLimited: "The update server is limiting requests right now. Try again in a few minutes.",
	FailureServer:      "The update server had a problem. Try again in a few minutes.",
	FailureSignature:   "The update information failed signature verification, so it was ignored. Try again later.",
	FailureManifest:    "The update information couldn't be read. Try again later.",
	FailureSource:      "The update address isn't allowed. Updates must come over a secure connection.",
	FailureDownload:    "The downloaded update failed verification and was deleted. Try again.",
	FailureNoArtifact:  "There is no update package for this kind of computer yet.",
	FailureCanceled:    "The update check was cancelled.",
	FailureDisabled:    "Update checks are turned off on this computer.",
	FailureUnknown:     "Couldn't check for updates. Try again.",
}

type Failure struct {
	Code   string
	Detail string
	cause  error
}

func (f *Failure) Message() string { return failureMessages[f.Code] }

func (f *Failure) Error() string {
	if f.Detail == "" {
		return f.Message()
	}
	return f.Message() + " (" + f.Detail + ")"
}

func (f *Failure) Unwrap() error { return f.cause }

func newFailure(code, detail string, cause error) *Failure {
	return &Failure{Code: code, Detail: SanitizeDetail(detail), cause: cause}
}

func Describe(err error) *Failure {
	if err == nil {
		return nil
	}
	var failure *Failure
	if errors.As(err, &failure) {
		return failure
	}
	switch {
	case errors.Is(err, ErrDisabled):
		return newFailure(FailureDisabled, "", err)
	case errors.Is(err, ErrNoArtifact):
		return newFailure(FailureNoArtifact, "", err)
	case errors.Is(err, ErrDigestMismatch), errors.Is(err, ErrArtifactTooLarge):
		return newFailure(FailureDownload, err.Error(), err)
	}
	return classifyTransport(err)
}

func classifyTransport(err error) *Failure {
	cause := err
	var requestErr *url.Error
	if errors.As(err, &requestErr) {
		cause = requestErr.Err
	}
	detail := cause.Error()
	var (
		dnsErr      *net.DNSError
		netErr      net.Error
		opErr       *net.OpError
		unknownCA   x509.UnknownAuthorityError
		invalidCert x509.CertificateInvalidError
		wrongHost   x509.HostnameError
		verifyErr   *tls.CertificateVerificationError
	)
	switch {
	case errors.Is(err, context.Canceled):
		return newFailure(FailureCanceled, "", err)
	case errors.As(err, &dnsErr):
		return newFailure(FailureOffline, "name lookup failed", err)
	case errors.As(err, &verifyErr), errors.As(err, &unknownCA), errors.As(err, &invalidCert), errors.As(err, &wrongHost):
		return newFailure(FailureSecureLink, detail, err)
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return newFailure(FailureTimeout, "", err)
	case errors.As(err, &opErr), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return newFailure(FailureOffline, detail, err)
	}
	return newFailure(FailureUnknown, detail, err)
}

func httpFailure(kind string, status int) *Failure {
	code := FailureServer
	switch status {
	case http.StatusNotFound, http.StatusGone:
		code = FailureNotFound
	case http.StatusForbidden, http.StatusTooManyRequests:
		code = FailureRateLimited
	}
	return newFailure(code, fmt.Sprintf("%s: HTTP %d", kind, status), nil)
}

func retryableStatus(status int) bool {
	return status == http.StatusRequestTimeout || status >= 500
}

func retryableFailure(f *Failure) bool {
	return f.Code == FailureOffline || f.Code == FailureTimeout
}

var (
	urlPattern   = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"']+`)
	queryPattern = regexp.MustCompile(`\?[^\s"']*=[^\s"']*`)
)

func SanitizeDetail(detail string) string {
	detail = urlPattern.ReplaceAllString(detail, "")
	detail = queryPattern.ReplaceAllString(detail, "")
	detail = strings.Join(strings.Fields(detail), " ")
	detail = strings.Trim(detail, ` ":`)
	if len(detail) > maxDetailBytes {
		detail = strings.ToValidUTF8(detail[:maxDetailBytes], "") + "…"
	}
	return detail
}

func newHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyFromEnvironment
	transport.DialContext = (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = tlsHandshakeTimeout
	transport.ResponseHeaderTimeout = responseHeaderTimeout
	transport.ForceAttemptHTTP2 = true
	return &http.Client{Transport: transport}
}

func (c *Checker) retry(ctx context.Context, attempt func() (retryable bool, err *Failure)) *Failure {
	for i := 0; ; i++ {
		retryable, failure := attempt()
		if failure == nil {
			return nil
		}
		if !retryable || i >= len(c.retryDelays) || ctx.Err() != nil {
			return failure
		}
		select {
		case <-ctx.Done():
			return failure
		case <-time.After(c.retryDelays[i]):
		}
	}
}
