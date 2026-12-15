//go:build darwin

package updater

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMacBundleAtomicExchangeAndRollback(t *testing.T) {
	install := t.TempDir()
	transaction := filepath.Join(install, "transaction")
	for _, dir := range []string{filepath.Join(install, "TailConnect.app"), filepath.Join(transaction, "payload", "TailConnect.app")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	old := []byte("old signature-covered content")
	newBytes := []byte("new signature-covered content")
	_ = os.WriteFile(filepath.Join(install, "TailConnect.app", "binary"), old, 0755)
	_ = os.WriteFile(filepath.Join(transaction, "payload", "TailConnect.app", "binary"), newBytes, 0755)
	rollback, err := replaceFiles(applyPlan{InstallDir: install, Bundle: true, Targets: []string{"TailConnect.app"}}, transaction, os.Rename)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(install, "TailConnect.app", "binary")); string(raw) != string(newBytes) {
		t.Fatal("new bundle bytes changed")
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(install, "TailConnect.app", "binary")); string(raw) != string(old) {
		t.Fatal("old bundle bytes not restored")
	}
}
