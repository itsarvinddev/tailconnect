package input

import "math"

const (
	portalWheelNotchUnits = 120.0
	defaultPortalStreamW  = 1920
	defaultPortalStreamH  = 1080
)

func portalPointerCoords(normX, normY float64, streamW, streamH int) (x, y float64) {
	if streamW <= 0 || streamH <= 0 {
		streamW, streamH = defaultPortalStreamW, defaultPortalStreamH
	}
	clamp := func(v float64) float64 {
		if math.IsNaN(v) || math.IsInf(v, -1) || v < 0 {
			return 0
		}
		if math.IsInf(v, 1) || v > 1 {
			return 1
		}
		return v
	}
	return clamp(normX) * float64(streamW), clamp(normY) * float64(streamH)
}

func accumulatePortalWheel(accum, delta float64) (steps int32, nextAccum float64) {
	if delta == 0 || math.IsNaN(delta) || math.IsInf(delta, 0) {
		return 0, accum
	}
	total := accum + delta
	steps = int32(math.Trunc(total / portalWheelNotchUnits))
	nextAccum = total - float64(steps)*portalWheelNotchUnits
	return steps, nextAccum
}

func linuxInputProbeStatus(uinputOK, wayland, portalActive, portalAvailable bool) (ready bool, hint string) {
	if uinputOK {
		return true, ""
	}
	if wayland && (portalActive || portalAvailable) {
		return true, ""
	}
	if wayland {
		return false, "Remote control is not set up yet. In TailConnect, choose Allow control and enter your password once. This desktop has no Wayland RemoteDesktop portal, so TailConnect needs access to /dev/uinput instead."
	}
	return false, "Remote control is not set up yet. In TailConnect, choose Allow control and enter your password once to grant access to /dev/uinput. To do it by hand, install 70-tailconnect-uinput.rules with TAG+=\"uaccess\"."
}
