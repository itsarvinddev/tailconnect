//go:build windows

package windowdrop

import (
	"context"
	"math"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procWindowFromPoint          = user32.NewProc("WindowFromPoint")
	procGetAncestor              = user32.NewProc("GetAncestor")
	procGetWindowRect            = user32.NewProc("GetWindowRect")
	procGetSystemMetrics         = user32.NewProc("GetSystemMetrics")
	procOpenInputDesktop         = user32.NewProc("OpenInputDesktop")
	procCloseDesktop             = user32.NewProc("CloseDesktop")
	procGetUserObjectInformation = user32.NewProc("GetUserObjectInformationW")
)

const (
	gaRoot             = 2
	smXVirtualScreen   = 76
	smYVirtualScreen   = 77
	smCXVirtualScreen  = 78
	smCYVirtualScreen  = 79
	uoiName            = 2
	desktopReadObjects = 0x0001
)

type rect struct{ Left, Top, Right, Bottom int32 }

type windowsProber struct{}

// NewPlatformProber returns the Win32 window probe.
func NewPlatformProber() Prober { return windowsProber{} }

func (windowsProber) Probe(ctx context.Context, p Point) (Result, error) {
	if err := ctx.Err(); err != nil {
		return None(), err
	}
	x, y, ok := virtualPixel(p.VX, p.VY)
	if !ok {
		return None(), nil
	}
	return Normalize(ClassifyWindows(describeRootAt(x, y))), nil
}

// virtualPixel maps a normalized virtual-desktop point the way SendInput's
// MOUSEEVENTF_VIRTUALDESK absolute coordinates do.
func virtualPixel(vx, vy float64) (int32, int32, bool) {
	if math.IsNaN(vx) || math.IsNaN(vy) || vx < 0 || vx > 1 || vy < 0 || vy > 1 {
		return 0, 0, false
	}
	left := int32(metric(smXVirtualScreen))
	top := int32(metric(smYVirtualScreen))
	w := int32(metric(smCXVirtualScreen))
	h := int32(metric(smCYVirtualScreen))
	if w <= 0 || h <= 0 {
		return 0, 0, false
	}
	x := left + min(int32(vx*float64(w)), w-1)
	y := top + min(int32(vy*float64(h)), h-1)
	return x, y, true
}

func metric(index uintptr) int32 {
	r, _, _ := procGetSystemMetrics.Call(index)
	return int32(r)
}

func windowFromPoint(x, y int32) windows.HWND {
	var r uintptr
	if unsafe.Sizeof(uintptr(0)) == 8 {
		// A POINT is passed by value in one 64-bit register.
		r, _, _ = procWindowFromPoint.Call(uintptr(uint32(x)) | uintptr(uint32(y))<<32)
	} else {
		r, _, _ = procWindowFromPoint.Call(uintptr(x), uintptr(y))
	}
	return windows.HWND(r)
}

func describeRootAt(x, y int32) WindowsWindow {
	hit := windowFromPoint(x, y)
	if hit == 0 {
		return WindowsWindow{}
	}
	r, _, _ := procGetAncestor.Call(uintptr(hit), gaRoot)
	root := windows.HWND(r)
	if root == 0 {
		root = hit
	}
	out := WindowsWindow{Found: true}
	var bounds rect
	if ok, _, _ := procGetWindowRect.Call(uintptr(root), uintptr(unsafe.Pointer(&bounds))); ok == 0 ||
		bounds.Right-bounds.Left <= 0 || bounds.Bottom-bounds.Top <= 0 {
		out.Empty = true
	}
	var class [256]uint16
	if n, err := windows.GetClassName(root, &class[0], int32(len(class))); err == nil && n > 0 {
		out.Class = windows.UTF16ToString(class[:n])
	}
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(root, &pid); err != nil || pid == 0 {
		return WindowsWindow{}
	}
	if pid == uint32(os.Getpid()) {
		out.Own = true
		return out
	}
	out.ExePath = processImage(pid)
	return out
}

func processImage(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

// ConsoleUnlocked reports whether input currently goes to the ordinary
// "Default" desktop: not the lock screen, login screen or a UAC prompt.
func ConsoleUnlocked() bool {
	desk, _, _ := procOpenInputDesktop.Call(0, 0, desktopReadObjects)
	if desk == 0 {
		return false
	}
	defer procCloseDesktop.Call(desk)
	var name [64]uint16
	var needed uint32
	ok, _, _ := procGetUserObjectInformation.Call(desk, uoiName,
		uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)*2), uintptr(unsafe.Pointer(&needed)))
	if ok == 0 {
		return false
	}
	return windows.UTF16ToString(name[:]) == "Default"
}
