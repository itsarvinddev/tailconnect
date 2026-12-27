package signaling

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/testutil/releasefeed"
	"github.com/itsarvinddev/tailconnect/internal/updater"
)

func TestUpdateDownloadAuthenticatesAndVerifiesBeforeResponse(t *testing.T) {
	const artifactName = "tailconnect_v2.0.0_linux_amd64.deb"
	const packageData = "release package bytes"
	digest := sha256.Sum256([]byte(packageData))
	var hits atomic.Int32
	var corrupt atomic.Bool
	upstream := releasefeed.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if strings.HasSuffix(r.URL.Path, "manifest.json") {
			_ = json.NewEncoder(w).Encode(updater.Manifest{SchemaVersion: 1, Version: "2.0.0", Artifacts: map[string]updater.ArtifactInfo{artifactName: {SHA256: hex.EncodeToString(digest[:])}}})
			return
		}
		if corrupt.Load() {
			_, _ = w.Write([]byte("CORRUPTED PACKAGE"))
			return
		}
		_, _ = w.Write([]byte(packageData))
	}))
	defer upstream.Close()
	s := &Server{updater: updater.NewChecker(updater.Config{CurrentVersion: "1.0.0", ManifestPublicKey: upstream.PublicKey, ManifestURL: upstream.URL + "/manifest.json", GOOS: "linux", GOARCH: "amd64", LinuxPackage: updater.LinuxPackageDeb})}
	request := func(remote string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/system/update/download", nil)
		r.RemoteAddr = remote
		return r
	}
	denied := httptest.NewRecorder()
	s.handleSystemUpdateDownload(denied, request("198.51.100.10:12345"))
	if denied.Code != http.StatusForbidden || hits.Load() != 0 {
		t.Fatalf("non-host download was not denied before fetch: %d hits=%d", denied.Code, hits.Load())
	}
	verified := httptest.NewRecorder()
	s.handleSystemUpdateDownload(verified, request("127.0.0.1:12345"))
	if verified.Code != http.StatusOK || verified.Body.String() != packageData {
		t.Fatalf("verified package response: %d %s", verified.Code, verified.Body.String())
	}
	if !strings.Contains(verified.Header().Get("Content-Disposition"), artifactName) || verified.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("incorrect download headers: %+v", verified.Header())
	}
	corrupt.Store(true)
	failed := httptest.NewRecorder()
	s.handleSystemUpdateDownload(failed, request("127.0.0.1:12345"))
	if failed.Code != http.StatusBadGateway || strings.Contains(failed.Body.String(), "CORRUPTED PACKAGE") || failed.Header().Get("Content-Disposition") != "" {
		t.Fatalf("unverified package escaped: status=%d headers=%+v body=%s", failed.Code, failed.Header(), failed.Body.String())
	}
}
