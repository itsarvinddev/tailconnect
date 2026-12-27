package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/testutil/releasefeed"
)

type signedFeed struct {
	manifest, signature []byte
	publicKey           string
}

func newSignedFeed(t *testing.T, artifacts map[string]ArtifactInfo) signedFeed {
	t.Helper()
	source := releasefeed.New(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(Manifest{SchemaVersion: 1, Version: "v9.0.0", Artifacts: artifacts})
	}))
	t.Cleanup(source.Close)
	read := func(path string) []byte {
		resp, err := source.Client().Get(source.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	manifest := read("/manifest.json")
	return signedFeed{manifest: manifest, signature: read("/manifest.json.asc"), publicKey: source.PublicKey}
}

func (f signedFeed) serve(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, ".asc") {
		_, _ = w.Write(f.signature)
		return
	}
	_, _ = w.Write(f.manifest)
}

func feedChecker(feed signedFeed, url string, adjust func(*Config)) *Checker {
	cfg := Config{
		CurrentVersion: "1.0.0", ManifestPublicKey: feed.publicKey, ManifestURL: url,
		GOOS: "linux", LinuxPackage: LinuxPackageDeb, GOARCH: "amd64",
		RetryDelays: []time.Duration{time.Millisecond, time.Millisecond},
	}
	if adjust != nil {
		adjust(&cfg)
	}
	return NewChecker(cfg)
}

func assertNoURL(t *testing.T, values ...string) {
	t.Helper()
	for _, value := range values {
		for _, leak := range []string{"://", "secret-token", "sig=", "jwt=", "?"} {
			if strings.Contains(value, leak) {
				t.Fatalf("%q leaked into %q", leak, value)
			}
		}
	}
}

func TestDefaultClientHasNoSingleTotalTimeout(t *testing.T) {
	checker := NewChecker(Config{})
	if checker.client.Timeout != 0 {
		t.Fatalf("client timeout %v covers the whole redirect chain", checker.client.Timeout)
	}
	transport := checker.client.Transport.(*http.Transport)
	if transport.Proxy == nil || transport.ResponseHeaderTimeout < 10*time.Second || transport.TLSHandshakeTimeout < 5*time.Second {
		t.Fatalf("transport timeouts: %+v", transport)
	}
	if checker.checkTimeout < 30*time.Second || checker.downloadTimeout < 10*time.Minute {
		t.Fatalf("overall deadlines: check %v download %v", checker.checkTimeout, checker.downloadTimeout)
	}
}

func TestSlowHeaderIsRetried(t *testing.T) {
	feed := newSignedFeed(t, nil)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		feed.serve(w, r)
	}))
	defer server.Close()
	result := feedChecker(feed, server.URL+"/manifest.json", func(c *Config) { c.AttemptTimeout = 200 * time.Millisecond }).Check(context.Background(), true)
	if result.Error != "" || !result.UpdateAvailable || hits.Load() != 3 {
		t.Fatalf("result %+v after %d requests", result, hits.Load())
	}
}

func TestRedirectThenSlowBodySucceeds(t *testing.T) {
	feed := newSignedFeed(t, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/cdn/") {
			time.Sleep(100 * time.Millisecond)
			http.Redirect(w, r, "/cdn"+r.URL.Path+"?sig=secret-token", http.StatusFound)
			return
		}
		w.(http.Flusher).Flush()
		time.Sleep(150 * time.Millisecond)
		feed.serve(w, r)
	}))
	defer server.Close()
	result := feedChecker(feed, server.URL+"/manifest.json", nil).Check(context.Background(), true)
	if result.Error != "" || result.LatestVersion != "v9.0.0" {
		t.Fatalf("slow redirected feed failed: %+v", result)
	}
}

func TestTransientServerErrorThenSuccess(t *testing.T) {
	feed := newSignedFeed(t, nil)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		feed.serve(w, r)
	}))
	defer server.Close()
	result := feedChecker(feed, server.URL+"/manifest.json", nil).Check(context.Background(), true)
	if result.Error != "" || hits.Load() != 3 {
		t.Fatalf("result %+v after %d requests", result, hits.Load())
	}
}

func TestHTTPStatusFailuresAreClassifiedAndNotRetried(t *testing.T) {
	for status, code := range map[int]string{
		http.StatusNotFound:        FailureNotFound,
		http.StatusForbidden:       FailureRateLimited,
		http.StatusTooManyRequests: FailureRateLimited,
	} {
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(status)
		}))
		result := feedChecker(signedFeed{}, server.URL+"/manifest.json?sig=secret-token", nil).Check(context.Background(), true)
		server.Close()
		if result.ErrorCode != code || result.Error == "" || hits.Load() != 1 {
			t.Fatalf("status %d: %+v after %d requests", status, result, hits.Load())
		}
		assertNoURL(t, result.Error, result.ErrorDetail)
	}
}

func TestForcedCheckAfterFailureTriesAgain(t *testing.T) {
	feed := newSignedFeed(t, nil)
	var broken atomic.Bool
	var hits atomic.Int32
	broken.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if broken.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		feed.serve(w, r)
	}))
	defer server.Close()
	checker := feedChecker(feed, server.URL+"/manifest.json", nil)
	if result := checker.Check(context.Background(), false); result.ErrorCode != FailureNotFound {
		t.Fatalf("expected failure: %+v", result)
	}
	broken.Store(false)
	if result := checker.Check(context.Background(), true); result.Error != "" || result.ErrorCode != "" {
		t.Fatalf("forced check reused the failure: %+v", result)
	}
	if ttl := checker.ttl(CheckResult{Error: "x"}); ttl > failureCacheTTL {
		t.Fatalf("failures are cached for %v", ttl)
	}
}

func TestAbandonedCheckIsNotCached(t *testing.T) {
	feed := newSignedFeed(t, nil)
	server := httptest.NewServer(http.HandlerFunc(feed.serve))
	defer server.Close()
	checker := feedChecker(feed, server.URL+"/manifest.json", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if result := checker.Check(ctx, false); result.ErrorCode != FailureCanceled {
		t.Fatalf("cancelled check: %+v", result)
	}
	if result := checker.Check(context.Background(), false); result.Error != "" {
		t.Fatalf("cancellation was cached: %+v", result)
	}
}

func TestNetworkFailuresNeverExposeURLs(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := "http://" + listener.Addr().String()
	listener.Close()
	hanging := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer hanging.Close()
	for base, code := range map[string]string{refused: FailureOffline, hanging.URL: FailureTimeout} {
		checker := feedChecker(signedFeed{}, base+"/manifest.json?sig=secret-token&jwt=secret-token", func(c *Config) { c.AttemptTimeout = 50 * time.Millisecond })
		result := checker.Check(context.Background(), true)
		if result.ErrorCode != code {
			t.Fatalf("%s: %+v", code, result)
		}
		assertNoURL(t, result.Error, result.ErrorDetail)
		_, downloadErr := checker.PrepareDownload(context.Background())
		if downloadErr == nil {
			t.Fatal("download succeeded without a manifest")
		}
		assertNoURL(t, downloadErr.Error(), Describe(downloadErr).Message())
	}
	if got := SanitizeDetail(`Get "https://release-assets.example/a?sig=secret-token": context deadline exceeded`); strings.Contains(got, "secret-token") || strings.Contains(got, "://") {
		t.Fatalf("unsanitized: %q", got)
	}
}

func TestSlowDownloadRetriesStallsAndVerifies(t *testing.T) {
	payload := []byte("verified package bytes")
	sum := sha256.Sum256(payload)
	const name = "tailconnect_v9.0.0_linux_amd64.deb"
	feed := newSignedFeed(t, map[string]ArtifactInfo{name: {SHA256: hex.EncodeToString(sum[:])}})
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, name) {
			feed.serve(w, r)
			return
		}
		flusher := w.(http.Flusher)
		if attempts.Add(1) == 1 {
			_, _ = w.Write(payload[:5])
			flusher.Flush()
			<-r.Context().Done()
			return
		}
		for _, b := range payload {
			_, _ = w.Write([]byte{b})
			flusher.Flush()
			time.Sleep(20 * time.Millisecond)
		}
	}))
	defer server.Close()
	checker := feedChecker(feed, server.URL+"/manifest.json", func(c *Config) { c.StallTimeout = 200 * time.Millisecond })
	var received bytes.Buffer
	if _, err := checker.Download(context.Background(), &received); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(received.Bytes(), payload) || attempts.Load() != 2 {
		t.Fatalf("got %q after %d attempts", received.Bytes(), attempts.Load())
	}
}
