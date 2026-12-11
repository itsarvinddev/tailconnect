package updater

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestWindowsPortableUpdatesServiceAndInstallerPayloadAsOneUnit(t *testing.T) {
	install := t.TempDir()
	transaction := filepath.Join(install, "transaction")
	payload := filepath.Join(transaction, "payload")
	if err := os.MkdirAll(payload, 0700); err != nil {
		t.Fatal(err)
	}
	wanted := []string{"tailassist-desktop.exe", "tailassist-agent.exe", "tailassist-updater.exe", "tailassist-windows-service.exe", "tailassist-win-capture.exe", "tailassist-desktop.exe.manifest", "ffmpeg.exe", "Install-RemoteUnlock.ps1", "Install-VirtualDisplay.ps1", "Install-TailAssist.ps1", "tailassist.ico", "LICENSE", "README.md"}
	candidate := map[string][]byte{}
	for _, name := range wanted {
		data := []byte("new portable bytes: " + name)
		if strings.HasSuffix(name, ".ps1") {
			var err error
			data, err = os.ReadFile(filepath.Join("..", "..", "apps", "desktop", "build", "windows", name))
			if err != nil {
				t.Fatal(err)
			}
		}
		candidate[name] = data
		if err := os.WriteFile(filepath.Join(payload, name), data, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(install, name), []byte("previous version: "+name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	plan := applyPlan{InstallDir: install, Targets: portableTargets("windows")}
	rollback, err := replaceFiles(plan, transaction, os.Rename)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range wanted {
		data, err := os.ReadFile(filepath.Join(install, name))
		if err != nil || string(data) != string(candidate[name]) {
			t.Fatalf("portable payload left stale %s: %v", name, err)
		}
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	for _, name := range wanted {
		data, err := os.ReadFile(filepath.Join(install, name))
		if err != nil || string(data) != "previous version: "+name {
			t.Fatalf("portable rollback lost %s: %v", name, err)
		}
	}
}

// Release smoke tests can opt into checking the real portable artifact. This
// shares preflight and transactional code with production without executing PE
// binaries, scripts, an installer, or a protected system service.
func TestWindowsPackagedPortableUpdateAndRollback(t *testing.T) {
	archive := os.Getenv("TAILASSIST_TEST_WINDOWS_PACKAGE")
	if archive == "" {
		t.Skip("set TAILASSIST_TEST_WINDOWS_PACKAGE to a packaged Windows zip")
	}
	if runtime.GOOS == "windows" {
		t.Skip("artifact smoke test runs on a build host; native Authenticode checks require an installed app")
	}
	install := t.TempDir()
	transaction := filepath.Join(install, "transaction")
	if err := os.Mkdir(transaction, 0700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	payload := filepath.Join(transaction, "payload")
	if err := extractArchive(context.Background(), file, filepath.Base(archive), payload); err != nil {
		t.Fatal(err)
	}
	plan := applyPlan{InstallDir: install, Platform: "windows", Architecture: "amd64", MainName: "tailassist-agent.exe"}
	if err := preparePlan(context.Background(), payload, &plan); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tailassist-windows-service.exe", "Install-RemoteUnlock.ps1", "Install-VirtualDisplay.ps1"} {
		found := false
		for _, target := range plan.Targets {
			if target == name {
				found = true
			}
		}
		if !found {
			t.Fatalf("packaged Windows update omitted %s", name)
		}
	}
	expected := map[string]string{}
	for _, target := range plan.Targets {
		hash, err := fileDigest(filepath.Join(payload, target))
		if err != nil {
			t.Fatal(err)
		}
		expected[target] = hash
		if err := os.WriteFile(filepath.Join(install, target), []byte("previous portable build"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	rollback, err := replaceFiles(plan, transaction, os.Rename)
	if err != nil {
		t.Fatal(err)
	}
	for target, hash := range expected {
		actual, err := fileDigest(filepath.Join(install, target))
		if err != nil || actual != hash {
			t.Fatalf("packaged payload changed or omitted %s: %v", target, err)
		}
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	for target := range expected {
		raw, err := os.ReadFile(filepath.Join(install, target))
		if err != nil || string(raw) != "previous portable build" {
			t.Fatalf("packaged rollback lost %s: %v", target, err)
		}
	}
}
