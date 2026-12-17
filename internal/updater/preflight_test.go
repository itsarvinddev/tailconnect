package updater

import (
	"debug/pe"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildMinimalPE(machine, characteristics uint16) []byte {
	// Go's debug/pe reads a 96-byte DOS header, so place the PE signature at 0x80
	// followed by "PE\x00\x00" and the 20-byte COFF FileHeader.
	const peOffset = 0x80
	buf := make([]byte, peOffset+4+20)
	buf[0] = 'M'
	buf[1] = 'Z'
	binary.LittleEndian.PutUint32(buf[0x3c:0x40], peOffset)
	copy(buf[peOffset:peOffset+4], []byte{'P', 'E', 0, 0})
	binary.LittleEndian.PutUint16(buf[peOffset+4:peOffset+6], machine)
	binary.LittleEndian.PutUint16(buf[peOffset+22:peOffset+24], characteristics)
	return buf
}

func TestValidateExecutableRejectsWindowsDLL(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "app.exe")
	dllPath := filepath.Join(dir, "lib.dll")
	wrongArchPath := filepath.Join(dir, "arm64.exe")

	if err := os.WriteFile(exePath, buildMinimalPE(pe.IMAGE_FILE_MACHINE_AMD64, pe.IMAGE_FILE_EXECUTABLE_IMAGE), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dllPath, buildMinimalPE(pe.IMAGE_FILE_MACHINE_AMD64, pe.IMAGE_FILE_EXECUTABLE_IMAGE|pe.IMAGE_FILE_DLL), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrongArchPath, buildMinimalPE(pe.IMAGE_FILE_MACHINE_ARM64, pe.IMAGE_FILE_EXECUTABLE_IMAGE), 0644); err != nil {
		t.Fatal(err)
	}

	if err := validateExecutable(exePath, "windows", "amd64"); err != nil {
		t.Fatalf("valid Windows EXE rejected: %v", err)
	}
	if err := validateExecutable(dllPath, "windows", "amd64"); err == nil {
		t.Fatal("Windows DLL accepted as executable")
	}
	if err := validateExecutable(wrongArchPath, "windows", "amd64"); err == nil {
		t.Fatal("wrong-architecture Windows EXE accepted")
	}
}

func TestMacGatekeeperAssessmentRequiresEnabledAcceptedDeveloperID(t *testing.T) {
	devIDOutput := strings.Join([]string{
		"Executable=/Applications/TailAssist.app/Contents/MacOS/TailAssist",
		"Identifier=dev.itsarvind.tailassist",
		"Authority=Developer ID Application: Example Corp (ABCDE12345)",
		"Authority=Developer ID Certification Authority",
		"Authority=Apple Root CA",
		"TeamIdentifier=ABCDE12345",
	}, "\n")
	sig, err := parseMacCodesignInfo(devIDOutput)
	if err != nil || sig != (macCodeSignature{team: "ABCDE12345", identifier: "dev.itsarvind.tailassist", developerID: true}) {
		t.Fatalf("Developer ID codesign info rejected: %+v err=%v", sig, err)
	}

	appleDevOutput := strings.Join([]string{
		"Identifier=dev.itsarvind.tailassist",
		"Authority=Apple Development: Dev User (ABCDE12345)",
		"Authority=Apple Worldwide Developer Relations Certification Authority",
		"TeamIdentifier=ABCDE12345",
	}, "\n")
	sig, err = parseMacCodesignInfo(appleDevOutput)
	if err != nil || sig != (macCodeSignature{team: "ABCDE12345", identifier: "dev.itsarvind.tailassist"}) {
		t.Fatalf("Apple Development codesign info parsed incorrectly: %+v err=%v", sig, err)
	}

	adHocOutput := strings.Join([]string{
		"Identifier=dev.itsarvind.tailassist",
		"Signature=adhoc",
		"TeamIdentifier=not set",
	}, "\n")
	sig, err = parseMacCodesignInfo(adHocOutput)
	if err != nil || sig != (macCodeSignature{identifier: "dev.itsarvind.tailassist"}) {
		t.Fatalf("ad-hoc codesign info parsed incorrectly: %+v err=%v", sig, err)
	}
	if _, err := parseMacCodesignInfo("Signature=adhoc\nTeamIdentifier=not set\n"); err == nil {
		t.Fatal("signature without an identifier accepted")
	}

	notarizedSpctl := "/tmp/TailAssist.app: accepted\nsource=Notarized Developer ID\norigin=Developer ID Application: Example Corp (ABCDE12345)\n"
	if err := verifyMacGatekeeperAssessment(notarizedSpctl, true); err != nil {
		t.Fatalf("valid notarized Developer ID assessment rejected: %v", err)
	}

	for name, tc := range map[string]struct {
		output string
		devID  bool
	}{
		"assessments disabled": {
			output: "/tmp/TailAssist.app: accepted (assessments disabled)\n",
			devID:  true,
		},
		"apple development authority even when accepted": {
			output: "/tmp/TailAssist.app: accepted\nsource=Developer ID\n",
			devID:  false,
		},
		"no usable signature": {
			output: "/tmp/TailAssist.app: accepted\nsource=no usable signature\n",
			devID:  true,
		},
		"unnotarized": {
			output: "/tmp/TailAssist.app: accepted\nsource=Unnotarized Developer ID\n",
			devID:  true,
		},
		"rejected": {
			output: "/tmp/TailAssist.app: rejected\n",
			devID:  true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := verifyMacGatekeeperAssessment(tc.output, tc.devID); err == nil {
				t.Fatalf("expected Gatekeeper rejection for %s", name)
			}
		})
	}
}

func TestWindowsPowerShellPathUsesSystemRootAndWindir(t *testing.T) {
	t.Setenv("SystemRoot", `D:\WinSys`)
	t.Setenv("WINDIR", `E:\Other`)
	got := windowsPowerShellPath()
	if !strings.HasPrefix(got, `D:\WinSys`) || !strings.HasSuffix(got, "powershell.exe") {
		t.Fatalf("SystemRoot not honored: %q", got)
	}

	t.Setenv("SystemRoot", "")
	t.Setenv("WINDIR", `E:\WinDir`)
	got = windowsPowerShellPath()
	if !strings.HasPrefix(got, `E:\WinDir`) || !strings.HasSuffix(got, "powershell.exe") {
		t.Fatalf("WINDIR fallback not honored: %q", got)
	}

	t.Setenv("SystemRoot", "")
	t.Setenv("WINDIR", "")
	got = windowsPowerShellPath()
	if !strings.HasPrefix(got, `C:\Windows`) || !strings.HasSuffix(got, "powershell.exe") {
		t.Fatalf("default Windows root not used: %q", got)
	}
}

func TestWindowsPublisherBatchVerificationAndMainNameFallback(t *testing.T) {
	installed := t.TempDir()
	candidate := t.TempDir()

	// Installed folder only has tailassist-desktop.exe (no tailassist-agent.exe yet).
	if err := os.WriteFile(filepath.Join(installed, "tailassist-desktop.exe"), []byte("old-desktop"), 0755); err != nil {
		t.Fatal(err)
	}
	targets := []string{"tailassist-desktop.exe", "tailassist-windows-service.exe", "ffmpeg.exe", "README.md"}
	for _, name := range targets {
		if err := os.WriteFile(filepath.Join(candidate, name), []byte("new-"+name), 0755); err != nil {
			t.Fatal(err)
		}
	}

	pairs, paths, err := collectWindowsVerificationTargets(installed, candidate, "tailassist-desktop.exe", targets)
	if err != nil {
		t.Fatalf("collect targets failed: %v", err)
	}
	if len(pairs) != 2 {
		t.Fatalf("expected 2 tailassist-*.exe pairs, got %d (%+v)", len(pairs), pairs)
	}
	wantFallback := filepath.Join(installed, "tailassist-desktop.exe")
	if pairs[1].installed != wantFallback {
		t.Fatalf("new target did not fall back to mainName %q: got %q", wantFallback, pairs[1].installed)
	}
	if len(paths) != 3 {
		t.Fatalf("expected deduplicated 3 unique paths in single batch, got %d (%v)", len(paths), paths)
	}

	encodeBatch := func(items ...windowsSignatureInfo) []byte {
		var lines []string
		for _, item := range items {
			raw, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, string(raw))
		}
		return []byte(strings.Join(lines, "\n") + "\n")
	}

	// Matching Subject AND Issuer (with UTF-8 BOM prefix) passes.
	validOut := append([]byte{0xEF, 0xBB, 0xBF}, encodeBatch(
		windowsSignatureInfo{Path: pairs[0].installed, Status: "Valid", Subject: "CN=TailAssist", Issuer: "CN=Trusted CA"},
		windowsSignatureInfo{Path: pairs[0].candidate, Status: "Valid", Subject: "CN=TailAssist", Issuer: "CN=Trusted CA"},
		windowsSignatureInfo{Path: pairs[1].candidate, Status: "Valid", Subject: "CN=TailAssist", Issuer: "CN=Trusted CA"},
	)...)
	if err := verifyWindowsSignatureBatch(pairs, validOut); err != nil {
		t.Fatalf("matching Subject+Issuer rejected: %v", err)
	}

	// Same Subject but DIFFERENT Issuer must be rejected.
	issuerMismatch := encodeBatch(
		windowsSignatureInfo{Path: pairs[0].installed, Status: "Valid", Subject: "CN=TailAssist", Issuer: "CN=Trusted CA"},
		windowsSignatureInfo{Path: pairs[0].candidate, Status: "Valid", Subject: "CN=TailAssist", Issuer: "CN=Rogue CA"},
		windowsSignatureInfo{Path: pairs[1].candidate, Status: "Valid", Subject: "CN=TailAssist", Issuer: "CN=Trusted CA"},
	)
	if err := verifyWindowsSignatureBatch(pairs, issuerMismatch); err == nil || !strings.Contains(err.Error(), "publisher differs") {
		t.Fatalf("different Issuer with identical Subject accepted: %v", err)
	}

	// Unsigned portable install remains allowed.
	unsignedOut := encodeBatch(
		windowsSignatureInfo{Path: pairs[0].installed, Status: "NotSigned"},
		windowsSignatureInfo{Path: pairs[0].candidate, Status: "NotSigned"},
		windowsSignatureInfo{Path: pairs[1].candidate, Status: "NotSigned"},
	)
	if err := verifyWindowsSignatureBatch(pairs, unsignedOut); err != nil {
		t.Fatalf("unsigned portable install rejected: %v", err)
	}

	// Signed install with tampered/unsigned candidate must fail.
	unsignedCandidate := encodeBatch(
		windowsSignatureInfo{Path: pairs[0].installed, Status: "Valid", Subject: "CN=TailAssist", Issuer: "CN=Trusted CA"},
		windowsSignatureInfo{Path: pairs[0].candidate, Status: "NotSigned"},
		windowsSignatureInfo{Path: pairs[1].candidate, Status: "Valid", Subject: "CN=TailAssist", Issuer: "CN=Trusted CA"},
	)
	if err := verifyWindowsSignatureBatch(pairs, unsignedCandidate); err == nil {
		t.Fatal("unsigned update accepted for signed installation")
	}

	// Missing batch entry must fail closed.
	missingEntry := encodeBatch(
		windowsSignatureInfo{Path: pairs[0].installed, Status: "Valid", Subject: "CN=TailAssist", Issuer: "CN=Trusted CA"},
		windowsSignatureInfo{Path: pairs[0].candidate, Status: "Valid", Subject: "CN=TailAssist", Issuer: "CN=Trusted CA"},
	)
	if err := verifyWindowsSignatureBatch(pairs, missingEntry); err == nil {
		t.Fatal("incomplete Authenticode batch output accepted")
	}
}

func TestMacSignatureContinuity(t *testing.T) {
	const id = "dev.itsarvind.tailassist"
	devID := macCodeSignature{team: "ABCDE12345", identifier: id, developerID: true}
	otherDevID := macCodeSignature{team: "ZZZZZ99999", identifier: id, developerID: true}
	appleDev := macCodeSignature{team: "ABCDE12345", identifier: id}
	adHoc := macCodeSignature{identifier: id}
	for _, tc := range []struct {
		name              string
		installed, update macCodeSignature
		wantGatekeeper    bool
		wantErr           string
	}{
		{name: "developer id to same team", installed: devID, update: devID, wantGatekeeper: true},
		{name: "developer id to other team", installed: devID, update: otherDevID, wantErr: "signing team"},
		{name: "developer id to ad-hoc", installed: devID, update: adHoc, wantErr: "signing team"},
		{name: "developer id to apple development", installed: devID, update: appleDev, wantErr: "Developer ID Application"},
		{name: "ad-hoc to ad-hoc", installed: adHoc, update: adHoc},
		{name: "apple development to ad-hoc", installed: appleDev, update: adHoc},
		{name: "ad-hoc to developer id", installed: adHoc, update: devID, wantGatekeeper: true},
		{name: "other bundle identifier", installed: adHoc, update: macCodeSignature{identifier: "dev.example.other"}, wantErr: "bundle identifier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gatekeeper, err := macSignatureContinuity(tc.installed, tc.update)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got err %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || gatekeeper != tc.wantGatekeeper {
				t.Fatalf("got gatekeeper=%v err=%v, want gatekeeper=%v", gatekeeper, err, tc.wantGatekeeper)
			}
		})
	}
}
