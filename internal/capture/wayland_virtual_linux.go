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

// xdg-desktop-portal source type 4 requests a GNOME Mutter VIRTUAL monitor whose resolution follows the negotiated PipeWire stream caps.
const portalSourceVirtual = uint32(4)

const (
	waylandTokenMonitor = "monitor"
	waylandTokenVirtual = "virtual"
)

var errPortalNoVirtual = errors.New("this desktop's portal cannot create virtual monitors (ScreenCast AvailableSourceTypes lacks VIRTUAL)")

type waylandCaptureRequest struct {
	sourceType uint32
	tokenKey   string
	sourceCaps string
	width      int
	height     int
}

func (r waylandCaptureRequest) virtual() bool { return r.sourceType == portalSourceVirtual }

func resolveWaylandCaptureRequest(displayID string, lookup func(string) (display.Mode, bool)) (waylandCaptureRequest, error) {
	mode, ok := lookup(displayID)
	if !ok {
		return waylandCaptureRequest{sourceType: portalSourceMonitor, tokenKey: waylandMonitorTokenKey(displayID)}, nil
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
