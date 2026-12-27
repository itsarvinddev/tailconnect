package config

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestDataDirInPrefersTheNewFolderAndKeepsAnExistingLegacyOne(t *testing.T) {
	base := t.TempDir()
	if got, want := DataDirIn(base), filepath.Join(base, "tailconnect"); got != want {
		t.Fatalf("fresh profile: got %q, want %q", got, want)
	}
	mkdir(t, filepath.Join(base, "tailassist"))
	if got, want := DataDirIn(base), filepath.Join(base, "tailassist"); got != want {
		t.Fatalf("legacy profile only: got %q, want %q", got, want)
	}
	mkdir(t, filepath.Join(base, "tailconnect"))
	if got, want := DataDirIn(base), filepath.Join(base, "tailconnect"); got != want {
		t.Fatalf("two empty folders: got %q, want %q", got, want)
	}
	writeFile(t, filepath.Join(base, "tailassist", "tailassist.sqlite"), "db")
	if got, want := DataDirIn(base), filepath.Join(base, "tailassist"); got != want {
		t.Fatalf("saved profile beside an empty new folder: got %q, want %q", got, want)
	}
	writeFile(t, filepath.Join(base, "tailconnect", "tailconnect.sqlite"), "db")
	if got, want := DataDirIn(base), filepath.Join(base, "tailconnect"); got != want {
		t.Fatalf("two saved profiles: got %q, want %q", got, want)
	}
}

func TestAdoptDataDirMovesALegacyProfile(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "tailassist")
	mkdir(t, filepath.Join(legacy, "tsnet"))
	writeFile(t, filepath.Join(legacy, "tailassist.sqlite"), "db")
	cfg := Config{DataDir: legacy, Addr: unusedAddr(t)}
	if err := cfg.adoptDataDirIn(base); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(base, "tailconnect")
	if cfg.DataDir != current {
		t.Fatalf("DataDir = %q, want %q", cfg.DataDir, current)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy folder still exists: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(current, "tailassist.sqlite")); err != nil || string(raw) != "db" {
		t.Fatalf("database after the move: %q %v", raw, err)
	}
	if got, want := cfg.DatabasePath(), filepath.Join(current, "tailassist.sqlite"); got != want {
		t.Fatalf("DatabasePath = %q, want the existing file %q", got, want)
	}
}

func TestAdoptDataDirLeavesAProfileThatAnotherCopyIsServing(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "tailassist")
	mkdir(t, legacy)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	cfg := Config{DataDir: legacy, Addr: listener.Addr().String()}
	if err := cfg.adoptDataDirIn(base); err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != legacy {
		t.Fatalf("DataDir changed to %q while the profile was in use", cfg.DataDir)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("legacy folder was moved while in use: %v", err)
	}
}

func TestAdoptDataDirLeavesOtherFoldersAlone(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "tailassist")
	mkdir(t, legacy)

	custom := Config{DataDir: filepath.Join(base, "elsewhere"), Addr: unusedAddr(t)}
	if err := custom.adoptDataDirIn(base); err != nil {
		t.Fatal(err)
	}
	if custom.DataDir != filepath.Join(base, "elsewhere") {
		t.Fatalf("a custom folder was replaced by %q", custom.DataDir)
	}

	mkdir(t, filepath.Join(base, "tailconnect"))
	both := Config{DataDir: legacy, Addr: unusedAddr(t)}
	if err := both.adoptDataDirIn(base); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("legacy folder was touched although the new one exists: %v", err)
	}
}

func TestDatabasePathUsesTheNewNameForAFreshProfile(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{DataDir: dir}
	if got, want := cfg.DatabasePath(), filepath.Join(dir, "tailconnect.sqlite"); got != want {
		t.Fatalf("DatabasePath = %q, want %q", got, want)
	}
}

func TestHostnameUsesTheNewNameEvenForAProfileThatAlreadyJoinedATailnet(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TAILCONNECT_DATA_DIR", dir)
	t.Setenv("TAILCONNECT_HOSTNAME", "")
	t.Setenv("TAILASSIST_HOSTNAME", "")

	mkdir(t, filepath.Join(dir, "tsnet"))
	writeFile(t, filepath.Join(dir, "tsnet", "tailscaled.state"), "{}")
	cfg, err := LoadFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hostname != "tailconnect" {
		t.Fatalf("joined profile hostname = %q, want tailconnect", cfg.Hostname)
	}

	t.Setenv("TAILCONNECT_HOSTNAME", "workstation")
	cfg, err = LoadFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hostname != "workstation" {
		t.Fatalf("explicit hostname = %q, want workstation", cfg.Hostname)
	}
}

func TestAdoptDataDirRenamesACleanlyClosedLegacyDatabase(t *testing.T) {
	t.Setenv("TAILCONNECT_UPDATE_READY_PATH", "")
	dir := t.TempDir()
	t.Setenv("TAILCONNECT_DATA_DIR", dir)
	writeFile(t, filepath.Join(dir, "tailassist.sqlite"), "db")
	writeFile(t, filepath.Join(dir, "tailassist.sqlite-shm"), "index")
	cfg := Config{DataDir: dir, Addr: unusedAddr(t)}
	if err := cfg.AdoptDataDir(); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "tailconnect.sqlite")); err != nil || string(raw) != "db" {
		t.Fatalf("database after the rename = %q, %v", raw, err)
	}
	for _, gone := range []string{"tailassist.sqlite", "tailassist.sqlite-shm"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s is still there: %v", gone, err)
		}
	}
	if got, want := cfg.DatabasePath(), filepath.Join(dir, "tailconnect.sqlite"); got != want {
		t.Fatalf("DatabasePath = %q, want %q", got, want)
	}
}

func TestAdoptDataDirKeepsALegacyDatabaseWithUnsavedChanges(t *testing.T) {
	t.Setenv("TAILCONNECT_UPDATE_READY_PATH", "")
	for _, pending := range []string{"-wal", "-journal"} {
		dir := t.TempDir()
		t.Setenv("TAILCONNECT_DATA_DIR", dir)
		writeFile(t, filepath.Join(dir, "tailassist.sqlite"), "db")
		writeFile(t, filepath.Join(dir, "tailassist.sqlite"+pending), "changes")
		cfg := Config{DataDir: dir, Addr: unusedAddr(t)}
		if err := cfg.AdoptDataDir(); err != nil {
			t.Fatal(err)
		}
		if got, want := cfg.DatabasePath(), filepath.Join(dir, "tailassist.sqlite"); got != want {
			t.Fatalf("with %s pending DatabasePath = %q, want %q", pending, got, want)
		}
		if _, err := os.Stat(filepath.Join(dir, "tailassist.sqlite"+pending)); err != nil {
			t.Fatalf("%s was removed: %v", pending, err)
		}
	}
}

func TestAdoptDataDirKeepsADatabaseThatAnotherCopyIsServing(t *testing.T) {
	t.Setenv("TAILCONNECT_UPDATE_READY_PATH", "")
	dir := t.TempDir()
	t.Setenv("TAILCONNECT_DATA_DIR", dir)
	writeFile(t, filepath.Join(dir, "tailassist.sqlite"), "db")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	cfg := Config{DataDir: dir, Addr: listener.Addr().String()}
	if err := cfg.AdoptDataDir(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tailassist.sqlite")); err != nil {
		t.Fatalf("the database in use was renamed: %v", err)
	}
}

func unusedAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	return addr
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAdoptDataDirWaitsUntilAnUpdateIsConfirmed(t *testing.T) {
	t.Setenv("TAILCONNECT_DATA_DIR", "")
	t.Setenv("TAILCONNECT_UPDATE_READY_PATH", "")
	if startedByUpdater() {
		t.Fatal("a normal start was treated as an update start")
	}
	t.Setenv("TAILCONNECT_UPDATE_READY_PATH", filepath.Join(t.TempDir(), "ready"))
	if !startedByUpdater() {
		t.Fatal("a start made by the updater was not recognised")
	}
	base := t.TempDir()
	legacy := filepath.Join(base, "tailassist")
	mkdir(t, legacy)
	cfg := Config{DataDir: legacy, Addr: unusedAddr(t)}
	if err := cfg.AdoptDataDir(); err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != legacy {
		t.Fatalf("the settings folder changed to %q before the update was confirmed", cfg.DataDir)
	}
}
