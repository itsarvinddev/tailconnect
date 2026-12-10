//go:build windows

package overlay

import (
	"fmt"
	"math"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/itsarvinddev/tailassist/internal/protocol"
)

var (
	ovUser32   = syscall.NewLazyDLL("user32.dll")
	ovGdi32    = syscall.NewLazyDLL("gdi32.dll")
	ovKernel32 = syscall.NewLazyDLL("kernel32.dll")

	procGetModuleHandleW      = ovKernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW      = ovUser32.NewProc("RegisterClassExW")
	procCreateWindowExW       = ovUser32.NewProc("CreateWindowExW")
	procDestroyWindow         = ovUser32.NewProc("DestroyWindow")
	procDefWindowProcW        = ovUser32.NewProc("DefWindowProcW")
	procShowWindow            = ovUser32.NewProc("ShowWindow")
	procSetWindowPos          = ovUser32.NewProc("SetWindowPos")
	procGetWindowRect         = ovUser32.NewProc("GetWindowRect")
	procSetWindowRgn          = ovUser32.NewProc("SetWindowRgn")
	procSetWindowLongPtrW     = ovUser32.NewProc("SetWindowLongPtrW")
	procGetWindowLongPtrW     = ovUser32.NewProc("GetWindowLongPtrW")
	procSetWindowDisplayAffin = ovUser32.NewProc("SetWindowDisplayAffinity")
	procUpdateLayeredWindow   = ovUser32.NewProc("UpdateLayeredWindow")
	procInvalidateRect        = ovUser32.NewProc("InvalidateRect")
	procBeginPaint            = ovUser32.NewProc("BeginPaint")
	procEndPaint              = ovUser32.NewProc("EndPaint")
	procGetDC                 = ovUser32.NewProc("GetDC")
	procReleaseDC             = ovUser32.NewProc("ReleaseDC")
	procGetMessageW           = ovUser32.NewProc("GetMessageW")
	procTranslateMessage      = ovUser32.NewProc("TranslateMessage")
	procDispatchMessageW      = ovUser32.NewProc("DispatchMessageW")
	procPostMessageW          = ovUser32.NewProc("PostMessageW")
	procPostQuitMessage       = ovUser32.NewProc("PostQuitMessage")
	procSetTimer              = ovUser32.NewProc("SetTimer")
	procKillTimer             = ovUser32.NewProc("KillTimer")
	procGetSystemMetrics      = ovUser32.NewProc("GetSystemMetrics")
	procGetCursorPos          = ovUser32.NewProc("GetCursorPos")
	procGetCursorInfo         = ovUser32.NewProc("GetCursorInfo")
	procLoadCursorW           = ovUser32.NewProc("LoadCursorW")
	procDrawTextW             = ovUser32.NewProc("DrawTextW")
	procFillRect              = ovUser32.NewProc("FillRect")
	procCreateCompatibleDC    = ovGdi32.NewProc("CreateCompatibleDC")
	procDeleteDC              = ovGdi32.NewProc("DeleteDC")
	procCreateDIBSection      = ovGdi32.NewProc("CreateDIBSection")
	procSelectObject          = ovGdi32.NewProc("SelectObject")
	procDeleteObject          = ovGdi32.NewProc("DeleteObject")
	procCreateSolidBrush      = ovGdi32.NewProc("CreateSolidBrush")
	procCreatePen             = ovGdi32.NewProc("CreatePen")
	procCreateFontW           = ovGdi32.NewProc("CreateFontW")
	procCreateRoundRectRgn    = ovGdi32.NewProc("CreateRoundRectRgn")
	procRoundRect             = ovGdi32.NewProc("RoundRect")
	procSetBkMode             = ovGdi32.NewProc("SetBkMode")
	procSetTextColor          = ovGdi32.NewProc("SetTextColor")
)

const (
	wsPopup           = 0x80000000
	wsExTopmost       = 0x00000008
	wsExTransparent   = 0x00000020
	wsExToolWindow    = 0x00000080
	wsExLayered       = 0x00080000
	wsExNoActivate    = 0x08000000
	swHide            = 0
	swShowNoActivate  = 4
	swpNoActivate     = 0x0010
	swpNoZOrder       = 0x0004
	hwndTopMost       = ^uintptr(0)  // -1
	gwlExStyle        = ^uintptr(19) // -20
	wdaExcludeCapture = 0x00000011
	ulwAlpha          = 0x00000002
	acSrcOver         = 0x00
	acSrcAlpha        = 0x01
	dibRGBColors      = 0
	biRGB             = 0
	psSolid           = 0
	transparentBk     = 1
	dtCenter          = 0x01
	dtVCenter         = 0x04
	dtSingleLine      = 0x20
	dtEndEllipsis     = 0x8000
	htClient          = 1
	htCaption         = 2
	smCXScreen        = 0
	smCYScreen        = 1

	wmDestroy     = 0x0002
	wmMove        = 0x0003
	wmPaint       = 0x000F
	wmNCHitTest   = 0x0084
	wmTimer       = 0x0113
	wmLButtonUp   = 0x0202
	wmAppCmd      = 0x8001
	wmAppShutdown = 0x8002

	timerAnimID        = 1
	timerPollID        = 2
	timerClockID       = 3
	timerPassthroughID = 4

	winLaserTTL  = 1400 * time.Millisecond
	winCursorTTL = 1500 * time.Millisecond
)

type wndClassExW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type winPoint struct {
	X int32
	Y int32
}

type winSize struct {
	CX int32
	CY int32
}

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
}

type paintStruct struct {
	HDC       uintptr
	Erase     int32
	RcPaint   winRect
	Restore   int32
	IncUpdate int32
	RGBRes    [32]byte
}

type blendFunction struct {
	BlendOp             byte
	BlendFlags          byte
	SourceConstantAlpha byte
	AlphaFormat         byte
}

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [1]uint32
}

type winCursorInfo struct {
	Size    uint32
	Flags   uint32
	HCursor uintptr
	Pt      winPoint
}

type hudButtonHit struct {
	Action string
	Rect   winRect
}

type winStroke struct {
	ID      string
	ActorID string
	R, G, B uint8
	Points  [][2]float64
}

type winLaserPoint struct {
	X, Y float64
	At   time.Time
}

type winLaser struct {
	Name    string
	R, G, B uint8
	Points  []winLaserPoint
}

type winVirtualCursor struct {
	Name     string
	R, G, B  uint8
	X, Y     float64
	Clicking bool
	At       time.Time
}

type windowsDriver struct {
	mu                 sync.Mutex
	closed             bool
	started            bool
	uiReady            chan struct{}
	uiDone             chan struct{}
	hudHwnd            uintptr
	canvasHwnd         uintptr
	queue              []Command
	onStopControl      func()
	onLocalMouseActive func()
	onAction           func(string)
	onCursorShape      func(protocol.CursorShapeEvent)
	onHUDBounds        func(HUDRect)

	// UI-thread-only state:
	displayRect     DisplayRect
	hudActive       bool
	hudPaused       bool
	hudHidden       bool
	hudDirect       bool
	hudControllers  []string
	hudStartedAt    time.Time
	hudButtons      []hudButtonHit
	strokes         []winStroke
	lasers          map[string]*winLaser
	cursors         map[string]*winVirtualCursor
	animTimerOn     bool
	lastRemotePx    *[2]float64
	prevPtrPx       *[2]float64
	lastLocalNotify time.Time
	stdCursors      map[uintptr]string
	lastCursorShape string
	dibDC           uintptr
	dibBmp          uintptr
	dibBits         unsafe.Pointer
	dibW, dibH      int
}

var (
	activeWinDriverMu sync.RWMutex
	activeWinDriver   *windowsDriver
)

// NewPlatformDriver returns the native pure-Go Win32 overlay driver providing:
//   - Floating draggable/hideable HUD excluded from capture + remote-click pass-through
//   - Click-through fullscreen per-pixel alpha canvas for laser, strokes & dual virtual cursor
//   - Physical local mouse detection + live system cursor shape streaming (GetCursorInfo)
func NewPlatformDriver() Driver {
	return &windowsDriver{
		lasers:  make(map[string]*winLaser),
		cursors: make(map[string]*winVirtualCursor),
	}
}

func (d *windowsDriver) SetCallbacks(onStopControl func(), onLocalMouseActive func()) {
	d.mu.Lock()
	d.onStopControl = onStopControl
	d.onLocalMouseActive = onLocalMouseActive
	d.mu.Unlock()
}

func (d *windowsDriver) SetActionCallback(onAction func(action string)) {
	d.mu.Lock()
	d.onAction = onAction
	d.mu.Unlock()
}

func (d *windowsDriver) SetCursorShapeCallback(onShape func(protocol.CursorShapeEvent)) {
	d.mu.Lock()
	d.onCursorShape = onShape
	d.mu.Unlock()
}

func (d *windowsDriver) SetHUDBoundsCallback(onBounds func(HUDRect)) {
	d.mu.Lock()
	d.onHUDBounds = onBounds
	d.mu.Unlock()
}

func (d *windowsDriver) Send(cmd Command) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	if !d.started {
		if cmd.Kind == "clear_all" || cmd.Kind == "clear_cursors" || cmd.Kind == "remote_pointer" || (cmd.Kind == "hud" && !cmd.Active) {
			d.mu.Unlock()
			return
		}
		d.started = true
		d.uiReady = make(chan struct{})
		d.uiDone = make(chan struct{})
		go d.runUILoop()
	}
	d.queue = append(d.queue, cmd)
	hwnd := d.hudHwnd
	ready := d.uiReady
	d.mu.Unlock()

	if hwnd == 0 && ready != nil {
		select {
		case <-ready:
			d.mu.Lock()
			hwnd = d.hudHwnd
			d.mu.Unlock()
		case <-time.After(500 * time.Millisecond):
			return
		}
	}
	if hwnd != 0 {
		procPostMessageW.Call(hwnd, wmAppCmd, 0, 0)
	}
}

func (d *windowsDriver) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	hwnd := d.hudHwnd
	done := d.uiDone
	d.mu.Unlock()

	if hwnd != 0 {
		procPostMessageW.Call(hwnd, wmAppShutdown, 0, 0)
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(1500 * time.Millisecond):
		}
	}
	return nil
}

func (d *windowsDriver) runUILoop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(d.uiDone)

	activeWinDriverMu.Lock()
	activeWinDriver = d
	activeWinDriverMu.Unlock()
	defer func() {
		activeWinDriverMu.Lock()
		if activeWinDriver == d {
			activeWinDriver = nil
		}
		activeWinDriverMu.Unlock()
	}()

	d.initStandardCursors()
	w, _, _ := procGetSystemMetrics.Call(smCXScreen)
	h, _, _ := procGetSystemMetrics.Call(smCYScreen)
	if w == 0 || h == 0 {
		w, h = 1920, 1080
	}
	d.displayRect = DisplayRect{X: 0, Y: 0, Width: int(w), Height: int(h)}

	hInst, _, _ := procGetModuleHandleW.Call(0)
	hudClass, _ := syscall.UTF16PtrFromString("TailAssistWinHUDClass")
	canvasClass, _ := syscall.UTF16PtrFromString("TailAssistWinCanvasClass")

	hudWC := wndClassExW{
		Size:      uint32(unsafe.Sizeof(wndClassExW{})),
		WndProc:   syscall.NewCallback(winHUDWndProc),
		Instance:  hInst,
		ClassName: hudClass,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&hudWC)))

	canvasWC := wndClassExW{
		Size:      uint32(unsafe.Sizeof(wndClassExW{})),
		WndProc:   syscall.NewCallback(winCanvasWndProc),
		Instance:  hInst,
		ClassName: canvasClass,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&canvasWC)))

	hudTitle, _ := syscall.UTF16PtrFromString("TailAssist Remote Control")
	hudHwnd, _, _ := procCreateWindowExW.Call(
		wsExTopmost|wsExToolWindow|wsExNoActivate,
		uintptr(unsafe.Pointer(hudClass)),
		uintptr(unsafe.Pointer(hudTitle)),
		wsPopup,
		uintptr(max(0, (d.displayRect.Width-470)/2)), 12, 470, 38,
		0, 0, hInst, 0,
	)
	canvasTitle, _ := syscall.UTF16PtrFromString("TailAssist Overlay Canvas")
	canvasHwnd, _, _ := procCreateWindowExW.Call(
		wsExTopmost|wsExLayered|wsExTransparent|wsExToolWindow|wsExNoActivate,
		uintptr(unsafe.Pointer(canvasClass)),
		uintptr(unsafe.Pointer(canvasTitle)),
		wsPopup,
		uintptr(d.displayRect.X), uintptr(d.displayRect.Y),
		uintptr(d.displayRect.Width), uintptr(d.displayRect.Height),
		0, 0, hInst, 0,
	)

	// Exclude the Floating HUD from DXGI/GDI screen capture (Windows 10 2004+ / 11)
	// so it stays cleanly local-only like macOS, paired with remote-click pass-through.
	if hudHwnd != 0 {
		procSetWindowDisplayAffin.Call(hudHwnd, wdaExcludeCapture)
		procSetTimer.Call(hudHwnd, timerPollID, 75, 0)
		procSetTimer.Call(hudHwnd, timerClockID, 1000, 0)
	}

	d.mu.Lock()
	d.hudHwnd = hudHwnd
	d.canvasHwnd = canvasHwnd
	close(d.uiReady)
	d.mu.Unlock()

	if hudHwnd != 0 {
		procPostMessageW.Call(hudHwnd, wmAppCmd, 0, 0)
	}

	var msg winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	d.releaseDIB()
	if canvasHwnd != 0 {
		procDestroyWindow.Call(canvasHwnd)
	}
	if hudHwnd != 0 {
		procDestroyWindow.Call(hudHwnd)
	}
}

func (d *windowsDriver) initStandardCursors() {
	d.stdCursors = make(map[uintptr]string, 16)
	defs := []struct {
		idc uintptr
		css string
	}{
		{32512, "default"},     // IDC_ARROW
		{32513, "text"},        // IDC_IBEAM
		{32514, "wait"},        // IDC_WAIT
		{32515, "crosshair"},   // IDC_CROSS
		{32516, "default"},     // IDC_UPARROW
		{32642, "nwse-resize"}, // IDC_SIZENWSE
		{32643, "nesw-resize"}, // IDC_SIZENESW
		{32644, "ew-resize"},   // IDC_SIZEWE
		{32645, "ns-resize"},   // IDC_SIZENS
		{32646, "move"},        // IDC_SIZEALL
		{32648, "not-allowed"}, // IDC_NO
		{32649, "pointer"},     // IDC_HAND
		{32650, "progress"},    // IDC_APPSTARTING
		{32651, "help"},        // IDC_HELP
	}
	for _, item := range defs {
		if h, _, _ := procLoadCursorW.Call(0, item.idc); h != 0 {
			d.stdCursors[h] = item.css
		}
	}
}

func getActiveWinDriver() *windowsDriver {
	activeWinDriverMu.RLock()
	d := activeWinDriver
	activeWinDriverMu.RUnlock()
	return d
}

func winCanvasWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return ret
}

func winHUDWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	d := getActiveWinDriver()
	if d == nil {
		ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
		return ret
	}
	switch msg {
	case wmAppCmd:
		d.drainCommands()
		return 0
	case wmAppShutdown:
		procPostQuitMessage.Call(0)
		return 0
	case wmTimer:
		switch wParam {
		case timerAnimID:
			d.onAnimTick()
		case timerPollID:
			d.onPollTick()
		case timerClockID:
			if d.hudActive {
				procInvalidateRect.Call(hwnd, 0, 0)
			}
		case timerPassthroughID:
			procKillTimer.Call(hwnd, timerPassthroughID)
			d.setHUDPassThrough(false)
		}
		return 0
	case wmPaint:
		d.paintHUD(hwnd)
		return 0
	case wmMove:
		d.emitHUDBounds()
		return 0
	case wmNCHitTest:
		x := int32(int16(lParam & 0xffff))
		y := int32(int16((lParam >> 16) & 0xffff))
		var wr winRect
		procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
		lx, ly := x-wr.Left, y-wr.Top
		for _, btn := range d.hudButtons {
			if lx >= btn.Rect.Left && lx <= btn.Rect.Right && ly >= btn.Rect.Top && ly <= btn.Rect.Bottom {
				return htClient
			}
		}
		return htCaption
	case wmLButtonUp:
		lx := int32(int16(lParam & 0xffff))
		ly := int32(int16((lParam >> 16) & 0xffff))
		for _, btn := range d.hudButtons {
			if lx >= btn.Rect.Left && lx <= btn.Rect.Right && ly >= btn.Rect.Top && ly <= btn.Rect.Bottom {
				d.handleHUDButton(btn.Action)
				break
			}
		}
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return ret
}

func (d *windowsDriver) handleHUDButton(action string) {
	if action == "toggle_hide" {
		d.hudHidden = !d.hudHidden
		d.refreshHUDWindow()
		return
	}
	d.mu.Lock()
	stopCb := d.onStopControl
	actionCb := d.onAction
	d.mu.Unlock()
	if action == "stop_control" {
		if stopCb != nil {
			go stopCb()
		}
		return
	}
	if actionCb != nil {
		go actionCb(action)
	}
}

func (d *windowsDriver) drainCommands() {
	d.mu.Lock()
	cmds := d.queue
	d.queue = nil
	d.mu.Unlock()

	for _, cmd := range cmds {
		d.applyCommand(cmd)
	}
}

func (d *windowsDriver) applyCommand(cmd Command) {
	switch cmd.Kind {
	case "hud":
		wasActive := d.hudActive
		d.hudActive = cmd.Active
		d.hudPaused = cmd.Paused
		d.hudControllers = append([]string(nil), cmd.Controllers...)
		d.hudDirect = cmd.DirectRemote
		if d.hudActive && !wasActive {
			d.hudStartedAt = time.Now()
		}
		if !d.hudActive {
			d.hudHidden = false
			d.hudPaused = false
			d.lastRemotePx = nil
			d.prevPtrPx = nil
			d.lastCursorShape = ""
		}
		d.refreshHUDWindow()

	case "hud_passthrough":
		if d.hudActive && d.hudHwnd != 0 {
			d.setHUDPassThrough(true)
			dur := cmd.DurationMs
			if dur < 100 {
				dur = 240
			}
			procSetTimer.Call(d.hudHwnd, timerPassthroughID, uintptr(dur), 0)
		}

	case "remote_pointer":
		px := float64(d.displayRect.X) + cmd.RemoteX*float64(d.displayRect.Width)
		py := float64(d.displayRect.Y) + cmd.RemoteY*float64(d.displayRect.Height)
		pt := [2]float64{px, py}
		d.lastRemotePx = &pt

	case "display":
		if cmd.Display != nil && cmd.Display.Width > 0 && cmd.Display.Height > 0 {
			d.displayRect = *cmd.Display
			if d.canvasHwnd != 0 {
				procSetWindowPos.Call(
					d.canvasHwnd, hwndTopMost,
					uintptr(d.displayRect.X), uintptr(d.displayRect.Y),
					uintptr(d.displayRect.Width), uintptr(d.displayRect.Height),
					swpNoActivate,
				)
			}
			d.refreshHUDWindow()
		}

	case "annotation":
		if cmd.Annotation != nil {
			d.applyAnnotation(*cmd.Annotation)
			d.ensureCanvasRedraw()
		}

	case "cursor":
		if cmd.Cursor != nil {
			c := cmd.Cursor
			aid := c.ActorID
			if aid == "" {
				aid = "remote"
			}
			if !c.Visible || !c.DualMode {
				delete(d.cursors, aid)
			} else {
				r, g, b := parseHexRGB(c.Color)
				d.cursors[aid] = &winVirtualCursor{
					Name:     firstNonEmpty(c.ActorName, aid),
					R:        r,
					G:        g,
					B:        b,
					X:        clamp01(c.X),
					Y:        clamp01(c.Y),
					Clicking: c.Clicking,
					At:       time.Now(),
				}
			}
			d.ensureCanvasRedraw()
		}

	case "clear_cursors":
		clear(d.cursors)
		d.lastRemotePx = nil
		d.ensureCanvasRedraw()

	case "clear_all":
		d.hudActive = false
		d.hudHidden = false
		d.hudPaused = false
		d.strokes = nil
		clear(d.lasers)
		clear(d.cursors)
		d.lastRemotePx = nil
		d.prevPtrPx = nil
		d.refreshHUDWindow()
		d.ensureCanvasRedraw()
	}
}

func (d *windowsDriver) setHUDPassThrough(enabled bool) {
	if d.hudHwnd == 0 {
		return
	}
	ex, _, _ := procGetWindowLongPtrW.Call(d.hudHwnd, gwlExStyle)
	if enabled {
		ex |= wsExTransparent
	} else {
		ex &^= wsExTransparent
	}
	procSetWindowLongPtrW.Call(d.hudHwnd, gwlExStyle, ex)
}

func (d *windowsDriver) refreshHUDWindow() {
	if d.hudHwnd == 0 {
		return
	}
	if !d.hudActive {
		procShowWindow.Call(d.hudHwnd, swHide)
		d.emitHUDBounds()
		return
	}
	w, h := int32(470), int32(38)
	if d.hudHidden {
		w, h = 132, 34
	}
	var wr winRect
	procGetWindowRect.Call(d.hudHwnd, uintptr(unsafe.Pointer(&wr)))
	curW := wr.Right - wr.Left
	x := wr.Left
	y := wr.Top
	if curW <= 0 {
		x = int32(d.displayRect.X + max(0, (d.displayRect.Width-int(w))/2))
		y = int32(d.displayRect.Y + 12)
	} else {
		midX := (wr.Left + wr.Right) / 2
		x = midX - w/2
	}
	procSetWindowPos.Call(d.hudHwnd, hwndTopMost, uintptr(x), uintptr(y), uintptr(w), uintptr(h), swpNoActivate)
	rgn, _, _ := procCreateRoundRectRgn.Call(0, 0, uintptr(w+1), uintptr(h+1), uintptr(h), uintptr(h))
	if rgn != 0 {
		procSetWindowRgn.Call(d.hudHwnd, rgn, 1)
	}
	procShowWindow.Call(d.hudHwnd, swShowNoActivate)
	procInvalidateRect.Call(d.hudHwnd, 0, 1)
	d.emitHUDBounds()
}

func (d *windowsDriver) emitHUDBounds() {
	d.mu.Lock()
	cb := d.onHUDBounds
	d.mu.Unlock()
	if cb == nil {
		return
	}
	if !d.hudActive || d.hudHwnd == 0 || d.displayRect.Width <= 0 || d.displayRect.Height <= 0 {
		cb(HUDRect{Visible: false})
		return
	}
	var wr winRect
	procGetWindowRect.Call(d.hudHwnd, uintptr(unsafe.Pointer(&wr)))
	cb(HUDRect{
		X:       float64(int(wr.Left)-d.displayRect.X) / float64(d.displayRect.Width),
		Y:       float64(int(wr.Top)-d.displayRect.Y) / float64(d.displayRect.Height),
		Width:   float64(wr.Right-wr.Left) / float64(d.displayRect.Width),
		Height:  float64(wr.Bottom-wr.Top) / float64(d.displayRect.Height),
		Visible: true,
	})
}

func rgbColorRef(r, g, b uint8) uintptr {
	return uintptr(uint32(r) | uint32(g)<<8 | uint32(b)<<16)
}

func (d *windowsDriver) paintHUD(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	var wr winRect
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
	w := wr.Right - wr.Left
	h := wr.Bottom - wr.Top

	bgCol := rgbColorRef(15, 18, 26)
	borderCol := rgbColorRef(245, 158, 11)
	if d.hudPaused {
		bgCol = rgbColorRef(15, 23, 38)
		borderCol = rgbColorRef(56, 189, 248)
	}
	bgBrush, _, _ := procCreateSolidBrush.Call(bgCol)
	borderPen, _, _ := procCreatePen.Call(psSolid, 2, borderCol)
	oldBrush, _, _ := procSelectObject.Call(hdc, bgBrush)
	oldPen, _, _ := procSelectObject.Call(hdc, borderPen)
	procRoundRect.Call(hdc, 0, 0, uintptr(w), uintptr(h), uintptr(h), uintptr(h))
	procSelectObject.Call(hdc, oldBrush)
	procSelectObject.Call(hdc, oldPen)
	procDeleteObject.Call(bgBrush)
	procDeleteObject.Call(borderPen)

	fontFace, _ := syscall.UTF16PtrFromString("Segoe UI")
	font, _, _ := procCreateFontW.Call(uintptr(^uint32(13)), 0, 0, 0, 600, 0, 0, 0, 0, 0, 0, 5, 0, uintptr(unsafe.Pointer(fontFace)))
	oldFont, _, _ := procSelectObject.Call(hdc, font)
	procSetBkMode.Call(hdc, transparentBk)
	defer func() {
		procSelectObject.Call(hdc, oldFont)
		procDeleteObject.Call(font)
	}()

	d.hudButtons = d.hudButtons[:0]
	elapsed := "00:00"
	if !d.hudStartedAt.IsZero() {
		secs := max(0, int(time.Since(d.hudStartedAt).Seconds()))
		elapsed = fmt.Sprintf("%02d:%02d", secs/60, secs%60)
	}

	drawPillBtn := func(rc winRect, label, action string, fill, fg uintptr) {
		b, _, _ := procCreateSolidBrush.Call(fill)
		p, _, _ := procCreatePen.Call(psSolid, 1, fill)
		ob, _, _ := procSelectObject.Call(hdc, b)
		op, _, _ := procSelectObject.Call(hdc, p)
		procRoundRect.Call(hdc, uintptr(rc.Left), uintptr(rc.Top), uintptr(rc.Right), uintptr(rc.Bottom), 18, 18)
		procSelectObject.Call(hdc, ob)
		procSelectObject.Call(hdc, op)
		procDeleteObject.Call(b)
		procDeleteObject.Call(p)

		procSetTextColor.Call(hdc, fg)
		txt, _ := syscall.UTF16PtrFromString(label)
		procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(txt)), ^uintptr(0), uintptr(unsafe.Pointer(&rc)), dtCenter|dtVCenter|dtSingleLine)
		d.hudButtons = append(d.hudButtons, hudButtonHit{Action: action, Rect: rc})
	}

	if d.hudHidden {
		procSetTextColor.Call(hdc, borderCol)
		lbl := "● " + elapsed
		txt, _ := syscall.UTF16PtrFromString(lbl)
		lrc := winRect{Left: 10, Top: 0, Right: 72, Bottom: h}
		procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(txt)), ^uintptr(0), uintptr(unsafe.Pointer(&lrc)), dtVCenter|dtSingleLine)
		drawPillBtn(winRect{Left: 74, Top: 6, Right: w - 8, Bottom: h - 6}, "Show", "toggle_hide", rgbColorRef(45, 52, 68), rgbColorRef(241, 245, 249))
		return
	}

	badge := "REMOTE"
	if d.hudPaused {
		badge = "PAUSED"
	} else if d.hudDirect {
		badge = "DIRECT"
	}
	who := "Remote Control"
	if len(d.hudControllers) > 0 {
		who = strings.Join(d.hudControllers, ", ")
	}
	header := fmt.Sprintf("● %s · %s  %s", badge, who, elapsed)
	procSetTextColor.Call(hdc, rgbColorRef(248, 250, 252))
	hTxt, _ := syscall.UTF16PtrFromString(header)
	hRect := winRect{Left: 14, Top: 0, Right: w - 214, Bottom: h}
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(hTxt)), ^uintptr(0), uintptr(unsafe.Pointer(&hRect)), dtVCenter|dtSingleLine|dtEndEllipsis)

	pauseLabel := "Pause"
	pauseFill := rgbColorRef(42, 48, 62)
	if d.hudPaused {
		pauseLabel = "Resume"
		pauseFill = rgbColorRef(14, 116, 144)
	}
	y1, y2 := int32(7), h-7
	drawPillBtn(winRect{Left: w - 210, Top: y1, Right: w - 156, Bottom: y2}, pauseLabel, "pause_control", pauseFill, rgbColorRef(241, 245, 249))
	drawPillBtn(winRect{Left: w - 152, Top: y1, Right: w - 104, Bottom: y2}, "Clear", "clear_annotations", rgbColorRef(42, 48, 62), rgbColorRef(241, 245, 249))
	drawPillBtn(winRect{Left: w - 100, Top: y1, Right: w - 58, Bottom: y2}, "Hide", "toggle_hide", rgbColorRef(42, 48, 62), rgbColorRef(241, 245, 249))
	drawPillBtn(winRect{Left: w - 54, Top: y1, Right: w - 8, Bottom: y2}, "Stop", "stop_control", rgbColorRef(220, 38, 38), rgbColorRef(255, 255, 255))
}

func (d *windowsDriver) onPollTick() {
	if !d.hudActive {
		return
	}
	// 1. Physical local mouse detection for conflict-free dual-cursor mode.
	if d.lastRemotePx != nil {
		var pt winPoint
		if r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); r != 0 {
			px, py := float64(pt.X), float64(pt.Y)
			prev := d.prevPtrPx
			cur := [2]float64{px, py}
			d.prevPtrPx = &cur
			if prev != nil &&
				math.Hypot(px-prev[0], py-prev[1]) > 10.0 &&
				math.Hypot(px-d.lastRemotePx[0], py-d.lastRemotePx[1]) > 28.0 &&
				time.Since(d.lastLocalNotify) > 250*time.Millisecond {
				d.lastLocalNotify = time.Now()
				d.mu.Lock()
				cb := d.onLocalMouseActive
				d.mu.Unlock()
				if cb != nil {
					go cb()
				}
			}
		}
	}

	// 2. Native Windows cursor shape tracking via GetCursorInfo.
	if !d.hudPaused {
		var ci winCursorInfo
		ci.Size = uint32(unsafe.Sizeof(ci))
		if r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r != 0 && ci.HCursor != 0 {
			css := d.stdCursors[ci.HCursor]
			if css == "" {
				css = "default"
			}
			if css != d.lastCursorShape {
				d.lastCursorShape = css
				d.mu.Lock()
				cb := d.onCursorShape
				d.mu.Unlock()
				if cb != nil {
					go cb(protocol.CursorShapeEvent{Shape: css})
				}
			}
		}
	}
}

func (d *windowsDriver) applyAnnotation(ev protocol.AnnotationEvent) {
	aid := firstNonEmpty(ev.ActorID, "peer")
	r, g, b := parseHexRGB(ev.Color)
	now := time.Now()
	switch ev.Kind {
	case protocol.AnnotationLaser:
		pt := winLaserPoint{X: clamp01(ev.X), Y: clamp01(ev.Y), At: now}
		entry := d.lasers[aid]
		if entry == nil {
			d.lasers[aid] = &winLaser{Name: firstNonEmpty(ev.ActorName, aid), R: r, G: g, B: b, Points: []winLaserPoint{pt}}
		} else {
			entry.Name = firstNonEmpty(ev.ActorName, aid)
			entry.R, entry.G, entry.B = r, g, b
			entry.Points = append(entry.Points, pt)
			if len(entry.Points) > 28 {
				entry.Points = entry.Points[len(entry.Points)-28:]
			}
		}
	case protocol.AnnotationStrokeStart:
		if ev.StrokeID != "" {
			d.strokes = append(d.strokes, winStroke{
				ID:      ev.StrokeID,
				ActorID: aid,
				R:       r,
				G:       g,
				B:       b,
				Points:  [][2]float64{{clamp01(ev.X), clamp01(ev.Y)}},
			})
			if len(d.strokes) > 80 {
				d.strokes = d.strokes[len(d.strokes)-80:]
			}
		}
	case protocol.AnnotationStrokePoint:
		for i := len(d.strokes) - 1; i >= 0; i-- {
			if d.strokes[i].ID == ev.StrokeID && d.strokes[i].ActorID == aid {
				if len(d.strokes[i].Points) < 600 {
					d.strokes[i].Points = append(d.strokes[i].Points, [2]float64{clamp01(ev.X), clamp01(ev.Y)})
				}
				break
			}
		}
	case protocol.AnnotationUndo:
		for i := len(d.strokes) - 1; i >= 0; i-- {
			if d.strokes[i].ActorID == aid {
				d.strokes = append(d.strokes[:i], d.strokes[i+1:]...)
				break
			}
		}
	case protocol.AnnotationClear:
		d.strokes = nil
		clear(d.lasers)
	}
}

func (d *windowsDriver) ensureCanvasRedraw() {
	if d.canvasHwnd == 0 {
		return
	}
	hasContent := len(d.strokes) > 0 || len(d.lasers) > 0 || len(d.cursors) > 0
	if !hasContent {
		procShowWindow.Call(d.canvasHwnd, swHide)
		if d.animTimerOn && d.hudHwnd != 0 {
			procKillTimer.Call(d.hudHwnd, timerAnimID)
			d.animTimerOn = false
		}
		return
	}
	d.renderLayeredCanvas()
	procShowWindow.Call(d.canvasHwnd, swShowNoActivate)
	if (len(d.lasers) > 0 || len(d.cursors) > 0) && !d.animTimerOn && d.hudHwnd != 0 {
		procSetTimer.Call(d.hudHwnd, timerAnimID, 33, 0)
		d.animTimerOn = true
	}
}

func (d *windowsDriver) onAnimTick() {
	now := time.Now()
	for aid, l := range d.lasers {
		kept := l.Points[:0]
		for _, p := range l.Points {
			if now.Sub(p.At) < winLaserTTL {
				kept = append(kept, p)
			}
		}
		if len(kept) == 0 {
			delete(d.lasers, aid)
		} else {
			l.Points = kept
		}
	}
	for aid, c := range d.cursors {
		if now.Sub(c.At) > winCursorTTL {
			delete(d.cursors, aid)
		}
	}
	d.ensureCanvasRedraw()
}

func (d *windowsDriver) releaseDIB() {
	if d.dibBmp != 0 {
		procDeleteObject.Call(d.dibBmp)
		d.dibBmp = 0
	}
	if d.dibDC != 0 {
		procDeleteDC.Call(d.dibDC)
		d.dibDC = 0
	}
	d.dibBits = nil
	d.dibW, d.dibH = 0, 0
}

func (d *windowsDriver) ensureDIB(w, h int) bool {
	if w <= 0 || h <= 0 {
		return false
	}
	if d.dibDC != 0 && d.dibW == w && d.dibH == h && d.dibBits != nil {
		return true
	}
	d.releaseDIB()
	screenDC, _, _ := procGetDC.Call(0)
	memDC, _, _ := procCreateCompatibleDC.Call(screenDC)
	if screenDC != 0 {
		procReleaseDC.Call(0, screenDC)
	}
	if memDC == 0 {
		return false
	}
	var bi bitmapInfo
	bi.Header.Size = uint32(unsafe.Sizeof(bi.Header))
	bi.Header.Width = int32(w)
	bi.Header.Height = -int32(h) // top-down DIB
	bi.Header.Planes = 1
	bi.Header.BitCount = 32
	bi.Header.Compression = biRGB
	var bits unsafe.Pointer
	bmp, _, _ := procCreateDIBSection.Call(memDC, uintptr(unsafe.Pointer(&bi)), dibRGBColors, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		procDeleteDC.Call(memDC)
		return false
	}
	procSelectObject.Call(memDC, bmp)
	d.dibDC = memDC
	d.dibBmp = bmp
	d.dibBits = bits
	d.dibW = w
	d.dibH = h
	return true
}

func (d *windowsDriver) renderLayeredCanvas() {
	w, h := d.displayRect.Width, d.displayRect.Height
	if !d.ensureDIB(w, h) {
		return
	}
	buf := unsafe.Slice((*uint32)(d.dibBits), w*h)
	clear(buf)

	blendPx := func(x, y int, r, g, b, a uint8) {
		if x < 0 || y < 0 || x >= w || y >= h || a == 0 {
			return
		}
		idx := y*w + x
		if a == 255 {
			buf[idx] = uint32(b) | uint32(g)<<8 | uint32(r)<<16 | uint32(255)<<24
			return
		}
		// Premultiplied BGRA alpha-over composite.
		sa := uint32(a)
		inv := 255 - sa
		dst := buf[idx]
		db := dst & 0xff
		dg := (dst >> 8) & 0xff
		dr := (dst >> 16) & 0xff
		da := (dst >> 24) & 0xff
		outB := (uint32(b)*sa + db*inv) / 255
		outG := (uint32(g)*sa + dg*inv) / 255
		outR := (uint32(r)*sa + dr*inv) / 255
		outA := sa + (da*inv)/255
		buf[idx] = outB | outG<<8 | outR<<16 | outA<<24
	}
	drawDisc := func(cx, cy, rad float64, r, g, b, a uint8) {
		ir := int(math.Ceil(rad))
		x0, x1 := int(cx)-ir, int(cx)+ir
		y0, y1 := int(cy)-ir, int(cy)+ir
		r2 := rad * rad
		for py := y0; py <= y1; py++ {
			dy := float64(py) - cy
			for px := x0; px <= x1; px++ {
				dx := float64(px) - cx
				if dx*dx+dy*dy <= r2 {
					blendPx(px, py, r, g, b, a)
				}
			}
		}
	}
	drawSegment := func(x0, y0, x1, y1, rad float64, r, g, b, a uint8) {
		dist := math.Hypot(x1-x0, y1-y0)
		steps := max(1, int(dist/max(1.0, rad*0.5)))
		for i := 0; i <= steps; i++ {
			t := float64(i) / float64(steps)
			drawDisc(x0+(x1-x0)*t, y0+(y1-y0)*t, rad, r, g, b, a)
		}
	}

	// 1. Freehand annotation strokes
	for _, st := range d.strokes {
		for i, pt := range st.Points {
			px, py := pt[0]*float64(w), pt[1]*float64(h)
			if i == 0 {
				drawDisc(px, py, 3.4, 0, 0, 0, 128)
				drawDisc(px, py, 2.0, st.R, st.G, st.B, 245)
			} else {
				ax, ay := st.Points[i-1][0]*float64(w), st.Points[i-1][1]*float64(h)
				drawSegment(ax, ay, px, py, 3.4, 0, 0, 0, 128)
				drawSegment(ax, ay, px, py, 2.0, st.R, st.G, st.B, 245)
			}
		}
	}

	// 2. Laser pointers
	now := time.Now()
	for _, l := range d.lasers {
		for i := 1; i < len(l.Points); i++ {
			age := now.Sub(l.Points[i].At).Seconds()
			alpha := math.Max(0, 1.0-age/winLaserTTL.Seconds())
			if alpha <= 0.02 {
				continue
			}
			ax, ay := l.Points[i-1].X*float64(w), l.Points[i-1].Y*float64(h)
			bx, by := l.Points[i].X*float64(w), l.Points[i].Y*float64(h)
			drawSegment(ax, ay, bx, by, 1.5+alpha*2.2, l.R, l.G, l.B, uint8(alpha*185))
		}
		if len(l.Points) > 0 {
			head := l.Points[len(l.Points)-1]
			ha := math.Max(0, 1.0-now.Sub(head.At).Seconds()/winLaserTTL.Seconds())
			if ha > 0.02 {
				hx, hy := head.X*float64(w), head.Y*float64(h)
				drawDisc(hx, hy, 13, l.R, l.G, l.B, uint8(ha*78))
				drawDisc(hx, hy, 5.5, l.R, l.G, l.B, uint8(ha*255))
				drawDisc(hx, hy, 2.2, 255, 255, 255, uint8(ha*255))
			}
		}
	}

	// 3. Dual-mode virtual remote cursors
	for _, c := range d.cursors {
		cx, cy := c.X*float64(w), c.Y*float64(h)
		if c.Clicking {
			drawDisc(cx, cy, 15, c.R, c.G, c.B, 90)
		}
		// High-contrast vector pointer arrow
		drawSegment(cx, cy, cx, cy+18, 2.0, 255, 255, 255, 255)
		drawSegment(cx, cy, cx+13, cy+12, 2.0, 255, 255, 255, 255)
		drawSegment(cx, cy+18, cx+6, cy+13, 2.0, 255, 255, 255, 255)
		drawSegment(cx+6, cy+13, cx+13, cy+12, 2.0, 255, 255, 255, 255)
		drawSegment(cx+1, cy+2, cx+1, cy+16, 1.4, c.R, c.G, c.B, 255)
		drawSegment(cx+1, cy+2, cx+11, cy+11, 1.4, c.R, c.G, c.B, 255)
		drawSegment(cx+5, cy+12, cx+9, cy+20, 1.6, c.R, c.G, c.B, 255)
	}

	dstPt := winPoint{X: int32(d.displayRect.X), Y: int32(d.displayRect.Y)}
	srcPt := winPoint{X: 0, Y: 0}
	sz := winSize{CX: int32(w), CY: int32(h)}
	blend := blendFunction{BlendOp: acSrcOver, SourceConstantAlpha: 255, AlphaFormat: acSrcAlpha}
	procUpdateLayeredWindow.Call(
		d.canvasHwnd,
		0,
		uintptr(unsafe.Pointer(&dstPt)),
		uintptr(unsafe.Pointer(&sz)),
		d.dibDC,
		uintptr(unsafe.Pointer(&srcPt)),
		0,
		uintptr(unsafe.Pointer(&blend)),
		ulwAlpha,
	)
}

func parseHexRGB(h string) (uint8, uint8, uint8) {
	s := strings.TrimPrefix(strings.TrimSpace(h), "#")
	if len(s) != 6 {
		return 56, 189, 248
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return 56, 189, 248
	}
	return uint8((v >> 16) & 0xff), uint8((v >> 8) & 0xff), uint8(v & 0xff)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
