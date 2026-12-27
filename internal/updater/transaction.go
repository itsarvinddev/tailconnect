package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/appname"
)

type plannedFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Mode   uint32 `json:"mode"`
}
type applyPlan struct {
	Schema         int           `json:"schema"`
	Version        string        `json:"version"`
	Platform       string        `json:"platform"`
	Architecture   string        `json:"architecture"`
	InstallDir     string        `json:"install_dir"`
	Bundle         bool          `json:"bundle"`
	NativeShell    bool          `json:"native_shell"`
	MainName       string        `json:"main_name"`
	RestartArgs    []string      `json:"restart_args"`
	ArtifactSHA256 string        `json:"artifact_sha256"`
	Nonce          string        `json:"nonce"`
	Files          []plannedFile `json:"files"`
	Targets        []string      `json:"targets"`
}

func portableTargets(goos string) []string {
	if goos == "windows" {
		return []string{
			"tailassist-desktop.exe", "tailassist-agent.exe", "tailassist-updater.exe",
			"tailassist-windows-service.exe", "tailassist-win-capture.exe",
			"tailassist-desktop.exe.manifest", "ffmpeg.exe",
			"Install-RemoteUnlock.ps1", "Install-VirtualDisplay.ps1", "Install-TailAssist.ps1",
			"tailassist.ico", "LICENSE", "README.md",
		}
	}
	if goos == "linux" {
		return []string{"tailassist-desktop", "tailassist-agent", "tailassist-updater", "tailassist-linux-capture", "install.sh"}
	}
	return []string{"tailassist-desktop", "tailassist-agent", "tailassist-updater"}
}

func allowedPortableTargets(goos string) []string {
	legacy := portableTargets(goos)
	allowed := append([]string(nil), legacy...)
	for _, name := range legacy {
		if current := appname.Renamed(name); current != name {
			allowed = append(allowed, current)
		}
	}
	return allowed
}

func isProgramFile(name string) bool {
	return strings.HasPrefix(appname.Renamed(name), appname.Current+"-") && !strings.HasSuffix(name, ".manifest")
}

func isMainProgram(name string) bool {
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	return appname.Same(name, "tailassist-agent"+ext) || appname.Same(name, "tailassist-desktop"+ext)
}

func stagePortableTargets(payload string, plan *applyPlan) error {
	roles := portableTargets(plan.Platform)
	staged := make([]string, len(roles))
	renamed := !appname.IsLegacy(plan.MainName)
	for i, role := range roles {
		current := appname.Renamed(role)
		_, currentErr := os.Lstat(filepath.Join(payload, current))
		legacyErr := os.ErrNotExist
		if current != role {
			_, legacyErr = os.Lstat(filepath.Join(payload, role))
		}
		switch {
		case currentErr == nil && legacyErr == nil:
			return fmt.Errorf("update package contains both %s and %s", role, current)
		case currentErr == nil:
			staged[i] = current
			renamed = renamed || current != role
		case legacyErr == nil:
			staged[i] = role
		case i < requiredPortableTargetCount:
			return fmt.Errorf("update package is incomplete: %s is missing", current)
		}
	}
	for i, role := range roles {
		if staged[i] == "" {
			continue
		}
		name := role
		if renamed {
			name = appname.Renamed(role)
		}
		full := filepath.Join(payload, name)
		if staged[i] != name {
			if err := regularFile(filepath.Join(payload, staged[i])); err != nil {
				return fmt.Errorf("update package is incomplete: %w", err)
			}
			if err := os.Rename(filepath.Join(payload, staged[i]), full); err != nil {
				return err
			}
		}
		if err := regularFile(full); err != nil {
			return fmt.Errorf("update package is incomplete: %w", err)
		}
		if i < requiredPortableTargetCount || strings.HasSuffix(name, ".exe") {
			if err := validateExecutable(full, plan.Platform, plan.Architecture); err != nil {
				return fmt.Errorf("update executable %s: %w", name, err)
			}
			if err := os.Chmod(full, 0755); err != nil {
				return err
			}
		}
		plan.Targets = append(plan.Targets, name)
	}
	return nil
}

const (
	macBundleName               = "TailConnect.app"
	legacyMacBundleName         = "TailAssist.app"
	macNativeShellExecutable    = "TailAssist"
	requiredPortableTargetCount = 3
	maxPlanBytes                = 8 << 20
	helperExitWaitTimeout       = 45 * time.Second
	successorReadyTimeout       = 45 * time.Second
)

func isMacBundleName(name string) bool {
	return name == macBundleName || name == legacyMacBundleName
}

func stageMacBundle(payload string, targets []string) error {
	if len(targets) != 1 || !isMacBundleName(targets[0]) {
		return errors.New("invalid macOS bundle target")
	}
	entries, err := os.ReadDir(payload)
	if err != nil {
		return err
	}
	var source string
	for _, entry := range entries {
		if !isMacBundleName(entry.Name()) {
			continue
		}
		if source != "" || !entry.IsDir() {
			return errors.New("invalid or ambiguous macOS update bundle")
		}
		source = entry.Name()
	}
	if source == "" {
		return errors.New("missing macOS update bundle")
	}
	if source == targets[0] {
		return nil
	}
	return os.Rename(filepath.Join(payload, source), filepath.Join(payload, targets[0]))
}

func preparePlan(ctx context.Context, payload string, plan *applyPlan) error {
	if plan.Bundle {
		if err := stageMacBundle(payload, plan.Targets); err != nil {
			return err
		}
		name := plan.Targets[0]
		if err := validateMacBundle(ctx, filepath.Join(plan.InstallDir, name), filepath.Join(payload, name)); err != nil {
			return err
		}
	} else {
		if err := stagePortableTargets(payload, plan); err != nil {
			return err
		}
		if err := validateWindowsPublisher(ctx, plan.InstallDir, payload, plan.MainName, plan.Targets); err != nil {
			return err
		}
	}
	files, err := inventory(payload, plan.Targets)
	if err != nil {
		return err
	}
	plan.Files = files
	return nil
}

func inventory(root string, targets []string) ([]plannedFile, error) {
	var files []plannedFile
	for _, target := range targets {
		err := filepath.WalkDir(filepath.Join(root, target), func(file string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return errors.New("staged update contains a symbolic link")
			}
			if entry.IsDir() {
				return nil
			}
			if !entry.Type().IsRegular() {
				return errors.New("staged update contains a special file")
			}
			rel, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if err := safeArchiveName(rel); err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			sum, err := fileDigest(file)
			if err != nil {
				return err
			}
			files = append(files, plannedFile{Name: rel, SHA256: sum, Mode: uint32(info.Mode().Perm())})
			if len(files) > maxArchiveFiles {
				return errors.New("too many staged update files")
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, nil
}

func fileDigest(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}

func RunHelper(ctx context.Context, planPath, expectedDigest string, parentLifetime io.Reader, readiness io.Writer) error {
	plan, transaction, err := loadPlan(ctx, planPath, expectedDigest)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		_ = persistApplyStatus(plan.InstallDir, ApplyStatus{Available: true, State: "failed", TargetVersion: plan.Version, Error: err.Error()})
		if _, backupErr := os.Stat(filepath.Join(transaction, "backup")); errors.Is(backupErr, os.ErrNotExist) {
			_ = os.RemoveAll(filepath.Join(transaction, "payload"))
		}
		return err
	}
	if _, err = fmt.Fprintln(readiness, "ready:"+plan.Nonce); err != nil {
		return fail(err)
	}
	exited := make(chan error, 1)
	go func() {
		var data [1]byte
		n, readErr := parentLifetime.Read(data[:])
		if n != 0 || !errors.Is(readErr, io.EOF) {
			if readErr == nil {
				readErr = errors.New("unexpected data in parent lifetime pipe")
			}
			exited <- readErr
			return
		}
		exited <- nil
	}()
	select {
	case err = <-exited:
		if err != nil {
			return fail(err)
		}
	case <-ctx.Done():
		return fail(ctx.Err())
	case <-time.After(helperExitWaitTimeout):
		return fail(errors.New("application did not exit; no update files were replaced"))
	}
	lease, err := acquireHelperInstallLock(ctx, plan.InstallDir)
	if err != nil {
		return fail(err)
	}
	defer lease.Close()
	if err = lease.matches(plan.Nonce); err != nil {
		return fail(err)
	}
	if err = validatePlanFiles(ctx, plan, transaction); err != nil {
		return fail(err)
	}
	rollback, err := replaceFiles(plan, transaction, os.Rename)
	if err != nil {
		return fail(err)
	}
	if err = restartAndConfirm(ctx, plan, transaction); err != nil {
		rollbackErr := rollback()
		if rollbackErr != nil {
			return fail(fmt.Errorf("update startup failed: %v; rollback failed: %w; backup retained in %s", err, rollbackErr, transaction))
		}
		_ = persistApplyStatus(plan.InstallDir, ApplyStatus{Available: true, State: "rolled_back", TargetVersion: plan.Version, Error: err.Error()})
		old := restartCommand(plan)
		old.Env = rollbackRestartEnv(plan, os.Environ())
		configureDetached(old)
		if restartErr := old.Start(); restartErr != nil {
			return fmt.Errorf("old version restored but restart failed: %w", restartErr)
		}
		_ = old.Process.Release()
		return fmt.Errorf("update rolled back: %w", err)
	}
	if err = persistApplyStatus(plan.InstallDir, ApplyStatus{Available: true, State: "applied", TargetVersion: plan.Version}); err != nil {
		return err
	}
	// Windows forbids a running executable from deleting itself, so remove backup and payload before best-effort transaction cleanup.
	_ = os.RemoveAll(filepath.Join(transaction, "backup"))
	_ = os.RemoveAll(filepath.Join(transaction, "payload"))
	_ = os.RemoveAll(transaction)
	return nil
}

func loadPlan(ctx context.Context, planPath, expectedDigest string) (applyPlan, string, error) {
	var plan applyPlan
	if !filepath.IsAbs(planPath) || filepath.Base(planPath) != "plan.json" || !isValidSHA256Hex(expectedDigest) {
		return plan, "", errors.New("invalid updater plan location or digest")
	}
	transaction := filepath.Dir(planPath)
	if !strings.HasPrefix(filepath.Base(transaction), ".tailassist-update-") {
		return plan, "", errors.New("invalid updater transaction directory")
	}
	if err := rejectSymlinkPath(planPath); err != nil {
		return plan, "", err
	}
	info, err := os.Stat(planPath)
	if err != nil {
		return plan, "", err
	}
	if !info.Mode().IsRegular() || info.Size() > maxPlanBytes {
		return plan, "", errors.New("invalid updater plan file")
	}
	raw, err := os.ReadFile(planPath)
	if err != nil {
		return plan, "", err
	}
	sum := sha256.Sum256(raw)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), expectedDigest) {
		return plan, "", ErrDigestMismatch
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&plan); err != nil {
		return plan, "", err
	}
	if plan.Schema != 1 || plan.Platform != runtime.GOOS || plan.Architecture != runtime.GOARCH || !isValidSHA256Hex(plan.Nonce) || !isValidSHA256Hex(plan.ArtifactSHA256) {
		return plan, "", errors.New("invalid updater plan identity")
	}
	if _, valid := parseSemver(plan.Version); !valid {
		return plan, "", errors.New("invalid updater target version")
	}
	if !filepath.IsAbs(plan.InstallDir) || filepath.Clean(plan.InstallDir) != plan.InstallDir || filepath.Dir(transaction) != plan.InstallDir || isManagedInstall(filepath.Join(plan.InstallDir, plan.MainName)) {
		return plan, "", errors.New("invalid updater installation path")
	}
	allowed := allowedPortableTargets(runtime.GOOS)
	if plan.Bundle {
		if runtime.GOOS != "darwin" {
			return plan, "", errors.New("bundle update on non-macOS host")
		}
		if len(plan.Targets) != 1 {
			return plan, "", errors.New("expected one macOS bundle target")
		}
		allowed = []string{macBundleName, legacyMacBundleName}
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	if !isMainProgram(plan.MainName) {
		return plan, "", errors.New("invalid updater restart target")
	}
	if plan.NativeShell && (!plan.Bundle || plan.Platform != "darwin" || !appname.Same(plan.MainName, "tailassist-desktop")) {
		return plan, "", errors.New("invalid native shell restart identity")
	}
	if len(plan.Targets) < 1 || len(plan.Targets) > len(allowed) || len(plan.Files) == 0 || len(plan.Files) > maxArchiveFiles {
		return plan, "", errors.New("invalid updater target count")
	}
	seen := map[string]bool{}
	legacyNames, currentNames := 0, 0
	for _, target := range plan.Targets {
		valid := false
		for _, name := range allowed {
			if target == name {
				valid = true
			}
		}
		role := appname.Renamed(target)
		if !valid || seen[role] {
			return plan, "", errors.New("invalid updater replacement target")
		}
		seen[role] = true
		if role != target {
			legacyNames++
		} else if appname.Original(target) != target {
			currentNames++
		}
	}
	if !plan.Bundle && legacyNames > 0 && currentNames > 0 {
		return plan, "", errors.New("updater plan mixes old and new program names")
	}
	if !plan.Bundle && (!seen["tailconnect-agent"+ext] || !seen["tailconnect-desktop"+ext] || !seen["tailconnect-updater"+ext]) {
		return plan, "", errors.New("updater plan omits required executable")
	}
	if err := validatePlanFiles(ctx, plan, transaction); err != nil {
		return plan, "", err
	}
	return plan, transaction, nil
}

func validatePlanFiles(ctx context.Context, plan applyPlan, transaction string) error {
	payload := filepath.Join(transaction, "payload")
	if err := rejectSymlinkPath(payload); err != nil {
		return err
	}
	actual, err := inventory(payload, plan.Targets)
	if err != nil {
		return err
	}
	if len(actual) != len(plan.Files) {
		return errors.New("staged updater file count changed")
	}
	for i, file := range actual {
		if file != plan.Files[i] {
			return fmt.Errorf("staged update changed: %s", file.Name)
		}
	}
	for _, target := range plan.Targets {
		for _, name := range []string{target, appname.Original(target)} {
			existing := filepath.Join(plan.InstallDir, name)
			if err := rejectSymlinkPath(existing); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if plan.Bundle {
		name := plan.Targets[0]
		return validateMacBundle(ctx, filepath.Join(plan.InstallDir, name), filepath.Join(payload, name))
	}
	for _, name := range plan.Targets {
		if isProgramFile(name) {
			if err := validateExecutable(filepath.Join(payload, name), plan.Platform, plan.Architecture); err != nil {
				return err
			}
		}
	}
	return validateWindowsPublisher(ctx, plan.InstallDir, payload, plan.MainName, plan.Targets)
}

type renameFunc func(string, string) error

func replaceFiles(plan applyPlan, transaction string, rename renameFunc) (func() error, error) {
	backup := filepath.Join(transaction, "backup")
	if err := os.Mkdir(backup, 0700); err != nil {
		return nil, err
	}
	if plan.Bundle {
		name := plan.Targets[0]
		live := filepath.Join(plan.InstallDir, name)
		staged := filepath.Join(transaction, "payload", name)
		saved := filepath.Join(backup, name)
		if err := atomicExchange(staged, live); err != nil {
			return nil, err
		}
		if err := rename(staged, saved); err != nil {
			undo := atomicExchange(staged, live)
			return nil, errors.Join(err, undo)
		}
		return func() error { return atomicExchange(saved, live) }, nil
	}
	type moved struct {
		name              string
		old, new, retired bool
	}
	var changes []moved
	rollback := func() error {
		var failures []error
		for i := len(changes) - 1; i >= 0; i-- {
			change := changes[i]
			live := filepath.Join(plan.InstallDir, change.name)
			if change.retired {
				if err := renameWithRetry(filepath.Join(backup, change.name), live, rename); err != nil {
					failures = append(failures, err)
				}
				continue
			}
			if !change.new {
				continue
			}
			if change.old {
				if err := renameWithRetry(filepath.Join(backup, change.name), live, rename); err != nil {
					failures = append(failures, err)
				}
			} else if err := os.Remove(live); err != nil && !errors.Is(err, os.ErrNotExist) {
				failures = append(failures, err)
			}
		}
		return errors.Join(failures...)
	}
	for _, name := range plan.Targets {
		changes = append(changes, moved{name: name})
		current := &changes[len(changes)-1]
		live := filepath.Join(plan.InstallDir, name)
		if info, err := os.Lstat(live); err == nil {
			if !info.Mode().IsRegular() {
				undo := rollback()
				return nil, errors.Join(errors.New("installed update target is not a regular file"), undo)
			}
			if err = copyRegular(live, filepath.Join(backup, name), info.Mode().Perm()); err != nil {
				undo := rollback()
				return nil, errors.Join(err, undo)
			}
			current.old = true
		} else if !errors.Is(err, os.ErrNotExist) {
			undo := rollback()
			return nil, errors.Join(err, undo)
		}
		if err := renameWithRetry(filepath.Join(transaction, "payload", name), live, rename); err != nil {
			undo := rollback()
			return nil, errors.Join(err, undo)
		}
		current.new = true
	}
	for _, name := range plan.Targets {
		legacy := appname.Original(name)
		if legacy == name {
			continue
		}
		live := filepath.Join(plan.InstallDir, legacy)
		info, err := os.Lstat(live)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil && !info.Mode().IsRegular() {
			err = errors.New("installed update target is not a regular file")
		}
		if err == nil {
			err = renameWithRetry(live, filepath.Join(backup, legacy), rename)
		}
		if err != nil {
			undo := rollback()
			return nil, errors.Join(err, undo)
		}
		changes = append(changes, moved{name: legacy, retired: true})
	}
	return rollback, nil
}

func renameWithRetry(old, new string, rename renameFunc) error {
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := rename(old, new)
		if err == nil {
			return nil
		}
		if !isRetryableRenameError(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func restartCommand(plan applyPlan) *exec.Cmd {
	target := appname.InstalledPath(plan.InstallDir, plan.MainName)
	args := plan.RestartArgs
	if plan.Bundle {
		executable := plan.MainName
		if plan.NativeShell {
			executable = macNativeShellExecutable
			args = nil
		}
		target = appname.InstalledPath(filepath.Join(plan.InstallDir, plan.Targets[0], "Contents", "MacOS"), executable)
	}
	cmd := exec.Command(target, args...)
	cmd.Dir = plan.InstallDir
	return cmd
}

func rollbackRestartEnv(plan applyPlan, env []string) []string {
	cleaned := cleanUpdateEnvironment(env)
	if plan.NativeShell {
		cleaned = append(cleaned, appname.EnvBoth("UPDATE_WAIT_SIBLINGS", "1")...)
	}
	return cleaned
}

func restartAndConfirm(ctx context.Context, plan applyPlan, transaction string) error {
	cmd := restartCommand(plan)
	readyPath := filepath.Join(transaction, "ready")
	if err := writePrivate(filepath.Join(transaction, "challenge"), []byte(plan.Nonce)); err != nil {
		return err
	}
	cmd.Env = append(cleanUpdateEnvironment(os.Environ()), appname.EnvBoth("UPDATE_READY_PATH", readyPath)...)
	cmd.Env = append(cmd.Env, appname.EnvBoth("UPDATE_READY_NONCE", plan.Nonce)...)
	configureDetached(cmd)
	stopSuccessor, releaseSuccessor, err := startSuccessor(cmd)
	if err != nil {
		return fmt.Errorf("updated application did not start: %w", err)
	}
	defer releaseSuccessor()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(successorReadyTimeout)
	defer timer.Stop()
	for {
		select {
		case <-ticker.C:
			if raw, err := os.ReadFile(readyPath); err == nil && string(raw) == plan.Nonce {
				return nil
			}
		case err := <-exited:
			stopSuccessor()
			return fmt.Errorf("updated application exited before readiness: %v", err)
		case <-timer.C:
			stopSuccessor()
			<-exited
			return errors.New("updated application did not become ready within 45 seconds")
		case <-ctx.Done():
			stopSuccessor()
			<-exited
			return ctx.Err()
		}
	}
}

func NotifyReady() error {
	file, nonce := os.Getenv("TAILCONNECT_UPDATE_READY_PATH"), os.Getenv("TAILCONNECT_UPDATE_READY_NONCE")
	if file == "" && nonce == "" {
		return nil
	}
	if !isValidSHA256Hex(nonce) || !filepath.IsAbs(file) || filepath.Base(file) != "ready" || !strings.HasPrefix(filepath.Base(filepath.Dir(file)), ".tailassist-update-") {
		return errors.New("invalid update startup handshake")
	}
	transaction := filepath.Dir(file)
	if err := rejectSymlinkPath(transaction); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(transaction, "challenge"))
	if err != nil || string(raw) != nonce {
		return errors.New("update startup challenge mismatch")
	}
	if err := writePrivate(file, []byte(nonce)); err != nil {
		return err
	}
	appname.UnsetEnvBoth("UPDATE_READY_PATH")
	appname.UnsetEnvBoth("UPDATE_READY_NONCE")
	return nil
}

func persistApplyStatus(installDir string, status ApplyStatus) error {
	raw, err := json.Marshal(status)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(installDir, ".tailassist-status-")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if _, err = file.Write(raw); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	destination := filepath.Join(installDir, ".tailassist-update-status.json")
	return renameWithRetry(name, destination, os.Rename)
}
