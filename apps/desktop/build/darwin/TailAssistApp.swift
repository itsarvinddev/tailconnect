import ApplicationServices
import Cocoa
import CoreGraphics
import Darwin
import Foundation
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
        startNativeHIDBridge()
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
        hidServer?.stop()
        hidServer = nil
        try? logHandle?.close()
        logHandle = nil
    }

    private func startNativeHIDBridge() {
        let caches = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first
            ?? URL(fileURLWithPath: NSHomeDirectory()).appendingPathComponent("Library/Caches")
        let dir = caches.appendingPathComponent("TailAssist", isDirectory: true)
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let sockPath = dir.appendingPathComponent("hid.sock").path
        let server = NativeHIDSocketServer(socketPath: sockPath)
        if server.start() {
            hidServer = server
            hidSocketPath = sockPath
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
            let trusted = AXIsProcessTrusted()
            return trusted ? "{\"trusted\":true}" : "{\"trusted\":false}"
        case "prompt":
            var trusted = false
            let sem = DispatchSemaphore(value: 0)
            DispatchQueue.main.async {
                let opts = [kAXTrustedCheckOptionPrompt.takeUnretainedValue() as String: true] as CFDictionary
                trusted = AXIsProcessTrustedWithOptions(opts)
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

let app = NSApplication.shared
let delegate = TailAssistAppDelegate()
app.delegate = delegate
app.setActivationPolicy(.regular)
app.run()
