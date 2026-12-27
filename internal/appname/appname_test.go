package appname

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRenamedAndOriginalMapProgramFileNames(t *testing.T) {
	pairs := map[string]string{
		"tailassist-desktop":              "tailconnect-desktop",
		"tailassist-agent.exe":            "tailconnect-agent.exe",
		"tailassist-desktop.exe.manifest": "tailconnect-desktop.exe.manifest",
		"tailassist.ico":                  "tailconnect.ico",
		"TailAssist":                      "TailConnect",
		"Install-TailAssist.ps1":          "Install-TailConnect.ps1",
		"ffmpeg.exe":                      "ffmpeg.exe",
		"install.sh":                      "install.sh",
	}
	for legacy, current := range pairs {
		if got := Renamed(legacy); got != current {
			t.Errorf("Renamed(%q) = %q, want %q", legacy, got, current)
		}
		if got := Renamed(current); got != current {
			t.Errorf("Renamed(%q) = %q, want it unchanged", current, got)
		}
		if got := Original(current); got != legacy {
			t.Errorf("Original(%q) = %q, want %q", current, got, legacy)
		}
		if !Same(legacy, current) {
			t.Errorf("Same(%q, %q) = false", legacy, current)
		}
		if IsLegacy(current) {
			t.Errorf("IsLegacy(%q) = true", current)
		}
	}
	if !IsLegacy("tailassist-updater") {
		t.Error("IsLegacy(tailassist-updater) = false")
	}
	if Same("tailassist-agent", "tailconnect-desktop") {
		t.Error("Same matched two different programs")
	}
}

func TestInstalledPrefersTheCurrentNameAndFallsBackToTheLegacyOne(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"tailassist-updater", "tailconnect-updater"} {
		if got := Installed(dir, name); got != name {
			t.Fatalf("with neither file present Installed(%q) = %q", name, got)
		}
	}
	writeFile(t, filepath.Join(dir, "tailassist-updater"))
	if got := Installed(dir, "tailconnect-updater"); got != "tailassist-updater" {
		t.Fatalf("with only the legacy file present got %q", got)
	}
	writeFile(t, filepath.Join(dir, "tailconnect-updater"))
	if got := Installed(dir, "tailassist-updater"); got != "tailconnect-updater" {
		t.Fatalf("with both files present got %q", got)
	}
	if got := InstalledPath(dir, "tailassist-updater"); got != filepath.Join(dir, "tailconnect-updater") {
		t.Fatalf("InstalledPath = %q", got)
	}
}

func TestInstalledIgnoresADirectoryWithTheProgramName(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "tailconnect-agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "tailassist-agent"))
	if got := Installed(dir, "tailconnect-agent"); got != "tailassist-agent" {
		t.Fatalf("got %q", got)
	}
}

func TestAdoptEnvCopiesNewVariablesToTheirLegacyNames(t *testing.T) {
	t.Setenv("TAILCONNECT_ADOPT_TEST_ONLY_NEW", "from-new")
	t.Setenv("TAILCONNECT_ADOPT_TEST_BOTH", "from-new")
	t.Setenv("TAILASSIST_ADOPT_TEST_BOTH", "from-legacy")
	t.Setenv("TAILCONNECT_ADOPT_TEST_EMPTY_LEGACY", "from-new")
	t.Setenv("TAILASSIST_ADOPT_TEST_EMPTY_LEGACY", "")
	t.Cleanup(func() { _ = os.Unsetenv("TAILASSIST_ADOPT_TEST_ONLY_NEW") })

	AdoptEnv()

	if got := os.Getenv("TAILASSIST_ADOPT_TEST_ONLY_NEW"); got != "from-new" {
		t.Errorf("new-only variable was not copied: %q", got)
	}
	if got := os.Getenv("TAILASSIST_ADOPT_TEST_BOTH"); got != "from-legacy" {
		t.Errorf("an explicit legacy value was overwritten: %q", got)
	}
	if got, set := os.LookupEnv("TAILASSIST_ADOPT_TEST_EMPTY_LEGACY"); !set || got != "" {
		t.Errorf("an explicitly empty legacy value was overwritten: %q", got)
	}
}

func TestEnvKeyFoldsBothSpellingsToOne(t *testing.T) {
	cases := map[string]string{
		"TAILCONNECT_UPDATE_READY_PATH": "TAILASSIST_UPDATE_READY_PATH",
		"tailconnect_update_ready_path": "TAILASSIST_UPDATE_READY_PATH",
		"TAILASSIST_UPDATE_READY_PATH":  "TAILASSIST_UPDATE_READY_PATH",
		"Path":                          "PATH",
	}
	for key, want := range cases {
		if got := EnvKey(key); got != want {
			t.Errorf("EnvKey(%q) = %q, want %q", key, got, want)
		}
	}
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
}
