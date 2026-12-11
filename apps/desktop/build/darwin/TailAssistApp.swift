import ApplicationServices
import AudioToolbox
import Cocoa
import CoreGraphics
import CoreMedia
import CoreVideo
import Darwin
import Foundation
import ScreenCaptureKit
import Security
import ServiceManagement
import VideoToolbox
import WebKit

private struct NativeRuntimeConfiguration {
    let dashboardURL: URL
    let bridgeDirectory: URL
    let logsDirectory: URL

    init(environment: [String: String] = ProcessInfo.processInfo.environment) {
        var dashboard = URL(string: "http://127.0.0.1:7443")!
        if let address = environment["TAILASSIST_ADDR"],
           var components = URLComponents(string: "http://" + address),
           let port = components.port, (1...65535).contains(port),
           components.user == nil, components.password == nil,
           components.path.isEmpty, components.query == nil, components.fragment == nil {
            let host = (components.host ?? "").trimmingCharacters(in: CharacterSet(charactersIn: "[]")).lowercased()
            if ["127.0.0.1", "localhost", "::1", "0.0.0.0", "::"].contains(host) {
                if host == "0.0.0.0" { components.host = "127.0.0.1" }
                if host == "::" { components.host = "[::1]" }
                if let url = components.url { dashboard = url }
            }
        }
        dashboardURL = dashboard
        if let dataDir = environment["TAILASSIST_DATA_DIR"], !dataDir.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            let root = URL(fileURLWithPath: (dataDir as NSString).expandingTildeInPath, isDirectory: true)
            bridgeDirectory = root.appendingPathComponent("native", isDirectory: true)
            logsDirectory = root.appendingPathComponent("logs", isDirectory: true)
        } else {
            let caches = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first
                ?? URL(fileURLWithPath: NSHomeDirectory()).appendingPathComponent("Library/Caches")
            bridgeDirectory = caches.appendingPathComponent("TailAssist", isDirectory: true)
            let library = FileManager.default.urls(for: .libraryDirectory, in: .userDomainMask).first
                ?? URL(fileURLWithPath: NSHomeDirectory()).appendingPathComponent("Library")
            logsDirectory = library.appendingPathComponent("Logs/TailAssist", isDirectory: true)
        }
    }
}

private struct HealthPayload: Decodable {
    let status: String?
    let version: String?
    let mode: String?
    let backend_state: String?
    let tailnet_ready: Bool?
    let magic_dns_name: String?
    let auth_url: String?
    let active_rooms: Int?
    let input_ready: Bool?
}

final class TailAssistAppDelegate: NSObject, NSApplicationDelegate, NSWindowDelegate, WKNavigationDelegate, WKUIDelegate, WKDownloadDelegate, WKScriptMessageHandler {
    private let runtime = NativeRuntimeConfiguration()
    private var dashboardURL: URL { runtime.dashboardURL }
    private var healthURL: URL { dashboardURL.appendingPathComponent("api/health") }

    private var mainWindow: NSWindow?
    private var webView: WKWebView?
    private var statusItem: NSStatusItem?
    private var statusLineItem: NSMenuItem?
    private var signInMenuItem: NSMenuItem?
    private var accessibilityMenuItem: NSMenuItem?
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
    private var isQuitting = false
    private let updateShutdownNonce = UUID().uuidString + UUID().uuidString
    private var loadedInitialURL = false
    private var consecutiveRestarts = 0
    private var activeDownloads: [ObjectIdentifier: URL] = [:]
    private var remoteKeyboardActive = false
    private var localKeyMonitor: Any?
    private var lastMonitoredModifiers: NSEvent.ModifierFlags = []

    func applicationDidFinishLaunching(_ notification: Notification) {
        // Single-instance check: activate existing TailAssist window instead of spawning a second instance.
        if let bundleID = Bundle.main.bundleIdentifier {
            let env = ProcessInfo.processInfo.environment
            let isIsolatedInstance =
                !(env["TAILASSIST_DATA_DIR"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty &&
                !(env["TAILASSIST_ADDR"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            let ownBundleURL = Bundle.main.bundleURL.standardizedFileURL
            let others = NSRunningApplication.runningApplications(withBundleIdentifier: bundleID)
                .filter { app in
                    guard app.processIdentifier != ProcessInfo.processInfo.processIdentifier else { return false }
                    if isIsolatedInstance {
                        return app.bundleURL?.standardizedFileURL == ownBundleURL
                    }
                    return true
                }
            let waitForSiblings = env["TAILASSIST_UPDATE_WAIT_SIBLINGS"] == "1"
            let updateStart = waitForSiblings ||
                (!(env["TAILASSIST_UPDATE_READY_PATH"] ?? "").isEmpty &&
                    (env["TAILASSIST_UPDATE_READY_NONCE"] ?? "").count == 64)
            if updateStart && !others.isEmpty {
                // The updater waits for the engine's exact lifetime pipe. Its
                // enclosing native UI may still be releasing capture/HID sockets.
                // Wait for those specific applications to exit before touching
                // bridge paths or applying the normal single-instance behavior.
                let deadline = Date().addingTimeInterval(25)
                while others.contains(where: { !$0.isTerminated }) && Date() < deadline {
                    RunLoop.current.run(until: Date().addingTimeInterval(0.05))
                }
                if others.contains(where: { !$0.isTerminated }) {
                    NSLog("TailAssist update startup: previous application has not exited")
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
        setupMainWindow()
        ensureDaemonRunningAndLoadWindow()

        healthTimer = Timer.scheduledTimer(withTimeInterval: 4.0, repeats: true) { [weak self] _ in
            self?.refreshHealth()
        }
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        showMainWindow(nil)
        return true
    }

    func applicationWillTerminate(_ notification: Notification) {
        isQuitting = true
        if let mon = localKeyMonitor {
            NSEvent.removeMonitor(mon)
            localKeyMonitor = nil
        }
        webView?.configuration.userContentController.removeScriptMessageHandler(forName: "remoteKeyboard")
        healthTimer?.invalidate()
        healthTimer = nil
        stopDaemon()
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
            self.configureSecureDesktop(action, completion: completion)
        }) { [weak self] in
            // This is an intentional whole-bundle update. Disable crash restart
            // before the Go engine exits and before the helper replaces the app.
            self?.isQuitting = true
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.3) {
                NSApp.terminate(nil)
            }
        }
        if ovSrv.start() {
            overlayServer = ovSrv
            overlaySocketPath = ovPath
        }
    }

    // MARK: - Native Application Menu (enables Cmd+C/V/X/A/Z/R/W/Q inside WKWebView)

    private func setupMainMenu() {
        let mainMenu = NSMenu()

        // App menu
        let appItem = NSMenuItem()
        let appMenu = NSMenu(title: "TailAssist")
        appMenu.addItem(withTitle: "Open TailAssist", action: #selector(showMainWindow(_:)), keyEquivalent: "o")
        appMenu.addItem(NSMenuItem.separator())
        appMenu.addItem(withTitle: "Hide TailAssist", action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
        appMenu.addItem(NSMenuItem.separator())
        appMenu.addItem(withTitle: "Quit TailAssist", action: #selector(quitApp(_:)), keyEquivalent: "q")
        appItem.submenu = appMenu
        mainMenu.addItem(appItem)

        // Edit menu (standard Cocoa responders forward directly into WKWebView)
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

        // View menu
        let viewItem = NSMenuItem()
        let viewMenu = NSMenu(title: "View")
        let reloadItem = NSMenuItem(title: "Reload", action: #selector(reloadWebView(_:)), keyEquivalent: "r")
        reloadItem.target = self
        viewMenu.addItem(reloadItem)
        viewItem.submenu = viewMenu
        mainMenu.addItem(viewItem)

        // Window menu
        let winItem = NSMenuItem()
        let winMenu = NSMenu(title: "Window")
        winMenu.addItem(withTitle: "Close Window", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        winMenu.addItem(withTitle: "Minimize", action: #selector(NSWindow.performMiniaturize(_:)), keyEquivalent: "m")
        winItem.submenu = winMenu
        mainMenu.addItem(winItem)

        NSApp.mainMenu = mainMenu
    }

    // MARK: - Native macOS Window + WKWebView

    private func setupMainWindow() {
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .default()
        config.preferences.javaScriptCanOpenWindowsAutomatically = true
        config.mediaTypesRequiringUserActionForPlayback = []
        config.userContentController.add(self, name: "remoteKeyboard")

        let wv = WKWebView(frame: .zero, configuration: config)
        wv.navigationDelegate = self
        wv.uiDelegate = self
        wv.allowsBackForwardNavigationGestures = false
        wv.setValue(false, forKey: "drawsBackground")

        let style: NSWindow.StyleMask = [.titled, .closable, .miniaturizable, .resizable]
        let rect = NSRect(x: 0, y: 0, width: 1280, height: 820)
        let window = NSWindow(contentRect: rect, styleMask: style, backing: .buffered, defer: false)
        window.title = "TailAssist"
        window.minSize = NSSize(width: 920, height: 600)
        window.backgroundColor = NSColor(calibratedRed: 0.055, green: 0.063, blue: 0.082, alpha: 1.0)
        window.isReleasedWhenClosed = false
        window.delegate = self
        window.contentView = wv
        window.center()

        // Splash screen while the embedded Go + tsnet engine boots (<300ms).
        let splashHTML = """
        <!doctype html>
        <html><head><meta charset="utf-8"><style>
        body{margin:0;height:100vh;display:flex;flex-direction:column;align-items:center;justify-content:center;
        background:#0e1015;color:#e5e7eb;font-family:-apple-system,BlinkMacSystemFont,sans-serif;}
        .spin{width:28px;height:28px;border:2.5px solid rgba(255,255,255,.14);border-top-color:#5b7cfa;
        border-radius:50%;animation:s .8s linear infinite;margin-bottom:14px;}
        @keyframes s{to{transform:rotate(360deg)}}
        p{margin:0;font-size:13px;color:#9ca3af;}
        </style></head><body><div class="spin"></div><p>Starting TailAssist…</p></body></html>
        """
        wv.loadHTMLString(splashHTML, baseURL: nil)

        mainWindow = window
        webView = wv
        installRemoteKeyboardMonitor()
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
    }

    // MARK: - Full Remote Keyboard Capture (bypasses NSMenu Cmd+C/V/X/A/Z/R/W/H/M interception)

    func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        guard message.name == "remoteKeyboard" else { return }
        if let dict = message.body as? [String: Any], let active = dict["active"] as? Bool {
            remoteKeyboardActive = active
            if !active {
                lastMonitoredModifiers = []
            }
        }
    }

    func windowDidResignKey(_ notification: Notification) {
        if remoteKeyboardActive {
            lastMonitoredModifiers = []
            webView?.evaluateJavaScript("window.__tailassistNativeBlur&&window.__tailassistNativeBlur()", completionHandler: nil)
        }
    }

    private func installRemoteKeyboardMonitor() {
        guard localKeyMonitor == nil else { return }
        localKeyMonitor = NSEvent.addLocalMonitorForEvents(matching: [.keyDown, .keyUp, .flagsChanged]) { [weak self] event in
            guard let self, self.remoteKeyboardActive, let win = self.mainWindow, event.window === win, win.isKeyWindow else {
                return event
            }
            let flags = event.modifierFlags.intersection([.command, .control, .option, .shift])
            // Always preserve Cmd+Q (Quit TailAssist) and Ctrl+Opt+Shift+Backspace (Panic Revoke) locally.
            if event.type == .keyDown && event.keyCode == 0x0C && flags == [.command] {
                return event
            }
            if event.type == .keyDown && event.keyCode == 0x33 && flags.contains([.control, .option, .shift]) {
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
            let js = "window.__tailassistNativeKey&&window.__tailassistNativeKey(\(hid),\(pressed ? "true" : "false"),\(modsJSON))"
            self.webView?.evaluateJavaScript(js, completionHandler: nil)
            return nil
        }
    }

    func windowShouldClose(_ sender: NSWindow) -> Bool {
        // Hide to Menu Bar on red close button so active sessions stay alive.
        sender.orderOut(nil)
        return false
    }

    // MARK: - WKNavigationDelegate & WKDownloadDelegate

    private func isLoopbackHost(_ host: String?) -> Bool {
        guard let host else { return false }
        let normalized = host.trimmingCharacters(in: CharacterSet(charactersIn: "[]")).lowercased()
        return normalized == "127.0.0.1" || normalized == "localhost" || normalized == "::1"
    }

    func webView(_ webView: WKWebView, decidePolicyFor navigationAction: WKNavigationAction, decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        guard let url = navigationAction.request.url else {
            decisionHandler(.allow)
            return
        }
        // Keep local TailAssist UI inside the native window; open external links
        // (e.g. Tailscale SSO login) in the system browser.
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
        let safeName = suggestedFilename.isEmpty ? "tailassist-file" : suggestedFilename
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
            let js = "window.dispatchEvent(new CustomEvent('tailassist:download-saved',{detail:\(json)}));"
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
            let js = "window.dispatchEvent(new CustomEvent('tailassist:download-failed',{detail:\(json)}));"
            webView?.evaluateJavaScript(js, completionHandler: nil)
        }
    }

    // MARK: - WKUIDelegate (WebRTC mic/cam, native file picker, external popups)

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
        if let win = mainWindow {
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

    // MARK: - Menu Bar UI

    private func setupMenuBar() {
        let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
        if let button = item.button {
            if let icon = loadStatusBarIcon() {
                button.image = icon
            } else {
                button.title = "TA"
            }
            button.toolTip = "TailAssist — Remote Desktop & Meet"
        }

        let menu = NSMenu()

        let header = NSMenuItem(title: "TailAssist — Starting…", action: nil, keyEquivalent: "")
        header.isEnabled = false
        menu.addItem(header)
        statusLineItem = header

        let signIn = NSMenuItem(title: "Sign in to Tailscale…", action: #selector(openSignInURL(_:)), keyEquivalent: "")
        signIn.target = self
        signIn.isHidden = true
        menu.addItem(signIn)
        signInMenuItem = signIn

        let axItem = NSMenuItem(title: "Enable Remote Control (Accessibility)…", action: #selector(promptAccessibility(_:)), keyEquivalent: "")
        axItem.target = self
        axItem.isHidden = true
        menu.addItem(axItem)
        accessibilityMenuItem = axItem

        menu.addItem(NSMenuItem.separator())

        let openItem = NSMenuItem(title: "Open TailAssist Window", action: #selector(showMainWindow(_:)), keyEquivalent: "o")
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

        let quitItem = NSMenuItem(title: "Quit TailAssist", action: #selector(quitApp(_:)), keyEquivalent: "q")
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

    // MARK: - Managed Go Engine Lifecycle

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

    private func configureSecureDesktop(_ action: String, completion: @escaping (Bool, String?) -> Void) {
        let service = SMAppService.daemon(plistName: "dev.itsarvind.tailassist.unlock.plist")
        let failure: (Error) -> Void = { error in
            let detail = error as NSError
            completion(false, "\(detail.localizedDescription) (\(detail.domain):\(detail.code))")
        }
        switch action {
        case "register":
            do { try service.register(); completion(true, nil) }
            catch {
                // A daemon registration can return EPERM while successfully
                // recording a pending OS approval. Keep that reviewable state.
                if service.status == .requiresApproval { completion(true, nil) }
                else { failure(error) }
            }
        case "unregister":
            if service.status == .notRegistered || service.status == .notFound {
                completion(true, nil)
                return
            }
            Task { @MainActor in
                do { try await service.unregister(); completion(true, nil) } catch { failure(error) }
            }
        case "open_settings":
            SMAppService.openSystemSettingsLoginItems()
            completion(true, nil)
        default:
            completion(false, "Unsupported native setup action")
        }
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

        var env = ProcessInfo.processInfo.environment
        let extraPath = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
        if let existing = env["PATH"], !existing.isEmpty {
            env["PATH"] = existing + ":" + extraPath
        } else {
            env["PATH"] = extraPath
        }
        if hidServer != nil, let sockPath = hidSocketPath {
            env["TAILASSIST_DARWIN_HID_SOCK"] = sockPath
        } else {
            env.removeValue(forKey: "TAILASSIST_DARWIN_HID_SOCK")
        }
        if captureServer != nil, let capPath = captureSocketPath {
            env["TAILASSIST_DARWIN_CAPTURE_SOCK"] = capPath
        } else {
            env.removeValue(forKey: "TAILASSIST_DARWIN_CAPTURE_SOCK")
        }
        if overlayServer != nil, let ovPath = overlaySocketPath {
            env["TAILASSIST_DARWIN_OVERLAY_SOCK"] = ovPath
            env["TAILASSIST_NATIVE_UPDATE_NONCE"] = updateShutdownNonce
        } else {
            env.removeValue(forKey: "TAILASSIST_DARWIN_OVERLAY_SOCK")
            env.removeValue(forKey: "TAILASSIST_NATIVE_UPDATE_NONCE")
        }
        env.removeValue(forKey: "TAILASSIST_UPDATE_WAIT_SIBLINGS")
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
                if self.isQuitting { return }
                self.statusLineItem?.title = "TailAssist — Engine stopped (code \(terminated.terminationStatus))"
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
            statusLineItem?.title = "TailAssist — Failed to start engine"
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

    // MARK: - Health Polling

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
                self.statusLineItem?.title = "TailAssist — Connecting…"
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
        accessibilityMenuItem?.isHidden = (payload.input_ready == true)

        if let authStr = payload.auth_url, !authStr.isEmpty, let url = URL(string: authStr) {
            currentAuthURL = url
            signInMenuItem?.isHidden = false
            statusLineItem?.title = "TailAssist \(ver) — Sign in required".trimmingCharacters(in: .whitespaces)
            return
        }

        currentAuthURL = nil
        signInMenuItem?.isHidden = true

        if payload.tailnet_ready == true {
            let dns = payload.magic_dns_name ?? "Tailnet Ready"
            let rooms = payload.active_rooms ?? 0
            let suffix = rooms > 0 ? " · \(rooms) active" : ""
            statusLineItem?.title = "TailAssist \(ver) — \(dns)\(suffix)"
        } else if let state = payload.backend_state, !state.isEmpty {
            statusLineItem?.title = "TailAssist \(ver) — \(state)"
        } else {
            statusLineItem?.title = "TailAssist \(ver) — Running"
        }
    }

    // MARK: - Actions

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

    @objc private func promptAccessibility(_ sender: Any?) {
        DispatchQueue.global(qos: .userInitiated).async {
            if !AXIsProcessTrusted() && !CGPreflightPostEventAccess() {
                resetOwnStaleTCCEntry(service: "Accessibility")
                Thread.sleep(forTimeInterval: 0.12)
            }
            DispatchQueue.main.async {
                let opts = [kAXTrustedCheckOptionPrompt.takeUnretainedValue() as String: true] as CFDictionary
                _ = AXIsProcessTrustedWithOptions(opts)
                _ = CGRequestPostEventAccess()
                if let settingsURL = URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility") {
                    NSWorkspace.shared.open(settingsURL)
                }
            }
        }
    }

    @objc private func openLogsFolder(_ sender: Any?) {
        let dir = logsDirectoryURL()
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        NSWorkspace.shared.open(dir)
    }

    @objc private func restartEngine(_ sender: Any?) {
        consecutiveRestarts = 0
        loadedInitialURL = false
        stopDaemon()
        statusLineItem?.title = "TailAssist — Restarting…"
        startDaemon()
        waitUntilHealthyAndLoad(attemptsRemaining: 50)
    }

    @objc private func quitApp(_ sender: Any?) {
        NSApp.terminate(nil)
    }
}

// MARK: - In-Process CoreGraphics HID Unix Socket Bridge
// Runs AXIsProcessTrusted() and CGEventPost() directly inside TailAssist.app
// (bundle ID dev.itsarvind.tailassist) so macOS Accessibility TCC trust applies
// immediately with zero helper-binary identifier mismatch.

private struct HIDBridgeCommand: Decodable {
    let kind: String
    let x: Double?
    let y: Double?
    let button: String?
    let pressed: Bool?
    let delta_x: Double?
    let delta_y: Double?
    let keycode: UInt16?
    let modifiers: [String]?
}

private let darwinKeyCodeToHIDMap: [UInt16: UInt16] = [
    0x00: 4, 0x0B: 5, 0x08: 6, 0x02: 7, 0x0E: 8, 0x03: 9, 0x05: 10, 0x04: 11, 0x22: 12, 0x26: 13,
    0x28: 14, 0x25: 15, 0x2E: 16, 0x2D: 17, 0x1F: 18, 0x23: 19, 0x0C: 20, 0x0F: 21, 0x01: 22, 0x11: 23,
    0x20: 24, 0x09: 25, 0x0D: 26, 0x07: 27, 0x10: 28, 0x06: 29,
    0x12: 30, 0x13: 31, 0x14: 32, 0x15: 33, 0x17: 34, 0x16: 35, 0x1A: 36, 0x1C: 37, 0x19: 38, 0x1D: 39,
    0x24: 40, 0x35: 41, 0x33: 42, 0x30: 43, 0x31: 44,
    0x1B: 45, 0x18: 46, 0x21: 47, 0x1E: 48, 0x2A: 49,
    0x29: 51, 0x27: 52, 0x32: 53, 0x2B: 54, 0x2F: 55, 0x2C: 56, 0x39: 57,
    0x7A: 58, 0x78: 59, 0x63: 60, 0x76: 61, 0x60: 62, 0x61: 63, 0x62: 64, 0x64: 65, 0x65: 66, 0x6D: 67, 0x67: 68, 0x6F: 69,
    0x73: 74, 0x74: 75, 0x75: 76, 0x77: 77, 0x79: 78,
    0x7C: 79, 0x7B: 80, 0x7D: 81, 0x7E: 82,
    0x4B: 84, 0x43: 85, 0x4E: 86, 0x45: 87, 0x4C: 88,
    0x53: 89, 0x54: 90, 0x55: 91, 0x56: 92, 0x57: 93, 0x58: 94, 0x59: 95, 0x5B: 96, 0x5C: 97, 0x52: 98,
    0x41: 99, 0x0A: 100,
    0x3B: 224, 0x38: 225, 0x3A: 226, 0x37: 227,
    0x3E: 228, 0x3C: 229, 0x3D: 230, 0x36: 231,
]

private func darwinKeyCodeToHID(_ keyCode: UInt16) -> UInt16? {
    return darwinKeyCodeToHIDMap[keyCode]
}

private func darwinModifierFlag(for keyCode: UInt16) -> NSEvent.ModifierFlags? {
    switch keyCode {
    case 0x3B, 0x3E: return .control
    case 0x38, 0x3C: return .shift
    case 0x3A, 0x3D: return .option
    case 0x37, 0x36: return .command
    case 0x39: return .capsLock
    default: return nil
    }
}

private func isDarwinModifierKeyCode(_ keyCode: UInt16) -> Bool {
    return darwinModifierFlag(for: keyCode) != nil
}

// MARK: - Code Signature Inspection & Stale TCC Recovery

private struct SelfCodeSignatureInfo {
    let signed: Bool
    let adhoc: Bool
    let teamID: String
}

private let cachedSelfCodeSignature: SelfCodeSignatureInfo = {
    var code: SecCode?
    guard SecCodeCopySelf([], &code) == errSecSuccess, let selfCode = code else {
        return SelfCodeSignatureInfo(signed: false, adhoc: true, teamID: "")
    }
    var staticCode: SecStaticCode?
    guard SecCodeCopyStaticCode(selfCode, [], &staticCode) == errSecSuccess, let sc = staticCode else {
        return SelfCodeSignatureInfo(signed: false, adhoc: true, teamID: "")
    }
    var infoCF: CFDictionary?
    let flags = SecCSFlags(rawValue: kSecCSSigningInformation)
    guard SecCodeCopySigningInformation(sc, flags, &infoCF) == errSecSuccess,
          let info = infoCF as? [String: Any] else {
        return SelfCodeSignatureInfo(signed: false, adhoc: true, teamID: "")
    }
    let teamID = (info[kSecCodeInfoTeamIdentifier as String] as? String) ?? ""
    let csFlags = (info[kSecCodeInfoFlags as String] as? UInt32) ?? 0
    let isAdhoc = ((csFlags & SecCodeSignatureFlags.adhoc.rawValue) != 0) || teamID.isEmpty
    return SelfCodeSignatureInfo(signed: !isAdhoc, adhoc: isAdhoc, teamID: teamID)
}()

/// Clears a stale/mismatched TCC entry ONLY for this app's own bundle ID when
/// macOS currently reports the permission as NOT granted, so upgrading from an
/// older unsigned/ad-hoc build never forces the user to manually click '-' and
/// '+' in System Settings.
private func resetOwnStaleTCCEntry(service: String) {
    guard let bundleID = Bundle.main.bundleIdentifier, !bundleID.isEmpty else { return }
    let proc = Process()
    proc.executableURL = URL(fileURLWithPath: "/usr/bin/tccutil")
    proc.arguments = ["reset", service, bundleID]
    proc.standardOutput = FileHandle.nullDevice
    proc.standardError = FileHandle.nullDevice
    do {
        try proc.run()
        let deadline = Date().addingTimeInterval(2.0)
        while proc.isRunning && Date() < deadline {
            Thread.sleep(forTimeInterval: 0.02)
        }
        if proc.isRunning {
            proc.terminate()
        }
    } catch {
        // Ignore if tccutil is unavailable; AX/Screen prompt still runs next.
    }
}

private final class NativeHIDSocketServer {
    private let socketPath: String
    private var listenFD: Int32 = -1
    private var running = false
    private let stateLock = NSLock()
    private var cachedEventSource: CGEventSource?
    private var lastX: Double = 0.5
    private var lastY: Double = 0.5
    private var pressedButtons = Set<String>()
    private var pressedKeys = Set<UInt16>()

    init(socketPath: String) {
        self.socketPath = socketPath
    }

    private func activeEventSource() -> CGEventSource? {
        stateLock.lock()
        defer { stateLock.unlock() }
        if let src = cachedEventSource {
            return src
        }
        let src = CGEventSource(stateID: .hidSystemState)
        if AXIsProcessTrusted() || CGPreflightPostEventAccess() {
            cachedEventSource = src
        }
        return src
    }

    func start() -> Bool {
        signal(SIGPIPE, SIG_IGN)
        unlink(socketPath)
        let fd = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { return false }

        var addr = sockaddr_un()
        addr.sun_family = sa_family_t(AF_UNIX)
        let pathBytes = Array(socketPath.utf8)
        let maxLen = MemoryLayout.size(ofValue: addr.sun_path) - 1
        guard pathBytes.count <= maxLen else {
            Darwin.close(fd)
            return false
        }
        withUnsafeMutablePointer(to: &addr.sun_path) { ptr in
            ptr.withMemoryRebound(to: CChar.self, capacity: maxLen + 1) { dst in
                for (i, b) in pathBytes.enumerated() {
                    dst[i] = CChar(bitPattern: b)
                }
                dst[pathBytes.count] = 0
            }
        }

        let bindRes = withUnsafePointer(to: &addr) { ptr in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sa in
                Darwin.bind(fd, sa, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard bindRes == 0 else {
            Darwin.close(fd)
            return false
        }
        chmod(socketPath, 0o600)
        guard Darwin.listen(fd, 8) == 0 else {
            Darwin.close(fd)
            unlink(socketPath)
            return false
        }

        listenFD = fd
        running = true
        DispatchQueue.global(qos: .userInteractive).async { [weak self] in
            self?.acceptLoop()
        }
        return true
    }

    func stop() {
        running = false
        if listenFD >= 0 {
            Darwin.close(listenFD)
            listenFD = -1
        }
        unlink(socketPath)
        releaseAll()
    }

    private func acceptLoop() {
        while running && listenFD >= 0 {
            let clientFD = Darwin.accept(listenFD, nil, nil)
            if clientFD < 0 {
                if !running { break }
                continue
            }
            var noSigPipe: Int32 = 1
            setsockopt(clientFD, SOL_SOCKET, SO_NOSIGPIPE, &noSigPipe, socklen_t(MemoryLayout<Int32>.size))
            DispatchQueue.global(qos: .userInteractive).async { [weak self] in
                self?.handleClient(clientFD)
            }
        }
    }

    private func handleClient(_ fd: Int32) {
        defer {
            Darwin.close(fd)
        }
        let decoder = JSONDecoder()
        var buffer = Data()
        var chunk = [UInt8](repeating: 0, count: 4096)

        while running {
            let n = Darwin.read(fd, &chunk, chunk.count)
            if n <= 0 { break }
            buffer.append(chunk, count: n)

            while let nlIndex = buffer.firstIndex(of: 0x0A) {
                let lineData = buffer.subdata(in: 0..<nlIndex)
                buffer.removeSubrange(0...nlIndex)
                if lineData.isEmpty { continue }
                guard let cmd = try? decoder.decode(HIDBridgeCommand.self, from: lineData) else {
                    continue
                }
                if let reply = execute(cmd) {
                    let out = Data((reply + "\n").utf8)
                    out.withUnsafeBytes { raw in
                        if let base = raw.baseAddress {
                            _ = Darwin.write(fd, base, out.count)
                        }
                    }
                }
            }
        }
    }

    private func execute(_ cmd: HIDBridgeCommand) -> String? {
        switch cmd.kind {
        case "probe":
            let ax = AXIsProcessTrusted()
            let post = CGPreflightPostEventAccess()
            let trusted = ax || post
            let sig = cachedSelfCodeSignature
            let safeTeam = sig.teamID.replacingOccurrences(of: "\"", with: "")
            return "{\"trusted\":\(trusted ? "true" : "false"),\"ax\":\(ax ? "true" : "false"),\"post_event\":\(post ? "true" : "false"),\"signed\":\(sig.signed ? "true" : "false"),\"adhoc\":\(sig.adhoc ? "true" : "false"),\"team_id\":\"\(safeTeam)\"}"
        case "prompt":
            if AXIsProcessTrusted() || CGPreflightPostEventAccess() {
                return "{\"trusted\":true}"
            }
            // Clear any stale/mismatched TCC entry (e.g. from an older ad-hoc
            // build) for our own bundle ID before prompting, so System Settings
            // registers the currently running TailAssist.app cleanly with zero
            // manual '-' / '+' removal.
            resetOwnStaleTCCEntry(service: "Accessibility")
            Thread.sleep(forTimeInterval: 0.12)
            var trusted = false
            let sem = DispatchSemaphore(value: 0)
            DispatchQueue.main.async {
                let opts = [kAXTrustedCheckOptionPrompt.takeUnretainedValue() as String: true] as CFDictionary
                let ax = AXIsProcessTrustedWithOptions(opts)
                var post = ax || CGPreflightPostEventAccess()
                if !post {
                    post = CGRequestPostEventAccess()
                }
                trusted = ax || post
                sem.signal()
            }
            _ = sem.wait(timeout: .now() + 2.0)
            return trusted ? "{\"trusted\":true}" : "{\"trusted\":false}"
        case "mouse_move":
            postMouseMove(cmd.x, cmd.y, cmd.modifiers)
            return nil
        case "mouse_button":
            postMouseButton(cmd.x, cmd.y, cmd.button ?? "left", cmd.pressed ?? false, cmd.modifiers)
            return nil
        case "mouse_wheel":
            postScroll(cmd.delta_x ?? 0, cmd.delta_y ?? 0)
            return nil
        case "key_down":
            if let kc = cmd.keycode { postKey(kc, true, cmd.modifiers) }
            return nil
        case "key_up":
            if let kc = cmd.keycode { postKey(kc, false, cmd.modifiers) }
            return nil
        case "release_all":
            releaseAll()
            return nil
        default:
            return nil
        }
    }

    private func displayPoint(_ nx: Double, _ ny: Double) -> CGPoint {
        let bounds = CGDisplayBounds(CGMainDisplayID())
        let cx = min(max(nx, 0.0), 1.0)
        let cy = min(max(ny, 0.0), 1.0)
        return CGPoint(
            x: bounds.origin.x + cx * bounds.size.width,
            y: bounds.origin.y + cy * bounds.size.height
        )
    }

    private func buildFlagsLocked(_ modifiers: [String]?) -> CGEventFlags {
        var flags: CGEventFlags = []
        for code in pressedKeys {
            switch code {
            case 0x38, 0x3C: flags.insert(.maskShift)
            case 0x3B, 0x3E: flags.insert(.maskControl)
            case 0x3A, 0x3D: flags.insert(.maskAlternate)
            case 0x37, 0x36: flags.insert(.maskCommand)
            default: break
            }
        }
        if let modifiers {
            for m in modifiers {
                switch m.lowercased() {
                case "shift": flags.insert(.maskShift)
                case "ctrl", "control": flags.insert(.maskControl)
                case "alt", "option": flags.insert(.maskAlternate)
                case "meta", "cmd", "command", "super": flags.insert(.maskCommand)
                default: break
                }
            }
        }
        return flags
    }

    private func postMouseMove(_ nx: Double?, _ ny: Double?, _ modifiers: [String]?) {
        stateLock.lock()
        if let nx { lastX = nx }
        if let ny { lastY = ny }
        let pt = displayPoint(lastX, lastY)
        let etype: CGEventType
        let cbtn: CGMouseButton
        if pressedButtons.contains("left") {
            etype = .leftMouseDragged
            cbtn = .left
        } else if pressedButtons.contains("right") {
            etype = .rightMouseDragged
            cbtn = .right
        } else if pressedButtons.contains("middle") {
            etype = .otherMouseDragged
            cbtn = .center
        } else {
            etype = .mouseMoved
            cbtn = .left
        }
        let flags = buildFlagsLocked(modifiers)
        let isDragging = !pressedButtons.isEmpty
        stateLock.unlock()

        // Simultaneous dual-cursor protection: when the local user is physically
        // moving their own mouse/trackpad, do not yank the hardware cursor on
        // remote hover moves (the named virtual cursor glides on ScreenOverlayWindow).
        if !isDragging && LocalMouseTracker.shared.isLocalMouseActive() {
            return
        }

        if let ev = CGEvent(mouseEventSource: activeEventSource(), mouseType: etype, mouseCursorPosition: pt, mouseButton: cbtn) {
            ev.setIntegerValueField(.eventSourceUserData, value: LocalMouseTracker.injectedEventTag)
            ev.flags = flags
            LocalMouseTracker.shared.recordInjectedMouse(pt)
            ev.post(tap: .cghidEventTap)
        }
    }

    private func postMouseButton(_ nx: Double?, _ ny: Double?, _ button: String, _ pressed: Bool, _ modifiers: [String]?) {
        stateLock.lock()
        if let nx, let ny, (nx > 0 || ny > 0) {
            lastX = nx
            lastY = ny
        }
        let pt = displayPoint(lastX, lastY)
        let norm = button.isEmpty ? "left" : button.lowercased()
        if pressed {
            pressedButtons.insert(norm)
        } else {
            pressedButtons.remove(norm)
        }
        let flags = buildFlagsLocked(modifiers)
        stateLock.unlock()

        let etype: CGEventType
        let cbtn: CGMouseButton
        switch norm {
        case "right":
            etype = pressed ? .rightMouseDown : .rightMouseUp
            cbtn = .right
        case "middle":
            etype = pressed ? .otherMouseDown : .otherMouseUp
            cbtn = .center
        default:
            etype = pressed ? .leftMouseDown : .leftMouseUp
            cbtn = .left
        }
        if let ev = CGEvent(mouseEventSource: activeEventSource(), mouseType: etype, mouseCursorPosition: pt, mouseButton: cbtn) {
            // Never let remote-injected clicks hit the local-only Floating HUD
            // (which is excluded from ScreenCaptureKit capture): temporarily pass
            // mouse events straight through the HUD to the window underneath.
            OverlayWindowRegistry.shared.passThroughHUDIfNeeded(atCGPoint: pt)
            ev.setIntegerValueField(.eventSourceUserData, value: LocalMouseTracker.injectedEventTag)
            ev.flags = flags
            LocalMouseTracker.shared.recordInjectedMouse(pt)
            ev.post(tap: .cghidEventTap)
        }
    }

    private func postScroll(_ dx: Double, _ dy: Double) {
        let wy = Int32(max(min(-dy, 2000), -2000))
        let wx = Int32(max(min(dx, 2000), -2000))
        if let curPos = CGEvent(source: nil)?.location {
            OverlayWindowRegistry.shared.passThroughHUDIfNeeded(atCGPoint: curPos)
        }
        if let ev = CGEvent(scrollWheelEvent2Source: nil, units: .pixel, wheelCount: 2, wheel1: wy, wheel2: wx, wheel3: 0) {
            ev.setIntegerValueField(.eventSourceUserData, value: LocalMouseTracker.injectedEventTag)
            ev.post(tap: .cghidEventTap)
        }
    }

    private func postKey(_ keycode: UInt16, _ pressed: Bool, _ modifiers: [String]?) {
        stateLock.lock()
        if pressed {
            pressedKeys.insert(keycode)
        } else {
            pressedKeys.remove(keycode)
        }
        let flags = buildFlagsLocked(modifiers)
        stateLock.unlock()

        if let ev = CGEvent(keyboardEventSource: activeEventSource(), virtualKey: CGKeyCode(keycode), keyDown: pressed) {
            // macOS requires .flagsChanged for standalone modifier virtual keys
            // and requires ALWAYS setting ev.flags (even empty) so stale system
            // modifier state never leaks into subsequent keystrokes.
            if isDarwinModifierKeyCode(keycode) {
                ev.type = .flagsChanged
            }
            ev.flags = flags
            ev.post(tap: .cghidEventTap)
        }
    }

    private func releaseAll() {
        stateLock.lock()
        let keys = Array(pressedKeys)
        let buttons = Array(pressedButtons)
        let pt = displayPoint(lastX, lastY)
        pressedKeys.removeAll()
        pressedButtons.removeAll()
        stateLock.unlock()

        for code in keys {
            if let ev = CGEvent(keyboardEventSource: activeEventSource(), virtualKey: CGKeyCode(code), keyDown: false) {
                if isDarwinModifierKeyCode(code) {
                    ev.type = .flagsChanged
                }
                ev.flags = []
                ev.post(tap: .cghidEventTap)
            }
        }
        for btn in buttons {
            let etype: CGEventType
            let cbtn: CGMouseButton
            switch btn {
            case "right":
                etype = .rightMouseUp
                cbtn = .right
            case "middle":
                etype = .otherMouseUp
                cbtn = .center
            default:
                etype = .leftMouseUp
                cbtn = .left
            }
            if let ev = CGEvent(mouseEventSource: nil, mouseType: etype, mouseCursorPosition: pt, mouseButton: cbtn) {
                ev.post(tap: .cghidEventTap)
            }
        }
    }
}

// MARK: - In-Process ScreenCaptureKit + VideoToolbox Hardware H.264 Capture Bridge
// Captures macOS displays directly via GPU-backed SCStream (NV12) and encodes
// zero-B-frame realtime H.264 on Apple Silicon Media Engine (VTCompressionSession),
// streaming framed Annex-B Access Units over ~/Library/Caches/TailAssist/capture.sock.

private struct CaptureBridgeCommand: Decodable {
    let kind: String
    let display_id: String?
    let fps: Int?
    let max_width: Int?
    let max_height: Int?
    let bitrate_kbps: Int?
    let codec: String?
    let hdr: Bool?
    let audio_enabled: Bool?
    let exclude_self_audio: Bool?
    let show_cursor: Bool?
}

private struct BridgeDisplayInfo: Encodable {
    let id: String
    let name: String
    let x: Int
    let y: Int
    let width: Int
    let height: Int
    let scale: Double
    let primary: Bool
}

private func writeAllFD(_ fd: Int32, _ data: Data) -> Bool {
    return data.withUnsafeBytes { raw in
        guard let base = raw.baseAddress else { return true }
        var sent = 0
        let total = data.count
        while sent < total {
            let n = Darwin.write(fd, base.advanced(by: sent), total - sent)
            if n <= 0 {
                if errno == EINTR { continue }
                return false
            }
            sent += n
        }
        return true
    }
}

private func enumerateBridgeDisplays() -> [(BridgeDisplayInfo, CGDirectDisplayID)] {
    let mainID = CGMainDisplayID()
    var activeCount: UInt32 = 0
    CGGetOnlineDisplayList(0, nil, &activeCount)
    var ids = [CGDirectDisplayID](repeating: 0, count: Int(max(activeCount, 1)))
    if activeCount > 0 {
        CGGetOnlineDisplayList(activeCount, &ids, &activeCount)
    } else {
        ids = [mainID]
        activeCount = 1
    }

    // Build NSScreen lookup map on main thread safely if needed, or read screen info directly.
    var screenNames: [CGDirectDisplayID: (String, Double)] = [:]
    let readScreens = {
        for screen in NSScreen.screens {
            if let num = screen.deviceDescription[NSDeviceDescriptionKey("NSScreenNumber")] as? NSNumber {
                let did = CGDirectDisplayID(num.uint32Value)
                let label = screen.localizedName.isEmpty ? "Display" : screen.localizedName
                screenNames[did] = (label, Double(screen.backingScaleFactor))
            }
        }
    }
    if Thread.isMainThread {
        readScreens()
    } else {
        DispatchQueue.main.sync(execute: readScreens)
    }

    var rawList: [(CGDirectDisplayID, Bool)] = []
    for idx in 0..<Int(activeCount) {
        let did = ids[idx]
        if CGDisplayIsActive(did) == 0 && did != mainID { continue }
        rawList.append((did, did == mainID))
    }
    if rawList.isEmpty {
        rawList.append((mainID, true))
    }
    // Primary display always comes first as display-0.
    rawList.sort { a, b in
        if a.1 != b.1 { return a.1 }
        return a.0 < b.0
    }

    var result: [(BridgeDisplayInfo, CGDirectDisplayID)] = []
    for (idx, item) in rawList.enumerated() {
        let did = item.0
        let isPrimary = item.1
        let bounds = CGDisplayBounds(did)
        let infoPair = screenNames[did]
        let name = infoPair?.0 ?? (isPrimary ? "Main Display" : "Display \(idx + 1)")
        let scale = infoPair?.1 ?? 1.0
        let info = BridgeDisplayInfo(
            id: "display-\(idx)",
            name: name,
            x: Int(bounds.origin.x.rounded()),
            y: Int(bounds.origin.y.rounded()),
            width: max(Int(bounds.size.width.rounded()), 1),
            height: max(Int(bounds.size.height.rounded()), 1),
            scale: scale,
            primary: isPrimary
        )
        result.append((info, did))
    }
    return result
}

// Encodes 48kHz stereo Float32 interleaved PCM from ScreenCaptureKit directly
// into 20ms (960-sample) Opus frames using macOS built-in AudioToolbox (zero
// external drivers like BlackHole and zero ffmpeg required).
private final class NativeOpusAudioEncoder {
    private final class FeedBox {
        var ptr: UnsafeMutableRawPointer?
        var byteSize: UInt32 = 0
        var fed = false
    }

    private var converter: AudioConverterRef?
    private var pcmRing: [Float] = []
    private var outBuf = [UInt8](repeating: 0, count: 4096)
    private let framesPerPacket = 960 // 20ms @ 48kHz
    private let channels = 2

    init?() {
        var inDesc = AudioStreamBasicDescription(
            mSampleRate: 48000,
            mFormatID: kAudioFormatLinearPCM,
            mFormatFlags: kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked,
            mBytesPerPacket: 8,
            mFramesPerPacket: 1,
            mBytesPerFrame: 8,
            mChannelsPerFrame: 2,
            mBitsPerChannel: 32,
            mReserved: 0
        )
        var outDesc = AudioStreamBasicDescription(
            mSampleRate: 48000,
            mFormatID: kAudioFormatOpus,
            mFormatFlags: 0,
            mBytesPerPacket: 0,
            mFramesPerPacket: 960,
            mBytesPerFrame: 0,
            mChannelsPerFrame: 2,
            mBitsPerChannel: 0,
            mReserved: 0
        )
        var conv: AudioConverterRef?
        let st = AudioConverterNew(&inDesc, &outDesc, &conv)
        guard st == noErr, let c = conv else { return nil }
        var bitrate: UInt32 = 96_000
        _ = AudioConverterSetProperty(c, kAudioConverterEncodeBitRate, UInt32(MemoryLayout<UInt32>.size), &bitrate)
        converter = c
        pcmRing.reserveCapacity(framesPerPacket * channels * 4)
    }

    deinit {
        dispose()
    }

    func dispose() {
        if let c = converter {
            converter = nil
            AudioConverterDispose(c)
        }
        pcmRing.removeAll(keepingCapacity: false)
    }

    func appendSampleBuffer(_ sampleBuffer: CMSampleBuffer, onPacket: (Data) -> Void) {
        guard converter != nil,
              let fmtDesc = CMSampleBufferGetFormatDescription(sampleBuffer),
              let asbdPtr = CMAudioFormatDescriptionGetStreamBasicDescription(fmtDesc) else {
            return
        }
        let asbd = asbdPtr.pointee
        let numFrames = CMSampleBufferGetNumSamples(sampleBuffer)
        guard numFrames > 0, asbd.mFormatID == kAudioFormatLinearPCM, (asbd.mFormatFlags & kAudioFormatFlagIsFloat) != 0 else {
            return
        }

        // Allocate sufficient space for up to 2 AudioBuffers (planar stereo or interleaved).
        let maxBuffers = max(Int(asbd.mChannelsPerFrame), 2)
        let listSize = MemoryLayout<AudioBufferList>.size + max(0, maxBuffers - 1) * MemoryLayout<AudioBuffer>.size
        let rawList = UnsafeMutableRawPointer.allocate(byteCount: listSize, alignment: MemoryLayout<AudioBufferList>.alignment)
        defer { rawList.deallocate() }
        let ablPtr = rawList.bindMemory(to: AudioBufferList.self, capacity: 1)

        var blockBuf: CMBlockBuffer?
        let status = CMSampleBufferGetAudioBufferListWithRetainedBlockBuffer(
            sampleBuffer,
            bufferListSizeNeededOut: nil,
            bufferListOut: ablPtr,
            bufferListSize: listSize,
            blockBufferAllocator: nil,
            blockBufferMemoryAllocator: nil,
            flags: kCMSampleBufferFlag_AudioBufferList_Assure16ByteAlignment,
            blockBufferOut: &blockBuf
        )
        guard status == noErr else { return }

        let buffers = UnsafeMutableAudioBufferListPointer(ablPtr)
        let isNonInterleaved = (asbd.mFormatFlags & kAudioFormatFlagIsNonInterleaved) != 0
        if isNonInterleaved {
            guard let buf0 = buffers.first, let raw0 = buf0.mData else { return }
            let left = raw0.bindMemory(to: Float.self, capacity: numFrames)
            let right: UnsafeMutablePointer<Float>
            if buffers.count >= 2, let raw1 = buffers[1].mData {
                right = raw1.bindMemory(to: Float.self, capacity: numFrames)
            } else {
                right = left
            }
            for i in 0..<numFrames {
                pcmRing.append(left[i])
                pcmRing.append(right[i])
            }
        } else {
            guard let buf0 = buffers.first, let raw0 = buf0.mData else { return }
            let ch = max(Int(asbd.mChannelsPerFrame), 1)
            let floats = raw0.bindMemory(to: Float.self, capacity: numFrames * ch)
            if ch >= 2 {
                for i in 0..<numFrames {
                    pcmRing.append(floats[i * ch])
                    pcmRing.append(floats[i * ch + 1])
                }
            } else {
                for i in 0..<numFrames {
                    let v = floats[i]
                    pcmRing.append(v)
                    pcmRing.append(v)
                }
            }
        }

        let neededFloats = framesPerPacket * channels
        // Cap ring backlog at ~200ms so audio never drifts behind live video.
        if pcmRing.count > neededFloats * 10 {
            pcmRing.removeFirst(pcmRing.count - neededFloats * 2)
        }

        while pcmRing.count >= neededFloats {
            let chunk = Array(pcmRing.prefix(neededFloats))
            pcmRing.removeFirst(neededFloats)
            if let opus = encodeChunk(chunk) {
                onPacket(opus)
            }
        }
    }

    private func encodeChunk(_ chunk: [Float]) -> Data? {
        guard let conv = converter else { return nil }
        var local = chunk
        let box = FeedBox()
        var outDesc = AudioStreamPacketDescription()
        var outPackets: UInt32 = 1
        let byteLen = local.count * MemoryLayout<Float>.size

        let st: OSStatus = local.withUnsafeMutableBytes { inRaw in
            box.ptr = inRaw.baseAddress
            box.byteSize = UInt32(byteLen)
            box.fed = false
            let userData = Unmanaged.passUnretained(box).toOpaque()

            return outBuf.withUnsafeMutableBytes { outRaw in
                var outABL = AudioBufferList(
                    mNumberBuffers: 1,
                    mBuffers: AudioBuffer(
                        mNumberChannels: 2,
                        mDataByteSize: UInt32(outRaw.count),
                        mData: outRaw.baseAddress
                    )
                )
                let proc: AudioConverterComplexInputDataProc = { _, ioNumberDataPackets, ioData, _, inUserData in
                    guard let inUserData else {
                        ioNumberDataPackets.pointee = 0
                        return noErr
                    }
                    let fb = Unmanaged<FeedBox>.fromOpaque(inUserData).takeUnretainedValue()
                    if fb.fed || fb.ptr == nil {
                        ioNumberDataPackets.pointee = 0
                        return noErr
                    }
                    fb.fed = true
                    ioNumberDataPackets.pointee = 960
                    ioData.pointee.mNumberBuffers = 1
                    ioData.pointee.mBuffers.mNumberChannels = 2
                    ioData.pointee.mBuffers.mDataByteSize = fb.byteSize
                    ioData.pointee.mBuffers.mData = fb.ptr
                    return noErr
                }
                return AudioConverterFillComplexBuffer(conv, proc, userData, &outPackets, &outABL, &outDesc)
            }
        }
        guard st == noErr, outPackets > 0, outDesc.mDataByteSize > 0 else { return nil }
        let start = Int(outDesc.mStartOffset)
        let size = Int(outDesc.mDataByteSize)
        guard start >= 0, start + size <= outBuf.count else { return nil }
        return Data(outBuf[start..<(start + size)])
    }
}

private final class ScreenKitVideoSession: NSObject, SCStreamOutput, SCStreamDelegate {
    private let queue = DispatchQueue(label: "dev.itsarvind.tailassist.capture", qos: .userInteractive)
    private let audioQueue = DispatchQueue(label: "dev.itsarvind.tailassist.capture.audio", qos: .userInteractive)
    private let writeLock = NSLock()
    private let clientFD: Int32
    private var fdClosed = false
    private var headerSent = false
    private let targetDisplayID: CGDirectDisplayID
    let videoCodec: String
    let isHDR: Bool
    private var targetFPS: Int
    private var maxWidth: Int
    private var maxHeight: Int
    private var nativeWidth: Int = 1920
    private var nativeHeight: Int = 1080
    private var bitrateKbps: Int
    private let captureAudio: Bool
    private let excludeSelfAudio: Bool
    private var showCursor: Bool

    private var stream: SCStream?
    private var streamConfig: SCStreamConfiguration?
    private var compressionSession: VTCompressionSession?
    private var opusEncoder: NativeOpusAudioEncoder?
    private var stopped = false
    private var forceNextKeyframe = true
    private var lastKeyframeUptimeNs: UInt64 = 0
    private var lastPixelBuffer: CVPixelBuffer?
    private var lastEncodeUptimeNs: UInt64 = 0
    private var idleKeepaliveTimer: DispatchSourceTimer?
    private var outWidth: Int = 1920
    private var outHeight: Int = 1080
    private var audioActive = false
    private var onStopped: (() -> Void)?

    private var isHEVC: Bool {
        return videoCodec == "h265" || videoCodec == "h265_hdr"
    }

    init(
        clientFD: Int32,
        displayID: CGDirectDisplayID,
        fps: Int,
        maxWidth: Int,
        maxHeight: Int,
        bitrateKbps: Int,
        codec: String,
        hdr: Bool,
        captureAudio: Bool,
        excludeSelfAudio: Bool,
        showCursor: Bool,
        onStopped: @escaping () -> Void
    ) {
        self.clientFD = clientFD
        self.targetDisplayID = displayID
        let normCodec = codec.lowercased()
        let wantHDR = hdr || normCodec == "h265_hdr" || normCodec == "hevc_hdr"
        if wantHDR {
            if #available(macOS 15.0, *) {
                self.isHDR = true
                self.videoCodec = "h265_hdr"
            } else {
                self.isHDR = false
                self.videoCodec = "h265"
            }
        } else if normCodec == "h265" || normCodec == "hevc" {
            self.isHDR = false
            self.videoCodec = "h265"
        } else {
            self.isHDR = false
            self.videoCodec = "h264"
        }
        self.targetFPS = max(5, min(fps, 120))
        self.maxWidth = max(640, min(maxWidth > 0 ? maxWidth : 3840, 7680))
        self.maxHeight = max(360, min(maxHeight > 0 ? maxHeight : 2160, 4320))
        self.bitrateKbps = max(300, min(bitrateKbps, 40000))
        self.captureAudio = captureAudio
        self.excludeSelfAudio = excludeSelfAudio
        self.showCursor = showCursor
        self.onStopped = onStopped
        super.init()
    }

    private func computeScaledDimensions(srcW: Int, srcH: Int, boundW: Int, boundH: Int) -> (Int, Int) {
        var w = max(srcW, 2)
        var h = max(srcH, 2)
        if w > boundW || h > boundH {
            let scale = min(Double(boundW) / Double(w), Double(boundH) / Double(h))
            w = max(2, Int((Double(w) * scale).rounded()) & ~1)
            h = max(2, Int((Double(h) * scale).rounded()) & ~1)
        } else {
            w = max(2, w & ~1)
            h = max(2, h & ~1)
        }
        return (w, h)
    }

    func start(completion: @escaping (Result<(Int, Int, Int, Bool), Error>) -> Void) {
        SCShareableContent.getExcludingDesktopWindows(false, onScreenWindowsOnly: true) { [weak self] content, err in
            guard let self else { return }
            if let err {
                completion(.failure(err))
                return
            }
            guard let content else {
                completion(.failure(NSError(domain: "TailAssistCapture", code: 1, userInfo: [NSLocalizedDescriptionKey: "ScreenCaptureKit returned empty shareable content"])))
                return
            }
            guard let chosen = content.displays.first(where: { $0.displayID == self.targetDisplayID }) else {
                completion(.failure(NSError(domain: "TailAssistCapture", code: 2, userInfo: [NSLocalizedDescriptionKey: "Selected display is unavailable for ScreenCaptureKit"])))
                return
            }

            // Capture up to native Retina pixel dimensions bounded by maxWidth x maxHeight
            // (default 3840x2160), preserving aspect ratio and even pixel alignment.
            var srcW = max(chosen.width, 2)
            var srcH = max(chosen.height, 2)
            if let mode = CGDisplayCopyDisplayMode(chosen.displayID) {
                let pw = mode.pixelWidth
                let ph = mode.pixelHeight
                if pw > 0 && ph > 0 {
                    srcW = pw
                    srcH = ph
                }
            }
            self.nativeWidth = srcW
            self.nativeHeight = srcH
            let (w, h) = self.computeScaledDimensions(srcW: srcW, srcH: srcH, boundW: self.maxWidth, boundH: self.maxHeight)
            self.outWidth = w
            self.outHeight = h

            do {
                try self.setupEncoder(width: w, height: h)
                let excludedIDs = OverlayWindowRegistry.shared.activeWindowNumbers()
                let excludedWins = content.windows.filter { excludedIDs.contains(Int($0.windowID)) }
                let filter = SCContentFilter(display: chosen, excludingWindows: excludedWins)
                let cfg = SCStreamConfiguration()
                cfg.width = w
                cfg.height = h
                if self.isHDR {
                    cfg.pixelFormat = kCVPixelFormatType_420YpCbCr10BiPlanarVideoRange
                    cfg.colorSpaceName = CGColorSpace.itur_2100_PQ
                    if #available(macOS 15.0, *) {
                        cfg.captureDynamicRange = .hdrCanonicalDisplay
                    }
                } else {
                    cfg.pixelFormat = kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
                    cfg.colorSpaceName = CGColorSpace.itur_709
                    if #available(macOS 15.0, *) {
                        // Hardware HDR->SDR tone-mapping when streaming an XDR display to SDR viewers.
                        cfg.captureDynamicRange = .SDR
                    }
                }
                cfg.minimumFrameInterval = CMTime(value: 1, timescale: CMTimeScale(self.targetFPS))
                cfg.queueDepth = 3
                cfg.showsCursor = self.showCursor
                if #available(macOS 14.0, *) {
                    cfg.scalesToFit = true
                }
                if self.captureAudio {
                    if let opus = NativeOpusAudioEncoder() {
                        self.opusEncoder = opus
                        cfg.capturesAudio = true
                        cfg.excludesCurrentProcessAudio = self.excludeSelfAudio
                        cfg.sampleRate = 48000
                        cfg.channelCount = 2
                        self.audioActive = true
                    }
                }

                self.streamConfig = cfg
                let scStream = SCStream(filter: filter, configuration: cfg, delegate: self)
                try scStream.addStreamOutput(self, type: .screen, sampleHandlerQueue: self.queue)
                if self.audioActive {
                    try scStream.addStreamOutput(self, type: .audio, sampleHandlerQueue: self.audioQueue)
                }
                self.stream = scStream
                scStream.startCapture { [weak self] startErr in
                    guard let self else { return }
                    if let startErr {
                        self.stop()
                        completion(.failure(startErr))
                        return
                    }
                    self.queue.async { [weak self] in
                        self?.forceNextKeyframe = true
                        self?.startIdleKeepaliveLocked()
                    }
                    completion(.success((w, h, self.targetFPS, self.audioActive)))
                }
            } catch {
                self.stop()
                completion(.failure(error))
            }
        }
    }

    private func setupEncoder(width: Int, height: Int) throws {
        var sess: VTCompressionSession?
        let codecType: CMVideoCodecType = isHEVC ? kCMVideoCodecType_HEVC : kCMVideoCodecType_H264
        var encoderSpec: [CFString: Any] = [
            kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder: true,
            kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder: isHEVC,
            kVTVideoEncoderSpecification_EnableLowLatencyRateControl: true
        ]
        var status = VTCompressionSessionCreate(
            allocator: nil,
            width: Int32(width),
            height: Int32(height),
            codecType: codecType,
            encoderSpecification: encoderSpec as CFDictionary,
            imageBufferAttributes: nil,
            compressedDataAllocator: nil,
            outputCallback: nil,
            refcon: nil,
            compressionSessionOut: &sess
        )
        if status != noErr || sess == nil {
            // Fallback without EnableLowLatencyRateControl on older Intel Macs.
            encoderSpec.removeValue(forKey: kVTVideoEncoderSpecification_EnableLowLatencyRateControl)
            sess = nil
            status = VTCompressionSessionCreate(
                allocator: nil,
                width: Int32(width),
                height: Int32(height),
                codecType: codecType,
                encoderSpecification: encoderSpec as CFDictionary,
                imageBufferAttributes: nil,
                compressedDataAllocator: nil,
                outputCallback: nil,
                refcon: nil,
                compressionSessionOut: &sess
            )
        }
        guard status == noErr, let session = sess else {
            throw NSError(domain: "TailAssistCapture", code: Int(status), userInfo: [NSLocalizedDescriptionKey: "VTCompressionSessionCreate failed (\(status))"])
        }

        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_RealTime, value: kCFBooleanTrue)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AllowFrameReordering, value: kCFBooleanFalse)
        if isHDR {
            let profileStatus = VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_HEVC_Main10_AutoLevel)
            guard profileStatus == noErr else {
                VTCompressionSessionInvalidate(session)
                throw NSError(domain: "TailAssistCapture", code: Int(profileStatus), userInfo: [NSLocalizedDescriptionKey: "Hardware encoder rejected HEVC Main10 HDR"])
            }
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ColorPrimaries, value: kCVImageBufferColorPrimaries_ITU_R_2020)
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_TransferFunction, value: kCVImageBufferTransferFunction_SMPTE_ST_2084_PQ)
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_YCbCrMatrix, value: kCVImageBufferYCbCrMatrix_ITU_R_2020)
        } else if isHEVC {
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_HEVC_Main_AutoLevel)
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ColorPrimaries, value: kCVImageBufferColorPrimaries_ITU_R_709_2)
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_TransferFunction, value: kCVImageBufferTransferFunction_ITU_R_709_2)
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_YCbCrMatrix, value: kCVImageBufferYCbCrMatrix_ITU_R_709_2)
        } else {
            // Use a stream decodable by every negotiated Baseline/High receiver;
            // profile changes require a separate global encoder compatibility check.
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel)
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ColorPrimaries, value: kCVImageBufferColorPrimaries_ITU_R_709_2)
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_TransferFunction, value: kCVImageBufferTransferFunction_ITU_R_709_2)
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_YCbCrMatrix, value: kCVImageBufferYCbCrMatrix_ITU_R_709_2)
        }
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ExpectedFrameRate, value: NSNumber(value: targetFPS))
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameInterval, value: NSNumber(value: min(max(targetFPS, 30), 120)))
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameIntervalDuration, value: NSNumber(value: 1.5))
        let avgBits = bitrateKbps * 1000
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AverageBitRate, value: NSNumber(value: avgBits))
        let maxBytesPerSec = Int(Double(avgBits) * 1.5 / 8.0)
        let dataRateLimits: [NSNumber] = [NSNumber(value: maxBytesPerSec), NSNumber(value: 1)]
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_DataRateLimits, value: dataRateLimits as CFArray)
        let prepareStatus = VTCompressionSessionPrepareToEncodeFrames(session)
        guard prepareStatus == noErr else {
            VTCompressionSessionInvalidate(session)
            throw NSError(domain: "TailAssistCapture", code: Int(prepareStatus), userInfo: [NSLocalizedDescriptionKey: "Hardware encoder preparation failed"])
        }
        if let prev = compressionSession {
            VTCompressionSessionInvalidate(prev)
        }
        compressionSession = session
    }

    func requestKeyframe() {
        queue.async { [weak self] in
            guard let self, !self.stopped else { return }
            let nowNs = DispatchTime.now().uptimeNanoseconds
            if self.lastKeyframeUptimeNs > 0 && nowNs > self.lastKeyframeUptimeNs && (nowNs - self.lastKeyframeUptimeNs) < 150_000_000 {
                return
            }
            self.lastKeyframeUptimeNs = nowNs
            self.forceNextKeyframe = true
            if let buf = self.lastPixelBuffer {
                let nowPts = CMClockGetTime(CMClockGetHostTimeClock())
                self.encodeBufferLocked(buf, pts: nowPts, forceKey: true)
            }
        }
    }

    func setShowCursor(_ show: Bool) {
        queue.async { [weak self] in
            guard let self, !self.stopped, self.showCursor != show else { return }
            self.showCursor = show
            guard let activeStream = self.stream, let cfg = self.streamConfig else { return }
            cfg.showsCursor = show
            activeStream.updateConfiguration(cfg) { _ in }
        }
    }

    func tune(fps: Int, bitrateKbps: Int, maxWidth: Int? = nil, maxHeight: Int? = nil) {
        queue.async { [weak self] in
            guard let self, !self.stopped else { return }
            let clampedFPS = max(5, min(fps, 120))
            let clampedKbps = max(300, min(bitrateKbps, 40000))
            let fpsChanged = clampedFPS != self.targetFPS
            let brChanged = clampedKbps != self.bitrateKbps
            self.targetFPS = clampedFPS
            self.bitrateKbps = clampedKbps

            let previousWidth = self.outWidth
            let previousHeight = self.outHeight
            let previousMaxWidth = self.maxWidth
            let previousMaxHeight = self.maxHeight
            var resChanged = false
            if let mw = maxWidth, let mh = maxHeight, mw > 0, mh > 0 {
                let boundW = max(640, min(mw, 7680))
                let boundH = max(360, min(mh, 4320))
                self.maxWidth = boundW
                self.maxHeight = boundH
                let (newW, newH) = self.computeScaledDimensions(srcW: self.nativeWidth, srcH: self.nativeHeight, boundW: boundW, boundH: boundH)
                if newW != self.outWidth || newH != self.outHeight {
                    self.outWidth = newW
                    self.outHeight = newH
                    resChanged = true
                }
            }

            if resChanged {
                self.lastPixelBuffer = nil
                self.forceNextKeyframe = true
                do {
                    try self.setupEncoder(width: self.outWidth, height: self.outHeight)
                } catch {
                    // setupEncoder retains the previous session until the new
                    // encoder is fully prepared; keep its capture dimensions.
                    self.outWidth = previousWidth
                    self.outHeight = previousHeight
                    self.maxWidth = previousMaxWidth
                    self.maxHeight = previousMaxHeight
                    return
                }
                if let activeStream = self.stream, let cfg = self.streamConfig {
                    cfg.width = self.outWidth
                    cfg.height = self.outHeight
                    cfg.minimumFrameInterval = CMTime(value: 1, timescale: CMTimeScale(clampedFPS))
                    activeStream.updateConfiguration(cfg) { _ in }
                }
                return
            }

            if let session = self.compressionSession, (fpsChanged || brChanged) {
                let avgBits = clampedKbps * 1000
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AverageBitRate, value: NSNumber(value: avgBits))
                let maxBytesPerSec = Int(Double(avgBits) * 1.5 / 8.0)
                let dataRateLimits: [NSNumber] = [NSNumber(value: maxBytesPerSec), NSNumber(value: 1)]
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_DataRateLimits, value: dataRateLimits as CFArray)
                if fpsChanged {
                    VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ExpectedFrameRate, value: NSNumber(value: clampedFPS))
                    VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameInterval, value: NSNumber(value: min(max(clampedFPS, 30), 120)))
                }
            }
            if fpsChanged, let activeStream = self.stream, let cfg = self.streamConfig {
                cfg.minimumFrameInterval = CMTime(value: 1, timescale: CMTimeScale(clampedFPS))
                activeStream.updateConfiguration(cfg) { _ in }
            }
        }
    }

    private func startIdleKeepaliveLocked() {
        idleKeepaliveTimer?.cancel()
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + .milliseconds(33), repeating: .milliseconds(33))
        timer.setEventHandler { [weak self] in
            guard let self, !self.stopped, let buf = self.lastPixelBuffer else { return }
            let nowNs = DispatchTime.now().uptimeNanoseconds
            let floorFPS = max(5, min(self.targetFPS, 30))
            let idleGapNs = UInt64(1_000_000_000 / floorFPS)
            if self.lastEncodeUptimeNs > 0 && nowNs > self.lastEncodeUptimeNs && (nowNs - self.lastEncodeUptimeNs) >= idleGapNs {
                let nowPts = CMClockGetTime(CMClockGetHostTimeClock())
                self.encodeBufferLocked(buf, pts: nowPts, forceKey: false)
            }
        }
        idleKeepaliveTimer = timer
        timer.resume()
    }

    func stop() {
        queue.async { [weak self] in
            self?.stopLocked()
        }
    }

    private func stopLocked() {
        guard !stopped else { return }
        stopped = true
        idleKeepaliveTimer?.cancel()
        idleKeepaliveTimer = nil
        let activeStream = stream
        stream = nil
        if let activeStream {
            activeStream.stopCapture { _ in }
        }
        if let sess = compressionSession {
            compressionSession = nil
            VTCompressionSessionInvalidate(sess)
        }
        audioQueue.async { [weak self] in
            self?.opusEncoder?.dispose()
            self?.opusEncoder = nil
        }
        lastPixelBuffer = nil
        closeFDOnce()
        let cb = onStopped
        onStopped = nil
        cb?()
    }

    private func closeFDOnce() {
        writeLock.lock()
        let shouldClose = !fdClosed
        fdClosed = true
        if shouldClose {
            Darwin.shutdown(clientFD, SHUT_RDWR)
            Darwin.close(clientFD)
        }
        writeLock.unlock()
    }

    func sendControlHeader(_ line: String) -> Bool {
        writeLock.lock()
        let ok: Bool
        if fdClosed {
            ok = false
        } else {
            ok = writeAllFD(clientFD, Data(line.utf8))
            if ok {
                headerSent = true
            }
        }
        writeLock.unlock()
        if ok {
            requestKeyframe()
        }
        return ok
    }

    private func writeFramePacket(_ packet: Data) -> Bool {
        writeLock.lock()
        defer { writeLock.unlock() }
        if fdClosed { return false }
        if !headerSent { return true }
        return writeAllFD(clientFD, packet)
    }

    func stream(_ stream: SCStream, didStopWithError error: Error) {
        queue.async { [weak self] in
            self?.stopLocked()
        }
    }

    func stream(_ stream: SCStream, didOutputSampleBuffer sampleBuffer: CMSampleBuffer, of type: SCStreamOutputType) {
        guard !stopped else { return }
        if type == .audio {
            guard let opus = opusEncoder else { return }
            opus.appendSampleBuffer(sampleBuffer) { [weak self] opusPacket in
                self?.emitEncodedAudio(opusPacket)
            }
            return
        }
        guard type == .screen else { return }
        if let attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, createIfNecessary: false) as? [[SCStreamFrameInfo: Any]],
           let statusRaw = attachments.first?[.status] as? Int,
           let status = SCFrameStatus(rawValue: statusRaw),
           status != .complete {
            return
        }
        guard let pixelBuffer = CMSampleBufferGetImageBuffer(sampleBuffer) else { return }
        lastPixelBuffer = pixelBuffer
        let pts = CMSampleBufferGetPresentationTimeStamp(sampleBuffer)
        let force = forceNextKeyframe
        forceNextKeyframe = false
        encodeBufferLocked(pixelBuffer, pts: pts, forceKey: force)
    }

    private func emitEncodedAudio(_ opusData: Data) {
        guard !opusData.isEmpty else { return }
        var packet = Data(capacity: 13 + opusData.count)
        var lenBE = UInt32(opusData.count).bigEndian
        var durBE = UInt64(20_000_000).bigEndian // 20ms @ 48kHz
        let flags: UInt8 = 0x02 // bit 1 = Opus audio packet
        withUnsafeBytes(of: &lenBE) { packet.append(contentsOf: $0) }
        withUnsafeBytes(of: &durBE) { packet.append(contentsOf: $0) }
        packet.append(flags)
        packet.append(opusData)
        if !writeFramePacket(packet) {
            stop()
        }
    }

    private func encodeBufferLocked(_ pixelBuffer: CVPixelBuffer, pts: CMTime, forceKey: Bool) {
        guard !stopped, let session = compressionSession else { return }
        let nowNs = DispatchTime.now().uptimeNanoseconds
        let defaultDurNs = UInt64(1_000_000_000 / max(targetFPS, 1))
        var durNs = defaultDurNs
        if lastEncodeUptimeNs > 0 && nowNs > lastEncodeUptimeNs {
            let delta = nowNs - lastEncodeUptimeNs
            durNs = min(max(delta, 4_000_000), 250_000_000)
        }
        lastEncodeUptimeNs = nowNs

        let frameProps: CFDictionary? = forceKey
            ? ([kVTEncodeFrameOptionKey_ForceKeyFrame: true] as CFDictionary)
            : nil
        let frameDur = CMTime(value: 1, timescale: CMTimeScale(targetFPS))

        let status = VTCompressionSessionEncodeFrame(
            session,
            imageBuffer: pixelBuffer,
            presentationTimeStamp: pts,
            duration: frameDur,
            frameProperties: frameProps,
            infoFlagsOut: nil
        ) { [weak self] encodeStatus, infoFlags, sampleBuffer in
            guard let self else { return }
            if encodeStatus == noErr, infoFlags.contains(.frameDropped) {
                if forceKey {
                    self.queue.async { [weak self] in self?.forceNextKeyframe = true }
                }
                return
            }
            guard encodeStatus == noErr, let sbuf = sampleBuffer, CMSampleBufferDataIsReady(sbuf) else { return }
            self.emitEncodedSample(sbuf, durationNs: durNs)
        }
        if status != noErr {
            stopLocked()
        }
    }

    private func emitEncodedSample(_ sampleBuffer: CMSampleBuffer, durationNs: UInt64) {
        var isKeyFrame = true
        if let attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, createIfNecessary: false) as? [[CFString: Any]],
           let first = attachments.first,
           let notSync = first[kCMSampleAttachmentKey_NotSync] as? Bool {
            isKeyFrame = !notSync
        }

        var annexB = Data()
        let startCode: [UInt8] = [0x00, 0x00, 0x00, 0x01]

        var nalHeaderLen: Int32 = 4
        if let fmtDesc = CMSampleBufferGetFormatDescription(sampleBuffer) {
            var paramCount = 0
            let getParameterSet = isHEVC
                ? CMVideoFormatDescriptionGetHEVCParameterSetAtIndex
                : CMVideoFormatDescriptionGetH264ParameterSetAtIndex
            _ = getParameterSet(
                fmtDesc,
                0, nil, nil, &paramCount, &nalHeaderLen
            )
            if isKeyFrame && paramCount > 0 {
                for idx in 0..<paramCount {
                    var ptr: UnsafePointer<UInt8>?
                    var size = 0
                    let st = getParameterSet(
                        fmtDesc,
                        idx, &ptr, &size, nil, nil
                    )
                    if st == noErr, let p = ptr, size > 0 {
                        annexB.append(contentsOf: startCode)
                        annexB.append(p, count: size)
                    }
                }
            }
        }

        guard let blockBuf = CMSampleBufferGetDataBuffer(sampleBuffer) else { return }
        let totalLen = CMBlockBufferGetDataLength(blockBuf)
        guard totalLen > 0 else { return }

        var rawData = Data(count: totalLen)
        let copyStatus = rawData.withUnsafeMutableBytes { dst -> OSStatus in
            guard let base = dst.baseAddress else { return kCMBlockBufferBadLengthParameterErr }
            return CMBlockBufferCopyDataBytes(blockBuf, atOffset: 0, dataLength: totalLen, destination: base)
        }
        guard copyStatus == noErr else { return }

        let hdrLen = max(Int(nalHeaderLen), 1)
        var offset = 0
        rawData.withUnsafeBytes { raw in
            guard let bytes = raw.bindMemory(to: UInt8.self).baseAddress else { return }
            while offset + hdrLen <= totalLen {
                var nalLen = 0
                for b in 0..<hdrLen {
                    nalLen = (nalLen << 8) | Int(bytes[offset + b])
                }
                offset += hdrLen
                if nalLen <= 0 || offset + nalLen > totalLen { break }
                annexB.append(contentsOf: startCode)
                annexB.append(bytes.advanced(by: offset), count: nalLen)
                offset += nalLen
            }
        }
        guard !annexB.isEmpty else { return }

        var packet = Data(capacity: 13 + annexB.count)
        var lenBE = UInt32(annexB.count).bigEndian
        var durBE = durationNs.bigEndian
        let flags: UInt8 = isKeyFrame ? 0x01 : 0x00
        withUnsafeBytes(of: &lenBE) { packet.append(contentsOf: $0) }
        withUnsafeBytes(of: &durBE) { packet.append(contentsOf: $0) }
        packet.append(flags)
        packet.append(annexB)

        if !writeFramePacket(packet) {
            stop()
        }
    }
}

private final class NativeCaptureSocketServer {
    private let socketPath: String
    private var listenFD: Int32 = -1
    private var running = false
    private let sessionLock = NSLock()
    private var activeSession: ScreenKitVideoSession?

    init(socketPath: String) {
        self.socketPath = socketPath
    }

    func start() -> Bool {
        signal(SIGPIPE, SIG_IGN)
        unlink(socketPath)
        let fd = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { return false }

        var addr = sockaddr_un()
        addr.sun_family = sa_family_t(AF_UNIX)
        let pathBytes = Array(socketPath.utf8)
        let maxLen = MemoryLayout.size(ofValue: addr.sun_path) - 1
        guard pathBytes.count <= maxLen else {
            Darwin.close(fd)
            return false
        }
        withUnsafeMutablePointer(to: &addr.sun_path) { ptr in
            ptr.withMemoryRebound(to: CChar.self, capacity: maxLen + 1) { dst in
                for (i, b) in pathBytes.enumerated() {
                    dst[i] = CChar(bitPattern: b)
                }
                dst[pathBytes.count] = 0
            }
        }

        let bindRes = withUnsafePointer(to: &addr) { ptr in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sa in
                Darwin.bind(fd, sa, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard bindRes == 0 else {
            Darwin.close(fd)
            return false
        }
        chmod(socketPath, 0o600)
        guard Darwin.listen(fd, 8) == 0 else {
            Darwin.close(fd)
            unlink(socketPath)
            return false
        }

        listenFD = fd
        running = true
        DispatchQueue.global(qos: .userInteractive).async { [weak self] in
            self?.acceptLoop()
        }
        return true
    }

    func stop() {
        running = false
        stopActiveSession()
        if listenFD >= 0 {
            Darwin.close(listenFD)
            listenFD = -1
        }
        unlink(socketPath)
    }

    private func stopActiveSession() {
        sessionLock.lock()
        let prev = activeSession
        activeSession = nil
        sessionLock.unlock()
        prev?.stop()
    }

    private func acceptLoop() {
        while running && listenFD >= 0 {
            let clientFD = Darwin.accept(listenFD, nil, nil)
            if clientFD < 0 {
                if !running { break }
                continue
            }
            var noSigPipe: Int32 = 1
            setsockopt(clientFD, SOL_SOCKET, SO_NOSIGPIPE, &noSigPipe, socklen_t(MemoryLayout<Int32>.size))
            DispatchQueue.global(qos: .userInteractive).async { [weak self] in
                self?.handleClient(clientFD)
            }
        }
    }

    private func readCommandLine(_ fd: Int32) -> Data? {
        var buf = Data()
        var chunk = [UInt8](repeating: 0, count: 1024)
        while buf.count < 8192 {
            let n = Darwin.read(fd, &chunk, chunk.count)
            if n <= 0 { break }
            buf.append(chunk, count: n)
            if let nl = buf.firstIndex(of: 0x0A) {
                return buf.subdata(in: 0..<nl)
            }
        }
        return buf.isEmpty ? nil : buf
    }

    private func sendJSONLine(_ fd: Int32, _ text: String) {
        _ = writeAllFD(fd, Data((text + "\n").utf8))
    }

    private func handleClient(_ fd: Int32) {
        guard let line = readCommandLine(fd),
              let cmd = try? JSONDecoder().decode(CaptureBridgeCommand.self, from: line) else {
            Darwin.close(fd)
            return
        }

        switch cmd.kind {
        case "probe_screen":
            let ready = CGPreflightScreenCaptureAccess()
            sendJSONLine(fd, ready ? "{\"screen_ready\":true}" : "{\"screen_ready\":false}")
            Darwin.close(fd)

        case "request_screen":
            var ready = CGPreflightScreenCaptureAccess()
            if !ready {
                resetOwnStaleTCCEntry(service: "ScreenCapture")
                Thread.sleep(forTimeInterval: 0.12)
                let sem = DispatchSemaphore(value: 0)
                DispatchQueue.main.async {
                    // ScreenCaptureKit content query reliably registers TailAssist.app
                    // in System Settings -> Screen & System Audio Recording on macOS 15+.
                    SCShareableContent.getExcludingDesktopWindows(false, onScreenWindowsOnly: true) { _, _ in }
                    ready = CGRequestScreenCaptureAccess()
                    sem.signal()
                }
                _ = sem.wait(timeout: .now() + 2.0)
            }
            sendJSONLine(fd, ready ? "{\"screen_ready\":true}" : "{\"screen_ready\":false}")
            Darwin.close(fd)

        case "list_displays":
            let displays = enumerateBridgeDisplays().map { $0.0 }
            let payload: [String: [BridgeDisplayInfo]] = ["displays": displays]
            if let encoded = try? JSONEncoder().encode(payload),
               let str = String(data: encoded, encoding: .utf8) {
                sendJSONLine(fd, str)
            } else {
                sendJSONLine(fd, "{\"displays\":[]}")
            }
            Darwin.close(fd)

        case "keyframe":
            sessionLock.lock()
            let cur = activeSession
            sessionLock.unlock()
            cur?.requestKeyframe()
            sendJSONLine(fd, "{\"ok\":true}")
            Darwin.close(fd)

        case "set_cursor_visible":
            sessionLock.lock()
            let cur = activeSession
            sessionLock.unlock()
            cur?.setShowCursor(cmd.show_cursor ?? true)
            sendJSONLine(fd, "{\"ok\":true}")
            Darwin.close(fd)

        case "tune":
            sessionLock.lock()
            let cur = activeSession
            sessionLock.unlock()
            if let cur {
                cur.tune(
                    fps: cmd.fps ?? 60,
                    bitrateKbps: cmd.bitrate_kbps ?? 12000,
                    maxWidth: cmd.max_width,
                    maxHeight: cmd.max_height
                )
                sendJSONLine(fd, "{\"ok\":true}")
            } else {
                sendJSONLine(fd, "{\"ok\":false,\"error\":\"no active session\"}")
            }
            Darwin.close(fd)

        case "stop":
            stopActiveSession()
            sendJSONLine(fd, "{\"ok\":true}")
            Darwin.close(fd)

        case "start":
            let allDisplays = enumerateBridgeDisplays()
            let requested = cmd.display_id == "primary" ? "display-0" : (cmd.display_id ?? "display-0")
            guard let targetCGID = allDisplays.first(where: { $0.0.id == requested })?.1 else {
                sendJSONLine(fd, "{\"ok\":false,\"error\":\"Selected display is no longer active\"}")
                Darwin.close(fd)
                return
            }
            stopActiveSession()
            let fps = cmd.fps ?? 60
            let maxW = cmd.max_width ?? 3840
            let maxH = cmd.max_height ?? 2160
            let bitrate = cmd.bitrate_kbps ?? 12000
            let hdr = cmd.hdr ?? false
            let audioEnabled = cmd.audio_enabled ?? true
            let excludeSelfAudio = cmd.exclude_self_audio ?? true
            let showCursor = cmd.show_cursor ?? true

            var sessionRef: ScreenKitVideoSession?
            let session = ScreenKitVideoSession(
                clientFD: fd,
                displayID: targetCGID,
                fps: fps,
                maxWidth: maxW,
                maxHeight: maxH,
                bitrateKbps: bitrate,
                codec: cmd.codec ?? "h264",
                hdr: hdr,
                captureAudio: audioEnabled,
                excludeSelfAudio: excludeSelfAudio,
                showCursor: showCursor,
                onStopped: { [weak self] in
                    guard let self else { return }
                    self.sessionLock.lock()
                    if let ref = sessionRef, self.activeSession === ref {
                        self.activeSession = nil
                    }
                    self.sessionLock.unlock()
                }
            )
            sessionRef = session
            sessionLock.lock()
            activeSession = session
            sessionLock.unlock()

            session.start { [weak self] result in
                switch result {
                case .success(let (w, h, actualFPS, audioOK)):
                    _ = session.sendControlHeader("{\"ok\":true,\"width\":\(w),\"height\":\(h),\"fps\":\(actualFPS),\"audio\":\(audioOK ? "true" : "false"),\"codec\":\"\(session.videoCodec)\",\"hdr\":\(session.isHDR ? "true" : "false")}\n")
                case .failure(let err):
                    let escaped = err.localizedDescription
                        .replacingOccurrences(of: "\\", with: "\\\\")
                        .replacingOccurrences(of: "\"", with: "\\\"")
                        .replacingOccurrences(of: "\n", with: " ")
                    _ = session.sendControlHeader("{\"ok\":false,\"error\":\"\(escaped)\"}\n")
                    session.stop()
                }
                _ = self
            }

        default:
            sendJSONLine(fd, "{\"ok\":false,\"error\":\"unknown command\"}")
            Darwin.close(fd)
        }
    }
}

// MARK: - Simultaneous Dual-Cursor Local Mouse Tracker + Native Screen Overlay & Floating HUD

private final class RemoteSafeHUDPanel: NSPanel {
    override func sendEvent(_ event: NSEvent) {
        // Drop any mouse/scroll event tagged as injected by TailAssist's remote HID server
        // so remote viewers can never accidentally click local-only HUD buttons.
        if let cgEv = event.cgEvent,
           cgEv.getIntegerValueField(.eventSourceUserData) == LocalMouseTracker.injectedEventTag {
            return
        }
        super.sendEvent(event)
    }

    override func setFrame(_ frameRect: NSRect, display flag: Bool) {
        super.setFrame(frameRect, display: flag)
        OverlayWindowRegistry.shared.updateHUD(panel: self, visible: isVisible)
    }

    override func setFrameOrigin(_ point: NSPoint) {
        super.setFrameOrigin(point)
        OverlayWindowRegistry.shared.updateHUD(panel: self, visible: isVisible)
    }
}

private final class OverlayWindowRegistry {
    static let shared = OverlayWindowRegistry()
    private let lock = NSLock()
    private var windowNumbers = Set<Int>()
    private weak var hudPanelRef: NSPanel?
    private var hudVisible = false
    private var hudCGRect: CGRect = .zero
    private var restoreWorkItem: DispatchWorkItem?

    func register(_ num: Int) {
        guard num > 0 else { return }
        lock.lock()
        windowNumbers.insert(num)
        lock.unlock()
    }

    func unregister(_ num: Int) {
        lock.lock()
        windowNumbers.remove(num)
        lock.unlock()
    }

    func activeWindowNumbers() -> Set<Int> {
        lock.lock()
        defer { lock.unlock() }
        return windowNumbers
    }

    func updateHUD(panel: NSPanel?, visible: Bool) {
        var cgRect: CGRect = .zero
        if visible, let panel {
            let f = panel.frame
            let primaryH = CGDisplayBounds(CGMainDisplayID()).height
            cgRect = CGRect(x: f.origin.x, y: primaryH - f.maxY, width: f.width, height: f.height)
        }
        lock.lock()
        hudPanelRef = panel
        hudVisible = visible
        hudCGRect = cgRect
        lock.unlock()
    }

    /// Temporarily makes the Floating HUD click-through whenever a remote HID
    /// click lands over its screen bounds, so the remote click passes cleanly
    /// through to the browser tab or app window underneath.
    func passThroughHUDIfNeeded(atCGPoint pt: CGPoint) {
        lock.lock()
        let panel = hudPanelRef
        let vis = hudVisible
        let rect = hudCGRect
        lock.unlock()
        guard vis, let panel, !rect.isEmpty, rect.insetBy(dx: -10, dy: -10).contains(pt) else {
            return
        }
        let apply = { [weak self, weak panel] in
            guard let panel else { return }
            panel.ignoresMouseEvents = true
            self?.restoreWorkItem?.cancel()
            let item = DispatchWorkItem { [weak panel] in
                panel?.ignoresMouseEvents = false
            }
            self?.restoreWorkItem = item
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.16, execute: item)
        }
        if Thread.isMainThread {
            apply()
        } else {
            DispatchQueue.main.sync(execute: apply)
        }
    }
}

private final class LocalMouseTracker {
    static let shared = LocalMouseTracker()
    static let injectedEventTag: Int64 = 0x5441494C // "TAIL"
    private let holdWindowSec: TimeInterval = 1.2

    private let lock = NSLock()
    private var activeUntil: TimeInterval = 0
    private var lastNotifyAt: TimeInterval = 0
    private var lastInjectedPoint: CGPoint = .zero
    private var lastInjectedAt: TimeInterval = 0
    private var onLocalActivity: (() -> Void)?
    private var globalMonitor: Any?
    private var localMonitor: Any?

    func recordInjectedMouse(_ pt: CGPoint) {
        let now = ProcessInfo.processInfo.systemUptime
        lock.lock()
        lastInjectedPoint = pt
        lastInjectedAt = now
        lock.unlock()
    }

    private func handleObservedMouseEvent(_ event: NSEvent) {
        let cg = event.cgEvent
        if let cg, cg.getIntegerValueField(.eventSourceUserData) == LocalMouseTracker.injectedEventTag {
            return
        }
        let now = ProcessInfo.processInfo.systemUptime
        let isMove = event.type == .mouseMoved || event.type == .leftMouseDragged || event.type == .rightMouseDragged
        if isMove {
            // Require genuine physical motion so synthetic hover/focus refreshes never trigger dual mode.
            let deltaMag = hypot(Double(event.deltaX), Double(event.deltaY))
            if deltaMag < 1.5 {
                return
            }
            lock.lock()
            let injAge = now - lastInjectedAt
            let injPt = lastInjectedPoint
            lock.unlock()
            if injAge < 0.12, let loc = cg?.location {
                let dist = hypot(Double(loc.x - injPt.x), Double(loc.y - injPt.y))
                if dist <= 8.0 {
                    return
                }
            }
        }
        markLocalActivity()
    }

    func start(onActivity: @escaping () -> Void) {
        lock.lock()
        onLocalActivity = onActivity
        lock.unlock()
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            let mask: NSEvent.EventTypeMask = [.mouseMoved, .leftMouseDragged, .rightMouseDragged, .leftMouseDown, .rightMouseDown]
            if self.globalMonitor == nil {
                self.globalMonitor = NSEvent.addGlobalMonitorForEvents(matching: mask) { [weak self] event in
                    self?.handleObservedMouseEvent(event)
                }
            }
            if self.localMonitor == nil {
                self.localMonitor = NSEvent.addLocalMonitorForEvents(matching: mask) { [weak self] event in
                    self?.handleObservedMouseEvent(event)
                    return event
                }
            }
        }
    }

    func stop() {
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            if let mon = self.globalMonitor {
                NSEvent.removeMonitor(mon)
                self.globalMonitor = nil
            }
            if let mon = self.localMonitor {
                NSEvent.removeMonitor(mon)
                self.localMonitor = nil
            }
        }
    }

    func markLocalActivity() {
        let now = ProcessInfo.processInfo.systemUptime
        var cb: (() -> Void)?
        lock.lock()
        activeUntil = now + holdWindowSec
        if now - lastNotifyAt > 0.25 {
            lastNotifyAt = now
            cb = onLocalActivity
        }
        lock.unlock()
        cb?()
    }

    func isLocalMouseActive() -> Bool {
        let now = ProcessInfo.processInfo.systemUptime
        lock.lock()
        let active = now < activeUntil
        lock.unlock()
        return active
    }
}

private struct OverlayDisplayPayload: Decodable {
    let x: Int
    let y: Int
    let width: Int
    let height: Int
}

private struct OverlayAnnotationPayload: Decodable {
    let kind: String
    let stroke_id: String?
    let actor_id: String?
    let actor_name: String?
    let color: String?
    let x: Double?
    let y: Double?
}

private struct OverlayCursorPayload: Decodable {
    let actor_id: String
    let actor_name: String?
    let color: String?
    let x: Double
    let y: Double
    let clicking: Bool?
    let dual_mode: Bool?
    let visible: Bool?
}

private struct OverlayBridgeCommand: Decodable {
    let kind: String
    let nonce: String?
    let action: String?
    let active: Bool?
    let paused: Bool?
    let controllers: [String]?
    let direct_remote: Bool?
    let annotation: OverlayAnnotationPayload?
    let cursor: OverlayCursorPayload?
    let display: OverlayDisplayPayload?
}

private func parseHexNSColor(_ hex: String?, alpha: CGFloat = 1.0) -> NSColor {
    let raw = (hex ?? "#38BDF8").trimmingCharacters(in: CharacterSet(charactersIn: "#"))
    guard raw.count == 6, let val = UInt32(raw, radix: 16) else {
        return NSColor(calibratedRed: 0.22, green: 0.74, blue: 0.97, alpha: alpha)
    }
    let r = CGFloat((val >> 16) & 0xFF) / 255.0
    let g = CGFloat((val >> 8) & 0xFF) / 255.0
    let b = CGFloat(val & 0xFF) / 255.0
    return NSColor(calibratedRed: r, green: g, blue: b, alpha: alpha)
}

private final class ScreenOverlayCanvasView: NSView {
    struct Stroke {
        let id: String
        let actorId: String
        let color: String
        var points: [CGPoint]
    }
    struct LaserTrail {
        var name: String
        var color: String
        var points: [(CGPoint, TimeInterval)]
    }
    struct VirtualCursor {
        var name: String
        var color: String
        var point: CGPoint
        var clicking: Bool
        var dualMode: Bool
        var updatedAt: TimeInterval
    }

    var strokes: [Stroke] = []
    var lasers: [String: LaserTrail] = [:]
    var cursors: [String: VirtualCursor] = [:]

    override var isFlipped: Bool { true }
    override var isOpaque: Bool { false }

    func hasDynamicContent() -> Bool {
        return !lasers.isEmpty || !cursors.isEmpty
    }

    func hasAnyContent() -> Bool {
        return !strokes.isEmpty || !lasers.isEmpty || !cursors.isEmpty
    }

    func prune(now: TimeInterval) {
        for (aid, var trail) in lasers {
            trail.points.removeAll { now - $0.1 > 1.4 }
            if trail.points.isEmpty {
                lasers.removeValue(forKey: aid)
            } else {
                lasers[aid] = trail
            }
        }
        for (aid, cur) in cursors {
            if now - cur.updatedAt > 1.5 {
                cursors.removeValue(forKey: aid)
            }
        }
    }

    override func draw(_ dirtyRect: NSRect) {
        NSColor.clear.setFill()
        dirtyRect.fill()
        guard let ctx = NSGraphicsContext.current?.cgContext else { return }

        let w = bounds.width
        let h = bounds.height
        guard w > 1, h > 1 else { return }
        let now = ProcessInfo.processInfo.systemUptime

        ctx.setLineCap(.round)
        ctx.setLineJoin(.round)

        // 1. Freehand strokes
        for stroke in strokes where !stroke.points.isEmpty {
            let drawPath = {
                ctx.beginPath()
                let p0 = stroke.points[0]
                ctx.move(to: CGPoint(x: p0.x * w, y: p0.y * h))
                if stroke.points.count == 1 {
                    ctx.addLine(to: CGPoint(x: p0.x * w + 0.2, y: p0.y * h + 0.2))
                } else {
                    for pt in stroke.points.dropFirst() {
                        ctx.addLine(to: CGPoint(x: pt.x * w, y: pt.y * h))
                    }
                }
            }
            drawPath()
            ctx.setStrokeColor(NSColor(calibratedWhite: 0, alpha: 0.48).cgColor)
            ctx.setLineWidth(6.5)
            ctx.strokePath()

            drawPath()
            ctx.setStrokeColor(parseHexNSColor(stroke.color, alpha: 0.96).cgColor)
            ctx.setLineWidth(3.4)
            ctx.strokePath()
        }

        // 2. Fading laser trails
        for trail in lasers.values where !trail.points.isEmpty {
            for i in 1..<trail.points.count {
                let a = trail.points[i - 1]
                let b = trail.points[i]
                let alpha = max(0.0, 1.0 - (now - b.1) / 1.4)
                if alpha <= 0.02 { continue }
                ctx.beginPath()
                ctx.move(to: CGPoint(x: a.0.x * w, y: a.0.y * h))
                ctx.addLine(to: CGPoint(x: b.0.x * w, y: b.0.y * h))
                ctx.setStrokeColor(parseHexNSColor(trail.color, alpha: CGFloat(alpha * 0.72)).cgColor)
                ctx.setLineWidth(CGFloat(2.0 + alpha * 4.5))
                ctx.strokePath()
            }
            if let head = trail.points.last {
                let ha = max(0.0, 1.0 - (now - head.1) / 1.4)
                if ha > 0.02 {
                    let px = head.0.x * w
                    let py = head.0.y * h
                    ctx.setFillColor(parseHexNSColor(trail.color, alpha: CGFloat(ha * 0.30)).cgColor)
                    ctx.fillEllipse(in: CGRect(x: px - 14, y: py - 14, width: 28, height: 28))
                    ctx.setFillColor(parseHexNSColor(trail.color, alpha: CGFloat(ha)).cgColor)
                    ctx.fillEllipse(in: CGRect(x: px - 5.5, y: py - 5.5, width: 11, height: 11))
                    ctx.setFillColor(NSColor(calibratedWhite: 1, alpha: CGFloat(ha)).cgColor)
                    ctx.fillEllipse(in: CGRect(x: px - 2.2, y: py - 2.2, width: 4.4, height: 4.4))
                    drawPill(ctx: ctx, x: px + 14, y: py - 10, label: trail.name, colorHex: trail.color, alpha: CGFloat(ha))
                }
            }
        }

        // 3. Named virtual remote cursors
        for cur in cursors.values {
            let px = cur.point.x * w
            let py = cur.point.y * h
            let accent = parseHexNSColor(cur.color, alpha: 0.98)

            if cur.clicking {
                ctx.setFillColor(parseHexNSColor(cur.color, alpha: 0.32).cgColor)
                ctx.fillEllipse(in: CGRect(x: px - 16, y: py - 16, width: 32, height: 32))
                ctx.setStrokeColor(accent.cgColor)
                ctx.setLineWidth(1.8)
                ctx.strokeEllipse(in: CGRect(x: px - 16, y: py - 16, width: 32, height: 32))
            }

            let arrow = CGMutablePath()
            arrow.move(to: CGPoint(x: px, y: py))
            arrow.addLine(to: CGPoint(x: px, y: py + 19))
            arrow.addLine(to: CGPoint(x: px + 5.0, y: py + 14.5))
            arrow.addLine(to: CGPoint(x: px + 8.8, y: py + 21.5))
            arrow.addLine(to: CGPoint(x: px + 11.6, y: py + 20.0))
            arrow.addLine(to: CGPoint(x: px + 7.8, y: py + 13.0))
            arrow.addLine(to: CGPoint(x: px + 14.0, y: py + 12.6))
            arrow.closeSubpath()

            ctx.addPath(arrow)
            ctx.setFillColor(accent.cgColor)
            ctx.fillPath()
            ctx.addPath(arrow)
            ctx.setStrokeColor(NSColor.white.cgColor)
            ctx.setLineWidth(1.6)
            ctx.strokePath()

            drawPill(ctx: ctx, x: px + 15, y: py + 15, label: cur.name, colorHex: cur.color, alpha: 0.96)
        }
    }

    private func drawPill(ctx: CGContext, x: CGFloat, y: CGFloat, label: String, colorHex: String, alpha: CGFloat) {
        let text = String(label.prefix(22)) as NSString
        let attrs: [NSAttributedString.Key: Any] = [
            .font: NSFont.systemFont(ofSize: 11.5, weight: .semibold),
            .foregroundColor: NSColor(calibratedWhite: 0.97, alpha: alpha)
        ]
        let sz = text.size(withAttributes: attrs)
        let padX: CGFloat = 7
        let padY: CGFloat = 3
        let bw = sz.width + padX * 2
        let bh = sz.height + padY * 2
        let bx = min(max(6, x), max(6, bounds.width - bw - 6))
        let by = min(max(6, y), max(6, bounds.height - bh - 6))
        let rect = CGRect(x: bx, y: by, width: bw, height: bh)
        let path = CGPath(roundedRect: rect, cornerWidth: 6, cornerHeight: 6, transform: nil)
        ctx.addPath(path)
        ctx.setFillColor(NSColor(calibratedRed: 0.06, green: 0.07, blue: 0.10, alpha: 0.88 * alpha).cgColor)
        ctx.fillPath()
        ctx.addPath(path)
        ctx.setStrokeColor(parseHexNSColor(colorHex, alpha: 0.9 * alpha).cgColor)
        ctx.setLineWidth(1.2)
        ctx.strokePath()
        text.draw(at: CGPoint(x: bx + padX, y: by + padY), withAttributes: attrs)
    }
}

private final class NativeOverlayUIController {
    private var canvasWindow: NSWindow?
    private var canvasView: ScreenOverlayCanvasView?
    private var hudPanel: NSPanel?
    private var hudContainer: NSVisualEffectView?
    private var hudDot: NSTextField?
    private var hudBadge: NSTextField?
    private var hudLabel: NSTextField?
    private var hudTimerLabel: NSTextField?
    private var hudSep: NSView?
    private var hudPauseBtn: NSButton?
    private var hudClearBtn: NSButton?
    private var hudAppBtn: NSButton?
    private var hudHideBtn: NSButton?
    private var hudStopBtn: NSButton?
    private var hudStack: NSStackView?

    private var hudActive = false
    private var hudPaused = false
    private var hudHidden = false
    private var hudControllers: [String] = []
    private var hudDirectRemote = false
    private var hudStartedAt: TimeInterval = 0
    private var hudElapsedTimer: Timer?
    private var cursorShapeTimer: Timer?
    private var lastCursorSeed: Int32 = -1
    private var lastCursorHash: UInt64 = 0
    private var cursorSeedCache: [Int32: String] = [:]
    private var cursorJSONCache: [UInt64: String] = [:]
    private var standardCursorShapes: [UInt64: String]?
    private var animTimer: Timer?
    private var onAction: ((String) -> Void)?
    private var onRawEvent: ((String) -> Void)?

    private static let cgsCurrentCursorSeedFn: (@convention(c) () -> Int32)? = {
        guard let h = dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", RTLD_LAZY),
              let sym = dlsym(h, "CGSCurrentCursorSeed") else {
            return nil
        }
        return unsafeBitCast(sym, to: (@convention(c) () -> Int32).self)
    }()

    init(onAction: @escaping (String) -> Void, onRawEvent: @escaping (String) -> Void) {
        self.onAction = onAction
        self.onRawEvent = onRawEvent
    }

    func shutdown() {
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            self.animTimer?.invalidate()
            self.animTimer = nil
            self.hudElapsedTimer?.invalidate()
            self.hudElapsedTimer = nil
            self.cursorShapeTimer?.invalidate()
            self.cursorShapeTimer = nil
            if let win = self.canvasWindow {
                OverlayWindowRegistry.shared.unregister(win.windowNumber)
                win.orderOut(nil)
            }
            if let panel = self.hudPanel {
                OverlayWindowRegistry.shared.unregister(panel.windowNumber)
                OverlayWindowRegistry.shared.updateHUD(panel: nil, visible: false)
                panel.orderOut(nil)
            }
        }
    }

    func apply(_ cmd: OverlayBridgeCommand) {
        DispatchQueue.main.async { [weak self] in
            self?.applyOnMain(cmd)
        }
    }

    private func ensureCanvasWindow() -> (NSWindow, ScreenOverlayCanvasView) {
        if let w = canvasWindow, let v = canvasView {
            return (w, v)
        }
        let frame = NSScreen.main?.frame ?? NSRect(x: 0, y: 0, width: 1440, height: 900)
        let win = NSWindow(contentRect: frame, styleMask: [.borderless], backing: .buffered, defer: false)
        win.backgroundColor = .clear
        win.isOpaque = false
        win.hasShadow = false
        win.ignoresMouseEvents = true
        win.level = .screenSaver
        win.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .stationary, .ignoresCycle]
        win.isReleasedWhenClosed = false
        let view = ScreenOverlayCanvasView(frame: NSRect(origin: .zero, size: frame.size))
        view.autoresizingMask = [.width, .height]
        win.contentView = view
        OverlayWindowRegistry.shared.register(win.windowNumber)
        canvasWindow = win
        canvasView = view
        return (win, view)
    }

    private func makePillButton(title: String, action: Selector, fill: NSColor, text: NSColor, border: NSColor? = nil) -> NSButton {
        let btn = NSButton(title: title, target: self, action: action)
        btn.isBordered = false
        btn.wantsLayer = true
        btn.layer?.cornerRadius = 11
        btn.layer?.backgroundColor = fill.cgColor
        if let border {
            btn.layer?.borderWidth = 1.0
            btn.layer?.borderColor = border.cgColor
        }
        btn.font = NSFont.systemFont(ofSize: 11, weight: .semibold)
        btn.attributedTitle = NSAttributedString(
            string: title,
            attributes: [
                .font: NSFont.systemFont(ofSize: 11, weight: .semibold),
                .foregroundColor: text
            ]
        )
        btn.setContentHuggingPriority(.required, for: .horizontal)
        btn.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            btn.heightAnchor.constraint(equalToConstant: 22),
            btn.widthAnchor.constraint(greaterThanOrEqualToConstant: 44),
        ])
        return btn
    }

    private func stylePillButton(_ btn: NSButton?, title: String, fill: NSColor, text: NSColor, border: NSColor? = nil) {
        guard let btn else { return }
        btn.layer?.backgroundColor = fill.cgColor
        btn.layer?.borderWidth = border != nil ? 1.0 : 0.0
        btn.layer?.borderColor = border?.cgColor
        btn.attributedTitle = NSAttributedString(
            string: title,
            attributes: [
                .font: NSFont.systemFont(ofSize: 11, weight: .semibold),
                .foregroundColor: text
            ]
        )
    }

    private func ensureHUDPanel() -> NSPanel {
        if let p = hudPanel {
            return p
        }
        let panel = RemoteSafeHUDPanel(
            contentRect: NSRect(x: 0, y: 0, width: 490, height: 38),
            styleMask: [.borderless, .nonactivatingPanel],
            backing: .buffered,
            defer: false
        )
        panel.backgroundColor = .clear
        panel.isOpaque = false
        panel.hasShadow = true
        panel.sharingType = .none
        panel.level = .statusBar
        panel.isMovableByWindowBackground = true
        panel.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .stationary, .ignoresCycle]
        panel.isReleasedWhenClosed = false
        panel.appearance = NSAppearance(named: .darkAqua)

        let glass = NSVisualEffectView()
        glass.material = .hudWindow
        glass.blendingMode = .behindWindow
        glass.state = .active
        glass.wantsLayer = true
        glass.layer?.cornerRadius = 19
        glass.layer?.masksToBounds = true
        glass.layer?.backgroundColor = NSColor(calibratedRed: 0.05, green: 0.06, blue: 0.09, alpha: 0.84).cgColor
        glass.layer?.borderWidth = 1.0
        glass.layer?.borderColor = NSColor(calibratedRed: 0.96, green: 0.62, blue: 0.04, alpha: 0.58).cgColor

        let grip = NSTextField(labelWithString: "⋮⋮")
        grip.font = NSFont.systemFont(ofSize: 11, weight: .medium)
        grip.textColor = NSColor(calibratedWhite: 1.0, alpha: 0.34)

        let dot = NSTextField(labelWithString: "●")
        dot.font = NSFont.systemFont(ofSize: 10, weight: .bold)
        dot.textColor = NSColor(calibratedRed: 0.96, green: 0.62, blue: 0.04, alpha: 1.0)

        let badge = NSTextField(labelWithString: "REMOTE")
        badge.font = NSFont.monospacedSystemFont(ofSize: 9.5, weight: .bold)
        badge.textColor = NSColor(calibratedRed: 0.99, green: 0.83, blue: 0.30, alpha: 1.0)
        badge.wantsLayer = true
        badge.layer?.cornerRadius = 8
        badge.layer?.backgroundColor = NSColor(calibratedRed: 0.96, green: 0.62, blue: 0.04, alpha: 0.18).cgColor
        badge.alignment = .center
        badge.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            badge.widthAnchor.constraint(greaterThanOrEqualToConstant: 52),
        ])

        let label = NSTextField(labelWithString: "Remote Control")
        label.font = NSFont.systemFont(ofSize: 12, weight: .semibold)
        label.textColor = NSColor(calibratedWhite: 0.97, alpha: 1.0)
        label.lineBreakMode = .byTruncatingTail
        label.maximumNumberOfLines = 1

        let timerLbl = NSTextField(labelWithString: "00:00")
        timerLbl.font = NSFont.monospacedDigitSystemFont(ofSize: 11, weight: .medium)
        timerLbl.textColor = NSColor(calibratedWhite: 0.68, alpha: 1.0)

        let sep = NSView()
        sep.wantsLayer = true
        sep.layer?.backgroundColor = NSColor(calibratedWhite: 1.0, alpha: 0.16).cgColor
        sep.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            sep.widthAnchor.constraint(equalToConstant: 1),
            sep.heightAnchor.constraint(equalToConstant: 16),
        ])

        let subtleFill = NSColor(calibratedWhite: 1.0, alpha: 0.10)
        let subtleBorder = NSColor(calibratedWhite: 1.0, alpha: 0.16)
        let subtleText = NSColor(calibratedWhite: 0.93, alpha: 1.0)

        let pauseBtn = makePillButton(title: " Pause ", action: #selector(clickPauseControl), fill: subtleFill, text: subtleText, border: subtleBorder)
        pauseBtn.toolTip = "Temporarily pause/resume remote input without disconnecting"

        let clearBtn = makePillButton(title: " Clear ", action: #selector(clickClearAnnotations), fill: subtleFill, text: subtleText, border: subtleBorder)
        clearBtn.toolTip = "Clear on-screen drawings and laser pointer"

        let appBtn = makePillButton(title: " App ", action: #selector(clickFocusApp), fill: subtleFill, text: subtleText, border: subtleBorder)
        appBtn.toolTip = "Bring TailAssist window to front"

        let hideBtn = makePillButton(title: " Hide ", action: #selector(toggleHUDHidden), fill: subtleFill, text: subtleText, border: subtleBorder)
        hideBtn.toolTip = "Collapse indicator into a compact chip"

        let stopBtn = makePillButton(
            title: " Stop ",
            action: #selector(clickStopControl),
            fill: NSColor(calibratedRed: 0.86, green: 0.15, blue: 0.15, alpha: 0.95),
            text: .white
        )
        stopBtn.toolTip = "Revoke remote control immediately"

        let stack = NSStackView(views: [grip, dot, badge, label, timerLbl, sep, pauseBtn, clearBtn, appBtn, hideBtn, stopBtn])
        stack.orientation = .horizontal
        stack.alignment = .centerY
        stack.spacing = 7
        stack.edgeInsets = NSEdgeInsets(top: 7, left: 12, bottom: 7, right: 9)
        stack.translatesAutoresizingMaskIntoConstraints = false

        glass.addSubview(stack)
        NSLayoutConstraint.activate([
            stack.leadingAnchor.constraint(equalTo: glass.leadingAnchor),
            stack.trailingAnchor.constraint(equalTo: glass.trailingAnchor),
            stack.topAnchor.constraint(equalTo: glass.topAnchor),
            stack.bottomAnchor.constraint(equalTo: glass.bottomAnchor),
        ])

        panel.contentView = glass
        OverlayWindowRegistry.shared.register(panel.windowNumber)
        hudPanel = panel
        hudContainer = glass
        hudDot = dot
        hudBadge = badge
        hudLabel = label
        hudTimerLabel = timerLbl
        hudSep = sep
        hudPauseBtn = pauseBtn
        hudClearBtn = clearBtn
        hudAppBtn = appBtn
        hudHideBtn = hideBtn
        hudStopBtn = stopBtn
        hudStack = stack
        positionHUDTopCenter(panel)
        return panel
    }

    private func positionHUDTopCenter(_ panel: NSPanel) {
        let screenFrame = NSScreen.main?.visibleFrame ?? NSRect(x: 0, y: 0, width: 1440, height: 900)
        let sz = panel.contentView?.fittingSize ?? NSSize(width: 490, height: 38)
        let w = max(sz.width, 96)
        let h = max(sz.height, 36)
        let x = screenFrame.midX - w / 2
        let y = screenFrame.maxY - h - 10
        panel.setFrame(NSRect(x: x, y: y, width: w, height: h), display: true)
    }

    private func formattedElapsed() -> String {
        guard hudActive, hudStartedAt > 0 else { return "00:00" }
        let total = max(0, Int(ProcessInfo.processInfo.systemUptime - hudStartedAt))
        return String(format: "%02d:%02d", total / 60, total % 60)
    }

    private func ensureHUDTimerRunning(_ running: Bool) {
        if running {
            if hudElapsedTimer == nil {
                hudElapsedTimer = Timer.scheduledTimer(withTimeInterval: 1.0, repeats: true) { [weak self] _ in
                    guard let self, self.hudActive else { return }
                    self.hudTimerLabel?.stringValue = self.formattedElapsed()
                }
            }
            if cursorShapeTimer == nil {
                let timer = Timer(timeInterval: 0.06, repeats: true) { [weak self] _ in
                    self?.pollSystemCursorShape(force: false)
                }
                RunLoop.main.add(timer, forMode: .common)
                cursorShapeTimer = timer
            }
            pollSystemCursorShape(force: true)
        } else {
            hudElapsedTimer?.invalidate()
            hudElapsedTimer = nil
            cursorShapeTimer?.invalidate()
            cursorShapeTimer = nil
            lastCursorSeed = -1
            lastCursorHash = 0
            cursorSeedCache.removeAll()
        }
    }

    private func renderCursorCGImage(_ img: NSImage, outW: Int, outH: Int) -> (pngB64: String, pixelHash: UInt64)? {
        let cs = CGColorSpaceCreateDeviceRGB()
        guard let ctx = CGContext(
            data: nil,
            width: outW,
            height: outH,
            bitsPerComponent: 8,
            bytesPerRow: outW * 4,
            space: cs,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ) else {
            return nil
        }
        ctx.interpolationQuality = .high
        var proposed = NSRect(x: 0, y: 0, width: outW, height: outH)
        if let cg = img.cgImage(forProposedRect: &proposed, context: nil, hints: nil) {
            ctx.draw(cg, in: CGRect(x: 0, y: 0, width: outW, height: outH))
        } else {
            NSGraphicsContext.saveGraphicsState()
            NSGraphicsContext.current = NSGraphicsContext(cgContext: ctx, flipped: false)
            img.draw(in: NSRect(x: 0, y: 0, width: outW, height: outH), from: .zero, operation: .sourceOver, fraction: 1.0)
            NSGraphicsContext.restoreGraphicsState()
        }
        var h: UInt64 = 14695981039346656037
        var nonZeroAlpha = 0
        if let ptr = ctx.data?.assumingMemoryBound(to: UInt8.self) {
            let totalBytes = outW * outH * 4
            for i in 0..<totalBytes {
                let b = ptr[i]
                h ^= UInt64(b)
                h = h &* 1099511628211
                if (i & 3) == 3 && b > 0 {
                    nonZeroAlpha += 1
                }
            }
        }
        guard nonZeroAlpha > 0, let outCG = ctx.makeImage() else {
            return nil
        }
        let rep = NSBitmapImageRep(cgImage: outCG)
        guard let pngData = rep.representation(using: .png, properties: [:]), !pngData.isEmpty else {
            return nil
        }
        return (pngData.base64EncodedString(), h)
    }

    private func ensureStandardCursorTable() -> [UInt64: String] {
        if let table = standardCursorShapes {
            return table
        }
        var table: [UInt64: String] = [:]
        let pairs: [(NSCursor, String)] = [
            (.arrow, "default"),
            (.iBeam, "text"),
            (.pointingHand, "pointer"),
            (.crosshair, "crosshair"),
            (.openHand, "grab"),
            (.closedHand, "grabbing"),
            (.resizeLeftRight, "ew-resize"),
            (.resizeUpDown, "ns-resize"),
            (.operationNotAllowed, "not-allowed"),
            (.dragCopy, "copy"),
            (.dragLink, "alias"),
            (.contextualMenu, "context-menu"),
            (.iBeamCursorForVerticalLayout, "vertical-text"),
        ]
        for (c, css) in pairs {
            let img = c.image
            let srcW = max(img.size.width, 1.0)
            let srcH = max(img.size.height, 1.0)
            let scale = min(1.0, min(28.0 / srcW, 28.0 / srcH))
            let outW = max(1, Int((srcW * scale).rounded()))
            let outH = max(1, Int((srcH * scale).rounded()))
            if let rendered = renderCursorCGImage(img, outW: outW, outH: outH) {
                table[rendered.pixelHash] = css
            }
        }
        standardCursorShapes = table
        return table
    }

    private func pollSystemCursorShape(force: Bool = false) {
        guard hudActive, !hudPaused else { return }

        // Fast zero-allocation WindowServer check: CGSCurrentCursorSeed() returns
        // a 32-bit integer that increments ONLY when the active OS cursor changes.
        var seed: Int32 = -1
        if let seedFn = NativeOverlayUIController.cgsCurrentCursorSeedFn {
            seed = seedFn()
            if !force && seed == lastCursorSeed {
                return
            }
            lastCursorSeed = seed
            if let cachedBySeed = cursorSeedCache[seed] {
                onRawEvent?(cachedBySeed)
                return
            }
        }

        guard let cur = NSCursor.currentSystem else { return }
        let img = cur.image
        let hot = cur.hotSpot
        let srcW = max(img.size.width, 1.0)
        let srcH = max(img.size.height, 1.0)
        let maxDim: CGFloat = 28.0
        let scale = min(1.0, min(maxDim / srcW, maxDim / srcH))
        let outW = max(1, Int((srcW * scale).rounded()))
        let outH = max(1, Int((srcH * scale).rounded()))
        let hotX = max(0, min(outW - 1, Int((hot.x * scale).rounded())))
        let hotY = max(0, min(outH - 1, Int((hot.y * scale).rounded())))

        guard let rendered = renderCursorCGImage(img, outW: outW, outH: outH) else {
            return
        }
        var contentKey = rendered.pixelHash
        contentKey ^= UInt64(hotX & 0xffff) << 16
        contentKey ^= UInt64(hotY & 0xffff)
        if !force && contentKey == lastCursorHash {
            if seed >= 0, let existing = cursorJSONCache[contentKey] {
                cursorSeedCache[seed] = existing
            }
            return
        }
        lastCursorHash = contentKey

        if let cached = cursorJSONCache[contentKey] {
            if seed >= 0 { cursorSeedCache[seed] = cached }
            onRawEvent?(cached)
            return
        }

        let stdTable = ensureStandardCursorTable()
        let semanticShape = stdTable[rendered.pixelHash] ?? "default"
        let payload = "{\"event\":\"cursor_shape\",\"shape\":\"\(semanticShape)\",\"image_png\":\"\(rendered.pngB64)\",\"hotspot_x\":\(hotX),\"hotspot_y\":\(hotY),\"width\":\(outW),\"height\":\(outH)}"
        if cursorJSONCache.count > 64 {
            cursorJSONCache.removeAll()
        }
        if cursorSeedCache.count > 128 {
            cursorSeedCache.removeAll()
        }
        cursorJSONCache[contentKey] = payload
        if seed >= 0 {
            cursorSeedCache[seed] = payload
        }
        onRawEvent?(payload)
    }

    @objc private func toggleHUDHidden() {
        hudHidden.toggle()
        refreshHUD()
    }

    @objc private func clickPauseControl() {
        onAction?("pause_control")
    }

    @objc private func clickClearAnnotations() {
        onAction?("clear_annotations")
    }

    @objc private func clickFocusApp() {
        NSApp.activate(ignoringOtherApps: true)
        for win in NSApp.windows where win !== hudPanel && win !== canvasWindow {
            win.makeKeyAndOrderFront(nil)
        }
        onAction?("focus_app")
    }

    @objc private func clickStopControl() {
        onAction?("stop_control")
    }

    private func refreshHUD() {
        guard hudActive else {
            ensureHUDTimerRunning(false)
            hudPanel?.orderOut(nil)
            OverlayWindowRegistry.shared.updateHUD(panel: hudPanel, visible: false)
            return
        }
        ensureHUDTimerRunning(true)
        let panel = ensureHUDPanel()
        hudTimerLabel?.stringValue = formattedElapsed()

        let accentColor = hudPaused
            ? NSColor(calibratedRed: 0.22, green: 0.74, blue: 0.97, alpha: 1.0)
            : NSColor(calibratedRed: 0.96, green: 0.62, blue: 0.04, alpha: 1.0)
        hudDot?.textColor = accentColor
        hudContainer?.layer?.borderColor = accentColor.withAlphaComponent(0.60).cgColor

        let subtleFill = NSColor(calibratedWhite: 1.0, alpha: 0.10)
        let subtleBorder = NSColor(calibratedWhite: 1.0, alpha: 0.16)
        let subtleText = NSColor(calibratedWhite: 0.93, alpha: 1.0)

        if hudHidden {
            hudBadge?.isHidden = true
            hudLabel?.isHidden = true
            hudSep?.isHidden = true
            hudPauseBtn?.isHidden = true
            hudClearBtn?.isHidden = true
            hudAppBtn?.isHidden = true
            hudStopBtn?.isHidden = true
            stylePillButton(hudHideBtn, title: " Show ", fill: subtleFill, text: subtleText, border: subtleBorder)
        } else {
            let names = hudControllers.prefix(2).joined(separator: ", ")
            hudBadge?.stringValue = hudPaused ? "PAUSED" : (hudDirectRemote ? "DIRECT" : "REMOTE")
            hudBadge?.textColor = hudPaused
                ? NSColor(calibratedRed: 0.49, green: 0.83, blue: 0.99, alpha: 1.0)
                : NSColor(calibratedRed: 0.99, green: 0.83, blue: 0.30, alpha: 1.0)
            hudBadge?.layer?.backgroundColor = accentColor.withAlphaComponent(0.18).cgColor
            hudLabel?.stringValue = names.isEmpty ? "Remote Control" : names

            if hudPaused {
                stylePillButton(
                    hudPauseBtn,
                    title: " Resume ",
                    fill: NSColor(calibratedRed: 0.22, green: 0.74, blue: 0.97, alpha: 0.24),
                    text: NSColor(calibratedRed: 0.73, green: 0.90, blue: 0.99, alpha: 1.0),
                    border: NSColor(calibratedRed: 0.22, green: 0.74, blue: 0.97, alpha: 0.55)
                )
            } else {
                stylePillButton(hudPauseBtn, title: " Pause ", fill: subtleFill, text: subtleText, border: subtleBorder)
            }
            stylePillButton(hudHideBtn, title: " Hide ", fill: subtleFill, text: subtleText, border: subtleBorder)

            hudBadge?.isHidden = false
            hudLabel?.isHidden = false
            hudSep?.isHidden = false
            hudPauseBtn?.isHidden = false
            hudClearBtn?.isHidden = false
            hudAppBtn?.isHidden = false
            hudStopBtn?.isHidden = false
        }
        panel.layoutIfNeeded()
        if let sz = panel.contentView?.fittingSize {
            var f = panel.frame
            let oldMidX = f.midX
            let oldMaxY = f.maxY
            f.size = NSSize(width: max(sz.width, 108), height: max(sz.height, 36))
            f.origin.x = oldMidX - f.size.width / 2
            f.origin.y = oldMaxY - f.size.height
            panel.setFrame(f, display: true)
        }
        panel.orderFrontRegardless()
        OverlayWindowRegistry.shared.updateHUD(panel: panel, visible: true)
    }

    private func updateCanvasVisibility() {
        guard let view = canvasView, let win = canvasWindow else { return }
        if view.hasAnyContent() {
            if !win.isVisible {
                win.orderFrontRegardless()
            }
            view.needsDisplay = true
            if view.hasDynamicContent() && animTimer == nil {
                animTimer = Timer.scheduledTimer(withTimeInterval: 1.0 / 30.0, repeats: true) { [weak self] _ in
                    self?.tickAnimation()
                }
            }
        } else {
            win.orderOut(nil)
            animTimer?.invalidate()
            animTimer = nil
        }
    }

    private func tickAnimation() {
        guard let view = canvasView else { return }
        view.prune(now: ProcessInfo.processInfo.systemUptime)
        view.needsDisplay = true
        if !view.hasDynamicContent() {
            animTimer?.invalidate()
            animTimer = nil
            if !view.hasAnyContent() {
                canvasWindow?.orderOut(nil)
            }
        }
    }

    private func applyOnMain(_ cmd: OverlayBridgeCommand) {
        switch cmd.kind {
        case "hud":
            let wasActive = hudActive
            hudActive = cmd.active ?? false
            hudPaused = cmd.paused ?? false
            hudControllers = cmd.controllers ?? []
            hudDirectRemote = cmd.direct_remote ?? false
            if hudActive && !wasActive {
                hudStartedAt = ProcessInfo.processInfo.systemUptime
            }
            if !hudActive {
                hudHidden = false
                hudPaused = false
                hudStartedAt = 0
            }
            refreshHUD()

        case "display":
            if let d = cmd.display, d.width > 0, d.height > 0 {
                let matched = NSScreen.screens.first { s in
                    Int(s.frame.width.rounded()) == d.width && Int(s.frame.height.rounded()) == d.height
                } ?? NSScreen.main
                if let frame = matched?.frame, let win = canvasWindow {
                    win.setFrame(frame, display: false)
                }
            }

        case "annotation":
            guard let ev = cmd.annotation else { return }
            let (_, view) = ensureCanvasWindow()
            let aid = ev.actor_id ?? "peer"
            let aname = ev.actor_name ?? aid
            let color = ev.color ?? "#F43F5E"
            let pt = CGPoint(x: min(max(ev.x ?? 0, 0), 1), y: min(max(ev.y ?? 0, 0), 1))
            let now = ProcessInfo.processInfo.systemUptime

            switch ev.kind {
            case "laser":
                var trail = view.lasers[aid] ?? ScreenOverlayCanvasView.LaserTrail(name: aname, color: color, points: [])
                trail.name = aname
                trail.color = color
                trail.points.append((pt, now))
                if trail.points.count > 28 {
                    trail.points.removeFirst(trail.points.count - 28)
                }
                view.lasers[aid] = trail
            case "stroke_start":
                if let sid = ev.stroke_id, !sid.isEmpty {
                    view.strokes.append(ScreenOverlayCanvasView.Stroke(id: sid, actorId: aid, color: color, points: [pt]))
                    if view.strokes.count > 80 {
                        view.strokes.removeFirst(view.strokes.count - 80)
                    }
                }
            case "stroke_point":
                if let sid = ev.stroke_id {
                    for i in stride(from: view.strokes.count - 1, through: 0, by: -1) {
                        if view.strokes[i].id == sid && view.strokes[i].actorId == aid {
                            if view.strokes[i].points.count < 600 {
                                view.strokes[i].points.append(pt)
                            }
                            break
                        }
                    }
                }
            case "undo":
                for i in stride(from: view.strokes.count - 1, through: 0, by: -1) {
                    if view.strokes[i].actorId == aid {
                        view.strokes.remove(at: i)
                        break
                    }
                }
            case "clear":
                view.strokes.removeAll()
                view.lasers.removeAll()
            default:
                break
            }
            updateCanvasVisibility()

        case "cursor":
            guard let c = cmd.cursor else { return }
            let (_, view) = ensureCanvasWindow()
            if c.visible == false || c.dual_mode != true {
                view.cursors.removeValue(forKey: c.actor_id)
            } else {
                view.cursors[c.actor_id] = ScreenOverlayCanvasView.VirtualCursor(
                    name: c.actor_name ?? c.actor_id,
                    color: c.color ?? "#38BDF8",
                    point: CGPoint(x: min(max(c.x, 0), 1), y: min(max(c.y, 0), 1)),
                    clicking: c.clicking ?? false,
                    dualMode: true,
                    updatedAt: ProcessInfo.processInfo.systemUptime
                )
            }
            updateCanvasVisibility()

        case "clear_cursors":
            canvasView?.cursors.removeAll()
            updateCanvasVisibility()

        case "clear_all":
            hudActive = false
            hudHidden = false
            refreshHUD()
            canvasView?.strokes.removeAll()
            canvasView?.lasers.removeAll()
            canvasView?.cursors.removeAll()
            updateCanvasVisibility()

        default:
            break
        }
    }
}

private final class NativeOverlaySocketServer {
    private let socketPath: String
    private let updateNonce: String
    private let onUpdateShutdown: (() -> Void)?
    private let secureSetup: ((String, @escaping (Bool, String?) -> Void) -> Void)?

    private final class SetupReply {
        let lock = NSLock()
        var data: Data?
        func store(ok: Bool, error: String?) {
            var response: [String: Any] = ["ok": ok]
            if let error { response["error"] = error }
            let encoded = try? JSONSerialization.data(withJSONObject: response)
            lock.lock(); data = encoded; lock.unlock()
        }
        func read() -> Data? { lock.lock(); defer { lock.unlock() }; return data }
    }
    private var listenFD: Int32 = -1
    private var running = false
    private let clientsLock = NSLock()
    // Overlay subscribers that receive broadcast events (never one-shot control/update sockets).
    private var clientFDs = Set<Int32>()
    // All currently accepted sockets; stop() uses shutdown() so handleClient() remains the sole closer.
    private var activeFDs = Set<Int32>()
    private var uiController: NativeOverlayUIController?

    init(socketPath: String, updateNonce: String = "", secureSetup: ((String, @escaping (Bool, String?) -> Void) -> Void)? = nil, onUpdateShutdown: (() -> Void)? = nil) {
        self.socketPath = socketPath
        self.updateNonce = updateNonce
        self.onUpdateShutdown = onUpdateShutdown
        self.secureSetup = secureSetup
    }

    func start() -> Bool {
        signal(SIGPIPE, SIG_IGN)
        unlink(socketPath)
        let fd = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { return false }

        var addr = sockaddr_un()
        addr.sun_family = sa_family_t(AF_UNIX)
        let pathBytes = Array(socketPath.utf8)
        let maxLen = MemoryLayout.size(ofValue: addr.sun_path) - 1
        guard pathBytes.count <= maxLen else {
            Darwin.close(fd)
            return false
        }
        withUnsafeMutablePointer(to: &addr.sun_path) { ptr in
            ptr.withMemoryRebound(to: CChar.self, capacity: maxLen + 1) { dst in
                for (i, b) in pathBytes.enumerated() {
                    dst[i] = CChar(bitPattern: b)
                }
                dst[pathBytes.count] = 0
            }
        }
        let bindRes = withUnsafePointer(to: &addr) { ptr in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sa in
                Darwin.bind(fd, sa, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard bindRes == 0 else {
            Darwin.close(fd)
            return false
        }
        chmod(socketPath, 0o600)
        guard Darwin.listen(fd, 8) == 0 else {
            Darwin.close(fd)
            unlink(socketPath)
            return false
        }

        uiController = NativeOverlayUIController(
            onAction: { [weak self] action in
                self?.broadcastEvent(action)
            },
            onRawEvent: { [weak self] rawJSON in
                self?.broadcastRawJSON(rawJSON)
            }
        )
        LocalMouseTracker.shared.start { [weak self] in
            self?.broadcastEvent("local_mouse_active")
        }

        listenFD = fd
        clientsLock.lock()
        running = true
        clientsLock.unlock()
        DispatchQueue.global(qos: .userInteractive).async { [weak self] in
            self?.acceptLoop()
        }
        return true
    }

    private func isRunning() -> Bool {
        clientsLock.lock()
        defer { clientsLock.unlock() }
        return running
    }

    func stop() {
        clientsLock.lock()
        running = false
        clientFDs.removeAll()
        for cfd in activeFDs {
            Darwin.shutdown(cfd, SHUT_RDWR)
        }
        clientsLock.unlock()
        LocalMouseTracker.shared.stop()
        uiController?.shutdown()
        uiController = nil
        if listenFD >= 0 {
            Darwin.close(listenFD)
            listenFD = -1
        }
        unlink(socketPath)
    }

    private func broadcastEvent(_ name: String) {
        broadcastRawJSON("{\"event\":\"\(name)\"}")
    }

    private func broadcastRawJSON(_ line: String) {
        let data = Data((line + "\n").utf8)
        clientsLock.lock()
        let fds = Array(clientFDs)
        clientsLock.unlock()
        for cfd in fds {
            _ = writeAllFD(cfd, data)
        }
    }

    private func acceptLoop() {
        while isRunning() && listenFD >= 0 {
            let clientFD = Darwin.accept(listenFD, nil, nil)
            if clientFD < 0 {
                if !isRunning() { break }
                continue
            }
            var noSigPipe: Int32 = 1
            setsockopt(clientFD, SOL_SOCKET, SO_NOSIGPIPE, &noSigPipe, socklen_t(MemoryLayout<Int32>.size))
            clientsLock.lock()
            if !running {
                clientsLock.unlock()
                Darwin.close(clientFD)
                break
            }
            activeFDs.insert(clientFD)
            clientsLock.unlock()
            DispatchQueue.global(qos: .userInteractive).async { [weak self] in
                self?.handleClient(clientFD)
            }
        }
    }

    private func handleClient(_ fd: Int32) {
        defer {
            clientsLock.lock()
            clientFDs.remove(fd)
            activeFDs.remove(fd)
            clientsLock.unlock()
            Darwin.close(fd)
        }
        let maxLineBytes = 1024 * 1024
        let decoder = JSONDecoder()
        var buffer = Data()
        var chunk = [UInt8](repeating: 0, count: 8192)
        var isOverlayClient = false
        while isRunning() {
            let n = Darwin.read(fd, &chunk, chunk.count)
            if n <= 0 { break }
            buffer.append(chunk, count: n)
            var exceededLimit = false
            while let nlIndex = buffer.firstIndex(of: 0x0A) {
                if nlIndex > maxLineBytes {
                    exceededLimit = true
                    break
                }
                let lineData = buffer.subdata(in: 0..<nlIndex)
                buffer.removeSubrange(0...nlIndex)
                if lineData.isEmpty { continue }
                guard let cmd = try? decoder.decode(OverlayBridgeCommand.self, from: lineData) else {
                    continue
                }
                if cmd.kind == "quit_for_update" {
                    guard !updateNonce.isEmpty, cmd.nonce == updateNonce else { return }
                    DispatchQueue.main.sync { self.onUpdateShutdown?() }
                    let ack = Array("update-shutdown-ready\n".utf8)
                    _ = ack.withUnsafeBytes { Darwin.write(fd, $0.baseAddress, $0.count) }
                    return
                }
                if cmd.kind == "secure_desktop_setup" {
                    guard !updateNonce.isEmpty, cmd.nonce == updateNonce,
                          let action = cmd.action, ["register", "unregister", "open_settings"].contains(action),
                          let secureSetup else { return }
                    let done = DispatchSemaphore(value: 0)
                    let reply = SetupReply()
                    DispatchQueue.main.async {
                        secureSetup(action) { ok, error in reply.store(ok: ok, error: error); done.signal() }
                    }
                    guard done.wait(timeout: .now() + 120) == .success, var data = reply.read() else { return }
                    data.append(0x0A)
                    data.withUnsafeBytes { bytes in
                        var offset = 0
                        while offset < bytes.count {
                            let count = Darwin.write(fd, bytes.baseAddress!.advanced(by: offset), bytes.count - offset)
                            if count <= 0 { break }
                            offset += count
                        }
                    }
                    return
                }
                if !isOverlayClient {
                    isOverlayClient = true
                    clientsLock.lock()
                    if running {
                        clientFDs.insert(fd)
                    }
                    clientsLock.unlock()
                }
                uiController?.apply(cmd)
            }
            if exceededLimit || buffer.count > maxLineBytes {
                break
            }
        }
    }
}

#if TAILASSIST_RUNTIME_TEST
private let defaults = NativeRuntimeConfiguration(environment: [:])
precondition(defaults.dashboardURL.absoluteString == "http://127.0.0.1:7443")
for (address, expected) in [("127.0.0.1:17543", "http://127.0.0.1:17543"), ("0.0.0.0:17543", "http://127.0.0.1:17543"), ("[::1]:17543", "http://[::1]:17543"), ("[::]:17543", "http://[::1]:17543")] {
    let value = NativeRuntimeConfiguration(environment: ["TAILASSIST_ADDR": address, "TAILASSIST_DATA_DIR": "/tmp/tailassist-config-test"])
    precondition(value.dashboardURL.absoluteString == expected)
    precondition(value.bridgeDirectory.path == "/tmp/tailassist-config-test/native")
    precondition(value.logsDirectory.path == "/tmp/tailassist-config-test/logs")
}
for invalid in ["evil.example:7443", "127.0.0.1:0", "user@localhost:7443", "localhost:7443/unsafe"] {
    precondition(NativeRuntimeConfiguration(environment: ["TAILASSIST_ADDR": invalid]).dashboardURL == defaults.dashboardURL)
}
print("native runtime configuration tests passed")
#else
let app = NSApplication.shared
let delegate = TailAssistAppDelegate()
app.delegate = delegate
app.setActivationPolicy(.regular)
app.run()
#endif
