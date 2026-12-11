//go:build darwin

package updater

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMacBundlePreservesInstalledNativeAssets(t *testing.T) {
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("requires native clang")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "inert.c")
	if err := os.WriteFile(source, []byte("int main(void){return 0;}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "inert")
	if out, err := exec.Command(clang, source, "-o", binary).CombinedOutput(); err != nil {
		t.Fatalf("compile fixture: %v %s", err, out)
	}
	old, next := filepath.Join(dir, "old.app"), filepath.Join(dir, "next.app")
	for _, root := range []string{old, next} {
		if err := os.MkdirAll(filepath.Join(root, "Contents", "MacOS"), 0755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"TailAssist", "tailassist-agent", "tailassist-desktop", "tailassist-updater"} {
			if err := copyRegular(binary, filepath.Join(root, "Contents", "MacOS", name), 0755); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := validateMacNativeAssets(old, next); err != nil {
		t.Fatalf("older bundle without optional helpers: %v", err)
	}
	for _, name := range []string{"tailassist-hid", "tailassist-display"} {
		if err := copyRegular(binary, filepath.Join(old, "Contents", "MacOS", name), 0755); err != nil {
			t.Fatal(err)
		}
		if err := validateMacNativeAssets(old, next); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("removed %s accepted: %v", name, err)
		}
		if err := copyRegular(binary, filepath.Join(next, "Contents", "MacOS", name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyRegular(binary, filepath.Join(next, "Contents", "MacOS", "tailassist-unlock-service"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := validateMacNativeAssets(old, next); err == nil {
		t.Fatal("incomplete new unlock service accepted")
	}
	if err := copyRegular(binary, filepath.Join(next, "Contents", "MacOS", "tailassist-unlock-client"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := validateMacNativeAssets(old, next); err == nil {
		t.Fatal("unlock service without registration plist accepted")
	}
	plist := filepath.Join(next, "Contents", "Library", "LaunchDaemons", "dev.itsarvind.tailassist.unlock.plist")
	if err := os.MkdirAll(filepath.Dir(plist), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plist, []byte("fixture"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := validateMacNativeAssets(old, next); err != nil {
		t.Fatal(err)
	}
}
