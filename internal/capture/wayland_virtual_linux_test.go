//go:build linux

package capture

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/display"
)

func pendingLookup(modes map[string]display.Mode) func(string) (display.Mode, bool) {
	return func(id string) (display.Mode, bool) {
		m, ok := modes[id]
		return m, ok
	}
}

func TestWaylandCaptureRequestForGNOMEVirtualDisplay(t *testing.T) {
	lookup := pendingLookup(map[string]display.Mode{
		"gnome-virtual-1": {Width: 2560, Height: 1440, Scale: 1, RefreshHz: 120},
		"gnome-virtual-2": {Width: 1920, Height: 1080, Scale: 1, RefreshHz: 59.94},
		"gnome-virtual-3": {Width: 1920, Height: 1080, Scale: 2, RefreshHz: 60},
	})

	monitor, err := resolveWaylandCaptureRequest("display-0", lookup)
	if err != nil || monitor.sourceType != portalSourceMonitor || monitor.tokenKey != waylandTokenMonitor || monitor.sourceCaps != "" || monitor.virtual() {
		t.Fatalf("monitor: %+v %v", monitor, err)
	}

	virtual, err := resolveWaylandCaptureRequest("gnome-virtual-1", lookup)
	if err != nil {
		t.Fatal(err)
	}
	if virtual.sourceType != 4 || virtual.tokenKey != waylandTokenVirtual || virtual.width != 2560 || virtual.height != 1440 {
		t.Fatalf("virtual: %+v", virtual)
	}
	if virtual.sourceCaps != "video/x-raw(ANY),width=2560,height=1440,max-framerate=120/1" {
		t.Fatalf("caps: %q", virtual.sourceCaps)
	}
	opts := buildPortalSelectSourceOptsFor("sel", "", true, virtual.sourceType)
	if got := opts["types"].Value().(uint32); got != 4 {
		t.Fatalf("types: %d", got)
	}

	fractional, _ := resolveWaylandCaptureRequest("gnome-virtual-2", lookup)
	if !strings.HasSuffix(fractional.sourceCaps, "max-framerate=59940/1000") {
		t.Fatalf("fractional caps: %q", fractional.sourceCaps)
	}

	if _, err := resolveWaylandCaptureRequest("gnome-virtual-3", lookup); err == nil || !strings.Contains(err.Error(), "HiDPI") {
		t.Fatalf("scale 2: %v", err)
	}
}

func TestPortalVirtualSourceTypeMustBeAvailable(t *testing.T) {
	if err := requirePortalSourceType(1|2, portalSourceVirtual); !errors.Is(err, errPortalNoVirtual) || !strings.Contains(err.Error(), "cannot create virtual monitors") {
		t.Fatalf("missing bit: %v", err)
	}
	if err := requirePortalSourceType(1|2|4, portalSourceVirtual); err != nil {
		t.Fatal(err)
	}
	if err := requirePortalSourceType(1, portalSourceMonitor); err != nil {
		t.Fatal(err)
	}
}

func TestVirtualRestoreTokenIsSeparate(t *testing.T) {
	t.Setenv("TAILCONNECT_WAYLAND_TOKEN_PATH", filepath.Join(t.TempDir(), "token"))
	saveWaylandRestoreToken("monitor-token")
	saveWaylandRestoreTokenFor(waylandTokenVirtual, "virtual-token")
	if got := loadWaylandRestoreToken(); got != "monitor-token" {
		t.Fatalf("monitor token: %q", got)
	}
	if got := loadWaylandRestoreTokenFor(waylandTokenVirtual); got != "virtual-token" {
		t.Fatalf("virtual token: %q", got)
	}
	saveWaylandRestoreTokenFor(waylandTokenVirtual, "")
	if loadWaylandRestoreToken() != "monitor-token" || loadWaylandRestoreTokenFor(waylandTokenVirtual) != "" {
		t.Fatal("clearing the virtual token touched the monitor token")
	}
}

func TestWaylandSourceCapsFollowPipewiresrc(t *testing.T) {
	caps := "video/x-raw(ANY),width=1280,height=720,max-framerate=60/1"
	args := insertWaylandSourceCaps(buildWaylandGstArgs(42, 3, 60, 4000, 1280, 720, 1920, 1080), caps)
	pipeline := buildWaylandGstPipelineString(args)
	if !strings.Contains(pipeline, "keepalive-time=") || !strings.Contains(pipeline, " ! "+caps+" ! queue ") {
		t.Fatalf("pipeline: %s", pipeline)
	}
	if strings.Index(pipeline, caps) > strings.Index(pipeline, "queue") {
		t.Fatalf("caps after queue: %s", pipeline)
	}
	primary, _, _, _ := buildWaylandVAAPICapturePipelines(42, 3, 60, 1280, 720, 1920, 1080, false)
	got := insertWaylandSourceCapsPipeline(primary, caps)
	if !strings.HasPrefix(got, "pipewiresrc ") || !strings.Contains(got, "path=42 do-timestamp=true keepalive-time=") || !strings.Contains(got, " ! "+caps+" ! queue ") {
		t.Fatalf("vaapi pipeline: %s", got)
	}
	if insertWaylandSourceCaps(args, "")[0] != args[0] || insertWaylandSourceCapsPipeline(primary, "") != primary {
		t.Fatal("monitor pipelines changed")
	}
}

func TestPendingVirtualDisplaysAreListedForCapture(t *testing.T) {
	infos := pendingVirtualDisplayInfos([]display.Display{{ID: "gnome-virtual-1", Name: "TailConnect virtual display 1", Current: display.Mode{Width: 1600, Height: 900, Scale: 1, RefreshHz: 60}}})
	if len(infos) != 1 || infos[0].ID != "gnome-virtual-1" || infos[0].Width != 1600 || !strings.Contains(infos[0].Name, "starts when shared") {
		t.Fatalf("infos: %+v", infos)
	}
}
