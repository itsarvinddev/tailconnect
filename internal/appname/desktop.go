package appname

import (
	"os"
	"path/filepath"
	"strings"
)

func DesktopID() string {
	return desktopIDIn(desktopDataDirs(os.Getenv, os.UserHomeDir))
}

func desktopIDIn(dataDirs []string) string {
	for _, id := range []string{Current, Legacy} {
		for _, dir := range dataDirs {
			if isFile(filepath.Join(dir, "applications", id+".desktop")) {
				return id
			}
		}
	}
	return Current
}

func desktopDataDirs(getenv func(string) string, homeDir func() (string, error)) []string {
	var dirs []string
	if home := getenv("XDG_DATA_HOME"); home != "" {
		dirs = append(dirs, home)
	} else if home, err := homeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "share"))
	}
	system := getenv("XDG_DATA_DIRS")
	if system == "" {
		system = "/usr/local/share:/usr/share"
	}
	for _, dir := range strings.Split(system, ":") {
		if dir != "" {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}
