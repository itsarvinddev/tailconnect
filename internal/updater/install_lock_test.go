package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/testutil/releasefeed"
)

func TestInstallLockExcludesConcurrentOwnersAndSurvivesStaleFile(t *testing.T) {
	install := t.TempDir()
	name := filepath.Join(install, ".tailassist-update-lock")
	// A file left by any earlier version does not itself denote ownership.
	if err := os.WriteFile(name, []byte("stale nonce from a killed process"), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := acquireInstallLock(install)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	nonce := strings.Repeat("a", 64)
	if err := first.claim(nonce); err != nil {
		t.Fatal(err)
	}
	if other, err := acquireInstallLock(install); !errors.Is(err, ErrApplyBusy) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("concurrent lock acquired: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(name); err != nil {
		t.Fatalf("lock file must remain at a stable path: %v", err)
	}
	second, err := acquireInstallLock(install)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := second.matches(nonce); err != nil {
		t.Fatal(err)
	}
	if err := second.claim(strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}
	if err := second.matches(nonce); err == nil {
		t.Fatal("previous transaction nonce accepted")
	}
}

func TestUpdateDownloadCrashProcess(t *testing.T) {
	install, manifest := os.Getenv("TAILASSIST_UPDATER_CRASH_INSTALL"), os.Getenv("TAILASSIST_UPDATER_CRASH_MANIFEST")
	if install == "" || manifest == "" {
		t.Skip("subprocess only")
	}
	name := "tailassist-agent"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if runtime.GOOS == "darwin" {
		install = filepath.Join(install, "TailAssist.app", "Contents", "MacOS")
	}
	a := NewApplier(ApplyConfig{Checker: NewChecker(Config{CurrentVersion: "1.0.0", ManifestPublicKey: os.Getenv("TAILASSIST_TEST_RELEASE_KEY"), ManifestURL: manifest}), ExecutablePath: filepath.Join(install, name)})
	if !a.Status().Available {
		t.Fatalf("subprocess applier unavailable: %+v", a.Status())
	}
	_, err := a.StageAndSchedule(context.Background(), "2.0.0")
	t.Fatalf("subprocess should be killed while its download is blocked: %v", err)
}

func TestUpdateLockReleasedWhenProcessDiesDuringDownload(t *testing.T) {
	install, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	binaries := install
	extension := ""
	suffix := ".tar.gz"
	if runtime.GOOS == "windows" {
		extension = ".exe"
		suffix = ".zip"
	}
	if runtime.GOOS == "darwin" {
		binaries = filepath.Join(install, "TailAssist.app", "Contents", "MacOS")
		if err := os.MkdirAll(binaries, 0755); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binaries, "tailassist-agent"+extension), []byte("old application remains untouched"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := copyRegular(self, filepath.Join(binaries, "tailassist-updater"+extension), 0755); err != nil {
		t.Fatal(err)
	}
	// Retry deliberately receives a verified but incomplete package. Reaching
	// extraction/preflight proves the new process reclaimed the crashed lease;
	// no test ever installs or launches replacement application bytes.
	archive := testTar(t, testEntry{name: "README.md", body: "update lock recovery fixture"})
	if runtime.GOOS == "windows" {
		var data bytes.Buffer
		writer := zip.NewWriter(&data)
		entry, err := writer.Create("README.md")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = entry.Write([]byte("update lock recovery fixture"))
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		archive = data.Bytes()
	}
	digest := sha256.Sum256(archive)
	artifactName := "tailconnect_v2.0.0_" + runtime.GOOS + "_" + runtime.GOARCH + suffix
	started := make(chan struct{})
	var once sync.Once
	var retry atomic.Bool
	upstream := releasefeed.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "manifest.json") {
			_ = json.NewEncoder(w).Encode(Manifest{SchemaVersion: 1, Version: "2.0.0", Artifacts: map[string]ArtifactInfo{artifactName: {SHA256: hex.EncodeToString(digest[:])}}})
			return
		}
		if !retry.Load() {
			once.Do(func() { close(started) })
			<-r.Context().Done()
			return
		}
		_, _ = w.Write(archive)
	}))
	defer upstream.Close()
	command := exec.Command(self, "-test.run=^TestUpdateDownloadCrashProcess$")
	command.Env = append(os.Environ(), "TAILASSIST_UPDATER_CRASH_INSTALL="+install, "TAILASSIST_UPDATER_CRASH_MANIFEST="+upstream.URL+"/manifest.json", "TAILASSIST_TEST_RELEASE_KEY="+upstream.PublicKey)
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("subprocess did not enter artifact download")
	}
	if lease, err := acquireInstallLock(install); !errors.Is(err, ErrApplyBusy) {
		if lease != nil {
			lease.Close()
		}
		t.Fatalf("downloader did not hold exclusive OS lock: %v", err)
	}
	if err := command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = command.Wait()
	if _, err := os.Stat(filepath.Join(install, ".tailassist-update-lock")); err != nil {
		t.Fatal("crash fixture did not retain the lock file")
	}
	retry.Store(true)
	a := NewApplier(ApplyConfig{Checker: NewChecker(Config{CurrentVersion: "1.0.0", ManifestPublicKey: upstream.PublicKey, ManifestURL: upstream.URL + "/manifest.json"}), ExecutablePath: filepath.Join(binaries, "tailassist-agent"+extension)})
	_, err = a.StageAndSchedule(context.Background(), "2.0.0")
	if errors.Is(err, ErrApplyBusy) || err == nil {
		t.Fatalf("retry did not reclaim stale lock safely: %v; child output=%s", err, output.String())
	}
	if !strings.Contains(err.Error(), "update preflight failed") && !strings.Contains(err.Error(), "update extraction failed") {
		t.Fatalf("retry failed before verified extraction/preflight: %v", err)
	}
	if raw, _ := os.ReadFile(filepath.Join(binaries, "tailassist-agent"+extension)); string(raw) != "old application remains untouched" {
		t.Fatal("crashed or retried preparation modified the installed application")
	}
}
