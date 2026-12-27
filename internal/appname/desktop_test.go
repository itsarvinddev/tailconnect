package appname

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDesktopIDFollowsTheInstalledLauncherEntry(t *testing.T) {
	user, system := t.TempDir(), t.TempDir()
	dirs := []string{user, system}
	if got := desktopIDIn(dirs); got != "tailconnect" {
		t.Fatalf("no launcher entry: got %q", got)
	}
	writeEntry(t, system, "tailassist")
	if got := desktopIDIn(dirs); got != "tailassist" {
		t.Fatalf("legacy launcher entry only: got %q", got)
	}
	writeEntry(t, user, "tailconnect")
	if got := desktopIDIn(dirs); got != "tailconnect" {
		t.Fatalf("both launcher entries: got %q", got)
	}
}

func TestDesktopDataDirsFollowTheXDGVariables(t *testing.T) {
	env := map[string]string{"XDG_DATA_HOME": "/data/home", "XDG_DATA_DIRS": "/opt/share::/usr/share"}
	got := desktopDataDirs(func(key string) string { return env[key] }, func() (string, error) { return "/home/u", nil })
	if want := []string{"/data/home", "/opt/share", "/usr/share"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	got = desktopDataDirs(func(string) string { return "" }, func() (string, error) { return "/home/u", nil })
	if want := []string{filepath.Join("/home/u", ".local", "share"), "/usr/local/share", "/usr/share"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("defaults: got %v, want %v", got, want)
	}

	got = desktopDataDirs(func(string) string { return "" }, func() (string, error) { return "", errors.New("no home") })
	if want := []string{"/usr/local/share", "/usr/share"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("without a home folder: got %v, want %v", got, want)
	}
}

func writeEntry(t *testing.T, dataDir, id string) {
	t.Helper()
	dir := filepath.Join(dataDir, "applications")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".desktop"), []byte("[Desktop Entry]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}
