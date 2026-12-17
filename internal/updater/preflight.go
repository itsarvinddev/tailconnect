package updater

import (
	"bufio"
	"bytes"
	"context"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func validateExecutable(file, goos, arch string) error {
	if err := regularFile(file); err != nil {
		return err
	}
	switch goos {
	case "linux":
		binary, err := elf.Open(file)
		if err != nil {
			return err
		}
		defer binary.Close()
		expected := map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}[arch]
		if expected == 0 || binary.Machine != expected || binary.Class != elf.ELFCLASS64 || (binary.Type != elf.ET_EXEC && binary.Type != elf.ET_DYN) {
			return errors.New("ELF executable architecture mismatch")
		}
	case "windows":
		binary, err := pe.Open(file)
		if err != nil {
			return err
		}
		defer binary.Close()
		expected := map[string]uint16{"amd64": pe.IMAGE_FILE_MACHINE_AMD64, "arm64": pe.IMAGE_FILE_MACHINE_ARM64}[arch]
		if expected == 0 || binary.Machine != expected || binary.Characteristics&pe.IMAGE_FILE_EXECUTABLE_IMAGE == 0 || binary.Characteristics&pe.IMAGE_FILE_DLL != 0 {
			return errors.New("Windows executable architecture mismatch")
		}
	case "darwin":
		expected := map[string]macho.Cpu{"amd64": macho.CpuAmd64, "arm64": macho.CpuArm64}[arch]
		if fat, err := macho.OpenFat(file); err == nil {
			defer fat.Close()
			for _, slice := range fat.Arches {
				if slice.Cpu == expected && slice.Type == macho.TypeExec {
					return nil
				}
			}
			return errors.New("universal Mach-O executable has no matching architecture")
		}
		binary, err := macho.Open(file)
		if err != nil {
			return err
		}
		defer binary.Close()
		if expected == 0 || binary.Cpu != expected || binary.Type != macho.TypeExec {
			return errors.New("Mach-O executable architecture mismatch")
		}
	default:
		return errors.New("unsupported executable platform")
	}
	return nil
}

func validateMacBundle(ctx context.Context, installed, candidate string) error {
	if runtime.GOOS != "darwin" {
		return errors.New("macOS signature checks require macOS")
	}
	if err := validateMacNativeAssets(installed, candidate); err != nil {
		return err
	}
	// Both bundles must carry an intact code seal and the same bundle
	// identifier. What else is required depends on the installed copy; see
	// macSignatureContinuity. Moving the verified bundle preserves every
	// signed byte.
	newSig, err := macSignatureDetails(ctx, candidate)
	if err != nil {
		return err
	}
	oldSig, err := macSignatureDetails(ctx, installed)
	if err != nil {
		return fmt.Errorf("installed app is not eligible for signed updates: %w", err)
	}
	needGatekeeper, err := macSignatureContinuity(oldSig, newSig)
	if err != nil || !needGatekeeper {
		return err
	}
	spctlOut, err := runPreflight(ctx, "/usr/sbin/spctl", "--assess", "--type", "execute", "--verbose=2", candidate)
	if err != nil {
		return fmt.Errorf("Gatekeeper rejected the update: %w", err)
	}
	if err := verifyMacGatekeeperAssessment(spctlOut, newSig.developerID); err != nil {
		return fmt.Errorf("Gatekeeper rejected the update: %w", err)
	}
	return nil
}

// macCodeSignature is the part of `codesign --display` output the updater
// compares. team is empty for an ad-hoc signature.
type macCodeSignature struct {
	team        string
	identifier  string
	developerID bool
}

// macSignatureContinuity decides whether a candidate bundle may replace the
// installed one and whether Gatekeeper must also approve it.
//
// A Developer ID install keeps its publisher: the update must come from the
// same team, carry a Developer ID Application signature and pass Gatekeeper.
//
// An ad-hoc or development-signed install (a preview or self-built copy) has
// no publisher to keep. Its updates are authenticated by the OpenPGP-signed
// manifest and the package's SHA-256 digest, both checked before extraction,
// so an ad-hoc candidate is accepted. A candidate that is Developer ID signed
// must still pass Gatekeeper, which moves the install onto the strict path.
func macSignatureContinuity(installed, candidate macCodeSignature) (bool, error) {
	if candidate.identifier != installed.identifier {
		return false, errors.New("update bundle identifier differs from installed app")
	}
	if installed.developerID {
		if candidate.team != installed.team {
			return false, errors.New("update signing team differs from installed app")
		}
		if !candidate.developerID {
			return false, errors.New("update bundle is not signed with a Developer ID Application authority")
		}
		return true, nil
	}
	return candidate.developerID, nil
}

func validateMacNativeAssets(installed, candidate string) error {
	for _, name := range []string{"TailAssist", "tailassist-agent", "tailassist-desktop", "tailassist-updater"} {
		if err := validateExecutable(filepath.Join(candidate, "Contents", "MacOS", name), "darwin", runtime.GOARCH); err != nil {
			return err
		}
	}
	for _, name := range []string{"tailassist-hid", "tailassist-display", "tailassist-unlock-service", "tailassist-unlock-client"} {
		old := filepath.Join(installed, "Contents", "MacOS", name)
		next := filepath.Join(candidate, "Contents", "MacOS", name)
		_, oldErr := os.Lstat(old)
		_, nextErr := os.Lstat(next)
		if oldErr == nil || nextErr == nil {
			if err := validateExecutable(next, "darwin", runtime.GOARCH); err != nil {
				return fmt.Errorf("update must preserve native helper %s: %w", name, err)
			}
		} else if !errors.Is(oldErr, os.ErrNotExist) || !errors.Is(nextErr, os.ErrNotExist) {
			return errors.New("cannot inspect native update helpers")
		}
	}
	plist := filepath.Join("Contents", "Library", "LaunchDaemons", "dev.itsarvind.tailassist.unlock.plist")
	if _, err := os.Lstat(filepath.Join(candidate, "Contents", "MacOS", "tailassist-unlock-service")); err == nil {
		if err := validateExecutable(filepath.Join(candidate, "Contents", "MacOS", "tailassist-unlock-client"), "darwin", runtime.GOARCH); err != nil {
			return fmt.Errorf("unlock service requires a matching client: %w", err)
		}
		if err := regularFile(filepath.Join(candidate, plist)); err != nil {
			return fmt.Errorf("unlock service requires its bundled registration: %w", err)
		}
	}
	if _, err := os.Lstat(filepath.Join(installed, plist)); err == nil {
		if err := regularFile(filepath.Join(candidate, plist)); err != nil {
			return fmt.Errorf("update must preserve unlock service registration: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func macSignatureDetails(ctx context.Context, bundle string) (macCodeSignature, error) {
	if _, err := runPreflight(ctx, "/usr/bin/codesign", "--verify", "--deep", "--strict", "--verbose=2", bundle); err != nil {
		return macCodeSignature{}, fmt.Errorf("app signature verification failed: %w", err)
	}
	output, err := runPreflight(ctx, "/usr/bin/codesign", "--display", "--verbose=4", bundle)
	if err != nil {
		return macCodeSignature{}, err
	}
	return parseMacCodesignInfo(output)
}

func parseMacCodesignInfo(output string) (macCodeSignature, error) {
	var sig macCodeSignature
	var leafAuthority string
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "TeamIdentifier=") {
			sig.team = strings.TrimPrefix(line, "TeamIdentifier=")
		}
		if strings.HasPrefix(line, "Identifier=") {
			sig.identifier = strings.TrimPrefix(line, "Identifier=")
		}
		if leafAuthority == "" && strings.HasPrefix(line, "Authority=") {
			leafAuthority = strings.TrimPrefix(line, "Authority=")
		}
	}
	if sig.team == "not set" {
		sig.team = ""
	}
	if sig.identifier == "" {
		return macCodeSignature{}, errors.New("app bundle signature has no identifier")
	}
	sig.developerID = sig.team != "" && strings.HasPrefix(leafAuthority, "Developer ID Application:")
	return sig, nil
}

func verifyMacGatekeeperAssessment(output string, hasDeveloperIDAuthority bool) error {
	lower := strings.ToLower(output)
	if strings.Contains(lower, "assessments disabled") {
		return errors.New("Gatekeeper assessments are disabled")
	}
	if !strings.Contains(lower, "accepted") {
		return errors.New("Gatekeeper did not accept the update bundle")
	}
	if strings.Contains(lower, "source=no usable signature") || strings.Contains(lower, "source=unnotarized") {
		return errors.New("Gatekeeper reported an unnotarized or unusable signature")
	}
	if !hasDeveloperIDAuthority {
		return errors.New("update bundle is not signed with a Developer ID Application authority")
	}
	return nil
}

type windowsTargetPair struct {
	installed string
	candidate string
}

type windowsSignatureInfo struct {
	Path    string `json:"path"`
	Status  string `json:"status"`
	Subject string `json:"subject"`
	Issuer  string `json:"issuer"`
}

func windowsPowerShellPath() string {
	root := strings.TrimSpace(os.Getenv("SystemRoot"))
	if root == "" {
		root = strings.TrimSpace(os.Getenv("WINDIR"))
	}
	if root == "" {
		root = `C:\Windows`
	}
	return filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
}

func collectWindowsVerificationTargets(installed, candidate, mainName string, targets []string) ([]windowsTargetPair, []string, error) {
	if mainName == "" {
		mainName = "tailassist-agent.exe"
	}
	fallbackInstalled := filepath.Join(installed, mainName)
	var pairs []windowsTargetPair
	seen := map[string]bool{}
	var paths []string
	addPath := func(p string) {
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	for _, target := range targets {
		if !strings.HasPrefix(target, "tailassist-") || !strings.HasSuffix(target, ".exe") {
			continue
		}
		installedTarget := filepath.Join(installed, target)
		if err := regularFile(installedTarget); errors.Is(err, os.ErrNotExist) {
			if fallbackErr := regularFile(fallbackInstalled); fallbackErr != nil {
				return nil, nil, fallbackErr
			}
			installedTarget = fallbackInstalled
		} else if err != nil {
			return nil, nil, err
		}
		candidateTarget := filepath.Join(candidate, target)
		pairs = append(pairs, windowsTargetPair{installed: installedTarget, candidate: candidateTarget})
		addPath(installedTarget)
		addPath(candidateTarget)
	}
	return pairs, paths, nil
}

func validateWindowsPublisher(ctx context.Context, installed, candidate, mainName string, targets []string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	// A signed installation must retain its Authenticode publisher. Unsigned
	// portable builds rely on the signed manifest and per-package digest.
	// the updater never requests UAC or touches the elevated service install.
	pairs, paths, err := collectWindowsVerificationTargets(installed, candidate, mainName, targets)
	if err != nil || len(pairs) == 0 {
		return err
	}
	stdout, err := windowsSignersBatch(ctx, paths)
	if err != nil {
		return err
	}
	return verifyWindowsSignatureBatch(pairs, stdout)
}

func windowsSignersBatch(ctx context.Context, paths []string) ([]byte, error) {
	timeout, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// Paths are sent as a newline-delimited environment value rather than
	// interpolated into PowerShell source; apostrophes and metacharacters cannot
	// become commands. All paths are verified in one invocation to avoid repeated
	// PowerShell startup latency.
	const script = `$ErrorActionPreference = 'Stop'; try { [Console]::OutputEncoding = [System.Text.Encoding]::UTF8 } catch {}; foreach ($p in $env:TAILASSIST_VERIFY_PATHS.Split([char]10)) { if ($p.Length -eq 0) { continue }; $s = Get-AuthenticodeSignature -LiteralPath $p; $subj = ''; $iss = ''; if ($null -ne $s.SignerCertificate) { $subj = [string]$s.SignerCertificate.Subject; $iss = [string]$s.SignerCertificate.Issuer }; [Console]::Out.WriteLine(([PSCustomObject]@{path=$p;status=[string]$s.Status;subject=$subj;issuer=$iss} | ConvertTo-Json -Compress)) }`
	command := exec.CommandContext(timeout, windowsPowerShellPath(), "-NoProfile", "-NonInteractive", "-Command", script)
	command.Env = append(cleanUpdateEnvironment(environ()), "TAILASSIST_VERIFY_PATHS="+strings.Join(paths, "\n"))
	configureHidden(command)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		return nil, fmt.Errorf("Authenticode verification failed: %w: %.1024s", err, detail)
	}
	return stdout.Bytes(), nil
}

func verifyWindowsSignatureBatch(pairs []windowsTargetPair, stdout []byte) error {
	stdout = bytes.TrimPrefix(stdout, []byte{0xEF, 0xBB, 0xBF})
	results := make(map[string]windowsSignatureInfo, len(pairs)*2)
	scanner := bufio.NewScanner(bytes.NewReader(stdout))
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var info windowsSignatureInfo
		if err := json.Unmarshal([]byte(line), &info); err != nil {
			return fmt.Errorf("Authenticode verification returned malformed output: %w", err)
		}
		if info.Path != "" {
			results[info.Path] = info
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("Authenticode verification output unreadable: %w", err)
	}
	for _, pair := range pairs {
		oldInfo, ok := results[pair.installed]
		if !ok {
			return errors.New("Authenticode verification missing installed executable result")
		}
		if oldInfo.Status == "NotSigned" {
			continue
		}
		if oldInfo.Status != "Valid" {
			return fmt.Errorf("installed executable Authenticode validation failed (%s)", oldInfo.Status)
		}
		oldSubject := strings.TrimSpace(oldInfo.Subject)
		oldIssuer := strings.TrimSpace(oldInfo.Issuer)
		if oldSubject == "" || oldIssuer == "" {
			return errors.New("installed executable Authenticode certificate metadata incomplete")
		}
		newInfo, ok := results[pair.candidate]
		if !ok {
			return errors.New("Authenticode verification missing update executable result")
		}
		if newInfo.Status != "Valid" {
			return fmt.Errorf("Windows update Authenticode validation failed (%s)", newInfo.Status)
		}
		newIdentity := strings.TrimSpace(newInfo.Subject) + "\n" + strings.TrimSpace(newInfo.Issuer)
		oldIdentity := oldSubject + "\n" + oldIssuer
		if newIdentity != oldIdentity {
			return errors.New("Windows update Authenticode publisher differs from installed executable")
		}
	}
	return nil
}

func runPreflight(ctx context.Context, command string, args ...string) (string, error) {
	timeout, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(timeout, command, args...)
	configureHidden(cmd)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s: %w: %.2048s", filepath.Base(command), err, output)
	}
	return string(output), nil
}
