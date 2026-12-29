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

	"github.com/itsarvinddev/tailconnect/internal/protocol"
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

	idcArrow       = 32512
	idcIBeam       = 32513
	idcWait        = 32514
	idcCross       = 32515
	idcUpArrow     = 32516
	idcSizeNWSE    = 32642
	idcSizeNESW    = 32643
	idcSizeWE      = 32644
	idcSizeNS      = 32645
	idcSizeAll     = 32646
	idcNo          = 32648
	idcHand        = 32649
	idcAppStarting = 32650
	idcHelp        = 32651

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

var (
	hwndTopMost = winSignedArg(-1)
	gwlExStyle  = winSignedArg(-20)
)

func winSignedArg(v int) uintptr {
	return uintptr(v)
}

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

type winUIThreadState struct {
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
	prevPtrAt       time.Time
	lastLocalNotify time.Time
	stdCursors      map[uintptr]string
	lastCursorShape string
	dibDC           uintptr
	dibBmp          uintptr
	dibBits         unsafe.Pointer
	dibW, dibH      int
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
	onLocalMouseGuess  func(since time.Time)
	onAction           func(string)
	onCursorShape      func(protocol.CursorShapeEvent)
	onHUDBounds        func(HUDRect)

	ui winUIThreadState
}

var (
	activeWinDriverMu sync.RWMutex
	activeWinDriver   *windowsDriver
)

func NewPlatformDriver() Driver {
	return &windowsDriver{
		ui: winUIThreadState{
			lasers:  make(map[string]*winLaser),
			cursors: make(map[string]*winVirtualCursor),
		},
	}
}

func (d *windowsDriver) SetCallbacks(onStopControl func(), onLocalMouseActive func()) {
	d.mu.Lock()
	d.onStopControl = onStopControl
	d.onLocalMouseActive = onLocalMouseActive
	d.mu.Unlock()
}

func (d *windowsDriver) SetLocalMouseGuessCallback(onGuess func(since time.Time)) {
	d.mu.Lock()
	d.onLocalMouseGuess = onGuess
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
		if cmd.Kind == cmdClearAll || cmd.Kind == cmdClearCursors || cmd.Kind == cmdRemotePointer || (cmd.Kind == cmdHUD && !cmd.Active) {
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
	d.ui.displayRect = DisplayRect{X: 0, Y: 0, Width: int(w), Height: int(h)}

	hInst, _, _ := procGetModuleHandleW.Call(0)
	hudClass, _ := syscall.UTF16PtrFromString("TailConnectWinHUDClass")
	canvasClass, _ := syscall.UTF16PtrFromString("TailConnectWinCanvasClass")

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

	hudTitle, _ := syscall.UTF16PtrFromString("TailConnect Remote Control")
	hudHwnd, _, _ := procCreateWindowExW.Call(
		wsExTopmost|wsExToolWindow|wsExNoActivate,
		uintptr(unsafe.Pointer(hudClass)),
		uintptr(unsafe.Pointer(hudTitle)),
		wsPopup,
		uintptr(max(0, (d.ui.displayRect.Width-470)/2)), 12, 470, 38,
		0, 0, hInst, 0,
	)
	canvasTitle, _ := syscall.UTF16PtrFromString("TailConnect Overlay Canvas")
	canvasHwnd, _, _ := procCreateWindowExW.Call(
		wsExTopmost|wsExLayered|wsExTransparent|wsExToolWindow|wsExNoActivate,
		uintptr(unsafe.Pointer(canvasClass)),
		uintptr(unsafe.Pointer(canvasTitle)),
		wsPopup,
		uintptr(d.ui.displayRect.X), uintptr(d.ui.displayRect.Y),
		uintptr(d.ui.displayRect.Width), uintptr(d.ui.displayRect.Height),
		0, 0, hInst, 0,
	)

	// Win32 WDA_EXCLUDEFROMCAPTURE requires Windows 10 2004+; older builds reject 0x11, so ignore failure.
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
	d.ui.stdCursors = make(map[uintptr]string, 16)
	defs := []struct {
		idc uintptr
		css string
	}{
		{idcArrow, "default"},
		{idcIBeam, "text"},
		{idcWait, "wait"},
		{idcCross, "crosshair"},
		{idcUpArrow, "default"},
		{idcSizeNWSE, "nwse-resize"},
		{idcSizeNESW, "nesw-resize"},
		{idcSizeWE, "ew-resize"},
		{idcSizeNS, "ns-resize"},
		{idcSizeAll, "move"},
		{idcNo, "not-allowed"},
		{idcHand, "pointer"},
		{idcAppStarting, "progress"},
		{idcHelp, "help"},
	}
	for _, item := range defs {
		if h, _, _ := procLoadCursorW.Call(0, item.idc); h != 0 {
			d.ui.stdCursors[h] = item.css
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
			if d.ui.hudActive {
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
		for _, btn := range d.ui.hudButtons {
			if lx >= btn.Rect.Left && lx <= btn.Rect.Right && ly >= btn.Rect.Top && ly <= btn.Rect.Bottom {
				return htClient
			}
		}
		return htCaption
	case wmLButtonUp:
		lx := int32(int16(lParam & 0xffff))
		ly := int32(int16((lParam >> 16) & 0xffff))
		for _, btn := range d.ui.hudButtons {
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
		d.ui.hudHidden = !d.ui.hudHidden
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
	case cmdHUD:
		wasActive := d.ui.hudActive
		d.ui.hudActive = cmd.Active
		d.ui.hudPaused = cmd.Paused
		d.ui.hudControllers = append([]string(nil), cmd.Controllers...)
		d.ui.hudDirect = cmd.DirectRemote
		if d.ui.hudActive && !wasActive {
			d.ui.hudStartedAt = time.Now()
		}
		if !d.ui.hudActive {
			d.ui.hudHidden = false
			d.ui.hudPaused = false
			d.ui.lastRemotePx = nil
			d.ui.prevPtrPx = nil
			d.ui.lastCursorShape = ""
		}
		d.refreshHUDWindow()

	case cmdHUDPassThrough:
		if d.ui.hudActive && d.hudHwnd != 0 {
			d.setHUDPassThrough(true)
			dur := cmd.DurationMs
			if dur < 100 {
				dur = defaultHUDPassThroughMs
			}
			procSetTimer.Call(d.hudHwnd, timerPassthroughID, uintptr(dur), 0)
		}

	case cmdRemotePointer:
		px := float64(d.ui.displayRect.X) + cmd.RemoteX*float64(d.ui.displayRect.Width)
		py := float64(d.ui.displayRect.Y) + cmd.RemoteY*float64(d.ui.displayRect.Height)
		pt := [2]float64{px, py}
		d.ui.lastRemotePx = &pt

	case cmdDisplay:
		if cmd.Display != nil && cmd.Display.Width > 0 && cmd.Display.Height > 0 {
			d.ui.displayRect = *cmd.Display
			if d.canvasHwnd != 0 {
				procSetWindowPos.Call(
					d.canvasHwnd, hwndTopMost,
					uintptr(d.ui.displayRect.X), uintptr(d.ui.displayRect.Y),
					uintptr(d.ui.displayRect.Width), uintptr(d.ui.displayRect.Height),
					swpNoActivate,
				)
			}
			d.refreshHUDWindow()
		}

	case cmdAnnotation:
		if cmd.Annotation != nil {
			d.applyAnnotation(*cmd.Annotation)
			d.ensureCanvasRedraw()
		}

	case cmdCursor:
		if cmd.Cursor != nil {
			c := cmd.Cursor
			aid := c.ActorID
			if aid == "" {
				aid = "remote"
			}
			if !c.Visible || !c.DualMode {
				delete(d.ui.cursors, aid)
			} else {
				r, g, b := parseHexRGB(c.Color)
				d.ui.cursors[aid] = &winVirtualCursor{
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

	case cmdClearCursors:
		clear(d.ui.cursors)
		d.ui.lastRemotePx = nil
		d.ensureCanvasRedraw()

	case cmdClearAll:
		d.ui.hudActive = false
		d.ui.hudHidden = false
		d.ui.hudPaused = false
		d.ui.strokes = nil
		clear(d.ui.lasers)
		clear(d.ui.cursors)
		d.ui.lastRemotePx = nil
		d.ui.prevPtrPx = nil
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
	if !d.ui.hudActive {
		procShowWindow.Call(d.hudHwnd, swHide)
		d.emitHUDBounds()
		return
	}
	w, h := int32(470), int32(38)
	if d.ui.hudHidden {
		w, h = 132, 34
	}
	var wr winRect
	procGetWindowRect.Call(d.hudHwnd, uintptr(unsafe.Pointer(&wr)))
	curW := wr.Right - wr.Left
	x := wr.Left
	y := wr.Top
	if curW <= 0 {
		x = int32(d.ui.displayRect.X + max(0, (d.ui.displayRect.Width-int(w))/2))
		y = int32(d.ui.displayRect.Y + 12)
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
	if !d.ui.hudActive || d.hudHwnd == 0 || d.ui.displayRect.Width <= 0 || d.ui.displayRect.Height <= 0 {
		cb(HUDRect{Visible: false})
		return
	}
	var wr winRect
	procGetWindowRect.Call(d.hudHwnd, uintptr(unsafe.Pointer(&wr)))
	cb(HUDRect{
		X:       float64(int(wr.Left)-d.ui.displayRect.X) / float64(d.ui.displayRect.Width),
		Y:       float64(int(wr.Top)-d.ui.displayRect.Y) / float64(d.ui.displayRect.Height),
		Width:   float64(wr.Right-wr.Left) / float64(d.ui.displayRect.Width),
		Height:  float64(wr.Bottom-wr.Top) / float64(d.ui.displayRect.Height),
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
	if d.ui.hudPaused {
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

	d.ui.hudButtons = d.ui.hudButtons[:0]
	elapsed := "00:00"
	if !d.ui.hudStartedAt.IsZero() {
		secs := max(0, int(time.Since(d.ui.hudStartedAt).Seconds()))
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
		d.ui.hudButtons = append(d.ui.hudButtons, hudButtonHit{Action: action, Rect: rc})
	}

	if d.ui.hudHidden {
		procSetTextColor.Call(hdc, borderCol)
		lbl := "● " + elapsed
		txt, _ := syscall.UTF16PtrFromString(lbl)
		lrc := winRect{Left: 10, Top: 0, Right: 72, Bottom: h}
		procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(txt)), ^uintptr(0), uintptr(unsafe.Pointer(&lrc)), dtVCenter|dtSingleLine)
		drawPillBtn(winRect{Left: 74, Top: 6, Right: w - 8, Bottom: h - 6}, "Show", "toggle_hide", rgbColorRef(45, 52, 68), rgbColorRef(241, 245, 249))
		return
	}

	badge := "REMOTE"
	if d.ui.hudPaused {
		badge = "PAUSED"
	} else if d.ui.hudDirect {
		badge = "DIRECT"
	}
	who := "Remote Control"
	if len(d.ui.hudControllers) > 0 {
		who = strings.Join(d.ui.hudControllers, ", ")
	}
	header := fmt.Sprintf("● %s · %s  %s", badge, who, elapsed)
	procSetTextColor.Call(hdc, rgbColorRef(248, 250, 252))
	hTxt, _ := syscall.UTF16PtrFromString(header)
	hRect := winRect{Left: 14, Top: 0, Right: w - 214, Bottom: h}
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(hTxt)), ^uintptr(0), uintptr(unsafe.Pointer(&hRect)), dtVCenter|dtSingleLine|dtEndEllipsis)

	pauseLabel := "Pause"
	pauseFill := rgbColorRef(42, 48, 62)
	if d.ui.hudPaused {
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
	if !d.ui.hudActive {
		return
	}
	d.pollLocalMouse()
	d.pollCursorShape()
}

func (d *windowsDriver) pollLocalMouse() {
	if d.ui.lastRemotePx == nil {
		return
	}
	var pt winPoint
	if r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); r == 0 {
		return
	}
	px, py := float64(pt.X), float64(pt.Y)
	prev := d.ui.prevPtrPx
	prevAt := d.ui.prevPtrAt
	cur := [2]float64{px, py}
	d.ui.prevPtrPx = &cur
	d.ui.prevPtrAt = time.Now()
	if prev != nil &&
		math.Hypot(px-prev[0], py-prev[1]) > 10.0 &&
		math.Hypot(px-d.ui.lastRemotePx[0], py-d.ui.lastRemotePx[1]) > 28.0 &&
		time.Since(d.ui.lastLocalNotify) > 250*time.Millisecond {
		d.ui.lastLocalNotify = time.Now()
		d.mu.Lock()
		guess := d.onLocalMouseGuess
		cb := d.onLocalMouseActive
		d.mu.Unlock()
		if guess != nil {
			go guess(prevAt)
		} else if cb != nil {
			go cb()
		}
	}
}

func (d *windowsDriver) pollCursorShape() {
	if d.ui.hudPaused {
		return
	}
	var ci winCursorInfo
	ci.Size = uint32(unsafe.Sizeof(ci))
	if r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 {
		return
	}
	css := windowsCursorShape(d.ui.stdCursors, ci.Flags, ci.HCursor)
	if css == d.ui.lastCursorShape {
		return
	}
	d.ui.lastCursorShape = css
	d.mu.Lock()
	cb := d.onCursorShape
	d.mu.Unlock()
	if cb != nil {
		go cb(protocol.CursorShapeEvent{Shape: css})
	}
}

func (d *windowsDriver) applyAnnotation(ev protocol.AnnotationEvent) {
	aid := firstNonEmpty(ev.ActorID, "peer")
	r, g, b := parseHexRGB(ev.Color)
	now := time.Now()
	switch ev.Kind {
	case protocol.AnnotationLaser:
		pt := winLaserPoint{X: clamp01(ev.X), Y: clamp01(ev.Y), At: now}
		entry := d.ui.lasers[aid]
		if entry == nil {
			d.ui.lasers[aid] = &winLaser{Name: firstNonEmpty(ev.ActorName, aid), R: r, G: g, B: b, Points: []winLaserPoint{pt}}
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
			d.ui.strokes = append(d.ui.strokes, winStroke{
				ID:      ev.StrokeID,
				ActorID: aid,
				R:       r,
				G:       g,
				B:       b,
				Points:  [][2]float64{{clamp01(ev.X), clamp01(ev.Y)}},
			})
			if len(d.ui.strokes) > 80 {
				d.ui.strokes = d.ui.strokes[len(d.ui.strokes)-80:]
			}
		}
	case protocol.AnnotationStrokePoint:
		for i := len(d.ui.strokes) - 1; i >= 0; i-- {
			if d.ui.strokes[i].ID == ev.StrokeID && d.ui.strokes[i].ActorID == aid {
				if len(d.ui.strokes[i].Points) < 600 {
					d.ui.strokes[i].Points = append(d.ui.strokes[i].Points, [2]float64{clamp01(ev.X), clamp01(ev.Y)})
				}
				break
			}
		}
	case protocol.AnnotationUndo:
		for i := len(d.ui.strokes) - 1; i >= 0; i-- {
			if d.ui.strokes[i].ActorID == aid {
				d.ui.strokes = append(d.ui.strokes[:i], d.ui.strokes[i+1:]...)
				break
			}
		}
	case protocol.AnnotationClear:
		d.ui.strokes = nil
		clear(d.ui.lasers)
	}
}

func (d *windowsDriver) ensureCanvasRedraw() {
	if d.canvasHwnd == 0 {
		return
	}
	hasContent := len(d.ui.strokes) > 0 || len(d.ui.lasers) > 0 || len(d.ui.cursors) > 0
	if !hasContent {
		procShowWindow.Call(d.canvasHwnd, swHide)
		if d.ui.animTimerOn && d.hudHwnd != 0 {
			procKillTimer.Call(d.hudHwnd, timerAnimID)
			d.ui.animTimerOn = false
		}
		return
	}
	d.renderLayeredCanvas()
	procShowWindow.Call(d.canvasHwnd, swShowNoActivate)
	if (len(d.ui.lasers) > 0 || len(d.ui.cursors) > 0) && !d.ui.animTimerOn && d.hudHwnd != 0 {
		procSetTimer.Call(d.hudHwnd, timerAnimID, 33, 0)
		d.ui.animTimerOn = true
	}
}

func (d *windowsDriver) onAnimTick() {
	now := time.Now()
	for aid, l := range d.ui.lasers {
		kept := l.Points[:0]
		for _, p := range l.Points {
			if now.Sub(p.At) < winLaserTTL {
				kept = append(kept, p)
			}
		}
		if len(kept) == 0 {
			delete(d.ui.lasers, aid)
		} else {
			l.Points = kept
		}
	}
	for aid, c := range d.ui.cursors {
		if now.Sub(c.At) > winCursorTTL {
			delete(d.ui.cursors, aid)
		}
	}
	d.ensureCanvasRedraw()
}

func (d *windowsDriver) releaseDIB() {
	if d.ui.dibBmp != 0 {
		procDeleteObject.Call(d.ui.dibBmp)
		d.ui.dibBmp = 0
	}
	if d.ui.dibDC != 0 {
		procDeleteDC.Call(d.ui.dibDC)
		d.ui.dibDC = 0
	}
	d.ui.dibBits = nil
	d.ui.dibW, d.ui.dibH = 0, 0
}

func topDownDIBHeight(h int) int32 { return -int32(h) }

func (d *windowsDriver) ensureDIB(w, h int) bool {
	if w <= 0 || h <= 0 {
		return false
	}
	if d.ui.dibDC != 0 && d.ui.dibW == w && d.ui.dibH == h && d.ui.dibBits != nil {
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
	bi.Header.Height = topDownDIBHeight(h)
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
	d.ui.dibDC = memDC
	d.ui.dibBmp = bmp
	d.ui.dibBits = bits
	d.ui.dibW = w
	d.ui.dibH = h
	return true
}

func (d *windowsDriver) renderLayeredCanvas() {
	w, h := d.ui.displayRect.Width, d.ui.displayRect.Height
	if !d.ensureDIB(w, h) {
		return
	}
	buf := unsafe.Slice((*uint32)(d.ui.dibBits), w*h)
	clear(buf)

	// Win32 UpdateLayeredWindow AC_SRC_ALPHA requires premultiplied BGRA pixels.
	blendPx := func(x, y int, r, g, b, a uint8) {
		if x < 0 || y < 0 || x >= w || y >= h || a == 0 {
			return
		}
		idx := y*w + x
		if a == 255 {
			buf[idx] = uint32(b) | uint32(g)<<8 | uint32(r)<<16 | uint32(255)<<24
			return
		}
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

	for _, st := range d.ui.strokes {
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

	now := time.Now()
	for _, l := range d.ui.lasers {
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

	for _, c := range d.ui.cursors {
		cx, cy := c.X*float64(w), c.Y*float64(h)
		if c.Clicking {
			drawDisc(cx, cy, 15, c.R, c.G, c.B, 90)
		}
		drawSegment(cx, cy, cx, cy+18, 2.0, 255, 255, 255, 255)
		drawSegment(cx, cy, cx+13, cy+12, 2.0, 255, 255, 255, 255)
		drawSegment(cx, cy+18, cx+6, cy+13, 2.0, 255, 255, 255, 255)
		drawSegment(cx+6, cy+13, cx+13, cy+12, 2.0, 255, 255, 255, 255)
		drawSegment(cx+1, cy+2, cx+1, cy+16, 1.4, c.R, c.G, c.B, 255)
		drawSegment(cx+1, cy+2, cx+11, cy+11, 1.4, c.R, c.G, c.B, 255)
		drawSegment(cx+5, cy+12, cx+9, cy+20, 1.6, c.R, c.G, c.B, 255)
	}

	dstPt := winPoint{X: int32(d.ui.displayRect.X), Y: int32(d.ui.displayRect.Y)}
	srcPt := winPoint{X: 0, Y: 0}
	sz := winSize{CX: int32(w), CY: int32(h)}
	blend := blendFunction{BlendOp: acSrcOver, SourceConstantAlpha: 255, AlphaFormat: acSrcAlpha}
	procUpdateLayeredWindow.Call(
		d.canvasHwnd,
		0,
		uintptr(unsafe.Pointer(&dstPt)),
		uintptr(unsafe.Pointer(&sz)),
		d.ui.dibDC,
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
