package linuxdistro

import (
	"os"
	"strings"
	"sync"
)

type Family string

const (
	Unknown Family = ""
	Arch    Family = "arch"
	Debian  Family = "debian"
	Fedora  Family = "fedora"
	SUSE    Family = "suse"
)

type Component int

const (
	PythonGStreamer Component = iota
	PipeWireSource
	BasePlugins
	VideoEncoder
	FFmpeg
	OpusAudio
)

var packages = map[Family]map[Component][]string{
	Arch: {
		PythonGStreamer: {"python-gobject", "gstreamer"},
		PipeWireSource:  {"gst-plugin-pipewire"},
		BasePlugins:     {"gst-plugins-base"},
		VideoEncoder:    {"gst-plugins-good"},
		FFmpeg:          {"ffmpeg"},
		OpusAudio:       {"gst-plugins-base", "gst-plugins-good"},
	},
	Debian: {
		PythonGStreamer: {"python3-gi", "gir1.2-gstreamer-1.0"},
		PipeWireSource:  {"gstreamer1.0-pipewire"},
		BasePlugins:     {"gstreamer1.0-plugins-base", "gir1.2-gst-plugins-base-1.0"},
		VideoEncoder:    {"gstreamer1.0-plugins-good"},
		FFmpeg:          {"ffmpeg"},
		OpusAudio:       {"gstreamer1.0-plugins-base", "gstreamer1.0-plugins-good"},
	},
	Fedora: {
		PythonGStreamer: {"python3-gobject", "gstreamer1"},
		PipeWireSource:  {"pipewire-gstreamer"},
		BasePlugins:     {"gstreamer1-plugins-base"},
		VideoEncoder:    {"gstreamer1-plugins-good"},
		FFmpeg:          {"ffmpeg-free"},
		OpusAudio:       {"gstreamer1-plugins-base", "gstreamer1-plugins-good"},
	},
	SUSE: {
		PythonGStreamer: {"python3-gobject", "typelib-1_0-Gst-1_0"},
		PipeWireSource:  {"gstreamer-plugin-pipewire"},
		BasePlugins:     {"gstreamer-plugins-base", "typelib-1_0-GstVideo-1_0"},
		VideoEncoder:    {"gstreamer-plugins-good"},
		FFmpeg:          {"ffmpeg"},
		OpusAudio:       {"gstreamer-plugins-base", "gstreamer-plugins-good"},
	},
}

var installCommands = map[Family]string{
	Arch:   "sudo pacman -S --needed",
	Debian: "sudo apt install",
	Fedora: "sudo dnf install",
	SUSE:   "sudo zypper install",
}

var genericNames = map[Component]string{
	PythonGStreamer: "the Python GObject bindings for GStreamer",
	PipeWireSource:  "the GStreamer PipeWire plugin",
	BasePlugins:     "the GStreamer base plugins",
	VideoEncoder:    "the GStreamer good plugins",
	FFmpeg:          "ffmpeg",
	OpusAudio:       "the GStreamer base and good plugins",
}

func ParseOSRelease(data string) Family {
	var ids []string
	for _, line := range strings.Split(data, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || (key != "ID" && key != "ID_LIKE") {
			continue
		}
		value = strings.ToLower(strings.Trim(strings.TrimSpace(value), `"'`))
		if key == "ID" {
			ids = append([]string{value}, ids...)
		} else {
			ids = append(ids, strings.Fields(value)...)
		}
	}
	for _, id := range ids {
		switch id {
		case "arch", "archlinux", "manjaro", "endeavouros", "cachyos", "omarchy", "garuda":
			return Arch
		case "debian", "ubuntu", "linuxmint", "pop", "zorin", "elementary", "raspbian", "kali":
			return Debian
		case "fedora", "rhel", "centos", "rocky", "almalinux", "nobara", "bazzite":
			return Fedora
		case "suse", "opensuse", "opensuse-leap", "opensuse-tumbleweed", "sles":
			return SUSE
		}
	}
	return Unknown
}

var (
	detectOnce sync.Once
	detected   Family
)

func Detect() Family {
	detectOnce.Do(func() {
		for _, path := range []string{"/etc/os-release", "/usr/lib/os-release"} {
			if data, err := os.ReadFile(path); err == nil {
				detected = ParseOSRelease(string(data))
				return
			}
		}
	})
	return detected
}

func (f Family) Packages(components ...Component) []string {
	seen := make(map[string]bool)
	var out []string
	for _, component := range components {
		for _, name := range packages[f][component] {
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

func (f Family) InstallHint(components ...Component) string {
	if len(components) == 0 {
		return ""
	}
	if names := f.Packages(components...); len(names) > 0 {
		return "Run: " + installCommands[f] + " " + strings.Join(names, " ")
	}
	seen := make(map[string]bool)
	var names []string
	for _, component := range components {
		if name := genericNames[component]; name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return "Install " + joinList(names) + " with your distribution's package manager."
}

func joinList(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + " and " + items[1]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}
