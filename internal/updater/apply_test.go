package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/testutil/releasefeed"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--plan" {
		if os.Getenv("TAILCONNECT_UPDATER_TEST_HANG_HELPER") == "1" {
			time.Sleep(time.Hour)
			os.Exit(0)
		}
		set := flag.NewFlagSet("test-updater", flag.ContinueOnError)
		plan := set.String("plan", "", "")
		digest := set.String("sha256", "", "")
		if err := set.Parse(os.Args[1:]); err != nil {
			os.Exit(2)
		}
		if err := RunHelper(context.Background(), *plan, *digest, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestUpdateSuccessorProcess(t *testing.T) {
	if os.Getenv("TAILCONNECT_UPDATER_TEST_SUCCESSOR") != "1" {
		t.Skip("subprocess only")
	}
	if os.Getenv("TAILCONNECT_UPDATER_TEST_FAIL") == "1" {
		os.Exit(7)
	}
	if err := NotifyReady(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
}

func TestReplaceFilesRestoresAllTargetsOnMidwayFailure(t *testing.T) {
	install := t.TempDir()
	transaction := filepath.Join(install, "transaction")
	if err := os.MkdirAll(filepath.Join(transaction, "payload"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tailassist-agent", "tailassist-desktop"} {
		if err := os.WriteFile(filepath.Join(install, name), []byte("old-"+name), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(transaction, "payload", name), []byte("new-"+name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(install, "unrelated"), []byte("untouched"), 0600)
	failed := false
	rename := func(src, dst string) error {
		if !failed && filepath.Base(src) == "tailassist-desktop" && strings.Contains(src, "payload") {
			failed = true
			return errors.New("simulated disk failure")
		}
		return os.Rename(src, dst)
	}
	_, err := replaceFiles(applyPlan{InstallDir: install, Targets: []string{"tailassist-agent", "tailassist-desktop"}}, transaction, rename)
	if err == nil {
		t.Fatal("injected replacement failure ignored")
	}
	for _, name := range []string{"tailassist-agent", "tailassist-desktop"} {
		raw, err := os.ReadFile(filepath.Join(install, name))
		if err != nil || string(raw) != "old-"+name {
			t.Fatalf("rollback lost %s: %q %v", name, raw, err)
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(install, "unrelated")); string(raw) != "untouched" {
		t.Fatal("unrelated file changed")
	}
}

func TestReplaceFilesRollbackRemovesNewTargets(t *testing.T) {
	install := t.TempDir()
	transaction := filepath.Join(install, "transaction")
	_ = os.MkdirAll(filepath.Join(transaction, "payload"), 0700)
	_ = os.WriteFile(filepath.Join(install, "tailassist-agent"), []byte("old"), 0755)
	for _, name := range []string{"tailassist-agent", "tailassist-updater"} {
		_ = os.WriteFile(filepath.Join(transaction, "payload", name), []byte("new"), 0755)
	}
	rollback, err := replaceFiles(applyPlan{InstallDir: install, Targets: []string{"tailassist-agent", "tailassist-updater"}}, transaction, os.Rename)
	if err != nil {
		t.Fatal(err)
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(install, "tailassist-agent")); string(raw) != "old" {
		t.Fatal("old bytes not restored")
	}
	if _, err := os.Stat(filepath.Join(install, "tailassist-updater")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("newly introduced target retained after rollback")
	}
}

func TestAutomaticUpdateHelperWaitsAndInstallsVerifiedArchive(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("portable Linux user-install integration")
	}
	t.Setenv("TAILCONNECT_UPDATER_TEST_SUCCESSOR", "1")
	install, checker := prepareTestInstall(t)
	a := NewApplier(ApplyConfig{Checker: checker, ExecutablePath: filepath.Join(install, "tailassist-agent"), RestartArgs: []string{"-test.run=^TestUpdateSuccessorProcess$"}})
	if !a.Status().Available {
		t.Fatalf("applier unavailable: %+v", a.Status())
	}
	status, err := a.StageAndSchedule(context.Background(), "2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "scheduled" || !status.RestartRequired {
		t.Fatalf("unexpected schedule: %+v", status)
	}
	if raw, _ := os.ReadFile(filepath.Join(install, "tailassist-agent")); string(raw) != "old-agent" {
		t.Fatal("live executable changed before parent exit")
	}
	if _, err := a.StageAndSchedule(context.Background(), "2.0.0"); !errors.Is(err, ErrApplyBusy) {
		t.Fatalf("concurrent update accepted: %v", err)
	}
	if err := a.parentLifetime.Close(); err != nil {
		t.Fatal(err)
	}
	_ = a.installLock.Close()
	final := waitApplyStatus(t, install, "applied")
	if final.TargetVersion != "2.0.0" {
		t.Fatalf("wrong applied version: %+v", final)
	}
	if err := validateExecutable(filepath.Join(install, "tailassist-agent"), runtime.GOOS, runtime.GOARCH); err != nil {
		t.Fatal(err)
	}
}

func TestAutomaticUpdateHelperCancellationAndStartupRollback(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("portable Linux user-install integration")
	}
	for _, mode := range []string{"cancel", "startup failure", "staged corruption"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("TAILCONNECT_UPDATER_TEST_SUCCESSOR", "1")
			if mode == "startup failure" {
				t.Setenv("TAILCONNECT_UPDATER_TEST_FAIL", "1")
			}
			install, checker := prepareTestInstall(t)
			a := NewApplier(ApplyConfig{Checker: checker, ExecutablePath: filepath.Join(install, "tailassist-agent"), RestartArgs: []string{"-test.run=^TestUpdateSuccessorProcess$"}})
			if _, err := a.StageAndSchedule(context.Background(), "2.0.0"); err != nil {
				t.Fatal(err)
			}
			if mode == "cancel" {
				if err := a.CancelScheduled(); err != nil {
					t.Fatal(err)
				}
				waitApplyStatus(t, install, "failed")
			} else if mode == "staged corruption" {
				entries, _ := os.ReadDir(install)
				for _, entry := range entries {
					if entry.IsDir() && strings.HasPrefix(entry.Name(), ".tailassist-update-") {
						if err := os.WriteFile(filepath.Join(install, entry.Name(), "payload", "tailassist-agent"), []byte("corruption after helper acknowledgement"), 0755); err != nil {
							t.Fatal(err)
						}
					}
				}
				_ = a.parentLifetime.Close()
				_ = a.installLock.Close()
				waitApplyStatus(t, install, "failed")
			} else {
				_ = a.parentLifetime.Close()
				_ = a.installLock.Close()
				waitApplyStatus(t, install, "rolled_back")
			}
			if raw, _ := os.ReadFile(filepath.Join(install, "tailassist-agent")); string(raw) != "old-agent" {
				t.Fatalf("old executable lost on %s", mode)
			}
		})
	}
}

func TestAutomaticUpdateMovesAnInstallToTheNewProgramNames(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("portable Linux user-install integration")
	}
	cases := []struct {
		name, installed, archive string
	}{
		{"legacy install, renamed archive", "tailassist", "tailconnect"},
		{"renamed install, legacy archive", "tailconnect", "tailassist"},
		{"renamed install, renamed archive", "tailconnect", "tailconnect"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TAILCONNECT_UPDATER_TEST_SUCCESSOR", "1")
			install, checker := prepareNamedTestInstall(t, tc.installed, tc.archive)
			a := NewApplier(ApplyConfig{Checker: checker, ExecutablePath: filepath.Join(install, tc.installed+"-agent"), RestartArgs: []string{"-test.run=^TestUpdateSuccessorProcess$"}})
			if !a.Status().Available {
				t.Fatalf("applier unavailable: %+v", a.Status())
			}
			if _, err := a.StageAndSchedule(context.Background(), "2.0.0"); err != nil {
				t.Fatal(err)
			}
			if err := a.parentLifetime.Close(); err != nil {
				t.Fatal(err)
			}
			_ = a.installLock.Close()
			waitApplyStatus(t, install, "applied")
			for _, program := range []string{"agent", "desktop", "updater"} {
				if err := validateExecutable(filepath.Join(install, "tailconnect-"+program), runtime.GOOS, runtime.GOARCH); err != nil {
					t.Fatalf("tailconnect-%s after the update: %v", program, err)
				}
				if _, err := os.Lstat(filepath.Join(install, "tailassist-"+program)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("tailassist-%s is still installed: %v", program, err)
				}
			}
		})
	}
}

func TestAutomaticUpdateRestoresTheLegacyProgramNamesWhenTheNewVersionFailsToStart(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("portable Linux user-install integration")
	}
	t.Setenv("TAILCONNECT_UPDATER_TEST_SUCCESSOR", "1")
	t.Setenv("TAILCONNECT_UPDATER_TEST_FAIL", "1")
	install, checker := prepareNamedTestInstall(t, "tailassist", "tailconnect")
	a := NewApplier(ApplyConfig{Checker: checker, ExecutablePath: filepath.Join(install, "tailassist-agent"), RestartArgs: []string{"-test.run=^TestUpdateSuccessorProcess$"}})
	if _, err := a.StageAndSchedule(context.Background(), "2.0.0"); err != nil {
		t.Fatal(err)
	}
	_ = a.parentLifetime.Close()
	_ = a.installLock.Close()
	waitApplyStatus(t, install, "rolled_back")
	for program, want := range map[string]string{"agent": "old-agent", "desktop": "old-desktop"} {
		if raw, err := os.ReadFile(filepath.Join(install, "tailassist-"+program)); err != nil || string(raw) != want {
			t.Fatalf("tailassist-%s after rollback: %q %v", program, raw, err)
		}
		if _, err := os.Lstat(filepath.Join(install, "tailconnect-"+program)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("tailconnect-%s was left behind by the rollback: %v", program, err)
		}
	}
	if err := validateExecutable(filepath.Join(install, "tailassist-updater"), runtime.GOOS, runtime.GOARCH); err != nil {
		t.Fatalf("tailassist-updater after rollback: %v", err)
	}
}

func TestReplaceFilesRetiresLegacyProgramNamesAndRollbackRestoresThem(t *testing.T) {
	install := t.TempDir()
	transaction := filepath.Join(install, "transaction")
	if err := os.MkdirAll(filepath.Join(transaction, "payload"), 0700); err != nil {
		t.Fatal(err)
	}
	programs := []string{"agent", "desktop", "updater"}
	var targets []string
	for _, program := range programs {
		if err := os.WriteFile(filepath.Join(install, "tailassist-"+program), []byte("old-"+program), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(transaction, "payload", "tailconnect-"+program), []byte("new-"+program), 0755); err != nil {
			t.Fatal(err)
		}
		targets = append(targets, "tailconnect-"+program)
	}
	if err := os.WriteFile(filepath.Join(transaction, "payload", "install.sh"), []byte("new-install"), 0755); err != nil {
		t.Fatal(err)
	}
	targets = append(targets, "install.sh")
	rollback, err := replaceFiles(applyPlan{InstallDir: install, Targets: targets}, transaction, os.Rename)
	if err != nil {
		t.Fatal(err)
	}
	for _, program := range programs {
		if raw, err := os.ReadFile(filepath.Join(install, "tailconnect-"+program)); err != nil || string(raw) != "new-"+program {
			t.Fatalf("tailconnect-%s after replace: %q %v", program, raw, err)
		}
		if _, err := os.Lstat(filepath.Join(install, "tailassist-"+program)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("tailassist-%s was not retired: %v", program, err)
		}
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	for _, program := range programs {
		if raw, err := os.ReadFile(filepath.Join(install, "tailassist-"+program)); err != nil || string(raw) != "old-"+program {
			t.Fatalf("tailassist-%s after rollback: %q %v", program, raw, err)
		}
		if _, err := os.Lstat(filepath.Join(install, "tailconnect-"+program)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("tailconnect-%s survived the rollback: %v", program, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(install, "install.sh")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("install.sh survived the rollback: %v", err)
	}
}

func TestReplaceFilesRestoresRetiredNamesWhenRetiringFailsMidway(t *testing.T) {
	install := t.TempDir()
	transaction := filepath.Join(install, "transaction")
	if err := os.MkdirAll(filepath.Join(transaction, "payload"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, program := range []string{"agent", "desktop"} {
		_ = os.WriteFile(filepath.Join(install, "tailassist-"+program), []byte("old-"+program), 0755)
		_ = os.WriteFile(filepath.Join(transaction, "payload", "tailconnect-"+program), []byte("new-"+program), 0755)
	}
	rename := func(src, dst string) error {
		if filepath.Base(src) == "tailassist-desktop" && strings.Contains(dst, "backup") {
			return errors.New("simulated disk failure")
		}
		return os.Rename(src, dst)
	}
	if _, err := replaceFiles(applyPlan{InstallDir: install, Targets: []string{"tailconnect-agent", "tailconnect-desktop"}}, transaction, rename); err == nil {
		t.Fatal("injected failure ignored")
	}
	for _, program := range []string{"agent", "desktop"} {
		if raw, err := os.ReadFile(filepath.Join(install, "tailassist-"+program)); err != nil || string(raw) != "old-"+program {
			t.Fatalf("tailassist-%s after the failed replace: %q %v", program, raw, err)
		}
		if _, err := os.Lstat(filepath.Join(install, "tailconnect-"+program)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("tailconnect-%s was left behind: %v", program, err)
		}
	}
}

func TestStagePortableTargetsKeepsOrAdoptsProgramNames(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	stage := func(t *testing.T, mainName string, archive ...string) ([]string, string, error) {
		t.Helper()
		payload := t.TempDir()
		for _, name := range archive {
			if err := copyRegular(self, filepath.Join(payload, name+ext), 0755); err != nil {
				t.Fatal(err)
			}
		}
		plan := applyPlan{Platform: runtime.GOOS, Architecture: runtime.GOARCH, MainName: mainName + ext}
		err := stagePortableTargets(payload, &plan)
		return plan.Targets, payload, err
	}
	legacy := []string{"tailassist-desktop", "tailassist-agent", "tailassist-updater"}
	current := []string{"tailconnect-desktop", "tailconnect-agent", "tailconnect-updater"}
	cases := []struct {
		name, mainName string
		archive, want  []string
	}{
		{"legacy install keeps a legacy archive as it is", "tailassist-agent", legacy, legacy},
		{"legacy install adopts the names of a renamed archive", "tailassist-desktop", current, current},
		{"renamed install renames the files of a legacy archive", "tailconnect-agent", legacy, current},
		{"renamed install keeps a renamed archive as it is", "tailconnect-desktop", current, current},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			targets, payload, err := stage(t, tc.mainName, tc.archive...)
			if err != nil {
				t.Fatal(err)
			}
			if len(targets) != len(tc.want) {
				t.Fatalf("targets = %v, want %v", targets, tc.want)
			}
			for i, name := range tc.want {
				if targets[i] != name+ext {
					t.Fatalf("targets = %v, want %v", targets, tc.want)
				}
				if err := regularFile(filepath.Join(payload, name+ext)); err != nil {
					t.Fatalf("staged file %s: %v", name, err)
				}
			}
		})
	}
	if _, _, err := stage(t, "tailassist-agent", "tailassist-desktop", "tailconnect-desktop", "tailassist-agent", "tailassist-updater"); err == nil {
		t.Fatal("an archive with both spellings of one program was accepted")
	}
	if _, _, err := stage(t, "tailassist-agent", "tailconnect-desktop", "tailconnect-agent"); err == nil {
		t.Fatal("an archive without the updater was accepted")
	}
}

func prepareTestInstall(t *testing.T) (string, *Checker) {
	t.Helper()
	return prepareNamedTestInstall(t, "tailassist", "tailassist")
}

func prepareNamedTestInstall(t *testing.T, installedPrefix, archivePrefix string) (string, *Checker) {
	t.Helper()
	install := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(install, installedPrefix+"-agent"), []byte("old-agent"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(install, installedPrefix+"-desktop"), []byte("old-desktop"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := copyRegular(self, filepath.Join(install, installedPrefix+"-updater"), 0755); err != nil {
		t.Fatal(err)
	}
	archive := testTar(t, testEntry{name: archivePrefix + "-agent", body: string(binary)}, testEntry{name: archivePrefix + "-desktop", body: string(binary)}, testEntry{name: archivePrefix + "-updater", body: string(binary)})
	digest := sha256.Sum256(archive)
	name := "tailconnect_v2.0.0_linux_" + runtime.GOARCH + ".tar.gz"
	server := releasefeed.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "manifest.json") {
			_ = json.NewEncoder(w).Encode(Manifest{SchemaVersion: 1, Version: "2.0.0", Artifacts: map[string]ArtifactInfo{name: {SHA256: hex.EncodeToString(digest[:])}, "tailconnect_v2.0.0_linux_" + runtime.GOARCH + ".deb": {SHA256: strings.Repeat("f", 64)}}})
			return
		}
		if !strings.HasSuffix(r.URL.Path, name) {
			t.Errorf("automatic installer selected nonportable artifact: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = io.Copy(w, bytes.NewReader(archive))
	}))
	t.Cleanup(server.Close)
	return install, NewChecker(Config{CurrentVersion: "1.0.0", ManifestPublicKey: server.PublicKey, ManifestURL: server.URL + "/manifest.json"})
}

func waitApplyStatus(t *testing.T, install, state string) ApplyStatus {
	t.Helper()
	deadline := time.After(15 * time.Second)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	var status ApplyStatus
	for {
		select {
		case <-ticker.C:
			raw, _ := os.ReadFile(filepath.Join(install, ".tailassist-update-status.json"))
			if json.Unmarshal(raw, &status) == nil && status.State == state {
				return status
			}
		case <-deadline:
			entries, _ := os.ReadDir(install)
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".tailassist-update-") {
					raw, _ := os.ReadFile(filepath.Join(install, entry.Name(), "helper.log"))
					t.Log(string(raw))
				}
			}
			t.Fatalf("timed out waiting for %s; status=%+v", state, status)
			return status
		}
	}
}

func TestNotifyReadyRejectsUnboundOutputPaths(t *testing.T) {
	file := filepath.Join(t.TempDir(), "arbitrary-output")
	t.Setenv("TAILCONNECT_UPDATE_READY_PATH", file)
	t.Setenv("TAILCONNECT_UPDATE_READY_NONCE", strings.Repeat("a", 64))
	if err := NotifyReady(); err == nil {
		t.Fatal("arbitrary handshake output accepted")
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("arbitrary output was written")
	}
}

func TestBundledRestartPreservesOriginalProcessAndArguments(t *testing.T) {
	for _, test := range []struct {
		name, main string
		native     bool
		args       []string
		executable string
		wantArgs   []string
	}{
		{name: "agent arguments", main: "tailassist-agent", args: []string{"--dev-local", "--addr", "127.0.0.1:9912"}, executable: "tailassist-agent", wantArgs: []string{"--dev-local", "--addr", "127.0.0.1:9912"}},
		{name: "direct desktop arguments", main: "tailassist-desktop", args: []string{"--no-open", "--addr", "127.0.0.1:9913"}, executable: "tailassist-desktop", wantArgs: []string{"--no-open", "--addr", "127.0.0.1:9913"}},
		{name: "native desktop shell", main: "tailassist-desktop", native: true, args: []string{"--no-open"}, executable: "TailAssist"},
	} {
		for _, name := range []string{"TailConnect.app", "TailAssist.app"} {
			t.Run(name+"/"+test.name, func(t *testing.T) {
				install := t.TempDir()
				cmd := restartCommand(applyPlan{Bundle: true, Targets: []string{name}, NativeShell: test.native, InstallDir: install, MainName: test.main, RestartArgs: test.args})
				wantPath := filepath.Join(install, name, "Contents", "MacOS", test.executable)
				if cmd.Path != wantPath || !reflect.DeepEqual(cmd.Args[1:], append([]string{}, test.wantArgs...)) {
					t.Fatalf("restart lost original process/arguments: %s %q", cmd.Path, cmd.Args)
				}
			})
		}
	}
}

func TestStageMacBundlePreservesInstallName(t *testing.T) {
	names := []string{"TailConnect.app", "TailAssist.app"}
	for _, from := range names {
		for _, to := range names {
			t.Run(from+" to "+to, func(t *testing.T) {
				payload := t.TempDir()
				if err := os.Mkdir(filepath.Join(payload, from), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(payload, from, "marker"), []byte("signed bytes"), 0644); err != nil {
					t.Fatal(err)
				}
				if err := stageMacBundle(payload, []string{to}); err != nil {
					t.Fatal(err)
				}
				if files, err := os.ReadDir(payload); err != nil || len(files) != 1 || files[0].Name() != to {
					t.Fatalf("wrong bundle after staging: %v, err=%v", files, err)
				}
				if data, err := os.ReadFile(filepath.Join(payload, to, "marker")); err != nil || string(data) != "signed bytes" {
					t.Fatalf("staged bundle content changed: %q, err=%v", data, err)
				}
			})
		}
	}
}

func TestStageMacBundleRejectsInvalidTargets(t *testing.T) {
	payload := t.TempDir()
	if err := stageMacBundle(payload, []string{"TailConnect.app"}); err == nil {
		t.Fatal("accepted missing bundle")
	}
	if err := os.Mkdir(filepath.Join(payload, "TailAssist.app"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, targets := range [][]string{nil, {"Other.app"}, {"../TailConnect.app"}, {"TailConnect.app", "TailAssist.app"}} {
		if err := stageMacBundle(payload, targets); err == nil {
			t.Fatalf("accepted invalid bundle target %q", targets)
		}
	}
	if err := os.Mkdir(filepath.Join(payload, "TailConnect.app"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := stageMacBundle(payload, []string{"TailConnect.app"}); err == nil {
		t.Fatal("accepted ambiguous update with two bundles")
	}
}

func prepareLightTestInstall(t *testing.T, version string) (string, *Checker) {
	t.Helper()
	install := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(install, "tailassist-agent"), []byte("old-agent"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := copyRegular(self, filepath.Join(install, "tailassist-updater"), 0755); err != nil {
		t.Fatal(err)
	}
	name := "tailassist_v" + version + "_linux_" + runtime.GOARCH + ".tar.gz"
	server := releasefeed.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "manifest.json") {
			_ = json.NewEncoder(w).Encode(Manifest{
				SchemaVersion: 1,
				Version:       version,
				Artifacts:     map[string]ArtifactInfo{name: {SHA256: strings.Repeat("a", 64)}},
			})
			return
		}
		http.Error(w, "unexpected artifact fetch", http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	return install, NewChecker(Config{CurrentVersion: "1.0.0", ManifestPublicKey: server.PublicKey, ManifestURL: server.URL + "/manifest.json"})
}

func TestApplierStatusRefreshesFromDiskAfterStartup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("portable Linux user-install fixture")
	}
	install, checker := prepareLightTestInstall(t, "2.0.0")
	a := NewApplier(ApplyConfig{Checker: checker, ExecutablePath: filepath.Join(install, "tailassist-agent")})
	if st := a.Status(); !st.Available || st.State != "idle" {
		t.Fatalf("unexpected initial status: %+v", st)
	}

	if err := persistApplyStatus(install, ApplyStatus{Available: true, State: "applied", TargetVersion: "2.0.0"}); err != nil {
		t.Fatal(err)
	}
	st := a.Status()
	if st.State != "applied" || st.TargetVersion != "2.0.0" || !st.Available {
		t.Fatalf("Status() returned stale cached state instead of refreshed disk status: %+v", st)
	}

	_, err := a.StageAndSchedule(context.Background(), "9.9.9")
	if !errors.Is(err, ErrVersionChanged) {
		t.Fatalf("expected ErrVersionChanged, got %v", err)
	}
	if st = a.Status(); st.State != "failed" || st.TargetVersion != "9.9.9" {
		t.Fatalf("stale disk status clobbered fresh in-process failure: %+v", st)
	}
}

func TestStageAndScheduleChecksVersionBeforeDownloadingArtifact(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("portable Linux user-install fixture")
	}
	install := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(install, "tailassist-agent"), []byte("old-agent"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := copyRegular(self, filepath.Join(install, "tailassist-updater"), 0755); err != nil {
		t.Fatal(err)
	}
	artifactDownloads := 0
	name := "tailconnect_v2.1.0_linux_" + runtime.GOARCH + ".tar.gz"
	server := releasefeed.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "manifest.json") {
			_ = json.NewEncoder(w).Encode(Manifest{
				SchemaVersion: 1,
				Version:       "2.1.0",
				Artifacts:     map[string]ArtifactInfo{name: {SHA256: strings.Repeat("a", 64)}},
			})
			return
		}
		artifactDownloads++
		t.Errorf("artifact URL requested despite version mismatch: %s", r.URL.Path)
		http.Error(w, "should not download", http.StatusInternalServerError)
	}))
	defer server.Close()

	checker := NewChecker(Config{CurrentVersion: "1.0.0", ManifestPublicKey: server.PublicKey, ManifestURL: server.URL + "/manifest.json"})
	a := NewApplier(ApplyConfig{Checker: checker, ExecutablePath: filepath.Join(install, "tailassist-agent")})
	if _, err := a.StageAndSchedule(context.Background(), "2.0.0"); !errors.Is(err, ErrVersionChanged) {
		t.Fatalf("expected ErrVersionChanged, got %v", err)
	}
	if artifactDownloads != 0 {
		t.Fatalf("downloaded artifact %d times on mismatched version", artifactDownloads)
	}
}

func TestStageAndScheduleCleansUpStaleTransactionDirs(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("portable Linux user-install fixture")
	}
	install, checker := prepareLightTestInstall(t, "2.0.0")
	staleDir := filepath.Join(install, ".tailassist-update-stale-leftover")
	if err := os.MkdirAll(staleDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleDir, "helper.log"), []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(install, "unrelated.txt")
	if err := os.WriteFile(unrelated, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}

	a := NewApplier(ApplyConfig{Checker: checker, ExecutablePath: filepath.Join(install, "tailassist-agent")})
	_, _ = a.StageAndSchedule(context.Background(), "9.9.9")

	if _, err := os.Stat(staleDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale transaction dir was not garbage collected: %v", err)
	}
	if raw, err := os.ReadFile(unrelated); err != nil || string(raw) != "keep" {
		t.Fatalf("unrelated file disturbed: %q %v", raw, err)
	}
}

type panicRoundTripper struct{}

func (panicRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	panic("simulated transport panic")
}

func TestStageAndSchedulePanicTransitionsStateToFailed(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("portable Linux user-install fixture")
	}
	install, _ := prepareLightTestInstall(t, "2.0.0")
	checker := NewChecker(Config{
		CurrentVersion: "1.0.0",
		ManifestURL:    "https://example.invalid/manifest.json",
		HTTPClient:     &http.Client{Transport: panicRoundTripper{}},
	})
	a := NewApplier(ApplyConfig{Checker: checker, ExecutablePath: filepath.Join(install, "tailassist-agent")})

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_, _ = a.StageAndSchedule(context.Background(), "2.0.0")
	}()
	if recovered == nil {
		t.Fatal("expected transport panic to propagate")
	}
	st := a.Status()
	if st.State != "failed" || st.Error == "" {
		t.Fatalf("applier stayed wedged after panic: %+v", st)
	}
	lease, err := acquireInstallLock(install)
	if err != nil {
		t.Fatalf("install lock remained held after panic: %v", err)
	}
	_ = lease.Close()
}

func TestStageAndScheduleHelperReadinessCancellation(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("portable Linux user-install fixture")
	}
	t.Setenv("TAILCONNECT_UPDATER_TEST_HANG_HELPER", "1")
	install, checker := prepareTestInstall(t)
	a := NewApplier(ApplyConfig{Checker: checker, ExecutablePath: filepath.Join(install, "tailassist-agent")})

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := a.StageAndSchedule(ctx, "2.0.0")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded when helper hangs, got %v", err)
	}
	if st := a.Status(); st.State != "failed" {
		t.Fatalf("unexpected state after helper cancel: %+v", st)
	}
}

func TestCleanUpdateEnvironmentAndNativeShellRollbackEnv(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"TAILCONNECT_ADDR=127.0.0.1:7443",
		"TAILCONNECT_UPDATE_READY_PATH=/tmp/ready",
		"TAILCONNECT_UPDATE_READY_NONCE=abc",
		"TAILCONNECT_NATIVE_UPDATE_NONCE=secret",
		"TAILCONNECT_DARWIN_HID_SOCK=/tmp/hid.sock",
		"TAILCONNECT_DARWIN_CAPTURE_SOCK=/tmp/cap.sock",
		"TAILCONNECT_DARWIN_OVERLAY_SOCK=/tmp/ov.sock",
		"TAILCONNECT_UPDATE_WAIT_SIBLINGS=1",
		"TAILCONNECT_VERIFY_PATHS=/tmp/a.exe",
		"TAILASSIST_UPDATE_READY_PATH=/tmp/legacy-ready",
		"TAILASSIST_NATIVE_UPDATE_NONCE=legacy",
	}
	cleaned := cleanUpdateEnvironment(base)
	wantCleaned := []string{"PATH=/usr/bin", "TAILCONNECT_ADDR=127.0.0.1:7443"}
	if !reflect.DeepEqual(cleaned, wantCleaned) {
		t.Fatalf("cleanUpdateEnvironment=%v want=%v", cleaned, wantCleaned)
	}

	nativeEnv := rollbackRestartEnv(applyPlan{NativeShell: true}, base)
	wantNative := []string{"PATH=/usr/bin", "TAILCONNECT_ADDR=127.0.0.1:7443", "TAILCONNECT_UPDATE_WAIT_SIBLINGS=1", "TAILASSIST_UPDATE_WAIT_SIBLINGS=1"}
	if !reflect.DeepEqual(nativeEnv, wantNative) {
		t.Fatalf("native rollback env=%v want=%v", nativeEnv, wantNative)
	}

	nonNativeEnv := rollbackRestartEnv(applyPlan{NativeShell: false}, base)
	if !reflect.DeepEqual(nonNativeEnv, wantCleaned) {
		t.Fatalf("non-native rollback env=%v want=%v", nonNativeEnv, wantCleaned)
	}
}
