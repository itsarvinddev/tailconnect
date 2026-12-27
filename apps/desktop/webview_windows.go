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

// go-webview2 pkg/edge locks the OS thread and initializes COM in init(), which would affect the engine process, so call the immutable WebView2.h COM vtables directly via combridge/webviewloader.
type webObject struct{ vtable *[61]uintptr }

const (
	slotEnvCreateController                         = 3
	slotControllerPutIsVisible                      = 4
	slotControllerPutBounds                         = 6
	slotControllerMoveFocus                         = 12
	slotControllerNotifyParentWindowPositionChanged = 23
	slotControllerClose                             = 24
	slotControllerGetCoreWebView2                   = 25
	slotController2PutDefaultBackgroundColor        = 27
	slotViewGetSettings                             = 3
	slotViewNavigate                                = 5
	slotViewAddNavigationStarting                   = 7
	slotViewAddPermissionRequested                  = 23
	slotViewAddScriptToExecuteOnDocumentCreated     = 27
	slotViewAddWebMessageReceived                   = 34
	slotViewAddNewWindowRequested                   = 44
	slotViewAddDocumentTitleChanged                 = 46
	slotViewGetDocumentTitle                        = 48
	slotViewAddContainsFullScreenElementChanged     = 52
	slotViewGetContainsFullScreenElement            = 54
	slotViewAddWindowCloseRequested                 = 59
	slotSettingsPutIsStatusBarEnabled               = 10
	slotSettingsPutAreDevToolsEnabled               = 12
	slotSettingsPutAreBrowserAcceleratorKeysEnabled = 24
	slotSettingsPutIsPasswordAutosaveEnabled        = 26
	slotSettingsPutIsGeneralAutofillEnabled         = 28
	slotSettingsPutIsPinchZoomEnabled               = 30
	slotSettingsPutIsSwipeNavigationEnabled         = 32
	slotNavArgsGetURI                               = 3
	slotNavArgsPutCancel                            = 8
	slotNewWinArgsGetURI                            = 3
	slotNewWinArgsPutHandled                        = 6
	slotPermArgsGetURI                              = 3
	slotPermArgsGetKind                             = 4
	slotPermArgsPutState                            = 7
	slotMsgArgsGetSource                            = 3
	slotMsgArgsGetWebMessageAsJSON                  = 4

	moveFocusProgrammatic = 0
	permissionStateAllow  = 1
	permissionStateDeny   = 2
)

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

// WebView2 COM event registration AddRefs the callback until controller.Close, so releasing Go's initial reference immediately is safe.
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

	// Set the WebView2 default background before environment creation to avoid a white flash before ICoreWebView2Controller2 is ready.
	_ = os.Setenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR", fmt.Sprintf("FF%06X", h.theme.RGB))
	return webviewloader.CreateCoreWebView2EnvironmentWithOptions(h, webviewloader.WithUserDataFolder(profile)) == nil
}

func (h *hostWindow) requestClose() {
	user32.NewProc("PostMessageW").Call(h.hwnd, wmClose, 0, 0)
}

func (h *hostWindow) EnvironmentCompleted(hr webviewloader.HRESULT, env *webviewloader.ICoreWebView2Environment) webviewloader.HRESULT {
	callback := combridge.New[controllerCreated](h.onController)
	defer callback.Close()
	if hr < 0 || env == nil || !(*webObject)(unsafe.Pointer(env)).call(slotEnvCreateController, h.hwnd, callback.Ref()) {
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
	if !controller.call(slotControllerGetCoreWebView2, uintptr(unsafe.Pointer(&h.view))) || h.view == nil || !h.configureWebView() {
		h.requestClose()
		return
	}
	h.resizeWebView(false)
	// WebView2 AddScriptToExecuteOnDocumentCreated is asynchronous, so wait for its completion callback before Navigate so the initial document receives themeScript.
	callback := combridge.New[scriptInstalled](func(hr uintptr, _ *uint16) {
		if int32(hr) < 0 || !h.view.call(slotViewNavigate, uintptr(unsafe.Pointer(winString(h.request.URL)))) {
			h.requestClose()
			return
		}
		h.show()
	})
	defer callback.Close()
	if !h.view.call(slotViewAddScriptToExecuteOnDocumentCreated, uintptr(unsafe.Pointer(winString(themeScript))), callback.Ref()) {
		h.requestClose()
	}
}

// WebView2 passes COREWEBVIEW2_COLOR by value as packed little-endian {A, R, G, B} bytes.
func (theme windowTheme) webViewColor(alpha byte) uintptr {
	r := (theme.RGB >> 16) & 0xff
	g := (theme.RGB >> 8) & 0xff
	b := theme.RGB & 0xff
	return uintptr(alpha) | uintptr(r)<<8 | uintptr(g)<<16 | uintptr(b)<<24
}

func (h *hostWindow) configureWebView() bool {
	controller2 := h.controller.query("{C979903E-D4CA-4228-92EB-47EE3FA96EAB}")
	if controller2 == nil {
		return false
	}
	defer controller2.unknown().Release()
	if !controller2.call(slotController2PutDefaultBackgroundColor, h.theme.webViewColor(0xff)) {
		return false
	}
	return h.configureWebViewSettings()
}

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
		color = h.theme.webViewColor(0xff)
	}
	controller2.call(slotController2PutDefaultBackgroundColor, color)
}

func (h *hostWindow) configureWebViewSettings() bool {
	var settings *webObject
	if !h.view.call(slotViewGetSettings, uintptr(unsafe.Pointer(&settings))) || settings == nil {
		return false
	}
	defer settings.unknown().Release()
	settings6 := settings.query("{11CB3ACD-9BC8-43B8-83BF-F40753714F87}")
	if settings6 == nil {
		return false
	}
	defer settings6.unknown().Release()
	var devTools uintptr
	if os.Getenv("TAILCONNECT_DEVTOOLS") == "1" {
		devTools = 1
	}
	if !settings6.call(slotSettingsPutIsStatusBarEnabled, 0) ||
		!settings6.call(slotSettingsPutAreDevToolsEnabled, devTools) ||
		!settings6.call(slotSettingsPutAreBrowserAcceleratorKeysEnabled, 0) ||
		!settings6.call(slotSettingsPutIsPasswordAutosaveEnabled, 0) ||
		!settings6.call(slotSettingsPutIsGeneralAutofillEnabled, 0) ||
		!settings6.call(slotSettingsPutIsPinchZoomEnabled, 0) ||
		!settings6.call(slotSettingsPutIsSwipeNavigationEnabled, 0) {
		return false
	}
	return subscribe(h.view, slotViewAddNavigationStarting, navigationStarting(h.onNavigate)) &&
		subscribe(h.view, slotViewAddNewWindowRequested, newWindowRequested(h.onPopup)) &&
		subscribe(h.view, slotViewAddPermissionRequested, permissionRequested(h.onPermission)) &&
		subscribe(h.view, slotViewAddDocumentTitleChanged, titleChanged(h.onTitle)) &&
		subscribe(h.view, slotViewAddContainsFullScreenElementChanged, fullscreenChanged(h.onFullscreen)) &&
		subscribe(h.view, slotViewAddWebMessageReceived, messageReceived(h.onMessage)) &&
		subscribe(h.view, slotViewAddWindowCloseRequested, closeRequested(func(*webObject) { h.requestClose() }))
}

func (h *hostWindow) onNavigate(args *webObject) {
	dest, target := windowRoute(h.request.Origin, args.stringAt(slotNavArgsGetURI), false)
	if dest == currentWindow {
		return
	}
	if !args.call(slotNavArgsPutCancel, 1) {
		h.requestClose()
		return
	}
	if dest == systemBrowser {
		go openDefaultBrowserNative(target)
	}
}

func (h *hostWindow) onPopup(args *webObject) {
	if !args.call(slotNewWinArgsPutHandled, 1) {
		h.requestClose()
		return
	}
	dest, target := windowRoute(h.request.Origin, args.stringAt(slotNewWinArgsGetURI), true)
	switch dest {
	case newViewer:
		go openWindowsWindow(viewerWindow, target)
	case systemBrowser:
		go openDefaultBrowserNative(target)
	}
}

func (h *hostWindow) onPermission(args *webObject) {
	var kind uint32
	state := uintptr(permissionStateDeny)
	if args.call(slotPermArgsGetKind, uintptr(unsafe.Pointer(&kind))) && allowWindowPermission(h.request.Origin, args.stringAt(slotPermArgsGetURI), kind) {
		state = permissionStateAllow
	}
	args.call(slotPermArgsPutState, state)
}

func (h *hostWindow) onTitle(*webObject) {
	title := h.view.stringAt(slotViewGetDocumentTitle)
	if title == "" {
		title = "TailConnect"
	}
	user32.NewProc("SetWindowTextW").Call(h.hwnd, uintptr(unsafe.Pointer(winString(title))))
}

func (h *hostWindow) onFullscreen(*webObject) {
	var fullscreen int32
	if h.view.call(slotViewGetContainsFullScreenElement, uintptr(unsafe.Pointer(&fullscreen))) {
		h.setFullscreen(fullscreen != 0)
	}
}

func (h *hostWindow) onMessage(args *webObject) {
	if !sameWindowOrigin(h.request.Origin, args.stringAt(slotMsgArgsGetSource)) {
		return
	}
	raw := args.stringAt(slotMsgArgsGetWebMessageAsJSON)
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
		c.call(slotControllerPutIsVisible, 0)
		return
	}
	var bounds windowRect
	getClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&bounds)))
	// Windows ARM64 passes the 16-byte RECT to put_Bounds in two registers whereas x64 passes a pointer.
	if runtime.GOARCH == "arm64" {
		words := *(*[2]uintptr)(unsafe.Pointer(&bounds))
		c.call(slotControllerPutBounds, words[0], words[1])
	} else {
		c.call(slotControllerPutBounds, uintptr(unsafe.Pointer(&bounds)))
	}
	c.call(slotControllerPutIsVisible, 1)
}

func (h *hostWindow) focusWebView() {
	if h.controller != nil {
		h.controller.call(slotControllerMoveFocus, moveFocusProgrammatic)
	}
}

func (h *hostWindow) closeWebView() {
	if h.controller != nil {
		c := h.controller
		h.controller = nil
		c.call(slotControllerClose)
		c.unknown().Release()
	}
	if h.view != nil {
		h.view.unknown().Release()
		h.view = nil
	}
}
