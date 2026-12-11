//go:build darwin

package updater

import (
	"context"
	"debug/macho"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These opt-in tests sign inert, disposable fixtures. They never register an
// application, run its executable, add trust exceptions, or alter Gatekeeper.
// Apple Development certificates can prove identity/seal checks but cannot
// substitute for the positive Developer ID + notarization release test.
func TestMacSignedBundlePreflight(t *testing.T) {
	identity := os.Getenv("TAILASSIST_TEST_MAC_SIGN_IDENTITY")
	if os.Getenv("TAILASSIST_TEST_MAC_SIGNATURES") != "1" || identity == "" {
		t.Skip("set TAILASSIST_TEST_MAC_SIGNATURES=1 and TAILASSIST_TEST_MAC_SIGN_IDENTITY for disposable native signing tests")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "fixture.c")
	if err := os.WriteFile(source, []byte("int main(void) { return 0; }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "fixture")
	runMacFixtureCommand(t, "/usr/bin/clang", "-Os", "-mmacosx-version-min=13.0", source, "-o", binary)
	ctx := context.Background()
	installed := makeMacPreflightBundle(t, dir, binary, "installed", "dev.itsarvind.tailassist", identity)
	installedIdentity, err := macSignatureIdentity(ctx, installed)
	if err != nil {
		t.Fatalf("valid signed fixture rejected: %v", err)
	}
	if !strings.HasSuffix(installedIdentity, "\ndev.itsarvind.tailassist") || strings.HasPrefix(installedIdentity, "\n") {
		t.Fatalf("invalid signed identity %q", installedIdentity)
	}
	t.Logf("validated publisher and identifier: %q", installedIdentity)
	t.Run("ad-hoc", func(t *testing.T) {
		candidate := makeMacPreflightBundle(t, dir, binary, "adhoc", "dev.itsarvind.tailassist", "-")
		if _, err := macSignatureIdentity(ctx, candidate); err == nil || !strings.Contains(err.Error(), "Developer ID") {
			t.Fatalf("ad-hoc identity accepted: %v", err)
		}
		if err := validateMacBundle(ctx, installed, candidate); err == nil {
			t.Fatal("ad-hoc replacement accepted")
		}
	})
	t.Run("bundle-identifier-continuity", func(t *testing.T) {
		candidate := makeMacPreflightBundle(t, dir, binary, "other-id", "dev.itsarvind.other", identity)
		if err := validateMacBundle(ctx, installed, candidate); err == nil || !strings.Contains(err.Error(), "bundle identifier differs") {
			t.Fatalf("changed app identity accepted: %v", err)
		}
	})
	t.Run("signing-team-continuity", func(t *testing.T) {
		other := os.Getenv("TAILASSIST_TEST_MAC_SIGN_IDENTITY_OTHER")
		if other == "" {
			t.Skip("a second signing team is not configured")
		}
		candidate := makeMacPreflightBundle(t, dir, binary, "other-team", "dev.itsarvind.tailassist", other)
		newIdentity, err := macSignatureIdentity(ctx, candidate)
		if err != nil {
			t.Fatal(err)
		}
		if strings.SplitN(newIdentity, "\n", 2)[0] == strings.SplitN(installedIdentity, "\n", 2)[0] {
			t.Fatal("secondary certificate must belong to a different signing team")
		}
		if err := validateMacBundle(ctx, installed, candidate); err == nil || !strings.Contains(err.Error(), "signing team") {
			t.Fatalf("changed publisher accepted: %v", err)
		}
	})
	t.Run("resource-seal", func(t *testing.T) {
		candidate := makeMacPreflightBundle(t, dir, binary, "tampered", "dev.itsarvind.tailassist", identity)
		if err := os.WriteFile(filepath.Join(candidate, "Contents", "Resources", "fixture.txt"), []byte("modified after signing\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := macSignatureIdentity(ctx, candidate); err == nil || !strings.Contains(err.Error(), "signature verification failed") {
			t.Fatalf("corrupted resource seal accepted: %v", err)
		}
	})
	t.Run("native-executable-seal", func(t *testing.T) {
		candidate := makeMacPreflightBundle(t, dir, binary, "tampered-executable", "dev.itsarvind.tailassist", identity)
		file := filepath.Join(candidate, "Contents", "MacOS", "tailassist-updater")
		image, err := macho.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		section := image.Section("__text")
		if section == nil || section.Size == 0 {
			image.Close()
			t.Fatal("fixture has no signature-covered executable section")
		}
		offset := int64(section.Offset)
		image.Close()
		h, err := os.OpenFile(file, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		var original [1]byte
		if _, err := h.ReadAt(original[:], offset); err != nil {
			h.Close()
			t.Fatal(err)
		}
		original[0] ^= 0xff
		_, writeErr := h.WriteAt(original[:], offset)
		closeErr := h.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("tamper fixture: %v %v", writeErr, closeErr)
		}
		if err := validateMacBundle(ctx, installed, candidate); err == nil || !strings.Contains(err.Error(), "signature verification failed") {
			t.Fatalf("tampered executable accepted: %v", err)
		}
	})
	t.Run("development-signature-is-not-release-approval", func(t *testing.T) {
		if !strings.HasPrefix(identity, "Apple Development:") {
			t.Skip("rejection fixture requires a development signing identity")
		}
		status := runMacFixtureCommand(t, "/usr/sbin/spctl", "--status")
		if !strings.Contains(status, "assessments enabled") {
			t.Skip("Gatekeeper assessments are already disabled on the test host; no settings changed")
		}
		candidate := makeMacPreflightBundle(t, dir, binary, "development", "dev.itsarvind.tailassist", identity)
		if _, err := macSignatureIdentity(ctx, candidate); err != nil {
			t.Fatalf("valid signed development identity rejected before Gatekeeper: %v", err)
		}
		if err := validateMacBundle(ctx, installed, candidate); err == nil || !strings.Contains(err.Error(), "Gatekeeper rejected") {
			t.Fatalf("unnotarized development build passed release preflight: %v", err)
		}
	})
}

func runMacFixtureCommand(t *testing.T, command string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, command, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture command %s failed: %v: %s", filepath.Base(command), err, out)
	}
	return string(out)
}

func makeMacPreflightBundle(t *testing.T, dir, binary, name, identifier, signer string) string {
	t.Helper()
	bundle := filepath.Join(dir, name, "TailAssist.app")
	macOS, resources := filepath.Join(bundle, "Contents", "MacOS"), filepath.Join(bundle, "Contents", "Resources")
	if err := os.MkdirAll(macOS, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(resources, 0755); err != nil {
		t.Fatal(err)
	}
	info := `<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict><key>CFBundleExecutable</key><string>TailAssist</string><key>CFBundleIdentifier</key><string>` + identifier + `</string><key>CFBundleName</key><string>TailAssist</string><key>CFBundlePackageType</key><string>APPL</string><key>CFBundleVersion</key><string>1</string><key>CFBundleShortVersionString</key><string>1.0</string></dict></plist>`
	if err := os.WriteFile(filepath.Join(bundle, "Contents", "Info.plist"), []byte(info), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(resources, "fixture.txt"), []byte("signature-covered fixture\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"TailAssist", "tailassist-agent", "tailassist-desktop", "tailassist-updater"} {
		out := filepath.Join(macOS, name)
		if err := copyRegular(binary, out, 0755); err != nil {
			t.Fatal(err)
		}
		if signer != "" {
			runMacFixtureCommand(t, "/usr/bin/codesign", "--force", "--options", "runtime", "--timestamp=none", "--identifier", name, "--sign", signer, out)
		}
	}
	if signer != "" {
		runMacFixtureCommand(t, "/usr/bin/codesign", "--force", "--options", "runtime", "--timestamp=none", "--sign", signer, bundle)
	}
	return bundle
}

func TestMacAdHocBundlePreflight(t *testing.T) {
	if os.Getenv("TAILASSIST_TEST_MAC_SIGNATURES") != "1" {
		t.Skip("set TAILASSIST_TEST_MAC_SIGNATURES=1 for native inert bundle fixtures")
	}
	dir := t.TempDir()
	source, binary := filepath.Join(dir, "fixture.c"), filepath.Join(dir, "fixture")
	if err := os.WriteFile(source, []byte("int main(void) { return 0; }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runMacFixtureCommand(t, "/usr/bin/clang", "-Os", "-mmacosx-version-min=13.0", source, "-o", binary)
	for _, signer := range []string{"", "-"} {
		name := "unsigned"
		if signer != "" {
			name = "adhoc"
		}
		t.Run(name, func(t *testing.T) {
			bundle := makeMacPreflightBundle(t, dir, binary, name, "dev.itsarvind.tailassist", signer)
			if _, err := macSignatureIdentity(context.Background(), bundle); err == nil {
				t.Fatal("untrusted signature accepted")
			}
			if err := validateMacBundle(context.Background(), bundle, bundle); err == nil {
				t.Fatal("untrusted bundle passed update preflight")
			}
		})
	}
	t.Run("valid-ad-hoc-resource-seal-rejects-tampering", func(t *testing.T) {
		bundle := makeMacPreflightBundle(t, dir, binary, "adhoc-resource-seal", "dev.itsarvind.tailassist", "-")
		if _, err := runPreflight(context.Background(), "/usr/bin/codesign", "--verify", "--deep", "--strict", bundle); err != nil {
			t.Fatalf("fixture seal invalid before mutation: %v", err)
		}
		if err := os.WriteFile(filepath.Join(bundle, "Contents", "Resources", "fixture.txt"), []byte("changed sealed resource"), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := macSignatureIdentity(context.Background(), bundle); err == nil || !strings.Contains(err.Error(), "signature verification failed") {
			t.Fatalf("changed resource seal accepted: %v", err)
		}
	})
	t.Run("valid-ad-hoc-code-seal-rejects-tampering", func(t *testing.T) {
		bundle := makeMacPreflightBundle(t, dir, binary, "adhoc-code-seal", "dev.itsarvind.tailassist", "-")
		file := filepath.Join(bundle, "Contents", "MacOS", "tailassist-updater")
		image, err := macho.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		section := image.Section("__text")
		if section == nil || section.Size == 0 {
			image.Close()
			t.Fatal("fixture has no executable text")
		}
		offset := int64(section.Offset)
		image.Close()
		h, err := os.OpenFile(file, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		var b [1]byte
		if _, err := h.ReadAt(b[:], offset); err != nil {
			h.Close()
			t.Fatal(err)
		}
		b[0] ^= 0xff
		_, writeErr := h.WriteAt(b[:], offset)
		closeErr := h.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("mutate fixture: %v %v", writeErr, closeErr)
		}
		if err := validateMacBundle(context.Background(), bundle, bundle); err == nil || !strings.Contains(err.Error(), "signature verification failed") {
			t.Fatalf("changed code seal accepted: %v", err)
		}
	})
}
