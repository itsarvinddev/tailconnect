package linuxdistro

import "testing"

func TestParseOSRelease(t *testing.T) {
	cases := []struct {
		name string
		data string
		want Family
	}{
		{"omarchy", "NAME=\"Omarchy\"\nID=omarchy\nID_LIKE=arch\n", Arch},
		{"arch", "ID=arch\n", Arch},
		{"unknown arch derivative", "ID=someos\nID_LIKE=arch\n", Arch},
		{"ubuntu", "ID=ubuntu\nID_LIKE=debian\n", Debian},
		{"zorin", "ID=zorin\nID_LIKE=\"ubuntu debian\"\n", Debian},
		{"debian", "ID=debian\n", Debian},
		{"fedora", "ID=fedora\n", Fedora},
		{"rocky", "ID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\n", Fedora},
		{"tumbleweed", "ID=\"opensuse-tumbleweed\"\nID_LIKE=\"opensuse suse\"\n", SUSE},
		{"id wins over id_like", "ID_LIKE=debian\nID=fedora\n", Fedora},
		{"nixos", "ID=nixos\n", Unknown},
		{"empty", "", Unknown},
	}
	for _, tc := range cases {
		if got := ParseOSRelease(tc.data); got != tc.want {
			t.Errorf("%s: ParseOSRelease = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestInstallHintNamesTheFamilyPackages(t *testing.T) {
	cases := []struct {
		family Family
		want   string
	}{
		{Arch, "Run: sudo pacman -S --needed gst-plugin-pipewire python-gobject gstreamer"},
		{Debian, "Run: sudo apt install gstreamer1.0-pipewire python3-gi gir1.2-gstreamer-1.0"},
		{Fedora, "Run: sudo dnf install pipewire-gstreamer python3-gobject gstreamer1"},
		{SUSE, "Run: sudo zypper install gstreamer-plugin-pipewire python3-gobject typelib-1_0-Gst-1_0"},
		{Unknown, "Install the GStreamer PipeWire plugin and the Python GObject bindings for GStreamer with your distribution's package manager."},
	}
	for _, tc := range cases {
		if got := tc.family.InstallHint(PipeWireSource, PythonGStreamer); got != tc.want {
			t.Errorf("%q: InstallHint = %q, want %q", tc.family, got, tc.want)
		}
	}
}

func TestInstallHintListsEachPackageOnce(t *testing.T) {
	want := "Run: sudo pacman -S --needed gst-plugins-base gst-plugins-good"
	if got := Arch.InstallHint(BasePlugins, VideoEncoder, BasePlugins); got != want {
		t.Errorf("InstallHint = %q, want %q", got, want)
	}
	if got := Arch.InstallHint(); got != "" {
		t.Errorf("InstallHint with nothing missing = %q, want empty", got)
	}
}
