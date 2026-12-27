import ApplicationServices
import Cocoa
import CoreGraphics
import Darwin
import Foundation
import WebKit

final class TailConnectAppDelegate: NSObject, NSApplicationDelegate, NSWindowDelegate, WKNavigationDelegate, WKUIDelegate, WKDownloadDelegate, WKScriptMessageHandler {
    private let runtime = NativeRuntimeConfiguration()
    private var dashboardURL: URL { runtime.dashboardURL }
    private var healthURL: URL { dashboardURL.appendingPathComponent("api/health") }

    private var mainWindow: NSWindow?
    private var webView: WKWebView?
    private var statusItem: NSStatusItem?
    private var statusLineItem: NSMenuItem?
    private var signInMenuItem: NSMenuItem?
    private var currentAuthURL: URL?

    private var daemonProcess: Process?
    private var logHandle: FileHandle?
    private var healthTimer: Timer?
    private var hidServer: NativeHIDSocketServer?
    private var hidSocketPath: String?
    private var captureServer: NativeCaptureSocketServer?
    private var captureSocketPath: String?
    private var overlayServer: NativeOverlaySocketServer?
    private var overlaySocketPath: String?
    private var viewerServer: NativeViewerSocketServer?
    private var viewerSocketPath: String?
    private var isQuitting = false
    private let updateShutdownNonce = UUID().uuidString + UUID().uuidString
    private var loadedInitialURL = false
    private var consecutiveRestarts = 0
    private var activeDownloads: [ObjectIdentifier: URL] = [:]
    private var remoteKeyboardActive = false
    private weak var remoteKeyboardWebView: WKWebView?
    private var viewerWindows: [ObjectIdentifier: (window: NSWindow, webView: WKWebView, metalView: NativeMetalVideoView, decoder: NativeVideoToolboxDecoder)] = [:]
    private var localKeyMonitor: Any?
    private var lastMonitoredModifiers: NSEvent.ModifierFlags = []
    private static let keyCodeQ: UInt16 = 0x0C
    private static let keyCodeDelete: UInt16 = 0x33

    func applicationDidFinishLaunching(_ notification: Notification) {
        if let bundleID = Bundle.main.bundleIdentifier {
            let env = ProcessInfo.processInfo.environment
            let isIsolatedInstance =
                !(env["TAILCONNECT_DATA_DIR"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty &&
                !(env["TAILCONNECT_ADDR"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            let ownBundleURL = Bundle.main.bundleURL.standardizedFileURL
            let others = NSRunningApplication.runningApplications(withBundleIdentifier: bundleID)
                .filter { app in
                    guard app.processIdentifier != ProcessInfo.processInfo.processIdentifier else { return false }
                    if isIsolatedInstance {
                        return app.bundleURL?.standardizedFileURL == ownBundleURL
                    }
                    return true
                }
            let waitForSiblings = env["TAILCONNECT_UPDATE_WAIT_SIBLINGS"] == "1"
            let updateStart = waitForSiblings ||
                (!(env["TAILCONNECT_UPDATE_READY_PATH"] ?? "").isEmpty &&
                    (env["TAILCONNECT_UPDATE_READY_NONCE"] ?? "").count == 64)
            if updateStart && !others.isEmpty {
                let deadline = Date().addingTimeInterval(25)
                while others.contains(where: { !$0.isTerminated }) && Date() < deadline {
                    RunLoop.current.run(until: Date().addingTimeInterval(0.05))
                }
                if others.contains(where: { !$0.isTerminated }) {
                    NSLog("TailConnect update startup: previous application has not exited")
                    NSApp.terminate(nil)
                    return
                }
            }
            if !updateStart, let existing = others.first {
                existing.activate(options: [.activateIgnoringOtherApps])
                NSApp.terminate(nil)
                return
            }
        }

        setupMainMenu()
        setupMenuBar()
        startNativeBridges()
        if runtime.isTestApp && (hidServer == nil || captureServer == nil || overlayServer == nil) {
            let alert = NSAlert()
            alert.messageText = "TailConnect Test could not start its local connections"
            alert.informativeText = "Check that the folder is writable and the socket paths are short enough.\n\(runtime.bridgeDirectory.path)"
            alert.runModal()
            NSApp.terminate(nil)
            return
        }
        setupMainWindow()
        ensureDaemonRunningAndLoadWindow()

        healthTimer = Timer.scheduledTimer(withTimeInterval: 4.0, repeats: true) { [weak self] _ in
            self?.refreshHealth()
        }
        scheduleLaunchServicesHandoffIfNeeded()
    }

    // macOS TCC makes directly exec'd updates inherit the exited updater as responsible process, breaking Screen Recording and Accessibility grants until relaunched via LaunchServices.
    static let launchServicesMarker = "TAILCONNECT_OPENED_BY_LAUNCH_SERVICES"
    private var handoffTimer: Timer?

    private func scheduleLaunchServicesHandoffIfNeeded() {
        let env = ProcessInfo.processInfo.environment
        guard env[Self.launchServicesMarker] != "1", !runtime.isTestApp else { return }
        let readyPath = env["TAILCONNECT_UPDATE_READY_PATH"] ?? ""
        let isUpdateStart = !readyPath.isEmpty && (env["TAILCONNECT_UPDATE_READY_NONCE"] ?? "").count == 64
        let isRollbackStart = env["TAILCONNECT_UPDATE_WAIT_SIBLINGS"] == "1"
        guard isUpdateStart || isRollbackStart else { return }
        let transactionPath = URL(fileURLWithPath: readyPath).deletingLastPathComponent().path
        let deadline = Date().addingTimeInterval(120)
        handoffTimer = Timer.scheduledTimer(withTimeInterval: 0.25, repeats: true) { [weak self] timer in
            guard let self, !self.isQuitting, Date() < deadline else {
                timer.invalidate()
                return
            }
            if isUpdateStart && FileManager.default.fileExists(atPath: transactionPath) { return }
            if !isUpdateStart && !self.loadedInitialURL { return }
            timer.invalidate()
            self.handoffTimer = nil
            self.handOffToLaunchServices()
        }
    }

    private func handOffToLaunchServices() {
        guard let bundleID = Bundle.main.bundleIdentifier else { return }
        let ownPID = ProcessInfo.processInfo.processIdentifier
        let existing = Set(NSRunningApplication.runningApplications(withBundleIdentifier: bundleID).map(\.processIdentifier))
        let config = NSWorkspace.OpenConfiguration()
        config.createsNewApplicationInstance = true
        config.activates = NSApp.isActive
        config.environment = ["TAILCONNECT_UPDATE_WAIT_SIBLINGS": "1", Self.launchServicesMarker: "1"]
        NSWorkspace.shared.openApplication(at: Bundle.main.bundleURL, configuration: config) { _, error in
            if let error {
                NSLog("TailConnect update relaunch through Launch Services failed: \(error.localizedDescription)")
            }
        }
        // NSWorkspace.openApplication's completion can wait on the successor while the successor waits for this process to exit, so poll runningApplications.
        let deadline = Date().addingTimeInterval(20)
        Timer.scheduledTimer(withTimeInterval: 0.1, repeats: true) { timer in
            let successor = NSRunningApplication.runningApplications(withBundleIdentifier: bundleID).contains {
                $0.processIdentifier != ownPID && !existing.contains($0.processIdentifier) && !$0.isTerminated
            }
            if successor {
                timer.invalidate()
                NSApp.terminate(nil)
            } else if Date() >= deadline {
                timer.invalidate()
                NSLog("TailConnect update relaunch: no Launch Services instance appeared; staying open")
            }
        }
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        showMainWindow(nil)
        return true
    }

    func applicationWillTerminate(_ notification: Notification) {
        isQuitting = true
        PrivacyScreenController.shared.setEnabled(false)
        if let mon = localKeyMonitor {
            NSEvent.removeMonitor(mon)
            localKeyMonitor = nil
        }
        webView?.configuration.userContentController.removeScriptMessageHandler(forName: "remoteKeyboard")
        healthTimer?.invalidate()
        healthTimer = nil
        stopDaemon()
        for entry in viewerWindows.values {
            entry.decoder.invalidate()
        }
        viewerWindows.removeAll()
        viewerServer?.stop()
        viewerServer = nil
        overlayServer?.stop()
        overlayServer = nil
        captureServer?.stop()
        captureServer = nil
        hidServer?.stop()
        hidServer = nil
        try? logHandle?.close()
        logHandle = nil
    }

    private func startNativeBridges() {
        let dir = runtime.bridgeDirectory
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])

        let hidPath = dir.appendingPathComponent("hid.sock").path
        let hidSrv = NativeHIDSocketServer(socketPath: hidPath)
        if hidSrv.start() {
            hidServer = hidSrv
            hidSocketPath = hidPath
        }

        let capPath = dir.appendingPathComponent("capture.sock").path
        let capSrv = NativeCaptureSocketServer(socketPath: capPath)
        if capSrv.start() {
            captureServer = capSrv
            captureSocketPath = capPath
        }

        let ovPath = dir.appendingPathComponent("overlay.sock").path
        let ovSrv = NativeOverlaySocketServer(socketPath: ovPath, updateNonce: updateShutdownNonce, secureSetup: { [weak self] action, completion in
            guard let self else { completion(false, "Native application is closing"); return }
            guard !self.runtime.isTestApp else {
                completion(false, "Secure Desktop setup is unavailable in TailConnect Test.")
                return
            }
            SecureDesktopSetup.configure(action, completion: completion)
        }, openViewer: { [weak self] url, title in
            self?.openViewerWindow(url: url, title: title) ?? false
        }) { [weak self] in
            self?.isQuitting = true
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.3) {
                NSApp.terminate(nil)
            }
        }
        if ovSrv.start() {
            overlayServer = ovSrv
            overlaySocketPath = ovPath
        }

        let viewerPath = dir.appendingPathComponent("viewer.sock").path
        let viewerSrv = NativeViewerSocketServer(socketPath: viewerPath)
        viewerSrv.onPlaneState = { [weak self] active, codec, hdr, chroma444 in
            self?.broadcastNativeViewerPlaneState(active: active, codec: codec, hdr: hdr, chroma444: chroma444)
        }
        if viewerSrv.start() {
            viewerServer = viewerSrv
            viewerSocketPath = viewerPath
        }
    }

    private func broadcastNativeViewerPlaneState(active: Bool, codec: String, hdr: Bool, chroma444: Bool) {
        let escapedCodec = codec.replacingOccurrences(of: "'", with: "")
        let js: String
        if active {
            js = "window.__tailconnectSetNativeVideo && window.__tailconnectSetNativeVideo({active:true,codec:'\(escapedCodec)',hdr:\(hdr ? "true" : "false"),chroma444:\(chroma444 ? "true" : "false"),transport:'udp-fec'});"
        } else {
            js = "window.__tailconnectSetNativeVideo && window.__tailconnectSetNativeVideo({active:false});"
        }
        for (_, entry) in viewerWindows {
            entry.webView.setValue(!active, forKey: "drawsBackground")
            entry.webView.evaluateJavaScript(js, completionHandler: nil)
        }
    }

    private func setupMainMenu() {
        let mainMenu = NSMenu()

        let appItem = NSMenuItem()
        let appMenu = NSMenu(title: "TailConnect")
        appMenu.addItem(withTitle: "Open TailConnect", action: #selector(showMainWindow(_:)), keyEquivalent: "o")
        appMenu.addItem(NSMenuItem.separator())
        addPermissionItems(to: appMenu)
        appMenu.addItem(NSMenuItem.separator())
        appMenu.addItem(withTitle: "Hide TailConnect", action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
        appMenu.addItem(NSMenuItem.separator())
        appMenu.addItem(withTitle: "Quit TailConnect", action: #selector(quitApp(_:)), keyEquivalent: "q")
        appItem.submenu = appMenu
        mainMenu.addItem(appItem)

        let editItem = NSMenuItem()
        let editMenu = NSMenu(title: "Edit")
        editMenu.addItem(withTitle: "Undo", action: Selector(("undo:")), keyEquivalent: "z")
        editMenu.addItem(withTitle: "Redo", action: Selector(("redo:")), keyEquivalent: "Z")
        editMenu.addItem(NSMenuItem.separator())
        editMenu.addItem(withTitle: "Cut", action: #selector(NSText.cut(_:)), keyEquivalent: "x")
        editMenu.addItem(withTitle: "Copy", action: #selector(NSText.copy(_:)), keyEquivalent: "c")
        editMenu.addItem(withTitle: "Paste", action: #selector(NSText.paste(_:)), keyEquivalent: "v")
        editMenu.addItem(withTitle: "Select All", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a")
        editItem.submenu = editMenu
        mainMenu.addItem(editItem)

        let viewItem = NSMenuItem()
        let viewMenu = NSMenu(title: "View")
        let reloadItem = NSMenuItem(title: "Reload", action: #selector(reloadWebView(_:)), keyEquivalent: "r")
        reloadItem.target = self
        viewMenu.addItem(reloadItem)
        viewItem.submenu = viewMenu
        mainMenu.addItem(viewItem)

        let winItem = NSMenuItem()
        let winMenu = NSMenu(title: "Window")
        winMenu.addItem(withTitle: "Close Window", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        winMenu.addItem(withTitle: "Minimize", action: #selector(NSWindow.performMiniaturize(_:)), keyEquivalent: "m")
        winItem.submenu = winMenu
        mainMenu.addItem(winItem)

        NSApp.mainMenu = mainMenu
    }

    private func makeWebViewConfiguration(dataStore: WKWebsiteDataStore) -> WKWebViewConfiguration {
        let config = WKWebViewConfiguration()
        config.websiteDataStore = dataStore
        config.preferences.javaScriptCanOpenWindowsAutomatically = true
        // WKWebView disables DOM element fullscreen by default unless isElementFullscreenEnabled is set.
        config.preferences.isElementFullscreenEnabled = true
        config.mediaTypesRequiringUserActionForPlayback = []
        config.userContentController.add(self, name: "remoteKeyboard")
        config.userContentController.add(self, name: "tailconnectWindow")
        return config
    }

    private func setupMainWindow() {
        let config = makeWebViewConfiguration(dataStore: .default())

        let wv = WKWebView(frame: .zero, configuration: config)
        wv.navigationDelegate = self
        wv.uiDelegate = self
        wv.allowsBackForwardNavigationGestures = false
        wv.allowsMagnification = false
        wv.allowsLinkPreview = false
        wv.setValue(false, forKey: "drawsBackground")

        let style: NSWindow.StyleMask = [.titled, .closable, .miniaturizable, .resizable]
        let rect = NSRect(x: 0, y: 0, width: 1280, height: 820)
        let window = NSWindow(contentRect: rect, styleMask: style, backing: .buffered, defer: false)
        window.title = "TailConnect"
        window.isMovable = true
        window.collectionBehavior.insert(.fullScreenPrimary)
        window.minSize = NSSize(width: 480, height: 360)
        window.backgroundColor = NSColor(name: nil) { appearance in
            appearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua
                ? NSColor(srgbRed: 8.0 / 255, green: 24.0 / 255, blue: 49.0 / 255, alpha: 1.0)
                : NSColor(srgbRed: 245.0 / 255, green: 248.0 / 255, blue: 1.0, alpha: 1.0)
        }
        window.isReleasedWhenClosed = false
        window.delegate = self
        window.contentView = wv
        window.center()

        let splashHTML = """
        <!doctype html>
        <html><head><meta charset="utf-8"><style>
        body{margin:0;height:100vh;display:flex;flex-direction:column;align-items:center;justify-content:center;
        background:#081831;color:#F1F9FF;font-family:-apple-system,BlinkMacSystemFont,sans-serif;}
        .spin{width:28px;height:28px;border:2.5px solid rgba(241,249,255,.16);border-top-color:#3AF9CE;
        border-radius:50%;animation:s .8s linear infinite;margin-bottom:14px;}
        @keyframes s{to{transform:rotate(360deg)}}
        p{margin:0;font-size:13px;color:#C0D2EE;}
        @media (prefers-color-scheme: light){body{background:#F5F8FF;color:#051935}
        .spin{border-color:rgba(5,25,53,.14);border-top-color:#124FF5}p{color:#405578}}
        @media (prefers-reduced-motion: reduce){.spin{animation-duration:2.4s}}
        </style></head><body><div class="spin"></div><p>Starting TailConnect…</p></body></html>
        """
        wv.loadHTMLString(splashHTML, baseURL: nil)

        mainWindow = window
        webView = wv
        installRemoteKeyboardMonitor()
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
    }

    func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        if message.name == "tailconnectWindow" {
            handleWindowRequest(message)
            return
        }
        guard message.name == "remoteKeyboard" else { return }
        if let dict = message.body as? [String: Any], let active = dict["active"] as? Bool {
            if active {
                remoteKeyboardWebView = message.webView
                remoteKeyboardActive = true
            } else if remoteKeyboardWebView == nil || message.webView === remoteKeyboardWebView {
                remoteKeyboardWebView = nil
                remoteKeyboardActive = false
                lastMonitoredModifiers = []
            }
        }
    }

    private var remoteKeyboardTarget: WKWebView? { remoteKeyboardWebView ?? webView }

    func windowDidResignKey(_ notification: Notification) {
        guard let target = remoteKeyboardTarget, (notification.object as? NSWindow) === target.window else { return }
        if remoteKeyboardActive {
            lastMonitoredModifiers = []
            target.evaluateJavaScript("window.__tailconnectNativeBlur&&window.__tailconnectNativeBlur()", completionHandler: nil)
        }
    }

    private func installRemoteKeyboardMonitor() {
        guard localKeyMonitor == nil else { return }
        localKeyMonitor = NSEvent.addLocalMonitorForEvents(matching: [.keyDown, .keyUp, .flagsChanged]) { [weak self] event in
            guard let self, self.remoteKeyboardActive, let target = self.remoteKeyboardTarget,
                  let win = target.window, event.window === win, win.isKeyWindow else {
                return event
            }
            let flags = event.modifierFlags.intersection([.command, .control, .option, .shift])
            if event.type == .keyDown && event.keyCode == Self.keyCodeQ && flags == [.command] {
                return event
            }
            if event.type == .keyDown && event.keyCode == Self.keyCodeDelete && flags.contains([.control, .option, .shift]) {
                return event
            }
            guard let hid = darwinKeyCodeToHID(event.keyCode) else {
                return event
            }
            let pressed: Bool
            if event.type == .flagsChanged {
                guard let modFlag = darwinModifierFlag(for: event.keyCode) else {
                    return event
                }
                let isNowDown = flags.contains(modFlag)
                let wasDown = self.lastMonitoredModifiers.contains(modFlag)
                self.lastMonitoredModifiers = flags
                if isNowDown == wasDown {
                    return nil
                }
                pressed = isNowDown
            } else {
                pressed = (event.type == .keyDown)
                self.lastMonitoredModifiers = flags
            }
            var mods: [String] = []
            if flags.contains(.control) { mods.append("\"ctrl\"") }
            if flags.contains(.shift) { mods.append("\"shift\"") }
            if flags.contains(.option) { mods.append("\"alt\"") }
            if flags.contains(.command) { mods.append("\"meta\"") }
            let modsJSON = "[" + mods.joined(separator: ",") + "]"
            let js = "window.__tailconnectNativeKey&&window.__tailconnectNativeKey(\(hid),\(pressed ? "true" : "false"),\(modsJSON))"
            target.evaluateJavaScript(js, completionHandler: nil)
            return nil
        }
    }

    func windowShouldClose(_ sender: NSWindow) -> Bool {
        if viewerWindows[ObjectIdentifier(sender)] != nil {
            return true
        }
        sender.orderOut(nil)
        return false
    }

    func windowWillClose(_ notification: Notification) {
        guard let window = notification.object as? NSWindow,
              let entry = viewerWindows.removeValue(forKey: ObjectIdentifier(window)) else { return }
        transitioningWindows.remove(ObjectIdentifier(window))
        let wv = entry.webView
        if remoteKeyboardWebView === wv {
            remoteKeyboardWebView = nil
            remoteKeyboardActive = false
            lastMonitoredModifiers = []
        }
        wv.configuration.userContentController.removeScriptMessageHandler(forName: "remoteKeyboard")
        wv.configuration.userContentController.removeScriptMessageHandler(forName: "tailconnectWindow")
        wv.stopLoading()
        wv.navigationDelegate = nil
        wv.uiDelegate = nil
        entry.decoder.invalidate()
        viewerServer?.attach(decoder: nil)
        // Closing an NSWindow does not fire pagehide in WKWebView, so load empty HTML first.
        wv.loadHTMLString("", baseURL: nil)
        window.contentView = nil
    }

    // WKWebView element fullscreen opens a separate Space from AppKit fullscreen, so toggle NSWindow fullscreen.
    private var transitioningWindows = Set<ObjectIdentifier>()

    private func reportWindowState(_ window: NSWindow) {
        let view: WKWebView? = (window.contentView as? WKWebView) ?? viewerWindows[ObjectIdentifier(window)]?.webView
        guard let view, isLoopbackHost(view.url?.host) else { return }
        let full = window.styleMask.contains(.fullScreen)
        view.evaluateJavaScript("window.dispatchEvent(new CustomEvent('tailconnect-fullscreen',{detail:\(full)}))", completionHandler: nil)
    }

    func windowWillEnterFullScreen(_ notification: Notification) {
        if let w = notification.object as? NSWindow { transitioningWindows.insert(ObjectIdentifier(w)) }
    }

    func windowWillExitFullScreen(_ notification: Notification) {
        windowWillEnterFullScreen(notification)
    }

    private func finishTransition(_ window: NSWindow) {
        transitioningWindows.remove(ObjectIdentifier(window))
        reportWindowState(window)
    }

    func windowDidEnterFullScreen(_ notification: Notification) {
        if let w = notification.object as? NSWindow { finishTransition(w) }
    }

    func windowDidExitFullScreen(_ notification: Notification) {
        if let w = notification.object as? NSWindow { finishTransition(w) }
    }

    func windowDidFailToEnterFullScreen(_ window: NSWindow) { finishTransition(window) }
    func windowDidFailToExitFullScreen(_ window: NSWindow) { finishTransition(window) }

    private func handleWindowRequest(_ message: WKScriptMessage) {
        guard message.frameInfo.isMainFrame,
              let dict = message.body as? [String: Any], let action = dict["action"] as? String,
              let wv = message.webView, isLoopbackHost(wv.url?.host),
              let window = wv.window else { return }
        switch action {
        case "state":
            reportWindowState(window)
        case "toggleFullscreen":
            guard !transitioningWindows.contains(ObjectIdentifier(window)) else { return }
            window.toggleFullScreen(nil)
        case "focus":
            if window.isMiniaturized { window.deminiaturize(nil) }
            window.makeKeyAndOrderFront(nil)
            NSApp.activate(ignoringOtherApps: true)
        default: break
        }
    }

    private func openViewerWindow(url: URL, title: String) -> Bool {
        guard url.scheme == "http" || url.scheme == "https", isLoopbackHost(url.host),
              url.user == nil, url.password == nil else { return false }

        let config = makeWebViewConfiguration(dataStore: webView?.configuration.websiteDataStore ?? .default())

        let wv = WKWebView(frame: .zero, configuration: config)
        wv.navigationDelegate = self
        wv.uiDelegate = self
        wv.allowsBackForwardNavigationGestures = false
        wv.setValue(false, forKey: "drawsBackground")

        let style: NSWindow.StyleMask = [.titled, .closable, .miniaturizable, .resizable]
        let frame = NSRect(x: 0, y: 0, width: 1440, height: 900)
        let window = NSWindow(contentRect: frame, styleMask: style, backing: .buffered, defer: false)
        window.title = title.isEmpty ? "TailConnect" : title
        window.isMovable = true
        window.collectionBehavior.insert(.fullScreenPrimary)
        window.isRestorable = false
        window.isReleasedWhenClosed = false
        window.minSize = NSSize(width: 380, height: 260)
        window.backgroundColor = NSColor(srgbRed: 3.0 / 255, green: 10.0 / 255, blue: 23.0 / 255, alpha: 1.0)
        window.delegate = self

        let container = NSView(frame: frame)
        container.autoresizingMask = [.width, .height]
        let metalView = NativeMetalVideoView(frame: frame)
        metalView.autoresizingMask = [.width, .height]
        wv.frame = frame
        wv.autoresizingMask = [.width, .height]
        container.addSubview(metalView)
        container.addSubview(wv)
        window.contentView = container
        window.center()

        let decoder = NativeVideoToolboxDecoder(view: metalView)
        viewerServer?.attach(decoder: decoder)
        viewerWindows[ObjectIdentifier(window)] = (window, wv, metalView, decoder)
        wv.load(URLRequest(url: url))
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
        return true
    }

    func webViewDidClose(_ webView: WKWebView) {
        guard let window = webView.window, viewerWindows[ObjectIdentifier(window)] != nil else { return }
        window.close()
    }

    func webView(_ webView: WKWebView, decidePolicyFor navigationAction: WKNavigationAction, decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        guard let url = navigationAction.request.url else {
            decisionHandler(.allow)
            return
        }
        if url.scheme == "about" || isLoopbackHost(url.host) {
            if navigationAction.shouldPerformDownload {
                decisionHandler(.download)
            } else {
                decisionHandler(.allow)
            }
            return
        }
        if url.scheme == "http" || url.scheme == "https" {
            NSWorkspace.shared.open(url)
            decisionHandler(.cancel)
            return
        }
        decisionHandler(.allow)
    }

    func webView(_ webView: WKWebView, decidePolicyFor navigationResponse: WKNavigationResponse, decisionHandler: @escaping (WKNavigationResponsePolicy) -> Void) {
        if let http = navigationResponse.response as? HTTPURLResponse,
           let disp = http.value(forHTTPHeaderField: "Content-Disposition"),
           disp.lowercased().contains("attachment") {
            decisionHandler(.download)
            return
        }
        if !navigationResponse.canShowMIMEType {
            decisionHandler(.download)
            return
        }
        decisionHandler(.allow)
    }

    func webView(_ webView: WKWebView, navigationAction: WKNavigationAction, didBecome download: WKDownload) {
        download.delegate = self
    }

    func webView(_ webView: WKWebView, navigationResponse: WKNavigationResponse, didBecome download: WKDownload) {
        download.delegate = self
    }

    func download(_ download: WKDownload, decideDestinationUsing response: URLResponse, suggestedFilename: String, completionHandler: @escaping (URL?) -> Void) {
        let downloadsDir = FileManager.default.urls(for: .downloadsDirectory, in: .userDomainMask).first
            ?? URL(fileURLWithPath: NSHomeDirectory()).appendingPathComponent("Downloads")
        let safeName = suggestedFilename.isEmpty ? "tailconnect-file" : suggestedFilename
        var dest = downloadsDir.appendingPathComponent(safeName)
        var counter = 1
        while FileManager.default.fileExists(atPath: dest.path) {
            let stem = (safeName as NSString).deletingPathExtension
            let ext = (safeName as NSString).pathExtension
            let candidate = ext.isEmpty ? "\(stem) (\(counter))" : "\(stem) (\(counter)).\(ext)"
            dest = downloadsDir.appendingPathComponent(candidate)
            counter += 1
        }
        activeDownloads[ObjectIdentifier(download)] = dest
        completionHandler(dest)
    }

    func downloadDidFinish(_ download: WKDownload) {
        let key = ObjectIdentifier(download)
        let dest = activeDownloads.removeValue(forKey: key)
        if let name = dest?.lastPathComponent,
           let encoded = try? JSONSerialization.data(withJSONObject: ["name": name, "path": dest?.path ?? ""]),
           let json = String(data: encoded, encoding: .utf8) {
            let js = "window.dispatchEvent(new CustomEvent('tailconnect:download-saved',{detail:\(json)}));"
            webView?.evaluateJavaScript(js, completionHandler: nil)
        }
    }

    func download(_ download: WKDownload, didFailWithError error: Error, resumeData: Data?) {
        let key = ObjectIdentifier(download)
        let dest = activeDownloads.removeValue(forKey: key)
        let payload: [String: String] = [
            "name": dest?.lastPathComponent ?? "file",
            "error": error.localizedDescription,
        ]
        if let encoded = try? JSONSerialization.data(withJSONObject: payload),
           let json = String(data: encoded, encoding: .utf8) {
            let js = "window.dispatchEvent(new CustomEvent('tailconnect:download-failed',{detail:\(json)}));"
            webView?.evaluateJavaScript(js, completionHandler: nil)
        }
    }

    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration, for navigationAction: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        if let url = navigationAction.request.url {
            if isLoopbackHost(url.host) {
                webView.load(URLRequest(url: url))
            } else {
                NSWorkspace.shared.open(url)
            }
        }
        return nil
    }

    func webView(_ webView: WKWebView, runOpenPanelWith parameters: WKOpenPanelParameters, initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping ([URL]?) -> Void) {
        let panel = NSOpenPanel()
        panel.canChooseFiles = true
        panel.canChooseDirectories = parameters.allowsDirectories
        panel.allowsMultipleSelection = parameters.allowsMultipleSelection
        if let win = webView.window ?? mainWindow {
            panel.beginSheetModal(for: win) { response in
                completionHandler(response == .OK ? panel.urls : nil)
            }
        } else {
            let response = panel.runModal()
            completionHandler(response == .OK ? panel.urls : nil)
        }
    }

    @available(macOS 12.0, *)
    func webView(_ webView: WKWebView, requestMediaCapturePermissionFor origin: WKSecurityOrigin, initiatedByFrame frame: WKFrameInfo, type: WKMediaCaptureType, decisionHandler: @escaping (WKPermissionDecision) -> Void) {
        if isLoopbackHost(origin.host) {
            decisionHandler(.grant)
        } else {
            decisionHandler(.prompt)
        }
    }

    private func setupMenuBar() {
        let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
        if let button = item.button {
            if let icon = loadStatusBarIcon() {
                button.image = icon
            } else {
                button.title = "TC"
            }
            button.toolTip = "TailConnect — Remote Desktop & Meet"
        }

        let menu = NSMenu()

        let header = NSMenuItem(title: "TailConnect — Starting…", action: nil, keyEquivalent: "")
        header.isEnabled = false
        menu.addItem(header)
        statusLineItem = header

        let signIn = NSMenuItem(title: "Sign in to Tailscale…", action: #selector(openSignInURL(_:)), keyEquivalent: "")
        signIn.target = self
        signIn.isHidden = true
        menu.addItem(signIn)
        signInMenuItem = signIn

        addPermissionItems(to: menu)
        menu.addItem(NSMenuItem.separator())

        let openItem = NSMenuItem(title: "Open TailConnect Window", action: #selector(showMainWindow(_:)), keyEquivalent: "o")
        openItem.target = self
        menu.addItem(openItem)

        let browserItem = NSMenuItem(title: "Open in Browser", action: #selector(openInBrowser(_:)), keyEquivalent: "")
        browserItem.target = self
        menu.addItem(browserItem)

        let logsItem = NSMenuItem(title: "View Logs…", action: #selector(openLogsFolder(_:)), keyEquivalent: "")
        logsItem.target = self
        menu.addItem(logsItem)

        menu.addItem(NSMenuItem.separator())

        let restartItem = NSMenuItem(title: "Restart Engine", action: #selector(restartEngine(_:)), keyEquivalent: "r")
        restartItem.target = self
        menu.addItem(restartItem)

        let quitItem = NSMenuItem(title: "Quit TailConnect", action: #selector(quitApp(_:)), keyEquivalent: "q")
        quitItem.target = self
        menu.addItem(quitItem)

        item.menu = menu
        statusItem = item
    }

    private func loadStatusBarIcon() -> NSImage? {
        if let url = Bundle.main.url(forResource: "tailassist-mark", withExtension: "png"),
           let img = NSImage(contentsOf: url) {
            img.size = NSSize(width: 18, height: 18)
            img.isTemplate = true
            return img
        }
        if let img = NSApp.applicationIconImage?.copy() as? NSImage {
            img.size = NSSize(width: 18, height: 18)
            img.isTemplate = false
            return img
        }
        return nil
    }

    private func ensureDaemonRunningAndLoadWindow() {
        probeHealth { [weak self] payload in
            guard let self else { return }
            if let payload {
                self.updateMenu(with: payload)
                self.loadDashboardIntoWindowOnce()
                return
            }
            self.startDaemon()
            self.waitUntilHealthyAndLoad(attemptsRemaining: 60)
        }
    }

    private func waitUntilHealthyAndLoad(attemptsRemaining: Int) {
        if isQuitting { return }
        probeHealth { [weak self] payload in
            guard let self else { return }
            if let payload {
                self.updateMenu(with: payload)
                self.loadDashboardIntoWindowOnce()
                return
            }
            if attemptsRemaining > 0 {
                DispatchQueue.main.asyncAfter(deadline: .now() + 0.15) { [weak self] in
                    self?.waitUntilHealthyAndLoad(attemptsRemaining: attemptsRemaining - 1)
                }
            } else {
                self.loadDashboardIntoWindowOnce()
            }
        }
    }

    private func loadDashboardIntoWindowOnce() {
        guard !loadedInitialURL else { return }
        loadedInitialURL = true
        webView?.load(URLRequest(url: dashboardURL))
    }

    private func siblingBinaryURL(_ name: String) -> URL? {
        guard let execDir = Bundle.main.executableURL?.deletingLastPathComponent() else {
            return nil
        }
        let bin = execDir.appendingPathComponent(name)
        return FileManager.default.isExecutableFile(atPath: bin.path) ? bin : nil
    }

    private func logsDirectoryURL() -> URL {
        return runtime.logsDirectory
    }

    private func openLogHandle() -> FileHandle? {
        let dir = logsDirectoryURL()
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let logFile = dir.appendingPathComponent("desktop.log")
        if !FileManager.default.fileExists(atPath: logFile.path) {
            FileManager.default.createFile(atPath: logFile.path, contents: nil)
        }
        guard let fh = try? FileHandle(forWritingTo: logFile) else { return nil }
        _ = try? fh.seekToEnd()
        return fh
    }

    private func startDaemon() {
        guard daemonProcess == nil, let binURL = siblingBinaryURL("tailassist-desktop") else { return }

        let proc = Process()
        proc.executableURL = binURL
        proc.arguments = ["--no-open"]

        var env = runtime.daemonEnvironment
        let extraPath = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
        if let existing = env["PATH"], !existing.isEmpty {
            env["PATH"] = existing + ":" + extraPath
        } else {
            env["PATH"] = extraPath
        }
        if hidServer != nil, let sockPath = hidSocketPath {
            env["TAILCONNECT_DARWIN_HID_SOCK"] = sockPath
        } else {
            env.removeValue(forKey: "TAILCONNECT_DARWIN_HID_SOCK")
        }
        if captureServer != nil, let capPath = captureSocketPath {
            env["TAILCONNECT_DARWIN_CAPTURE_SOCK"] = capPath
        } else {
            env.removeValue(forKey: "TAILCONNECT_DARWIN_CAPTURE_SOCK")
        }
        if overlayServer != nil, let ovPath = overlaySocketPath {
            env["TAILCONNECT_DARWIN_OVERLAY_SOCK"] = ovPath
            env["TAILCONNECT_NATIVE_UPDATE_NONCE"] = updateShutdownNonce
        } else {
            env.removeValue(forKey: "TAILCONNECT_DARWIN_OVERLAY_SOCK")
            env.removeValue(forKey: "TAILCONNECT_NATIVE_UPDATE_NONCE")
        }
        if viewerServer != nil, let vPath = viewerSocketPath {
            env["TAILCONNECT_DARWIN_VIEWER_SOCK"] = vPath
        } else {
            env.removeValue(forKey: "TAILCONNECT_DARWIN_VIEWER_SOCK")
        }
        env.removeValue(forKey: "TAILCONNECT_UPDATE_WAIT_SIBLINGS")
        env.removeValue(forKey: Self.launchServicesMarker)
        proc.environment = env

        if let fh = openLogHandle() {
            logHandle = fh
            proc.standardOutput = fh
            proc.standardError = fh
        } else {
            proc.standardOutput = FileHandle.nullDevice
            proc.standardError = FileHandle.nullDevice
        }

        proc.terminationHandler = { [weak self] terminated in
            DispatchQueue.main.async {
                guard let self else { return }
                self.daemonProcess = nil
                PrivacyScreenController.shared.setEnabled(false)
                if self.isQuitting { return }
                self.statusLineItem?.title = "TailConnect — Engine stopped (code \(terminated.terminationStatus))"
                if self.consecutiveRestarts < 3 {
                    self.consecutiveRestarts += 1
                    DispatchQueue.main.asyncAfter(deadline: .now() + 1.5) { [weak self] in
                        guard let self, !self.isQuitting else { return }
                        self.startDaemon()
                    }
                }
            }
        }

        do {
            try proc.run()
            daemonProcess = proc
        } catch {
            statusLineItem?.title = "TailConnect — Failed to start engine"
        }
    }

    private func stopDaemon() {
        guard let proc = daemonProcess else { return }
        daemonProcess = nil
        if proc.isRunning {
            proc.terminate()
            let deadline = Date().addingTimeInterval(2.0)
            while proc.isRunning && Date() < deadline {
                Thread.sleep(forTimeInterval: 0.05)
            }
            if proc.isRunning {
                kill(proc.processIdentifier, SIGKILL)
            }
        }
    }

    private func refreshHealth() {
        probeHealth { [weak self] payload in
            guard let self else { return }
            if let payload {
                self.consecutiveRestarts = 0
                self.updateMenu(with: payload)
                if !self.loadedInitialURL {
                    self.loadDashboardIntoWindowOnce()
                }
            } else {
                self.statusLineItem?.title = "TailConnect — Connecting…"
            }
        }
    }

    private func probeHealth(completion: @escaping (HealthPayload?) -> Void) {
        var req = URLRequest(url: healthURL)
        req.timeoutInterval = 1.5
        URLSession.shared.dataTask(with: req) { data, response, _ in
            guard let http = response as? HTTPURLResponse,
                  http.statusCode == 200,
                  let data,
                  let parsed = try? JSONDecoder().decode(HealthPayload.self, from: data) else {
                DispatchQueue.main.async { completion(nil) }
                return
            }
            DispatchQueue.main.async { completion(parsed) }
        }.resume()
    }

    private func updateMenu(with payload: HealthPayload) {
        let ver = payload.version.map { "v\($0)" } ?? ""

        if let authStr = payload.auth_url, !authStr.isEmpty, let url = URL(string: authStr) {
            currentAuthURL = url
            signInMenuItem?.isHidden = false
            statusLineItem?.title = "TailConnect \(ver) — Sign in required".trimmingCharacters(in: .whitespaces)
            return
        }

        currentAuthURL = nil
        signInMenuItem?.isHidden = true

        if payload.tailnet_ready == true {
            let dns = payload.magic_dns_name ?? "Tailnet Ready"
            let rooms = payload.active_rooms ?? 0
            let suffix = rooms > 0 ? " · \(rooms) active" : ""
            statusLineItem?.title = "TailConnect \(ver) — \(dns)\(suffix)"
        } else if let state = payload.backend_state, !state.isEmpty {
            statusLineItem?.title = "TailConnect \(ver) — \(state)"
        } else {
            statusLineItem?.title = "TailConnect \(ver) — Running"
        }
    }

    @objc private func showMainWindow(_ sender: Any?) {
        if mainWindow == nil {
            setupMainWindow()
            loadDashboardIntoWindowOnce()
        }
        mainWindow?.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
    }

    @objc private func reloadWebView(_ sender: Any?) {
        if webView?.url == nil {
            webView?.load(URLRequest(url: dashboardURL))
        } else {
            webView?.reload()
        }
    }

    @objc private func openInBrowser(_ sender: Any?) {
        NSWorkspace.shared.open(dashboardURL)
    }

    @objc private func openSignInURL(_ sender: Any?) {
        if let url = currentAuthURL {
            NSWorkspace.shared.open(url)
        } else {
            showMainWindow(nil)
        }
    }

    private func addPermissionItems(to menu: NSMenu) {
        for permission in HostPermission.allCases {
            let item = NSMenuItem(title: permission.title, action: #selector(openPermissionSettings(_:)), keyEquivalent: "")
            item.target = self
            item.representedObject = permission
            menu.addItem(item)
        }
    }

    @objc private func openPermissionSettings(_ sender: NSMenuItem) {
        guard let permission = sender.representedObject as? HostPermission else { return }
        permission.requestIfNeeded()
        NSWorkspace.shared.open(permission.settingsURL)
    }

    @objc private func openLogsFolder(_ sender: Any?) {
        let dir = logsDirectoryURL()
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        NSWorkspace.shared.open(dir)
    }

    @objc private func restartEngine(_ sender: Any?) {
        consecutiveRestarts = 0
        loadedInitialURL = false
        PrivacyScreenController.shared.setEnabled(false)
        stopDaemon()
        statusLineItem?.title = "TailConnect — Restarting…"
        startDaemon()
        waitUntilHealthyAndLoad(attemptsRemaining: 50)
    }

    @objc private func quitApp(_ sender: Any?) {
        NSApp.terminate(nil)
    }
}
