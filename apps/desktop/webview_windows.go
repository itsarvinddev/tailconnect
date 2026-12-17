package main

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/combridge"
	"github.com/wailsapp/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

// Use the binding's pure Go loader and reference-counted callback bridge.
// Its higher-level edge package initializes COM and locks the startup thread
// at import time, which would also affect the engine. The slots below are
// from the immutable Win32 WebView2.h interfaces (including IUnknown).
type webObject struct{ vtable *[61]uintptr }

//go:uintptrescapes
func (o *webObject) call(slot int, args ...uintptr) bool {
	hr, _, _ := syscall.SyscallN(o.vtable[slot], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return int32(hr) >= 0
}

func (o *webObject) unknown() *combridge.IUnknownImpl {
	return combridge.IUnknownFromPointer(unsafe.Pointer(o))
}

func (o *webObject) query(iid string) *webObject {
	id, err := windows.GUIDFromString(iid)
	var out *combridge.IUnknownImpl
	if err != nil || o.unknown().QueryInterface(&id, &out) != nil {
		return nil
	}
	return (*webObject)(unsafe.Pointer(out))
}

func (o *webObject) stringAt(slot int) string {
	var text *uint16
	if !o.call(slot, uintptr(unsafe.Pointer(&text))) || text == nil {
		return ""
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(text))
	return windows.UTF16PtrToString(text)
}

// WebView2 holds a COM reference from registration through controller.Close.
// Complete handlers receive an HRESULT and result, events a sender and args.
type controllerCreated func(uintptr, *webObject)
type scriptInstalled func(uintptr, *uint16)
type navigationStarting func(*webObject)
type newWindowRequested func(*webObject)
type permissionRequested func(*webObject)
type titleChanged func(*webObject)
type fullscreenChanged func(*webObject)
type messageReceived func(*webObject)
type closeRequested func(*webObject)

func registerEvent[T ~func(*webObject)](iid string) {
	combridge.RegisterVTable[combridge.IUnknown, T](iid, func(this, _ uintptr, args *webObject) uintptr {
		combridge.Resolve[T](this)(args)
		return 0
	})
}

func subscribe[T ~func(*webObject)](view *webObject, slot int, handler T) bool {
	callback := combridge.New(handler)
	defer callback.Close()
	var token int64
	return view.call(slot, callback.Ref(), uintptr(unsafe.Pointer(&token)))
}

func (h *hostWindow) createWebView(profile string) bool {
	combridge.RegisterVTable[combridge.IUnknown, controllerCreated]("{6C4819F3-C9B7-4260-8127-C9F5BDE7F68C}", func(this, hr uintptr, controller *webObject) uintptr {
		combridge.Resolve[controllerCreated](this)(hr, controller)
		return 0
	})
	combridge.RegisterVTable[combridge.IUnknown, scriptInstalled]("{B99369F3-9B11-47B5-BC6F-8E7895FCEA17}", func(this, hr uintptr, id *uint16) uintptr {
		combridge.Resolve[scriptInstalled](this)(hr, id)
		return 0
	})
	registerEvent[navigationStarting]("{9ADBE429-F36D-432B-9DDC-F8881FBD76E3}")
	registerEvent[newWindowRequested]("{D4C185FE-C81C-4989-97AF-2D3FA7AB5651}")
	registerEvent[permissionRequested]("{15E1C6A3-C72A-4DF3-91D7-D097FBEC6BFD}")
	registerEvent[titleChanged]("{F5F2B923-953E-4042-9F95-F3A118E1AFD4}")
	registerEvent[fullscreenChanged]("{E45D98B1-AFEF-45BE-8BAF-6C7728867F73}")
	registerEvent[messageReceived]("{57213F19-00E6-49FA-8E07-898EA01ECBD2}")
	registerEvent[closeRequested]("{5C19E9E0-092F-486B-AFFA-CA8231913039}")

	// Cover the interval before ICoreWebView2Controller2 is available.
	_ = os.Setenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR", fmt.Sprintf("FF%06X", h.theme.RGB))
	return webviewloader.CreateCoreWebView2EnvironmentWithOptions(h, webviewloader.WithUserDataFolder(profile)) == nil
}

func (h *hostWindow) requestClose() {
	user32.NewProc("PostMessageW").Call(h.hwnd, wmClose, 0, 0)
}

func (h *hostWindow) EnvironmentCompleted(hr webviewloader.HRESULT, env *webviewloader.ICoreWebView2Environment) webviewloader.HRESULT {
	callback := combridge.New[controllerCreated](h.onController)
	defer callback.Close()
	if hr < 0 || env == nil || !(*webObject)(unsafe.Pointer(env)).call(3, h.hwnd, callback.Ref()) { // CreateCoreWebView2Controller
		h.requestClose()
	}
	return 0
}

func (h *hostWindow) onController(hr uintptr, controller *webObject) {
	if int32(hr) < 0 || controller == nil {
		h.requestClose()
		return
	}
	controller.unknown().AddRef()
	h.controller = controller
	if !controller.call(25, uintptr(unsafe.Pointer(&h.view))) || h.view == nil || !h.configureWebView() {
		h.requestClose()
		return
	}
	h.resizeWebView(false)
	// The script registration itself is asynchronous. Navigate only after it
	// completes, so even the initial document reports the correct caption.
	callback := combridge.New[scriptInstalled](func(hr uintptr, _ *uint16) {
		if int32(hr) < 0 || !h.view.call(5, uintptr(unsafe.Pointer(winString(h.request.URL)))) {
			h.requestClose()
			return
		}
		h.show()
	})
	defer callback.Close()
	if !h.view.call(27, uintptr(unsafe.Pointer(winString(themeScript))), callback.Ref()) {
		h.requestClose()
	}
}

func (h *hostWindow) configureWebView() bool {
	controller2 := h.controller.query("{C979903E-D4CA-4228-92EB-47EE3FA96EAB}")
	if controller2 == nil {
		return false
	}
	defer controller2.unknown().Release()
	// COREWEBVIEW2_COLOR is passed by value as four bytes A,R,G,B.
	if !controller2.call(27, 0xff|uintptr(h.theme.colorRef())<<8) {
		return false
	}
	return h.configureWebViewSettings()
}

// setTransparentBackground toggles WebView2's alpha channel to 0 so a native
// D3D11 DXGI FLIP_DISCARD viewer plane can render directly beneath the UI dock.
func (h *hostWindow) setTransparentBackground(transparent bool) {
	if h.controller == nil {
		return
	}
	controller2 := h.controller.query("{C979903E-D4CA-4228-92EB-47EE3FA96EAB}")
	if controller2 == nil {
		return
	}
	defer controller2.unknown().Release()
	var color uintptr
	if !transparent {
		color = 0xff | uintptr(h.theme.colorRef())<<8
	}
	controller2.call(27, color)
}

func (h *hostWindow) configureWebViewSettings() bool {

	var settings *webObject
	if !h.view.call(3, uintptr(unsafe.Pointer(&settings))) || settings == nil {
		return false
	}
	defer settings.unknown().Release()
	settings6 := settings.query("{11CB3ACD-9BC8-43B8-83BF-F40753714F87}")
	if settings6 == nil {
		return false
	}
	defer settings6.unknown().Release()
	var devTools uintptr
	if os.Getenv("TAILASSIST_DEVTOOLS") == "1" {
		devTools = 1
	}
	if !settings6.call(10, 0) || // IsStatusBarEnabled
		!settings6.call(12, devTools) || // AreDevToolsEnabled
		!settings6.call(24, 0) || // AreBrowserAcceleratorKeysEnabled
		!settings6.call(26, 0) || // IsPasswordAutosaveEnabled
		!settings6.call(28, 0) || // IsGeneralAutofillEnabled
		!settings6.call(30, 0) || // IsPinchZoomEnabled
		!settings6.call(32, 0) { // IsSwipeNavigationEnabled
		return false
	}
	// Keep keyboard zoom and the default text-field context menu.
	return subscribe(h.view, 7, navigationStarting(h.onNavigate)) &&
		subscribe(h.view, 44, newWindowRequested(h.onPopup)) &&
		subscribe(h.view, 23, permissionRequested(h.onPermission)) &&
		subscribe(h.view, 46, titleChanged(h.onTitle)) &&
		subscribe(h.view, 52, fullscreenChanged(h.onFullscreen)) &&
		subscribe(h.view, 34, messageReceived(h.onMessage)) &&
		subscribe(h.view, 59, closeRequested(func(*webObject) { h.requestClose() }))
}

func (h *hostWindow) onNavigate(args *webObject) {
	dest, target := windowRoute(h.request.Origin, args.stringAt(3), false)
	if dest == currentWindow {
		return
	}
	if !args.call(8, 1) { // Cancel
		h.requestClose()
		return
	}
	if dest == systemBrowser {
		go openDefaultBrowserNative(target)
	}
}

func (h *hostWindow) onPopup(args *webObject) {
	if !args.call(6, 1) { // Handled, including refused schemes
		h.requestClose()
		return
	}
	dest, target := windowRoute(h.request.Origin, args.stringAt(3), true)
	switch dest {
	case newViewer:
		go openWindowsWindow(viewerWindow, target)
	case systemBrowser:
		go openDefaultBrowserNative(target)
	}
}

func (h *hostWindow) onPermission(args *webObject) {
	var kind uint32
	const allow, deny = 1, 2
	state := uintptr(deny)
	if args.call(4, uintptr(unsafe.Pointer(&kind))) && allowWindowPermission(h.request.Origin, args.stringAt(3), kind) {
		state = allow
	}
	args.call(7, state) // PermissionRequestedEventArgs.State
}

func (h *hostWindow) onTitle(*webObject) {
	title := h.view.stringAt(48)
	if title == "" {
		title = "TailConnect"
	}
	user32.NewProc("SetWindowTextW").Call(h.hwnd, uintptr(unsafe.Pointer(winString(title))))
}

func (h *hostWindow) onFullscreen(*webObject) {
	var fullscreen int32
	if h.view.call(54, uintptr(unsafe.Pointer(&fullscreen))) {
		h.setFullscreen(fullscreen != 0)
	}
}

func (h *hostWindow) onMessage(args *webObject) {
	if !sameWindowOrigin(h.request.Origin, args.stringAt(3)) {
		return
	}
	raw := args.stringAt(4)
	switch parseWindowCommand(raw) {
	case windowCommandFocus:
		h.bringToFront()
		return
	case windowCommandYield:
		h.allowForegroundHandoff()
		return
	}
	if theme, ok := parseWindowTheme(raw); ok {
		h.applyTheme(theme)
	}
}

const themeScript = `(() => {
	if (window !== window.top) return;
	let previous;
	const report = () => {
		const theme = document.documentElement?.dataset.theme;
		const color = document.querySelector('meta[name="theme-color"]')?.content || '';
		if (!theme || previous === theme + color) return;
		previous = theme + color;
		window.chrome.webview.postMessage({theme, color});
	};
	window.addEventListener('DOMContentLoaded', () => {
		report();
		const observer = new MutationObserver(report);
		observer.observe(document.documentElement, {attributes: true, attributeFilter: ['data-theme']});
		observer.observe(document.head, {subtree: true, childList: true, attributes: true, attributeFilter: ['name', 'content']});
	}, {once: true});
})();`

func (h *hostWindow) resizeWebView(minimized bool) {
	c := h.controller
	if c == nil {
		return
	}
	if minimized {
		c.call(4, 0) // IsVisible
		return
	}
	var bounds windowRect
	getClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&bounds)))
	// put_Bounds takes RECT by value. Windows ARM64 passes 16 bytes in
	// two registers, Windows x64 passes a pointer to a copy.
	if runtime.GOARCH == "arm64" {
		words := *(*[2]uintptr)(unsafe.Pointer(&bounds))
		c.call(6, words[0], words[1])
	} else {
		c.call(6, uintptr(unsafe.Pointer(&bounds)))
	}
	c.call(4, 1)
}

func (h *hostWindow) focusWebView() {
	if h.controller != nil {
		h.controller.call(12, 0) // MoveFocus(PROGRAMMATIC)
	}
}

func (h *hostWindow) closeWebView() {
	if h.controller != nil {
		c := h.controller
		h.controller = nil
		c.call(24) // Close releases event subscriptions
		c.unknown().Release()
	}
	if h.view != nil {
		h.view.unknown().Release()
		h.view = nil
	}
}
