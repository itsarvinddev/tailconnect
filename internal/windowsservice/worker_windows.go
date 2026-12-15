//go:build windows

package windowsservice

import (
	"context"
	"errors"
	"github.com/tailscale/go-winio"
	"io"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"golang.org/x/sys/windows"
)

type Injector interface {
	Inject(context.Context, protocol.InputEvent) error
	ReleaseAll(context.Context) error
}

var user = windows.NewLazySystemDLL("user32.dll")
var gdi = windows.NewLazySystemDLL("gdi32.dll")
var openInputDesktop = user.NewProc("OpenInputDesktop")
var setThreadDesktop = user.NewProc("SetThreadDesktop")
var closeDesktop = user.NewProc("CloseDesktop")
var getDC = user.NewProc("GetDC")
var releaseDC = user.NewProc("ReleaseDC")
var getSystemMetrics = user.NewProc("GetSystemMetrics")
var createCompatibleDC = gdi.NewProc("CreateCompatibleDC")
var deleteDC = gdi.NewProc("DeleteDC")
var createDIBSection = gdi.NewProc("CreateDIBSection")
var deleteObject = gdi.NewProc("DeleteObject")
var selectObject = gdi.NewProc("SelectObject")
var stretchBlt = gdi.NewProc("StretchBlt")
var setStretchBltMode = gdi.NewProc("SetStretchBltMode")
var getUserObjectInformation = user.NewProc("GetUserObjectInformationW")
var getThreadDesktop = user.NewProc("GetThreadDesktop")
var getCurrentThreadID = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetCurrentThreadId")

// workerDesktopAccess is what the worker needs on the input desktop:
// DESKTOP_READOBJECTS (0x01) and DESKTOP_WRITEOBJECTS (0x80) for GDI capture,
// DESKTOP_JOURNALPLAYBACK (0x20) without which SendInput fails with access
// denied, and DESKTOP_SWITCHDESKTOP (0x100). It never switches desktops.
const workerDesktopAccess = 0x01 | 0x20 | 0x80 | 0x100

// RunWorker has no network listener or window. Its private SYSTEM-only local pipe
// is bound to the exact broker PID and approved image in both directions.
func RunWorker(inject Injector, pipe string, parentPID uint32) error {
	if e := requireSystem(); e != nil {
		return e
	}
	if !validWorkerPipe(pipe) || parentPID == 0 {
		return errors.New("invalid private worker channel")
	}
	cfg, e := readConfig()
	if e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	conn, e := winio.DialPipeContext(ctx, pipe)
	if e != nil {
		return e
	}
	defer conn.Close()
	pid, e := pipePID(conn, true)
	if e != nil || pid != parentPID {
		return errors.New("untrusted worker parent PID")
	}
	if e = verifyServer(conn, cfg); e != nil {
		return e
	}
	// Match the normal desktop PerMonitorV2 manifest when reading monitor bounds.
	user.NewProc("SetProcessDpiAwarenessContext").Call(^uintptr(3))
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	thread, _, _ := getCurrentThreadID.Call()
	original, _, _ := getThreadDesktop.Call(thread)
	var current uintptr
	var currentName string
	defer func() {
		inject.ReleaseAll(context.Background())
		setThreadDesktop.Call(original)
		if current != 0 {
			closeDesktop.Call(current)
		}
	}()
	for {
		var r request
		e := readMessage(conn, &r)
		if e == io.EOF {
			return nil
		}
		if e != nil {
			return e
		}
		if e = r.validate(); e != nil {
			writeResult(conn, e)
			continue
		}
		// OpenInputDesktop follows Default/Winlogon/UAC in this interactive session.
		// No desktop switch, credential access, or secure-attention bypass is performed.
		desktop, _, callErr := openInputDesktop.Call(0, 0, workerDesktopAccess)
		if desktop == 0 {
			writeResult(conn, callErr)
			continue
		}
		// Desktop identity uses its name, not its per-open handle. Retain held modifiers within a desktop.
		var name [256]uint16
		var needed uint32
		ok, _, callErr := getUserObjectInformation.Call(desktop, 2, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)*2), uintptr(unsafe.Pointer(&needed)))
		if ok == 0 {
			closeDesktop.Call(desktop)
			writeResult(conn, callErr)
			continue
		}
		nextName := windows.UTF16ToString(name[:])
		if nextName != currentName {
			inject.ReleaseAll(context.Background())
			ok, _, callErr = setThreadDesktop.Call(desktop)
			if ok == 0 {
				closeDesktop.Call(desktop)
				writeResult(conn, callErr)
				continue
			}
			if current != 0 {
				closeDesktop.Call(current)
			}
			current = desktop
			currentName = nextName
		} else {
			closeDesktop.Call(desktop)
		}
		switch r.Command {
		case "input":
			writeResult(conn, inject.Inject(context.Background(), *r.Event))
		case "release":
			writeResult(conn, inject.ReleaseAll(context.Background()))
		case "status":
			writeResult(conn, nil)
		case "capture":
			f, e := captureDesktop(r.Width, r.Height, r.MonitorIndex)
			if e != nil {
				writeResult(conn, e)
				continue
			}
			if e = writeMessage(conn, response{Width: f.Width, Height: f.Height, Bytes: len(f.Pixels)}); e != nil {
				return e
			}
			if _, e = conn.Write(f.Pixels); e != nil {
				return e
			}
		default:
			writeResult(conn, errors.New("worker command denied"))
		}
	}
}

type bitmapInfoHeader struct {
	Size                   uint32
	Width, Height          int32
	Planes, BitCount       uint16
	Compression, SizeImage uint32
	XPels, YPels           int32
	ClrUsed, ClrImportant  uint32
}

func captureDesktop(width, height, monitorIndex int) (Frame, error) {
	// Top-down 32-bit DIB has tightly packed BGRA rows. Scaling preserves aspect ratio.
	bounds, e := monitorBounds(monitorIndex)
	if e != nil {
		return Frame{}, e
	}
	sw := uintptr(bounds.right - bounds.left)
	sh := uintptr(bounds.bottom - bounds.top)
	if sw == 0 || sh == 0 || sw > 32768 || sh > 32768 {
		return Frame{}, errors.New("invalid interactive monitor bounds")
	}
	if width*int(sh) > height*int(sw) {
		width = height * int(sw) / int(sh)
	} else {
		height = width * int(sh) / int(sw)
	}
	width &^= 1
	height &^= 1
	if width < 320 || height < 200 {
		return Frame{}, errors.New("display aspect ratio outside secure capture bounds")
	}
	screen, _, e := getDC.Call(0)
	if screen == 0 {
		return Frame{}, e
	}
	defer releaseDC.Call(0, screen)
	mem, _, e := createCompatibleDC.Call(screen)
	if mem == 0 {
		return Frame{}, e
	}
	defer deleteDC.Call(mem)
	header := bitmapInfoHeader{Size: 40, Width: int32(width), Height: -int32(height), Planes: 1, BitCount: 32}
	var pixels unsafe.Pointer
	bitmap, _, e := createDIBSection.Call(screen, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&pixels)), 0, 0)
	if bitmap == 0 || pixels == nil {
		return Frame{}, e
	}
	defer deleteObject.Call(bitmap)
	old, _, _ := selectObject.Call(mem, bitmap)
	defer selectObject.Call(mem, old)
	setStretchBltMode.Call(mem, 4)
	ok, _, e := stretchBlt.Call(mem, 0, 0, uintptr(width), uintptr(height), screen, uintptr(bounds.left), uintptr(bounds.top), sw, sh, 0x00CC0020|0x40000000)
	if ok == 0 {
		return Frame{}, e
	}
	data := make([]byte, width*height*4)
	copy(data, unsafe.Slice((*byte)(pixels), len(data)))
	return Frame{Width: width, Height: height, Pixels: data}, nil
}

type monitorRect struct{ left, top, right, bottom int32 }
type monitorInfo struct {
	size          uint32
	monitor, work monitorRect
	flags         uint32
	device        [32]uint16
}
type monitorSelection struct {
	count  int
	bounds [16]monitorRect
}

var enumDisplayMonitors = user.NewProc("EnumDisplayMonitors")
var getMonitorInfo = user.NewProc("GetMonitorInfoW")
var monitorCallback = syscall.NewCallback(func(monitor, dc uintptr, rect *monitorRect, selection *monitorSelection) uintptr {
	var info monitorInfo
	info.size = uint32(unsafe.Sizeof(info))
	ok, _, _ := getMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info)))
	if ok == 0 || info.monitor.right <= info.monitor.left || info.monitor.bottom <= info.monitor.top {
		return 1
	}
	if selection.count < len(selection.bounds) {
		selection.bounds[selection.count] = info.monitor
		selection.count++
	}
	return 1
})

func monitorBounds(index int) (monitorRect, error) {
	var selection monitorSelection
	ok, _, e := enumDisplayMonitors.Call(0, 0, monitorCallback, uintptr(unsafe.Pointer(&selection)))
	if ok == 0 {
		return monitorRect{}, e
	}
	if index < 0 || index >= selection.count {
		return monitorRect{}, errors.New("selected monitor unavailable on current input desktop")
	}
	return selection.bounds[index], nil
}
