//go:build linux

package sessionenv

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// sessionKeys are the variables TailConnect reads to pick a Linux backend.
// The two display variables come first: nothing is adopted without one.
var sessionKeys = []string{
	"WAYLAND_DISPLAY",
	"DISPLAY",
	"XAUTHORITY",
	"XDG_SESSION_TYPE",
	"XDG_CURRENT_DESKTOP",
	"XDG_SESSION_DESKTOP",
	"DESKTOP_SESSION",
	"DBUS_SESSION_BUS_ADDRESS",
	"HYPRLAND_INSTANCE_SIGNATURE",
	"SWAYSOCK",
}

const maxValueLen = 1024

// host is what the repair needs from the machine, so tests can replace it.
type host struct {
	getenv     func(string) string
	setenv     func(string, string) error
	managerEnv func(runtimeDir string) map[string]string
	exists     func(path string) bool
	listDir    func(dir string) []string
	uid        int
}

func repairPlatform() []string {
	return repair(host{
		getenv:     os.Getenv,
		setenv:     os.Setenv,
		managerEnv: systemdUserEnvironment,
		exists: func(path string) bool {
			_, err := os.Stat(path)
			return err == nil
		},
		listDir: func(dir string) []string {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return nil
			}
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				if e.Type()&os.ModeSocket != 0 {
					names = append(names, e.Name())
				}
			}
			return names
		},
		uid: os.Getuid(),
	})
}

func repair(h host) []string {
	get := func(key string) string { return strings.TrimSpace(h.getenv(key)) }
	if get("WAYLAND_DISPLAY") != "" || get("DISPLAY") != "" {
		return nil
	}

	runtimeDir := get("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		candidate := "/run/user/" + strconv.Itoa(h.uid)
		if h.exists(candidate) {
			runtimeDir = candidate
		}
	}

	found := map[string]string{}
	if h.managerEnv != nil {
		for key, value := range h.managerEnv(runtimeDir) {
			if usable(value) {
				found[key] = value
			}
		}
	}

	// A session manager can keep a display name after that session ended.
	// Only a display whose socket still exists is adopted.
	if name := found["WAYLAND_DISPLAY"]; name != "" && !h.exists(waylandSocketPath(runtimeDir, name)) {
		delete(found, "WAYLAND_DISPLAY")
	}
	if name := found["DISPLAY"]; name != "" {
		if socket, ok := x11SocketPath(name); ok && !h.exists(socket) {
			delete(found, "DISPLAY")
		}
	}
	if found["WAYLAND_DISPLAY"] == "" && runtimeDir != "" {
		if name := firstWaylandSocket(h.listDir(runtimeDir)); name != "" {
			found["WAYLAND_DISPLAY"] = name
		}
	}
	if found["WAYLAND_DISPLAY"] == "" && found["DISPLAY"] == "" {
		return nil
	}

	if found["WAYLAND_DISPLAY"] != "" {
		found["XDG_SESSION_TYPE"] = "wayland"
	} else if found["XDG_SESSION_TYPE"] == "" {
		found["XDG_SESSION_TYPE"] = "x11"
	}
	if found["DBUS_SESSION_BUS_ADDRESS"] == "" && runtimeDir != "" && h.exists(filepath.Join(runtimeDir, "bus")) {
		found["DBUS_SESSION_BUS_ADDRESS"] = "unix:path=" + filepath.Join(runtimeDir, "bus")
	}
	if get("XDG_RUNTIME_DIR") == "" && runtimeDir != "" {
		found["XDG_RUNTIME_DIR"] = runtimeDir
	}

	var set []string
	for _, key := range append([]string{"XDG_RUNTIME_DIR"}, sessionKeys...) {
		value := found[key]
		if value == "" || get(key) != "" {
			continue
		}
		if err := h.setenv(key, value); err == nil {
			set = append(set, key)
		}
	}
	return set
}

func usable(value string) bool {
	if value == "" || len(value) > maxValueLen {
		return false
	}
	return !strings.ContainsAny(value, "\x00\r\n")
}

func waylandSocketPath(runtimeDir, name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(runtimeDir, name)
}

// x11SocketPath maps a local display such as ":0" or ":1.0" to its socket.
// Remote displays have no local socket to check.
func x11SocketPath(display string) (string, bool) {
	if !strings.HasPrefix(display, ":") {
		return "", false
	}
	number := strings.TrimPrefix(display, ":")
	if dot := strings.IndexByte(number, '.'); dot >= 0 {
		number = number[:dot]
	}
	if _, err := strconv.Atoi(number); err != nil {
		return "", false
	}
	return "/tmp/.X11-unix/X" + number, true
}

func firstWaylandSocket(names []string) string {
	var sockets []string
	for _, name := range names {
		if IsWaylandSocketName(name) {
			sockets = append(sockets, name)
		}
	}
	sort.Strings(sockets)
	if len(sockets) == 0 {
		return ""
	}
	return sockets[0]
}

// IsWaylandSocketName reports whether a runtime-directory entry is named like
// a compositor socket ("wayland-0"), not its lock file.
func IsWaylandSocketName(name string) bool {
	number, ok := strings.CutPrefix(name, "wayland-")
	if !ok || number == "" {
		return false
	}
	_, err := strconv.Atoi(number)
	return err == nil
}

// systemdUserEnvironment reads the user manager's environment, which a
// desktop session fills in at login. It returns nil when there is none.
func systemdUserEnvironment(runtimeDir string) map[string]string {
	systemctl, err := exec.LookPath("systemctl")
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, systemctl, "--user", "show-environment")
	cmd.Env = os.Environ()
	if strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")) == "" && runtimeDir != "" {
		cmd.Env = append(cmd.Env, "XDG_RUNTIME_DIR="+runtimeDir)
	}
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return parseEnvironment(string(out))
}

// parseEnvironment keeps the plain KEY=value lines for the keys TailConnect
// uses. Values the manager printed in shell-quoted form are skipped.
func parseEnvironment(out string) map[string]string {
	wanted := make(map[string]bool, len(sessionKeys))
	for _, key := range sessionKeys {
		wanted[key] = true
	}
	env := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(strings.TrimRight(line, "\r"), "=")
		if !ok || !wanted[key] {
			continue
		}
		if strings.HasPrefix(value, "$'") || strings.HasPrefix(value, "\"") || strings.HasPrefix(value, "'") {
			continue
		}
		env[key] = value
	}
	return env
}
