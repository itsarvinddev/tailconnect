//go:build linux

package capture

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/itsarvinddev/tailconnect/internal/display"
)

// portalSourceVirtual asks the ScreenCast portal for a new virtual monitor
// instead of an existing one. GNOME sizes it from the negotiated stream.
const portalSourceVirtual = uint32(4)

const (
	waylandTokenMonitor = "monitor"
	waylandTokenVirtual = "virtual"
)

var errPortalNoVirtual = errors.New("this desktop's portal cannot create virtual monitors (ScreenCast AvailableSourceTypes lacks VIRTUAL)")

// waylandCaptureRequest is what a Wayland capture asks the portal for.
type waylandCaptureRequest struct {
	sourceType uint32
	tokenKey   string // Restore tokens for virtual monitors never replace the monitor token.
	sourceCaps string // Caps right after pipewiresrc; empty for real monitors.
	width      int
	height     int
}

func (r waylandCaptureRequest) virtual() bool { return r.sourceType == portalSourceVirtual }

// resolveWaylandCaptureRequest maps a display ID to a portal request. IDs of
// pending GNOME virtual displays get the VIRTUAL source type and caps that
// make the compositor create the monitor at the requested size and rate.
func resolveWaylandCaptureRequest(displayID string, lookup func(string) (display.Mode, bool)) (waylandCaptureRequest, error) {
	mode, ok := lookup(displayID)
	if !ok {
		return waylandCaptureRequest{sourceType: portalSourceMonitor, tokenKey: waylandTokenMonitor}, nil
	}
	if mode.Scale != 1 {
		return waylandCaptureRequest{}, errors.New("GNOME virtual displays cannot use HiDPI scaling; the screen-cast portal gives no control over scale")
	}
	if err := mode.Validate(); err != nil {
		return waylandCaptureRequest{}, err
	}
	caps := fmt.Sprintf("video/x-raw(ANY),width=%d,height=%d,max-framerate=%s", mode.Width, mode.Height, gstFraction(mode.RefreshHz))
	return waylandCaptureRequest{
		sourceType: portalSourceVirtual,
		tokenKey:   waylandTokenVirtual,
		sourceCaps: caps,
		width:      mode.Width,
		height:     mode.Height,
	}, nil
}

func gstFraction(hz float64) string {
	if hz == math.Trunc(hz) {
		return fmt.Sprintf("%d/1", int(hz))
	}
	return fmt.Sprintf("%d/1000", int(math.Round(hz*1000)))
}

func requirePortalSourceType(available, want uint32) error {
	if want == portalSourceVirtual && available&portalSourceVirtual == 0 {
		return errPortalNoVirtual
	}
	return nil
}

// insertWaylandSourceCaps places a capsfilter directly after the pipewiresrc
// element, whose properties end at the first link.
func insertWaylandSourceCaps(args []string, caps string) []string {
	if caps == "" {
		return args
	}
	i := slices.Index(args, "!")
	if i < 0 {
		return args
	}
	return slices.Insert(slices.Clone(args), i, "!", caps)
}

func insertWaylandSourceCapsPipeline(pipeline, caps string) string {
	if caps == "" || pipeline == "" {
		return pipeline
	}
	before, after, ok := strings.Cut(pipeline, " ! ")
	if !ok {
		return pipeline
	}
	return before + " ! " + caps + " ! " + after
}

// pendingVirtualDisplayInfos lets a GNOME virtual display be chosen for
// capture before it exists.
func pendingVirtualDisplayInfos(pending []display.Display) []DisplayInfo {
	out := make([]DisplayInfo, 0, len(pending))
	for _, d := range pending {
		out = append(out, DisplayInfo{
			ID:     d.ID,
			Name:   d.Name + " (starts when shared)",
			Width:  d.Current.Width,
			Height: d.Current.Height,
			Scale:  1,
		})
	}
	return out
}
