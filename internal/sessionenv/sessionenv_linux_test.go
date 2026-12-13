//go:build linux

package sessionenv

import (
	"reflect"
	"sort"
	"testing"
)

type fakeHost struct {
	env     map[string]string
	manager map[string]string
	paths   map[string]bool
	sockets map[string][]string
	asked   bool
}

func (f *fakeHost) host() host {
	return host{
		getenv: func(key string) string { return f.env[key] },
		setenv: func(key, value string) error {
			f.env[key] = value
			return nil
		},
		managerEnv: func(string) map[string]string {
			f.asked = true
			return f.manager
		},
		exists:  func(path string) bool { return f.paths[path] },
		listDir: func(dir string) []string { return f.sockets[dir] },
		uid:     1000,
	}
}

func sorted(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func TestRepairAdoptsSessionWhenStartedWithoutOne(t *testing.T) {
	f := &fakeHost{
		env: map[string]string{"XDG_RUNTIME_DIR": "/run/user/1000"},
		manager: map[string]string{
			"WAYLAND_DISPLAY":     "wayland-0",
			"DISPLAY":             ":0",
			"XDG_CURRENT_DESKTOP": "ubuntu:GNOME",
		},
		paths: map[string]bool{
			"/run/user/1000/wayland-0": true,
			"/tmp/.X11-unix/X0":        true,
			"/run/user/1000/bus":       true,
		},
	}
	got := sorted(repair(f.host()))
	want := []string{"DBUS_SESSION_BUS_ADDRESS", "DISPLAY", "WAYLAND_DISPLAY", "XDG_CURRENT_DESKTOP", "XDG_SESSION_TYPE"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("set %v, want %v", got, want)
	}
	if f.env["WAYLAND_DISPLAY"] != "wayland-0" || f.env["XDG_SESSION_TYPE"] != "wayland" {
		t.Fatalf("session not adopted: %v", f.env)
	}
	if f.env["DBUS_SESSION_BUS_ADDRESS"] != "unix:path=/run/user/1000/bus" {
		t.Fatalf("bus address = %q", f.env["DBUS_SESSION_BUS_ADDRESS"])
	}
}

func TestRepairLeavesAKnownDisplayAlone(t *testing.T) {
	for _, key := range []string{"WAYLAND_DISPLAY", "DISPLAY"} {
		f := &fakeHost{
			env:     map[string]string{key: "set"},
			manager: map[string]string{"WAYLAND_DISPLAY": "wayland-9", "XDG_CURRENT_DESKTOP": "GNOME"},
			paths:   map[string]bool{"/run/user/1000/wayland-9": true},
		}
		if got := repair(f.host()); got != nil {
			t.Fatalf("%s set: repair changed %v", key, got)
		}
		if f.asked {
			t.Fatalf("%s set: the session manager was asked", key)
		}
	}
}

func TestRepairFindsTheSocketWithoutASessionManager(t *testing.T) {
	f := &fakeHost{
		env:     map[string]string{},
		paths:   map[string]bool{"/run/user/1000": true},
		sockets: map[string][]string{"/run/user/1000": {"bus", "wayland-1", "wayland-0", "wayland-0.lock", "pipewire-0"}},
	}
	got := sorted(repair(f.host()))
	want := []string{"WAYLAND_DISPLAY", "XDG_RUNTIME_DIR", "XDG_SESSION_TYPE"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("set %v, want %v", got, want)
	}
	if f.env["WAYLAND_DISPLAY"] != "wayland-0" || f.env["XDG_RUNTIME_DIR"] != "/run/user/1000" {
		t.Fatalf("env = %v", f.env)
	}
}

func TestRepairIgnoresAnEndedSession(t *testing.T) {
	f := &fakeHost{
		env: map[string]string{"XDG_RUNTIME_DIR": "/run/user/1000"},
		manager: map[string]string{
			"WAYLAND_DISPLAY":     "wayland-0",
			"DISPLAY":             ":0",
			"XDG_CURRENT_DESKTOP": "ubuntu:GNOME",
		},
		paths: map[string]bool{},
	}
	if got := repair(f.host()); got != nil {
		t.Fatalf("headless machine: repair set %v", got)
	}
	if len(f.env) != 1 {
		t.Fatalf("env changed: %v", f.env)
	}
}

func TestRepairAdoptsAnX11Session(t *testing.T) {
	f := &fakeHost{
		env:     map[string]string{"XDG_RUNTIME_DIR": "/run/user/1000"},
		manager: map[string]string{"DISPLAY": ":1", "XAUTHORITY": "/run/user/1000/xauth"},
		paths:   map[string]bool{"/tmp/.X11-unix/X1": true},
	}
	got := sorted(repair(f.host()))
	want := []string{"DISPLAY", "XAUTHORITY", "XDG_SESSION_TYPE"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("set %v, want %v", got, want)
	}
	if f.env["XDG_SESSION_TYPE"] != "x11" {
		t.Fatalf("session type = %q", f.env["XDG_SESSION_TYPE"])
	}
}

func TestRepairRejectsUnusableValues(t *testing.T) {
	f := &fakeHost{
		env: map[string]string{"XDG_RUNTIME_DIR": "/run/user/1000"},
		manager: map[string]string{
			"WAYLAND_DISPLAY":     "wayland-0",
			"XDG_CURRENT_DESKTOP": "GNOME\nINJECTED=1",
		},
		paths: map[string]bool{"/run/user/1000/wayland-0": true},
	}
	repair(f.host())
	if _, ok := f.env["XDG_CURRENT_DESKTOP"]; ok {
		t.Fatal("a value with a line break was adopted")
	}
}

func TestParseEnvironmentKeepsOnlyPlainSessionKeys(t *testing.T) {
	got := parseEnvironment("HOME=/home/someone\nWAYLAND_DISPLAY=wayland-0\nXDG_CURRENT_DESKTOP=ubuntu:GNOME\nDISPLAY=$':0'\nnot a line\n")
	want := map[string]string{"WAYLAND_DISPLAY": "wayland-0", "XDG_CURRENT_DESKTOP": "ubuntu:GNOME"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parsed %v, want %v", got, want)
	}
}

func TestIsWaylandSocketName(t *testing.T) {
	for name, want := range map[string]bool{
		"wayland-0": true, "wayland-12": true, "wayland-0.lock": false, "wayland-": false, "bus": false,
	} {
		if got := IsWaylandSocketName(name); got != want {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
}
