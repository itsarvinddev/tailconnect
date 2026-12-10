import Cocoa
import Foundation

private struct HealthPayload: Decodable {
    let status: String?
    let version: String?
    let mode: String?
    let backend_state: String?
    let tailnet_ready: Bool?
    let magic_dns_name: String?
    let auth_url: String?
    let active_rooms: Int?
}

final class TailAssistAppDelegate: NSObject, NSApplicationDelegate {
    private let dashboardURL = URL(string: "http://127.0.0.1:7443")!
    private let healthURL = URL(string: "http://127.0.0.1:7443/api/health")!

    private var statusItem: NSStatusItem?
    private var statusLineItem: NSMenuItem?
    private var signInMenuItem: NSMenuItem?
    private var currentAuthURL: URL?

    private var daemonProcess: Process?
    private var logHandle: FileHandle?
    private var healthTimer: Timer?
    private var isQuitting = false
    private var openedInitialDashboard = false
    private var consecutiveRestarts = 0

    func applicationDidFinishLaunching(_ notification: Notification) {
        // Single-instance check: if another TailAssist.app is already running,
        // open the dashboard and exit immediately.
        if let bundleID = Bundle.main.bundleIdentifier {
            let others = NSRunningApplication.runningApplications(withBundleIdentifier: bundleID)
                .filter { $0.processIdentifier != ProcessInfo.processInfo.processIdentifier }
            if !others.isEmpty {
                NSWorkspace.shared.open(dashboardURL)
                NSApp.terminate(nil)
                return
            }
        }

        setupMenuBar()
        ensureDaemonRunningAndOpenDashboard()

        healthTimer = Timer.scheduledTimer(withTimeInterval: 4.0, repeats: true) { [weak self] _ in
            self?.refreshHealth()
        }
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        openDashboard(nil)
        return true
    }

    func applicationWillTerminate(_ notification: Notification) {
        isQuitting = true
        healthTimer?.invalidate()
        healthTimer = nil
        stopDaemon()
        try? logHandle?.close()
        logHandle = nil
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

        menu.addItem(NSMenuItem.separator())

        let openItem = NSMenuItem(title: "Open Dashboard", action: #selector(openDashboard(_:)), keyEquivalent: "o")
        openItem.target = self
        menu.addItem(openItem)

        let copyItem = NSMenuItem(title: "Copy Dashboard URL", action: #selector(copyDashboardURL(_:)), keyEquivalent: "")
        copyItem.target = self
        menu.addItem(copyItem)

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

    private func ensureDaemonRunningAndOpenDashboard() {
        probeHealth { [weak self] payload in
            guard let self else { return }
            if let payload {
                self.updateMenu(with: payload)
                self.openDashboardOnce()
                return
            }
            self.startDaemon()
            self.waitUntilHealthyAndOpen(attemptsRemaining: 50)
        }
    }

    private func waitUntilHealthyAndOpen(attemptsRemaining: Int) {
        if isQuitting { return }
        probeHealth { [weak self] payload in
            guard let self else { return }
            if let payload {
                self.updateMenu(with: payload)
                self.openDashboardOnce()
                return
            }
            if attemptsRemaining > 0 {
                DispatchQueue.main.asyncAfter(deadline: .now() + 0.15) { [weak self] in
                    self?.waitUntilHealthyAndOpen(attemptsRemaining: attemptsRemaining - 1)
                }
            } else {
                // Open dashboard URL anyway so user sees status even on slow boot.
                self.openDashboardOnce()
            }
        }
    }

    private func openDashboardOnce() {
        guard !openedInitialDashboard else { return }
        openedInitialDashboard = true
        NSWorkspace.shared.open(dashboardURL)
    }

    private func daemonBinaryURL() -> URL? {
        guard let execDir = Bundle.main.executableURL?.deletingLastPathComponent() else {
            return nil
        }
        let bin = execDir.appendingPathComponent("tailassist-desktop")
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
        guard daemonProcess == nil, let binURL = daemonBinaryURL() else { return }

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

    // MARK: - Menu Actions

    @objc private func openDashboard(_ sender: Any?) {
        NSWorkspace.shared.open(dashboardURL)
    }

    @objc private func openSignInURL(_ sender: Any?) {
        if let url = currentAuthURL {
            NSWorkspace.shared.open(url)
        } else {
            NSWorkspace.shared.open(dashboardURL)
        }
    }

    @objc private func copyDashboardURL(_ sender: Any?) {
        let pb = NSPasteboard.general
        pb.clearContents()
        pb.setString(dashboardURL.absoluteString, forType: .string)
    }

    @objc private func openLogsFolder(_ sender: Any?) {
        let dir = logsDirectoryURL()
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        NSWorkspace.shared.open(dir)
    }

    @objc private func restartEngine(_ sender: Any?) {
        consecutiveRestarts = 0
        stopDaemon()
        statusLineItem?.title = "TailAssist — Restarting…"
        startDaemon()
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.5) { [weak self] in
            self?.refreshHealth()
        }
    }

    @objc private func quitApp(_ sender: Any?) {
        NSApp.terminate(nil)
    }
}

let app = NSApplication.shared
let delegate = TailAssistAppDelegate()
app.delegate = delegate
app.setActivationPolicy(.accessory)
app.run()
