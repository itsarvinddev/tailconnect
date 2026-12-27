package appname

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	Current = "tailconnect"
	Legacy  = "tailassist"

	envPrefix       = "TAILCONNECT_"
	legacyEnvPrefix = "TAILASSIST_"
)

var (
	toCurrent = strings.NewReplacer("tailassist", "tailconnect", "TailAssist", "TailConnect")
	toLegacy  = strings.NewReplacer("tailconnect", "tailassist", "TailConnect", "TailAssist")
)

func Renamed(name string) string {
	return toCurrent.Replace(name)
}

func Original(name string) string {
	return toLegacy.Replace(name)
}

var runsUnderLegacyName = sync.OnceValue(func() bool {
	executable, err := os.Executable()
	return err == nil && IsLegacy(filepath.Base(executable))
})

func Local(name string) string {
	if runsUnderLegacyName() {
		return Original(name)
	}
	return Renamed(name)
}

func IsLegacy(name string) bool {
	return Renamed(name) != name
}

func Same(a, b string) bool {
	return Renamed(a) == Renamed(b)
}

func Installed(dir, name string) string {
	current := Renamed(name)
	if isFile(filepath.Join(dir, current)) {
		return current
	}
	if legacy := Original(name); isFile(filepath.Join(dir, legacy)) {
		return legacy
	}
	return name
}

func InstalledPath(dir, name string) string {
	return filepath.Join(dir, Installed(dir, name))
}

func AdoptEnv() {
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(strings.ToUpper(key), envPrefix) {
			continue
		}
		legacy := legacyEnvPrefix + strings.ToUpper(key)[len(envPrefix):]
		if _, set := os.LookupEnv(legacy); !set {
			_ = os.Setenv(legacy, value)
		}
	}
}

func EnvKey(key string) string {
	upper := strings.ToUpper(key)
	if strings.HasPrefix(upper, envPrefix) {
		return legacyEnvPrefix + upper[len(envPrefix):]
	}
	return upper
}

func isFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}
