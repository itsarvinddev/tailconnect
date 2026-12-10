import ApplicationServices
import AudioToolbox
import Cocoa
import CoreGraphics
import CoreMedia
import CoreVideo
import Darwin
import Foundation
import ScreenCaptureKit
import VideoToolbox
import WebKit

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

final class TailAssistAppDelegate: NSObject, NSApplicationDelegate, NSWindowDelegate, WKNavigationDelegate, WKUIDelegate, WKDownloadDelegate {
    private let dashboardURL = URL(string: "http://127.0.0.1:7443")!
    private let healthURL = URL(string: "http://127.0.0.1:7443/api/health")!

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
    private var isQuitting = false
    private var loadedInitialURL = false
    private var consecutiveRestarts = 0

    func applicationDidFinishLaunching(_ notification: Notification) {
        // Single-instance check: activate existing TailAssist window instead of spawning a second instance.
        if let bundleID = Bundle.main.bundleIdentifier {
            let others = NSRunningApplication.runningApplications(withBundleIdentifier: bundleID)
                .filter { $0.processIdentifier != ProcessInfo.processInfo.processIdentifier }
            if let existing = others.first {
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
        healthTimer?.invalidate()
        healthTimer = nil
        stopDaemon()
        captureServer?.stop()
        captureServer = nil
        hidServer?.stop()
        hidServer = nil
        try? logHandle?.close()
        logHandle = nil
    }

    private func startNativeBridges() {
        let caches = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first
            ?? URL(fileURLWithPath: NSHomeDirectory()).appendingPathComponent("Library/Caches")
        let dir = caches.appendingPathComponent("TailAssist", isDirectory: true)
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
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
    }

    func windowShouldClose(_ sender: NSWindow) -> Bool {
        // Hide to Menu Bar on red close button so active sessions stay alive.
        sender.orderOut(nil)
        return false
    }

    // MARK: - WKNavigationDelegate & WKDownloadDelegate

    func webView(_ webView: WKWebView, decidePolicyFor navigationAction: WKNavigationAction, decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        guard let url = navigationAction.request.url else {
            decisionHandler(.allow)
            return
        }
        // Keep local TailAssist UI inside the native window; open external links
        // (e.g. Tailscale SSO login) in the system browser.
        if url.scheme == "about" || url.host == "127.0.0.1" || url.host == "localhost" {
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
        completionHandler(dest)
    }

    func downloadDidFinish(_ download: WKDownload) {
        // File saved cleanly to ~/Downloads.
    }

    // MARK: - WKUIDelegate (WebRTC mic/cam, native file picker, external popups)

    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration, for navigationAction: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        if let url = navigationAction.request.url {
            if url.host == "127.0.0.1" || url.host == "localhost" {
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
        if origin.host == "127.0.0.1" || origin.host == "localhost" {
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
        let base = FileManager.default.urls(for: .libraryDirectory, in: .userDomainMask).first
            ?? URL(fileURLWithPath: NSHomeDirectory()).appendingPathComponent("Library")
        return base.appendingPathComponent("Logs/TailAssist", isDirectory: true)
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
        if let sockPath = hidSocketPath {
            env["TAILASSIST_DARWIN_HID_SOCK"] = sockPath
        }
        if let capPath = captureSocketPath {
            env["TAILASSIST_DARWIN_CAPTURE_SOCK"] = capPath
        }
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
        let opts = [kAXTrustedCheckOptionPrompt.takeUnretainedValue() as String: true] as CFDictionary
        _ = AXIsProcessTrustedWithOptions(opts)
        if let settingsURL = URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility") {
            NSWorkspace.shared.open(settingsURL)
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

private final class NativeHIDSocketServer {
    private let socketPath: String
    private var listenFD: Int32 = -1
    private var running = false
    private let stateLock = NSLock()
    private var lastX: Double = 0.5
    private var lastY: Double = 0.5
    private var pressedButtons = Set<String>()
    private var pressedKeys = Set<UInt16>()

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
            return "{\"trusted\":\(trusted ? "true" : "false"),\"ax\":\(ax ? "true" : "false"),\"post_event\":\(post ? "true" : "false")}"
        case "prompt":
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
            _ = sem.wait(timeout: .now() + 1.5)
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
        stateLock.unlock()

        if let ev = CGEvent(mouseEventSource: nil, mouseType: etype, mouseCursorPosition: pt, mouseButton: cbtn) {
            if !flags.isEmpty { ev.flags = flags }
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
        if let ev = CGEvent(mouseEventSource: nil, mouseType: etype, mouseCursorPosition: pt, mouseButton: cbtn) {
            if !flags.isEmpty { ev.flags = flags }
            ev.post(tap: .cghidEventTap)
        }
    }

    private func postScroll(_ dx: Double, _ dy: Double) {
        let wy = Int32(max(min(-dy, 2000), -2000))
        let wx = Int32(max(min(dx, 2000), -2000))
        if let ev = CGEvent(scrollWheelEvent2Source: nil, units: .pixel, wheelCount: 2, wheel1: wy, wheel2: wx, wheel3: 0) {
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

        if let ev = CGEvent(keyboardEventSource: nil, virtualKey: CGKeyCode(keycode), keyDown: pressed) {
            if !flags.isEmpty { ev.flags = flags }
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
            if let ev = CGEvent(keyboardEventSource: nil, virtualKey: CGKeyCode(code), keyDown: false) {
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
    let bitrate_kbps: Int?
    let audio_enabled: Bool?
    let exclude_self_audio: Bool?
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
    private let targetFPS: Int
    private let bitrateKbps: Int
    private let captureAudio: Bool
    private let excludeSelfAudio: Bool

    private var stream: SCStream?
    private var compressionSession: VTCompressionSession?
    private var opusEncoder: NativeOpusAudioEncoder?
    private var stopped = false
    private var forceNextKeyframe = true
    private var lastPixelBuffer: CVPixelBuffer?
    private var lastEncodeUptimeNs: UInt64 = 0
    private var outWidth: Int = 1920
    private var outHeight: Int = 1080
    private var audioActive = false
    private var onStopped: (() -> Void)?

    init(
        clientFD: Int32,
        displayID: CGDirectDisplayID,
        fps: Int,
        bitrateKbps: Int,
        captureAudio: Bool,
        excludeSelfAudio: Bool,
        onStopped: @escaping () -> Void
    ) {
        self.clientFD = clientFD
        self.targetDisplayID = displayID
        self.targetFPS = max(5, min(fps, 60))
        self.bitrateKbps = max(300, min(bitrateKbps, 16000))
        self.captureAudio = captureAudio
        self.excludeSelfAudio = excludeSelfAudio
        self.onStopped = onStopped
        super.init()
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
            let display = content.displays.first(where: { $0.displayID == self.targetDisplayID }) ?? content.displays.first
            guard let chosen = display else {
                completion(.failure(NSError(domain: "TailAssistCapture", code: 2, userInfo: [NSLocalizedDescriptionKey: "No active display available for ScreenCaptureKit"])))
                return
            }

            // Cap capture resolution at 1920x1080 (preserving aspect ratio, even dimensions)
            // for crisp, ultra-low-latency streaming across Tailscale & Wi-Fi.
            var w = max(chosen.width, 2)
            var h = max(chosen.height, 2)
            if let mode = CGDisplayCopyDisplayMode(chosen.displayID) {
                let pw = mode.pixelWidth
                let ph = mode.pixelHeight
                if pw > 0 && ph > 0 {
                    w = pw
                    h = ph
                }
            }
            let maxW = 1920
            let maxH = 1080
            if w > maxW || h > maxH {
                let scale = min(Double(maxW) / Double(w), Double(maxH) / Double(h))
                w = max(2, Int((Double(w) * scale).rounded()) & ~1)
                h = max(2, Int((Double(h) * scale).rounded()) & ~1)
            } else {
                w = max(2, w & ~1)
                h = max(2, h & ~1)
            }
            self.outWidth = w
            self.outHeight = h

            do {
                try self.setupEncoder(width: w, height: h)
                let filter = SCContentFilter(display: chosen, excludingWindows: [])
                let cfg = SCStreamConfiguration()
                cfg.width = w
                cfg.height = h
                cfg.pixelFormat = kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
                cfg.colorSpaceName = CGColorSpace.sRGB
                cfg.minimumFrameInterval = CMTime(value: 1, timescale: CMTimeScale(self.targetFPS))
                cfg.queueDepth = 3
                cfg.showsCursor = true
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

                let scStream = SCStream(filter: filter, configuration: cfg, delegate: self)
                try scStream.addStreamOutput(self, type: .screen, sampleHandlerQueue: self.queue)
                if self.audioActive {
                    try scStream.addStreamOutput(self, type: .audio, sampleHandlerQueue: self.audioQueue)
                }
                self.stream = scStream
                scStream.startCapture { startErr in
                    if let startErr {
                        self.stop()
                        completion(.failure(startErr))
                        return
                    }
                    self.forceNextKeyframe = true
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
        let encoderSpec: [CFString: Any] = [
            kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder: true
        ]
        let status = VTCompressionSessionCreate(
            allocator: nil,
            width: Int32(width),
            height: Int32(height),
            codecType: kCMVideoCodecType_H264,
            encoderSpecification: encoderSpec as CFDictionary,
            imageBufferAttributes: nil,
            compressedDataAllocator: nil,
            outputCallback: nil,
            refcon: nil,
            compressionSessionOut: &sess
        )
        guard status == noErr, let session = sess else {
            throw NSError(domain: "TailAssistCapture", code: Int(status), userInfo: [NSLocalizedDescriptionKey: "VTCompressionSessionCreate failed (\(status))"])
        }

        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_RealTime, value: kCFBooleanTrue)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AllowFrameReordering, value: kCFBooleanFalse)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ExpectedFrameRate, value: NSNumber(value: targetFPS))
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameInterval, value: NSNumber(value: targetFPS * 2))
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameIntervalDuration, value: NSNumber(value: 2.0))
        let avgBits = bitrateKbps * 1000
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AverageBitRate, value: NSNumber(value: avgBits))
        let maxBytesPerSec = Int(Double(avgBits) * 1.4 / 8.0)
        let dataRateLimits: [NSNumber] = [NSNumber(value: maxBytesPerSec), NSNumber(value: 1)]
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_DataRateLimits, value: dataRateLimits as CFArray)
        VTCompressionSessionPrepareToEncodeFrames(session)
        compressionSession = session
    }

    func requestKeyframe() {
        queue.async { [weak self] in
            guard let self, !self.stopped else { return }
            self.forceNextKeyframe = true
            if let buf = self.lastPixelBuffer {
                let nowPts = CMClockGetTime(CMClockGetHostTimeClock())
                self.encodeBufferLocked(buf, pts: nowPts, forceKey: true)
            }
        }
    }

    func stop() {
        queue.async { [weak self] in
            self?.stopLocked()
        }
    }

    private func stopLocked() {
        guard !stopped else { return }
        stopped = true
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
            durNs = min(max(delta, 5_000_000), 250_000_000)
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
        ) { [weak self] encodeStatus, _, sampleBuffer in
            guard let self, encodeStatus == noErr, let sbuf = sampleBuffer, CMSampleBufferDataIsReady(sbuf) else { return }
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
            CMVideoFormatDescriptionGetH264ParameterSetAtIndex(
                fmtDesc,
                parameterSetIndex: 0,
                parameterSetPointerOut: nil,
                parameterSetSizeOut: nil,
                parameterSetCountOut: &paramCount,
                nalUnitHeaderLengthOut: &nalHeaderLen
            )
            if isKeyFrame && paramCount > 0 {
                for idx in 0..<paramCount {
                    var ptr: UnsafePointer<UInt8>?
                    var size = 0
                    let st = CMVideoFormatDescriptionGetH264ParameterSetAtIndex(
                        fmtDesc,
                        parameterSetIndex: idx,
                        parameterSetPointerOut: &ptr,
                        parameterSetSizeOut: &size,
                        parameterSetCountOut: nil,
                        nalUnitHeaderLengthOut: nil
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
                let sem = DispatchSemaphore(value: 0)
                DispatchQueue.main.async {
                    // ScreenCaptureKit content query reliably registers TailAssist.app
                    // in System Settings -> Screen & System Audio Recording on macOS 15+.
                    SCShareableContent.getExcludingDesktopWindows(false, onScreenWindowsOnly: true) { _, _ in }
                    ready = CGRequestScreenCaptureAccess()
                    sem.signal()
                }
                _ = sem.wait(timeout: .now() + 1.5)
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

        case "stop":
            stopActiveSession()
            sendJSONLine(fd, "{\"ok\":true}")
            Darwin.close(fd)

        case "start":
            stopActiveSession()
            let allDisplays = enumerateBridgeDisplays()
            let requested = cmd.display_id ?? "display-0"
            let targetCGID = allDisplays.first(where: { $0.0.id == requested })?.1
                ?? allDisplays.first?.1
                ?? CGMainDisplayID()
            let fps = cmd.fps ?? 30
            let bitrate = cmd.bitrate_kbps ?? 2500
            let audioEnabled = cmd.audio_enabled ?? true
            let excludeSelfAudio = cmd.exclude_self_audio ?? true

            var sessionRef: ScreenKitVideoSession?
            let session = ScreenKitVideoSession(
                clientFD: fd,
                displayID: targetCGID,
                fps: fps,
                bitrateKbps: bitrate,
                captureAudio: audioEnabled,
                excludeSelfAudio: excludeSelfAudio,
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
                    _ = session.sendControlHeader("{\"ok\":true,\"width\":\(w),\"height\":\(h),\"fps\":\(actualFPS),\"audio\":\(audioOK ? "true" : "false")}\n")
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

let app = NSApplication.shared
let delegate = TailAssistAppDelegate()
app.delegate = delegate
app.setActivationPolicy(.regular)
app.run()
