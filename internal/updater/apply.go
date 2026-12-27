package updater

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/appname"
)

var (
	ErrApplyUnavailable = errors.New("automatic installation is unavailable")
	ErrApplyBusy        = errors.New("an update is already being prepared or installed")
	ErrVersionChanged   = errors.New("the reviewed update version changed; check for updates again")
)

const (
	maxApplyStatusBytes      = 8 << 10
	maxHelperHandshakeBytes  = 8 << 10
	parentLifetimeCancelByte = 1
)

type ApplyConfig struct {
	Checker        *Checker
	ExecutablePath string
	HelperPath     string
	RestartArgs    []string
}

type ApplyStatus struct {
	Available       bool   `json:"available"`
	State           string `json:"state"`
	Reason          string `json:"reason,omitempty"`
	TargetVersion   string `json:"target_version,omitempty"`
	RestartRequired bool   `json:"restart_required"`
	Error           string `json:"error,omitempty"`
	ErrorCode       string `json:"error_code,omitempty"`
	ReasonCode      string `json:"reason_code,omitempty"`
}

type Applier struct {
	cfg                                      ApplyConfig
	installDir, bundle, mainName, statusPath string
	mu                                       sync.Mutex
	status                                   ApplyStatus
	lastStatusRaw                            []byte
	lastStatusMod                            time.Time
	parentLifetime                           *os.File
	installLock                              *installLock
}

func NewApplier(cfg ApplyConfig) *Applier {
	a := &Applier{cfg: cfg, status: ApplyStatus{State: "idle"}}
	if cfg.ExecutablePath == "" {
		cfg.ExecutablePath, _ = os.Executable()
	}
	a.cfg = cfg
	if err := a.discover(); err != nil {
		a.status.Reason = err.Error()
		a.status.ReasonCode = reasonCode(err)
		return a
	}
	a.status.Available = true
	if persisted, raw, modTime, ok := readPersistedApplyStatus(a.statusPath); ok {
		a.status = persisted
		a.lastStatusRaw = raw
		a.lastStatusMod = modTime
	}
	return a
}

const (
	ReasonManaged     = "managed"
	ReasonNotWritable = "not_writable"
	ReasonRestart     = "restart_required"
	ReasonUnavailable = "unavailable"
)

var (
	errManagedInstall = errors.New("this installation is managed or protected; use the package installer to update it")
	errNotWritable    = errors.New("the application folder is not writable; use the package installer to update it")
	errStaleShell     = errors.New("restart the updated native shell before enabling automatic installation")
)

func reasonCode(err error) string {
	switch {
	case errors.Is(err, errManagedInstall):
		return ReasonManaged
	case errors.Is(err, errNotWritable):
		return ReasonNotWritable
	case errors.Is(err, errStaleShell):
		return ReasonRestart
	}
	return ReasonUnavailable
}

const (
	ApplyVersionChanged = "version_changed"
	ApplyInstallFailed  = "install_failed"
)

func applyFailure(err error) (code, message string) {
	if errors.Is(err, ErrVersionChanged) {
		return ApplyVersionChanged, "A different version is now available. Check for updates again."
	}
	if err != nil {
		log.Printf("[Updater] preparing update failed: %s", SanitizeDetail(err.Error()))
		if f := Describe(err); f.Code != FailureUnknown {
			return f.Code, f.Message()
		}
	}
	return ApplyInstallFailed, "The update couldn't be installed. Try again, or use the installer from the download page."
}

func readPersistedApplyStatus(path string) (ApplyStatus, []byte, time.Time, bool) {
	if path == "" {
		return ApplyStatus{}, nil, time.Time{}, false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxApplyStatusBytes {
		return ApplyStatus{}, nil, time.Time{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > maxApplyStatusBytes {
		return ApplyStatus{}, nil, time.Time{}, false
	}
	var previous ApplyStatus
	if json.Unmarshal(raw, &previous) != nil {
		return ApplyStatus{}, nil, time.Time{}, false
	}
	if previous.State != "applied" && previous.State != "rolled_back" && previous.State != "failed" {
		return ApplyStatus{}, nil, time.Time{}, false
	}
	previous.Available = true
	return previous, raw, info.ModTime(), true
}

func (a *Applier) snapshotStatusFileLocked() {
	if _, raw, modTime, ok := readPersistedApplyStatus(a.statusPath); ok {
		a.lastStatusRaw = raw
		a.lastStatusMod = modTime
	} else {
		a.lastStatusRaw = nil
		a.lastStatusMod = time.Time{}
	}
}

func (a *Applier) Status() ApplyStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status.Available && a.status.State != "preparing" && a.status.State != "scheduled" {
		if persisted, raw, modTime, ok := readPersistedApplyStatus(a.statusPath); ok {
			if a.status.State == "idle" || !bytes.Equal(raw, a.lastStatusRaw) || !modTime.Equal(a.lastStatusMod) {
				a.status = persisted
				a.lastStatusRaw = raw
				a.lastStatusMod = modTime
			}
		}
	}
	return a.status
}

func (a *Applier) discover() error {
	if a.cfg.Checker == nil || a.cfg.Checker.disabled {
		return ErrDisabled
	}
	if a.cfg.Checker.goos != runtime.GOOS || a.cfg.Checker.goarch != runtime.GOARCH {
		return errors.New("update platform does not match the running application")
	}
	executable, err := filepath.Abs(a.cfg.ExecutablePath)
	if err != nil {
		return err
	}
	if err := rejectSymlinkPath(executable); err != nil {
		return err
	}
	a.mainName = filepath.Base(executable)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	if !isMainProgram(a.mainName) {
		return errors.New("run the packaged TailConnect application to enable automatic installation")
	}
	a.installDir = filepath.Dir(executable)
	if runtime.GOOS == "darwin" {
		if os.Getenv("TAILCONNECT_DARWIN_OVERLAY_SOCK") != "" && os.Getenv("TAILCONNECT_NATIVE_UPDATE_NONCE") == "" {
			return errStaleShell
		}
		if filepath.Base(a.installDir) != "MacOS" || filepath.Base(filepath.Dir(a.installDir)) != "Contents" {
			return errors.New("automatic macOS updates require the signed TailConnect.app bundle")
		}
		a.bundle = filepath.Dir(filepath.Dir(a.installDir))
		if !isMacBundleName(filepath.Base(a.bundle)) {
			return errors.New("unexpected macOS app bundle name")
		}
		a.installDir = filepath.Dir(a.bundle)
	}
	if isManagedInstall(executable) {
		return errManagedInstall
	}
	if a.cfg.HelperPath == "" {
		a.cfg.HelperPath = appname.InstalledPath(filepath.Dir(executable), "tailassist-updater"+ext)
	}
	helper, err := filepath.Abs(a.cfg.HelperPath)
	if err != nil {
		return err
	}
	a.cfg.HelperPath = helper
	if filepath.Dir(helper) != filepath.Dir(executable) {
		return errors.New("update helper must be packaged beside the application")
	}
	if err := regularFile(helper); err != nil {
		return fmt.Errorf("packaged update helper unavailable: %w", err)
	}
	if err := validateExecutable(helper, runtime.GOOS, runtime.GOARCH); err != nil {
		return fmt.Errorf("invalid packaged update helper: %w", err)
	}
	probe, err := os.CreateTemp(a.installDir, ".tailassist-write-test-")
	if err != nil {
		return errNotWritable
	}
	probe.Close()
	os.Remove(probe.Name())
	a.statusPath = filepath.Join(a.installDir, ".tailassist-update-status.json")
	return nil
}

func (a *Applier) StageAndSchedule(ctx context.Context, expectedVersion string) (result ApplyStatus, err error) {
	a.mu.Lock()
	if !a.status.Available {
		result = a.status
		a.mu.Unlock()
		return result, ErrApplyUnavailable
	}
	if a.status.State == "preparing" || a.status.State == "scheduled" {
		result = a.status
		a.mu.Unlock()
		return result, ErrApplyBusy
	}
	if _, valid := parseSemver(expectedVersion); !valid {
		a.mu.Unlock()
		return a.Status(), ErrVersionChanged
	}
	a.status = ApplyStatus{Available: true, State: "preparing", TargetVersion: expectedVersion}
	a.mu.Unlock()
	var transaction string
	scheduled := false
	var lease *installLock
	defer func() {
		if !scheduled {
			_ = lease.Close()
		}
		if !scheduled && transaction != "" {
			_ = os.RemoveAll(transaction)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if !scheduled {
			a.status.State = "failed"
			a.status.ErrorCode, a.status.Error = applyFailure(err)
			a.snapshotStatusFileLocked()
		}
		result = a.status
	}()
	lockNonce := randomNonce()
	if lockNonce == "" {
		return result, errors.New("failed to generate update handshake")
	}
	lease, err = acquireInstallLock(a.installDir)
	if err != nil {
		return result, err
	}
	if err = lease.claim(lockNonce); err != nil {
		return result, err
	}
	cleanupStaleTransactionDirs(a.installDir, "")
	artifact, err := a.cfg.Checker.prepareInstallDownloadForVersion(ctx, expectedVersion)
	if err != nil {
		return result, err
	}
	defer artifact.Close()
	if !artifact.Result.UpdateAvailable || artifact.Result.LatestVersion != expectedVersion {
		return result, ErrVersionChanged
	}
	transaction, err = os.MkdirTemp(a.installDir, ".tailassist-update-")
	if err != nil {
		return result, err
	}
	if err = os.Chmod(transaction, 0700); err != nil {
		return result, err
	}
	payload := filepath.Join(transaction, "payload")
	if err = extractArchive(ctx, artifact.File, artifact.Name, payload); err != nil {
		return result, fmt.Errorf("update extraction failed: %w", err)
	}
	plan := applyPlan{Schema: 1, Version: expectedVersion, Platform: runtime.GOOS, Architecture: runtime.GOARCH, InstallDir: a.installDir, Bundle: a.bundle != "", MainName: a.mainName, RestartArgs: append([]string(nil), a.cfg.RestartArgs...), ArtifactSHA256: artifact.Result.ArtifactSHA256}
	if plan.Bundle {
		plan.Targets = []string{filepath.Base(a.bundle)}
	}
	plan.NativeShell = plan.Bundle && appname.Same(a.mainName, "tailassist-desktop") && os.Getenv("TAILCONNECT_DARWIN_OVERLAY_SOCK") != "" && len(os.Getenv("TAILCONNECT_NATIVE_UPDATE_NONCE")) >= 32 && len(os.Getenv("TAILCONNECT_NATIVE_UPDATE_NONCE")) <= 128
	if err = preparePlan(ctx, payload, &plan); err != nil {
		return result, fmt.Errorf("update preflight failed: %w", err)
	}
	plan.Nonce = lockNonce
	planBytes, err := json.Marshal(plan)
	if err != nil {
		return result, err
	}
	planPath := filepath.Join(transaction, "plan.json")
	if err = writePrivate(planPath, planBytes); err != nil {
		return result, err
	}
	// Windows cannot replace running executables in place, so copy the helper outside the install targets before running it.
	helperName := "helper"
	if runtime.GOOS == "windows" {
		helperName += ".exe"
	}
	helperPath := filepath.Join(transaction, helperName)
	if err = copyRegular(a.cfg.HelperPath, helperPath, 0700); err != nil {
		return result, err
	}
	lifetimeReader, lifetimeWriter, err := os.Pipe()
	if err != nil {
		return result, err
	}
	defer lifetimeReader.Close()
	digest := sha256.Sum256(planBytes)
	cmd := exec.Command(helperPath, "--plan", planPath, "--sha256", hex.EncodeToString(digest[:]))
	cmd.Stdin = lifetimeReader
	cmd.Env = cleanUpdateEnvironment(os.Environ())
	configureDetached(cmd)
	readyReader, readyWriter, err := os.Pipe()
	if err != nil {
		lifetimeWriter.Close()
		return result, err
	}
	cmd.Stdout = readyWriter
	logFile, err := os.OpenFile(filepath.Join(transaction, "helper.log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		readyReader.Close()
		readyWriter.Close()
		lifetimeWriter.Close()
		return result, err
	}
	cmd.Stderr = logFile
	if err = cmd.Start(); err != nil {
		logFile.Close()
		readyReader.Close()
		readyWriter.Close()
		lifetimeWriter.Close()
		return result, err
	}
	logFile.Close()
	readyWriter.Close()
	ready := make(chan error, 1)
	go func() {
		line, readErr := bufio.NewReader(io.LimitReader(readyReader, maxHelperHandshakeBytes)).ReadString('\n')
		if readErr == nil && strings.TrimSpace(line) != "ready:"+plan.Nonce {
			readErr = errors.New("invalid updater helper handshake")
		}
		ready <- readErr
	}()
	readyTimer := time.NewTimer(20 * time.Second)
	defer readyTimer.Stop()
	gotReady := false
	select {
	case err = <-ready:
		gotReady = true
	case <-ctx.Done():
		err = ctx.Err()
	case <-readyTimer.C:
		err = errors.New("update helper readiness timed out")
	}
	_ = readyReader.Close()
	if err != nil {
		terminateLaunched(cmd)
		_ = lifetimeWriter.Close()
		if !gotReady {
			<-ready
		}
		_ = cmd.Wait()
		return result, err
	}
	go func() { _ = cmd.Wait(); _ = lease.Close() }()
	a.mu.Lock()
	a.parentLifetime = lifetimeWriter
	a.installLock = lease
	a.status.State = "scheduled"
	a.status.RestartRequired = true
	a.mu.Unlock()
	scheduled = true
	return result, nil
}

func randomNonce() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}

func (a *Applier) CancelScheduled() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status.State != "scheduled" || a.parentLifetime == nil {
		return nil
	}
	_, err := a.parentLifetime.Write([]byte{parentLifetimeCancelByte})
	closeErr := a.parentLifetime.Close()
	lockErr := a.installLock.Close()
	a.parentLifetime = nil
	a.status.State = "failed"
	a.status.RestartRequired = false
	a.status.ErrorCode = FailureCanceled
	a.status.Error = "update cancelled before application shutdown"
	if err != nil {
		return err
	}
	return errors.Join(closeErr, lockErr)
}

func cleanupStaleTransactionDirs(installDir, keepName string) {
	entries, err := os.ReadDir(installDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == keepName || !strings.HasPrefix(name, ".tailassist-update-") {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		_ = os.RemoveAll(filepath.Join(installDir, name))
	}
}

func cleanUpdateEnvironment(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		upper := appname.EnvKey(key)
		if strings.HasPrefix(upper, "TAILCONNECT_UPDATE_READY_") {
			continue
		}
		switch upper {
		case "TAILCONNECT_NATIVE_UPDATE_NONCE",
			"TAILCONNECT_DARWIN_HID_SOCK",
			"TAILCONNECT_DARWIN_CAPTURE_SOCK",
			"TAILCONNECT_DARWIN_OVERLAY_SOCK",
			"TAILCONNECT_UPDATE_WAIT_SIBLINGS",
			"TAILCONNECT_OPENED_BY_LAUNCH_SERVICES",
			"TAILCONNECT_VERIFY_PATHS":
			continue
		}
		out = append(out, entry)
	}
	return out
}

func isManagedInstall(executable string) bool {
	if runtime.GOOS == "linux" {
		for _, prefix := range []string{"/usr/", "/bin/", "/sbin/", "/opt/", "/snap/", "/nix/"} {
			if strings.HasPrefix(executable, prefix) {
				return true
			}
		}
	}
	if runtime.GOOS == "windows" {
		for _, key := range []string{"ProgramFiles", "ProgramFiles(x86)", "SystemRoot"} {
			if base := os.Getenv(key); base != "" && pathWithin(base, executable) {
				return true
			}
		}
	}
	return false
}

func pathWithin(base, file string) bool {
	relative, err := filepath.Rel(base, file)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

func rejectSymlinkPath(file string) error {
	for current := file; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("automatic updates do not follow symbolic links")
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
	}
}

func regularFile(file string) error {
	info, err := os.Lstat(file)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", filepath.Base(file))
	}
	return nil
}
func writePrivate(file string, data []byte) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
func copyRegular(src, dst string, mode os.FileMode) error {
	if err := regularFile(src); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	closeErr := out.Close()
	if err != nil {
		return err
	}
	return closeErr
}
