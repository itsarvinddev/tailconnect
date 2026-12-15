//go:build windows

package privacy

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	windowsBackendName     = "windows-curtain"
	windowsUnsupportedHint = "Privacy screen requires Windows 10 2004 or newer with WDA_EXCLUDEFROMCAPTURE support"
	windowsCurtainNotice   = "TailConnect Privacy Screen Active — Press Ctrl+Alt+Shift+Backspace or disconnect to restore"

	wsPopup          = 0x80000000
	wsExTopmost      = 0x00000008
	wsExTransparent  = 0x00000020
	wsExToolWindow   = 0x00000080
	wsExLayered      = 0x00080000
	wsExNoActivate   = 0x08000000
	lwaAlpha         = 0x00000002
	wdaExcludeCapt   = 0x00000011
	swShowNoActivate = 4
	swpNoActivate    = 0x0010
	swpShowWindow    = 0x0040
	hwndTopMost      = ^uintptr(0) // -1
	htTransparent    = ^uintptr(0) // -1
	maNoActivate     = 3

	smCXScreen        = 0
	smCYScreen        = 1
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79

	wmDestroy       = 0x0002
	wmPaint         = 0x000F
	wmClose         = 0x0010
	wmEraseBkgnd    = 0x0014
	wmMouseActivate = 0x0021
	wmNCHitTest     = 0x0084

	transparentBk = 1
	dtCenter      = 0x0001
	dtWordBreak   = 0x0010
	dtCalcRect    = 0x0400
	dtNoPrefix    = 0x0800

	fwSemiBold             = 600
	defaultCharset         = 1
	outDefaultPrecis       = 0
	clipDefaultPrecis      = 0
	cleartypeQuality       = 5
	defaultPitchAndFamily  = 0
	errorClassAlreadyExist = 1410
)

var (
	privKernel32 = syscall.NewLazyDLL("kernel32.dll")
	privUser32   = syscall.NewLazyDLL("user32.dll")
	privGdi32    = syscall.NewLazyDLL("gdi32.dll")

	procPrivGetModuleHandleW           = privKernel32.NewProc("GetModuleHandleW")
	procPrivRegisterClassExW           = privUser32.NewProc("RegisterClassExW")
	procPrivCreateWindowExW            = privUser32.NewProc("CreateWindowExW")
	procPrivDestroyWindow              = privUser32.NewProc("DestroyWindow")
	procPrivDefWindowProcW             = privUser32.NewProc("DefWindowProcW")
	procPrivShowWindow                 = privUser32.NewProc("ShowWindow")
	procPrivUpdateWindow               = privUser32.NewProc("UpdateWindow")
	procPrivSetWindowPos               = privUser32.NewProc("SetWindowPos")
	procPrivGetClientRect              = privUser32.NewProc("GetClientRect")
	procPrivSetLayeredWindowAttributes = privUser32.NewProc("SetLayeredWindowAttributes")
	procPrivSetWindowDisplayAffinity   = privUser32.NewProc("SetWindowDisplayAffinity")
	procPrivBeginPaint                 = privUser32.NewProc("BeginPaint")
	procPrivEndPaint                   = privUser32.NewProc("EndPaint")
	procPrivFillRect                   = privUser32.NewProc("FillRect")
	procPrivDrawTextW                  = privUser32.NewProc("DrawTextW")
	procPrivGetMessageW                = privUser32.NewProc("GetMessageW")
	procPrivTranslateMessage           = privUser32.NewProc("TranslateMessage")
	procPrivDispatchMessageW           = privUser32.NewProc("DispatchMessageW")
	procPrivPostMessageW               = privUser32.NewProc("PostMessageW")
	procPrivPostQuitMessage            = privUser32.NewProc("PostQuitMessage")
	procPrivGetSystemMetrics           = privUser32.NewProc("GetSystemMetrics")

	procPrivCreateSolidBrush = privGdi32.NewProc("CreateSolidBrush")
	procPrivCreateFontW      = privGdi32.NewProc("CreateFontW")
	procPrivSelectObject     = privGdi32.NewProc("SelectObject")
	procPrivDeleteObject     = privGdi32.NewProc("DeleteObject")
	procPrivSetBkMode        = privGdi32.NewProc("SetBkMode")
	procPrivSetTextColor     = privGdi32.NewProc("SetTextColor")

	privWndProcOnce sync.Once
	privWndProcPtr  uintptr

	privLayoutMu sync.RWMutex
	privLayout   curtainLayout
)

type curtainLayout struct {
	virtX int32
	virtY int32
	primW int32
	primH int32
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

type windowsDriver struct {
	mu          sync.Mutex
	enabled     bool
	unsupported bool
	hint        string
	hwnd        uintptr
	done        chan struct{}
}

func newPlatformDriver() Driver {
	return &windowsDriver{}
}

func (d *windowsDriver) Status() Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.done != nil {
		select {
		case <-d.done:
			d.enabled = false
			d.hwnd = 0
			d.done = nil
		default:
		}
	}
	if d.unsupported {
		return Status{
			Supported: false,
			Enabled:   false,
			Backend:   windowsBackendName,
			Hint:      d.hint,
		}
	}
	return Status{
		Supported: true,
		Enabled:   d.enabled,
		Backend:   windowsBackendName,
	}
}

func (d *windowsDriver) SetEnabled(enabled bool) error {
	if !enabled {
		return d.disable()
	}
	return d.enable()
}

func (d *windowsDriver) Close() error {
	return d.disable()
}

type startResult struct {
	hwnd        uintptr
	unsupported bool
	err         error
}

func (d *windowsDriver) enable() error {
	d.mu.Lock()
	if d.unsupported {
		hint := d.hint
		d.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrUnsupported, hint)
	}
	if d.done != nil {
		select {
		case <-d.done:
			d.enabled = false
			d.hwnd = 0
			d.done = nil
		default:
			if d.enabled && d.hwnd != 0 {
				d.mu.Unlock()
				return nil
			}
		}
	}
	done := make(chan struct{})
	startCh := make(chan startResult, 1)
	d.mu.Unlock()

	go runWindowsCurtainThread(startCh, done)

	var res startResult
	select {
	case res = <-startCh:
	case <-time.After(3 * time.Second):
		return fmt.Errorf("timed out creating Windows privacy screen window")
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if res.err != nil {
		if res.unsupported {
			d.unsupported = true
			d.hint = windowsUnsupportedHint
		}
		d.enabled = false
		d.hwnd = 0
		d.done = nil
		return res.err
	}
	d.enabled = true
	d.hwnd = res.hwnd
	d.done = done
	return nil
}

func (d *windowsDriver) disable() error {
	d.mu.Lock()
	hwnd := d.hwnd
	done := d.done
	d.enabled = false
	d.hwnd = 0
	d.done = nil
	d.mu.Unlock()

	if hwnd != 0 {
		procPrivPostMessageW.Call(hwnd, wmClose, 0, 0)
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
	return nil
}

func runWindowsCurtainThread(startCh chan<- startResult, done chan struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(done)

	rawVX, _, _ := procPrivGetSystemMetrics.Call(smXVirtualScreen)
	rawVY, _, _ := procPrivGetSystemMetrics.Call(smYVirtualScreen)
	rawVW, _, _ := procPrivGetSystemMetrics.Call(smCXVirtualScreen)
	rawVH, _, _ := procPrivGetSystemMetrics.Call(smCYVirtualScreen)
	rawPW, _, _ := procPrivGetSystemMetrics.Call(smCXScreen)
	rawPH, _, _ := procPrivGetSystemMetrics.Call(smCYScreen)

	vx := int32(rawVX)
	vy := int32(rawVY)
	vw := int32(rawVW)
	vh := int32(rawVH)
	pw := int32(rawPW)
	ph := int32(rawPH)
	if vw <= 0 || vh <= 0 {
		vx, vy = 0, 0
		vw, vh = pw, ph
	}
	if vw <= 0 || vh <= 0 {
		vw, vh = 1920, 1080
	}
	if pw <= 0 || ph <= 0 {
		pw, ph = vw, vh
	}

	privLayoutMu.Lock()
	privLayout = curtainLayout{virtX: vx, virtY: vy, primW: pw, primH: ph}
	privLayoutMu.Unlock()

	hInst, _, _ := procPrivGetModuleHandleW.Call(0)
	className, err := syscall.UTF16PtrFromString("TailAssistPrivacyCurtainClass")
	if err != nil {
		startCh <- startResult{err: err}
		return
	}
	windowTitle, err := syscall.UTF16PtrFromString("TailConnect Privacy Screen")
	if err != nil {
		startCh <- startResult{err: err}
		return
	}

	privWndProcOnce.Do(func() {
		privWndProcPtr = syscall.NewCallback(privacyCurtainWndProc)
	})

	wc := wndClassExW{
		Size:      uint32(unsafe.Sizeof(wndClassExW{})),
		WndProc:   privWndProcPtr,
		Instance:  hInst,
		ClassName: className,
	}
	atom, _, regErr := procPrivRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	if atom == 0 {
		if errno, ok := regErr.(syscall.Errno); !ok || errno != errorClassAlreadyExist {
			startCh <- startResult{err: fmt.Errorf("RegisterClassExW failed: %w", regErr)}
			return
		}
	}

	exStyle := uintptr(wsExTopmost | wsExToolWindow | wsExLayered | wsExTransparent | wsExNoActivate)
	hwnd, _, createErr := procPrivCreateWindowExW.Call(
		exStyle,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(windowTitle)),
		wsPopup,
		uintptr(int(vx)),
		uintptr(int(vy)),
		uintptr(int(vw)),
		uintptr(int(vh)),
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		startCh <- startResult{err: fmt.Errorf("CreateWindowExW failed: %w", createErr)}
		return
	}

	// Set full opacity via layered window attributes before excluding from capture.
	if ret, _, attrErr := procPrivSetLayeredWindowAttributes.Call(hwnd, 0, 255, lwaAlpha); ret == 0 {
		procPrivDestroyWindow.Call(hwnd)
		startCh <- startResult{err: fmt.Errorf("SetLayeredWindowAttributes failed: %w", attrErr)}
		return
	}

	// CRITICAL SAFETY: Verify WDA_EXCLUDEFROMCAPTURE BEFORE showing the curtain.
	// If unsupported (e.g. Windows older than 10 2004), destroy immediately so we
	// NEVER black out the remote viewer's captured stream too.
	if ret, _, _ := procPrivSetWindowDisplayAffinity.Call(hwnd, wdaExcludeCapt); ret == 0 {
		procPrivDestroyWindow.Call(hwnd)
		startCh <- startResult{
			unsupported: true,
			err:         fmt.Errorf("%w: %s", ErrUnsupported, windowsUnsupportedHint),
		}
		return
	}

	procPrivSetWindowPos.Call(
		hwnd,
		hwndTopMost,
		uintptr(int(vx)),
		uintptr(int(vy)),
		uintptr(int(vw)),
		uintptr(int(vh)),
		swpNoActivate|swpShowWindow,
	)
	procPrivShowWindow.Call(hwnd, swShowNoActivate)
	procPrivUpdateWindow.Call(hwnd)

	startCh <- startResult{hwnd: hwnd}

	var msg winMsg
	for {
		ret, _, _ := procPrivGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procPrivTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procPrivDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func privacyCurtainWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmEraseBkgnd:
		return 1
	case wmMouseActivate:
		return maNoActivate
	case wmNCHitTest:
		return htTransparent
	case wmPaint:
		paintPrivacyCurtain(hwnd)
		return 0
	case wmClose:
		procPrivDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		procPrivPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procPrivDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return ret
}

func paintPrivacyCurtain(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procPrivBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procPrivEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	var client winRect
	procPrivGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&client)))

	blackBrush, _, _ := procPrivCreateSolidBrush.Call(0x000000)
	if blackBrush != 0 {
		procPrivFillRect.Call(hdc, uintptr(unsafe.Pointer(&client)), blackBrush)
		procPrivDeleteObject.Call(blackBrush)
	}

	// Center notice text on the primary monitor within the virtual desktop client area.
	privLayoutMu.RLock()
	layout := privLayout
	privLayoutMu.RUnlock()

	target := client
	primLeft := -layout.virtX
	primTop := -layout.virtY
	primRight := primLeft + layout.primW
	primBottom := primTop + layout.primH
	if primLeft >= client.Left && primTop >= client.Top && primRight <= client.Right && primBottom <= client.Bottom && layout.primW > 200 && layout.primH > 100 {
		target = winRect{Left: primLeft, Top: primTop, Right: primRight, Bottom: primBottom}
	}

	face, err := syscall.UTF16PtrFromString("Segoe UI")
	var font, oldFont uintptr
	if err == nil {
		// -22 px height, semi-bold, ClearType quality.
		negHeight := -int32(22)
		font, _, _ = procPrivCreateFontW.Call(
			uintptr(int(negHeight)), 0, 0, 0, fwSemiBold,
			0, 0, 0, defaultCharset, outDefaultPrecis, clipDefaultPrecis,
			cleartypeQuality, defaultPitchAndFamily,
			uintptr(unsafe.Pointer(face)),
		)
		if font != 0 {
			oldFont, _, _ = procPrivSelectObject.Call(hdc, font)
		}
	}
	defer func() {
		if font != 0 {
			if oldFont != 0 {
				procPrivSelectObject.Call(hdc, oldFont)
			}
			procPrivDeleteObject.Call(font)
		}
	}()

	procPrivSetBkMode.Call(hdc, transparentBk)
	// Subtle muted white text (RGB 210, 210, 210 -> COLORREF 0x00D2D2D2).
	procPrivSetTextColor.Call(hdc, 0x00D2D2D2)

	noticePtr, err := syscall.UTF16PtrFromString(windowsCurtainNotice)
	if err != nil {
		return
	}
	marginX := int32(48)
	textRect := winRect{
		Left:   target.Left + marginX,
		Top:    target.Top,
		Right:  target.Right - marginX,
		Bottom: target.Bottom,
	}
	if textRect.Right <= textRect.Left {
		textRect = target
	}
	measure := textRect
	procPrivDrawTextW.Call(
		hdc,
		uintptr(unsafe.Pointer(noticePtr)),
		^uintptr(0), // -1 (null-terminated)
		uintptr(unsafe.Pointer(&measure)),
		dtCenter|dtWordBreak|dtCalcRect|dtNoPrefix,
	)
	textHeight := measure.Bottom - measure.Top
	availHeight := target.Bottom - target.Top
	if textHeight > 0 && availHeight > textHeight {
		textRect.Top = target.Top + (availHeight-textHeight)/2
		textRect.Bottom = textRect.Top + textHeight
	}
	procPrivDrawTextW.Call(
		hdc,
		uintptr(unsafe.Pointer(noticePtr)),
		^uintptr(0),
		uintptr(unsafe.Pointer(&textRect)),
		dtCenter|dtWordBreak|dtNoPrefix,
	)
}
