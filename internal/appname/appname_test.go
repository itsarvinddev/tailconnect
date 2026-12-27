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

func TestAdoptEnvCopiesLegacyVariablesToTheirNewNames(t *testing.T) {
	t.Setenv("TAILASSIST_ADOPT_TEST_ONLY_OLD", "from-legacy")
	t.Setenv("TAILASSIST_ADOPT_TEST_BOTH", "from-legacy")
	t.Setenv("TAILCONNECT_ADOPT_TEST_BOTH", "from-new")
	t.Setenv("TAILASSIST_ADOPT_TEST_EMPTY_NEW", "from-legacy")
	t.Setenv("TAILCONNECT_ADOPT_TEST_EMPTY_NEW", "")
	t.Cleanup(func() { _ = os.Unsetenv("TAILCONNECT_ADOPT_TEST_ONLY_OLD") })

	AdoptEnv()

	if got := os.Getenv("TAILCONNECT_ADOPT_TEST_ONLY_OLD"); got != "from-legacy" {
		t.Errorf("legacy-only variable was not copied: %q", got)
	}
	if got := os.Getenv("TAILCONNECT_ADOPT_TEST_BOTH"); got != "from-new" {
		t.Errorf("an explicit new value was overwritten: %q", got)
	}
	if got, set := os.LookupEnv("TAILCONNECT_ADOPT_TEST_EMPTY_NEW"); !set || got != "" {
		t.Errorf("an explicitly empty new value was overwritten: %q", got)
	}
}

func TestEnvKeyFoldsBothSpellingsToOne(t *testing.T) {
	cases := map[string]string{
		"TAILASSIST_UPDATE_READY_PATH":  "TAILCONNECT_UPDATE_READY_PATH",
		"tailassist_update_ready_path":  "TAILCONNECT_UPDATE_READY_PATH",
		"TAILCONNECT_UPDATE_READY_PATH": "TAILCONNECT_UPDATE_READY_PATH",
		"Path":                          "PATH",
	}
	for key, want := range cases {
		if got := EnvKey(key); got != want {
			t.Errorf("EnvKey(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestEnvBothNamesAVariableInBothSpellings(t *testing.T) {
	got := EnvBoth("UPDATE_READY_PATH", "/x/ready")
	want := []string{"TAILCONNECT_UPDATE_READY_PATH=/x/ready", "TAILASSIST_UPDATE_READY_PATH=/x/ready"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("EnvBoth = %v, want %v", got, want)
	}
	t.Setenv("TAILCONNECT_ADOPT_TEST_UNSET", "a")
	t.Setenv("TAILASSIST_ADOPT_TEST_UNSET", "b")
	UnsetEnvBoth("ADOPT_TEST_UNSET")
	if _, set := os.LookupEnv("TAILCONNECT_ADOPT_TEST_UNSET"); set {
		t.Error("the new spelling is still set")
	}
	if _, set := os.LookupEnv("TAILASSIST_ADOPT_TEST_UNSET"); set {
		t.Error("the legacy spelling is still set")
	}
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
}
