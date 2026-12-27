package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/itsarvinddev/tailconnect/internal/appname"
)

var (
	user32              = windows.NewLazySystemDLL("user32.dll")
	getMessage          = user32.NewProc("GetMessageW")
	translateMessage    = user32.NewProc("TranslateMessage")
	dispatchMessage     = user32.NewProc("DispatchMessageW")
	defWindowProc       = user32.NewProc("DefWindowProcW")
	getClientRect       = user32.NewProc("GetClientRect")
	showWindow          = user32.NewProc("ShowWindow")
	setWindowPos        = user32.NewProc("SetWindowPos")
	setForegroundWindow = user32.NewProc("SetForegroundWindow")
	moveMemory          = windows.NewLazySystemDLL("kernel32.dll").NewProc("RtlMoveMemory")
	dwmSetAttribute     = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")
	errWindowStart      = errors.New("could not start WebView2 window")
)

const (
	wmDestroy                            = 0x02
	wmMove                               = 0x03
	wmSize                               = 0x05
	wmSetFocus                           = 0x07
	wmClose                              = 0x10
	wmGetMinMaxInfo                      = 0x24
	wmDPIChanged                         = 0x02e0
	sizeMinimized                        = 1
	wsOverlappedWindow                   = 0x00cf0000
	wsClipChildren                       = 0x02000000
	gwlStyle                             = ^uintptr(15)
	swpFrameChanged                      = 0x20
	swpNoZOrder                          = 0x04
	swpNoActivate                        = 0x10
	swpNoMoveNoSize                      = 0x03
	dpiAwarenessContextPerMonitorAwareV2 = ^uintptr(3)
	idcArrow                             = 32512
	imageIcon                            = 1
	lrLoadFromFile                       = 0x10
	monitorDefaultToNearest              = 2
	wpfRestoreToMaximized                = 2
	dwmwaUseImmersiveDarkMode            = 20
	dwmwaCaptionColor                    = 35
	dwmwaTextColor                       = 36
	flashwAll                            = 0x00000003
	flashwTimerNoFG                      = 0x0000000c
	asfwAny                              = ^uintptr(0)
)

type winPoint struct{ X, Y int32 }
type minMaxInfo struct {
	Reserved, MaxSize, MaxPosition, MinTrackSize, MaxTrackSize winPoint
}
type winMessage struct {
	Hwnd           uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	Point          winPoint
	Private        uint32
}

type windowClass struct {
	Size, Style                        uint32
	Proc                               uintptr
	ClassExtra, WindowExtra            int32
	Instance, Icon, Cursor, Background uintptr
	Menu, Name                         *uint16
	SmallIcon                          uintptr
}

type monitorInfo struct {
	Size         uint32
	Screen, Work windowRect
	Flags        uint32
}

type windowPlacement struct {
	Length, Flags, Show      uint32
	MinPosition, MaxPosition winPoint
	Normal                   windowRect
}

type hostWindow struct {
	request           windowRequest
	hwnd              uintptr
	statePath         string
	start             windowState
	theme             windowTheme
	unlockDashboard   func()
	ready             bool
	fullscreen        bool
	previousStyle     uintptr
	previousPlacement windowPlacement
	controller, view  *webObject
}

func winString(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(s)
	return p
}

// Win32 ReleaseMutex requires the OS thread that acquired the mutex.
func windowLock(name string, timeout uint32) (func(), bool) {
	runtime.LockOSThread()
	lock, err := windows.CreateMutex(nil, false, winString(`Local\TailConnect.`+name))
	if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		runtime.UnlockOSThread()
		return nil, false
	}
	result, err := windows.WaitForSingleObject(lock, timeout)
	if err != nil || (result != windows.WAIT_OBJECT_0 && result != windows.WAIT_ABANDONED) {
		windows.CloseHandle(lock)
		runtime.UnlockOSThread()
		return nil, false
	}
	return sync.OnceFunc(func() {
		windows.ReleaseMutex(lock)
		windows.CloseHandle(lock)
		runtime.UnlockOSThread()
	}), true
}

func runHostWindow(req windowRequest) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	h := &hostWindow{request: req, unlockDashboard: func() {}}
	class := winString("TailConnect." + string(req.Kind))
	if req.Kind == dashboardWindow {
		unlock, ok := windowLock("DashboardStartup", 5000)
		if !ok {
			return errWindowStart
		}
		defer unlock()
		h.unlockDashboard = unlock
		existing, _, _ := user32.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(class)), 0)
		if existing != 0 {
			if minimized, _, _ := user32.NewProc("IsIconic").Call(existing); minimized != 0 {
				showWindow.Call(existing, windows.SW_RESTORE)
			}
			setForegroundWindow.Call(existing)
			reportWindowReady()
			return nil
		}
	}

	root := os.Getenv("LOCALAPPDATA")
	if !filepath.IsAbs(root) {
		return errWindowStart
	}
	dir := filepath.Join(root, "TailAssist")
	profile := filepath.Join(dir, "WebView2")
	if os.MkdirAll(profile, 0700) != nil {
		return errWindowStart
	}
	h.statePath = filepath.Join(dir, "window-state.json")
	if dpi := user32.NewProc("SetProcessDpiAwarenessContext"); dpi.Find() == nil {
		dpi.Call(dpiAwarenessContextPerMonitorAwareV2)
	}
	hr, _, _ := procCoInitEx.Call(0, coInitApartmentThread|coInitDisableOLE1DDE)
	if int32(hr) < 0 {
		return errWindowStart
	}
	defer procCoUninit.Call()
	shell32DLL.NewProc("SetCurrentProcessExplicitAppUserModelID").Call(uintptr(unsafe.Pointer(winString("dev.itsarvind.TailAssist"))))
	h.theme = initialTheme(windowsDarkMode())
	h.start = initialPlacement(req.Kind, loadWindowStates(h.statePath)[req.Kind])
	if !h.createFrame(class) {
		return errWindowStart
	}
	h.applyTheme(h.theme)
	if !h.createWebView(profile) {
		return errWindowStart
	}
	defer h.closeWebView()

	var msg winMessage
	for {
		n, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(n) <= 0 {
			if !h.ready || int32(n) < 0 {
				return errWindowStart
			}
			return nil
		}
		translateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (h *hostWindow) createFrame(class *uint16) bool {
	var module windows.Handle
	if windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &module) != nil {
		return false
	}
	wc := windowClass{Instance: uintptr(module), Proc: windows.NewCallback(h.windowProc), Name: class}
	wc.Size = uint32(unsafe.Sizeof(wc))
	wc.Cursor, _, _ = user32.NewProc("LoadCursorW").Call(0, idcArrow)
	wc.Background, _, _ = windows.NewLazySystemDLL("gdi32.dll").NewProc("CreateSolidBrush").Call(uintptr(h.theme.colorRef()))
	if exe, err := os.Executable(); err == nil {
		icon := winString(appname.InstalledPath(filepath.Dir(exe), "tailconnect.ico"))
		loadIcon := func(size uintptr) uintptr {
			v, _, _ := user32.NewProc("LoadImageW").Call(0, uintptr(unsafe.Pointer(icon)), imageIcon, size, size, lrLoadFromFile)
			return v
		}
		wc.Icon = loadIcon(uintptr(scaled(32, 96, h.start.DPI)))
		wc.SmallIcon = loadIcon(uintptr(scaled(16, 96, h.start.DPI)))
	}
	if atom, _, _ := user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return false
	}
	s := h.start
	h.hwnd, _, _ = user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(winString("TailConnect"))),
		wsOverlappedWindow|wsClipChildren, uintptr(s.X), uintptr(s.Y), uintptr(s.Width), uintptr(s.Height), 0, 0, wc.Instance, 0)
	return h.hwnd != 0
}

func (h *hostWindow) show() {
	cmd := uintptr(windows.SW_SHOWNORMAL)
	if h.start.Maximized {
		cmd = windows.SW_SHOWMAXIMIZED
	}
	showWindow.Call(h.hwnd, cmd)
	// Win32's first ShowWindow call in a process honors STARTUPINFO.wShowWindow (which may be SW_HIDE), so retry if still hidden.
	visible := user32.NewProc("IsWindowVisible")
	if shown, _, _ := visible.Call(h.hwnd); shown == 0 {
		showWindow.Call(h.hwnd, cmd)
		if shown, _, _ := visible.Call(h.hwnd); shown == 0 {
			h.requestClose()
			return
		}
	}
	setForegroundWindow.Call(h.hwnd)
	h.focusWebView()
	h.ready = true
	h.unlockDashboard()
	reportWindowReady()
}

func (h *hostWindow) windowProc(hwnd uintptr, msg uint32, w, l uintptr) uintptr {
	switch msg {
	case wmGetMinMaxInfo:
		if !h.fullscreen {
			var size winPoint
			size.X, size.Y = minimumSize(h.request.Kind, windowDPI(hwnd))
			moveMemory.Call(l+unsafe.Offsetof(minMaxInfo{}.MinTrackSize), uintptr(unsafe.Pointer(&size)), unsafe.Sizeof(size))
		}
		return 0
	case wmDPIChanged:
		var r windowRect
		moveMemory.Call(uintptr(unsafe.Pointer(&r)), l, unsafe.Sizeof(r))
		if h.fullscreen {
			r = currentMonitor(hwnd).Screen
		}
		positionFrame(hwnd, r, swpNoZOrder|swpNoActivate)
		return 0
	case wmSize:
		h.resizeWebView(w == sizeMinimized)
		return 0
	case wmMove:
		if h.controller != nil {
			h.controller.call(slotControllerNotifyParentWindowPositionChanged)
		}
	case wmSetFocus:
		h.focusWebView()
		return 0
	case wmClose:
		if h.ready {
			h.remember()
		}
		h.closeWebView()
		user32.NewProc("DestroyWindow").Call(hwnd)
		return 0
	case wmDestroy:
		user32.NewProc("PostQuitMessage").Call(0)
		return 0
	}
	result, _, _ := defWindowProc.Call(hwnd, uintptr(msg), w, l)
	return result
}

func positionFrame(hwnd uintptr, r windowRect, flags uintptr) {
	setWindowPos.Call(hwnd, 0, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), flags)
}

func (h *hostWindow) placement() windowPlacement {
	var p windowPlacement
	p.Length = uint32(unsafe.Sizeof(p))
	user32.NewProc("GetWindowPlacement").Call(h.hwnd, uintptr(unsafe.Pointer(&p)))
	return p
}

func (h *hostWindow) setFullscreen(on bool) {
	if h.fullscreen == on {
		return
	}
	h.fullscreen = on
	setStyle := user32.NewProc("SetWindowLongPtrW")
	if on {
		h.previousPlacement = h.placement()
		// Win32 maximized windows retain WS_MAXIMIZE bounds and leave taskbar/border artifacts on resize, so restore before stripping the frame.
		if zoomed, _, _ := user32.NewProc("IsZoomed").Call(h.hwnd); zoomed != 0 {
			showWindow.Call(h.hwnd, windows.SW_RESTORE)
		}
		h.previousStyle, _, _ = user32.NewProc("GetWindowLongPtrW").Call(h.hwnd, gwlStyle)
		screen := currentMonitor(h.hwnd).Screen
		setStyle.Call(h.hwnd, gwlStyle, h.previousStyle&^wsOverlappedWindow)
		positionFrame(h.hwnd, screen, swpFrameChanged)
	} else {
		setStyle.Call(h.hwnd, gwlStyle, h.previousStyle)
		user32.NewProc("SetWindowPlacement").Call(h.hwnd, uintptr(unsafe.Pointer(&h.previousPlacement)))
		setWindowPos.Call(h.hwnd, 0, 0, 0, 0, 0, swpFrameChanged|swpNoMoveNoSize|swpNoZOrder|swpNoActivate)
	}
}

func windowDPI(hwnd uintptr) int32 {
	dpi, _, _ := user32.NewProc("GetDpiForWindow").Call(hwnd)
	return validDPI(int32(dpi))
}

func monitorDetails(monitor uintptr) monitorInfo {
	var info monitorInfo
	info.Size = uint32(unsafe.Sizeof(info))
	user32.NewProc("GetMonitorInfoW").Call(monitor, uintptr(unsafe.Pointer(&info)))
	return info
}

func currentMonitor(hwnd uintptr) monitorInfo {
	monitor, _, _ := user32.NewProc("MonitorFromWindow").Call(hwnd, monitorDefaultToNearest)
	return monitorDetails(monitor)
}

func initialPlacement(kind windowKind, saved windowState) windowState {
	var r windowRect
	if saved.valid() {
		r = windowRect{saved.X, saved.Y, saved.X + saved.Width, saved.Y + saved.Height}
	} else {
		var pt winPoint
		user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&pt)))
		r = windowRect{pt.X, pt.Y, pt.X + 1, pt.Y + 1}
	}
	monitor, _, _ := user32.NewProc("MonitorFromRect").Call(uintptr(unsafe.Pointer(&r)), monitorDefaultToNearest)
	var x, y int32
	windows.NewLazySystemDLL("shcore.dll").NewProc("GetDpiForMonitor").Call(monitor, 0, uintptr(unsafe.Pointer(&x)), uintptr(unsafe.Pointer(&y)))
	return placeWindow(kind, saved, monitorDetails(monitor).Work, x)
}

func (h *hostWindow) remember() {
	p := h.placement()
	if h.fullscreen {
		p = h.previousPlacement
	}
	m := currentMonitor(h.hwnd)
	// Win32 GetWindowPlacement returns rcNormalPosition in taskbar-relative workspace coordinates, so offset by Work-Screen for screen coordinates.
	r := p.Normal
	s := windowState{
		X: r.Left + m.Work.Left - m.Screen.Left, Y: r.Top + m.Work.Top - m.Screen.Top,
		Width: r.Right - r.Left, Height: r.Bottom - r.Top, DPI: windowDPI(h.hwnd),
		Maximized: p.Show == windows.SW_SHOWMAXIMIZED || p.Flags&wpfRestoreToMaximized != 0,
	}
	if !s.valid() {
		return
	}
	if unlock, ok := windowLock("WindowState", 1000); ok {
		defer unlock()
		_ = saveWindowState(h.statePath, h.request.Kind, s)
	}
}

func windowsDarkMode() bool {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	light, _, err := key.GetIntegerValue("AppsUseLightTheme")
	return err == nil && light == 0
}

func (h *hostWindow) applyTheme(theme windowTheme) {
	set := func(attribute uintptr, value uint32) {
		dwmSetAttribute.Call(h.hwnd, attribute, uintptr(unsafe.Pointer(&value)), 4)
	}
	var dark, text uint32
	if theme.Dark {
		dark, text = 1, 0xffffff
	}
	set(dwmwaUseImmersiveDarkMode, dark)
	set(dwmwaCaptionColor, theme.colorRef())
	set(dwmwaTextColor, text)
}

func (h *hostWindow) bringToFront() {
	if iconic, _, _ := user32.NewProc("IsIconic").Call(h.hwnd); iconic != 0 {
		showWindow.Call(h.hwnd, windows.SW_RESTORE)
	}
	if ok, _, _ := setForegroundWindow.Call(h.hwnd); ok == 0 {
		type flashInfo struct {
			Size    uint32
			Hwnd    uintptr
			Flags   uint32
			Count   uint32
			Timeout uint32
		}
		info := flashInfo{Hwnd: h.hwnd, Flags: flashwAll | flashwTimerNoFG, Count: 3}
		info.Size = uint32(unsafe.Sizeof(info))
		user32.NewProc("FlashWindowEx").Call(uintptr(unsafe.Pointer(&info)))
		return
	}
	h.focusWebView()
}

// Windows blocks cross-process SetForegroundWindow unless the foreground process first calls AllowSetForegroundWindow.
func (h *hostWindow) allowForegroundHandoff() {
	user32.NewProc("AllowSetForegroundWindow").Call(asfwAny)
}
