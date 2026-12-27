//go:build darwin

package updater

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMacNativeSuccessorHandshakeAndArguments(t *testing.T) {
	if os.Getenv("TAILCONNECT_TEST_MAC_SIGNATURES") != "1" {
		t.Skip("set TAILCONNECT_TEST_MAC_SIGNATURES=1 for native inert process fixtures")
	}
	for _, mode := range []struct {
		name  string
		shell bool
		main  string
		args  []string
	}{
		{"agent-with-flags", false, "tailassist-agent", []string{"--serve-test", "--addr=127.0.0.1:0"}},
		{"direct-desktop-with-flags", false, "tailassist-desktop", []string{"--serve-test", "--addr=127.0.0.1:0"}},
		{"native-shell", true, "tailassist-desktop", []string{"--engine-argument-must-not-reach-shell"}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			install := t.TempDir()
			binaryDir := filepath.Join(install, "TailConnect.app", "Contents", "MacOS")
			if err := os.MkdirAll(binaryDir, 0755); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(install, "successor.c")
			code := `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
int main(int argc, char **argv) {
 const char *shell=getenv("TAILCONNECT_TEST_EXPECT_SHELL");
 if (shell && strcmp(shell,"1")==0) { if(argc!=1)return 21; }
 else { if(argc!=3 || strcmp(argv[1],"--serve-test") || strcmp(argv[2],"--addr=127.0.0.1:0")) return 22; }
 const char *ready=getenv("TAILCONNECT_UPDATE_READY_PATH"),*nonce=getenv("TAILCONNECT_UPDATE_READY_NONCE");
 if(!ready||!nonce||strlen(nonce)!=64)return 23;
 FILE *file=fopen(ready,"wx");if(!file)return 24;
 if(fputs(nonce,file)<0||fclose(file))return 25;
 usleep(300000);return 0;
}`
			if err := os.WriteFile(source, []byte(code), 0600); err != nil {
				t.Fatal(err)
			}
			binary := filepath.Join(binaryDir, mode.main)
			if mode.shell {
				binary = filepath.Join(binaryDir, "TailAssist")
			}
			runMacFixtureCommand(t, "/usr/bin/clang", "-Os", source, "-o", binary)
			if mode.shell {
				t.Setenv("TAILCONNECT_TEST_EXPECT_SHELL", "1")
			} else {
				t.Setenv("TAILCONNECT_TEST_EXPECT_SHELL", "0")
			}
			transaction, err := os.MkdirTemp(install, ".tailassist-update-")
			if err != nil {
				t.Fatal(err)
			}
			plan := applyPlan{InstallDir: install, Bundle: true, Targets: []string{"TailConnect.app"}, NativeShell: mode.shell, MainName: mode.main, RestartArgs: mode.args, Nonce: strings.Repeat("a", 64)}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := restartAndConfirm(ctx, plan, transaction); err != nil {
				t.Fatalf("native successor did not preserve execution mode/readiness: %v", err)
			}
		})
	}
}

func TestMacNativeFailedSuccessorRestoresBundle(t *testing.T) {
	if os.Getenv("TAILCONNECT_TEST_MAC_SIGNATURES") != "1" {
		t.Skip("set TAILCONNECT_TEST_MAC_SIGNATURES=1 for native inert process fixtures")
	}
	install := t.TempDir()
	transaction, err := os.MkdirTemp(install, ".tailassist-update-")
	if err != nil {
		t.Fatal(err)
	}
	oldBundle, newBundle := filepath.Join(install, "TailAssist.app"), filepath.Join(transaction, "payload", "TailAssist.app")
	for _, bundle := range []string{oldBundle, newBundle} {
		if err := os.MkdirAll(filepath.Join(bundle, "Contents", "MacOS"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(oldBundle, "old-marker"), []byte("existing application bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(install, "failed.c")
	if err := os.WriteFile(source, []byte("int main(void) { return 7; }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runMacFixtureCommand(t, "/usr/bin/clang", "-Os", source, "-o", filepath.Join(newBundle, "Contents", "MacOS", "tailassist-agent"))
	plan := applyPlan{InstallDir: install, Bundle: true, MainName: "tailassist-agent", Targets: []string{"TailAssist.app"}, Nonce: strings.Repeat("b", 64)}
	rollback, err := replaceFiles(plan, transaction, os.Rename)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := restartAndConfirm(ctx, plan, transaction); err == nil || !strings.Contains(err.Error(), "exited before readiness") {
		t.Fatalf("failed native startup was accepted: %v", err)
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(oldBundle, "old-marker")); err != nil || string(b) != "existing application bytes" {
		t.Fatalf("startup failure lost installed bundle: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(oldBundle, "Contents", "MacOS", "tailassist-agent")); !os.IsNotExist(err) {
		t.Fatalf("failed new executable retained: %v", err)
	}
}
