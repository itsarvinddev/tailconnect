import Darwin
import Foundation

struct NativeRuntimeConfiguration {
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

struct HealthPayload: Decodable {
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

func isLoopbackHost(_ host: String?) -> Bool {
    guard let host else { return false }
    let normalized = host.trimmingCharacters(in: CharacterSet(charactersIn: "[]")).lowercased()
    return normalized == "127.0.0.1" || normalized == "localhost" || normalized == "::1"
}

/// Clears a stale/mismatched TCC entry ONLY for this app's own bundle ID when
/// macOS currently reports the permission as NOT granted, so upgrading from an
/// older unsigned/ad-hoc build never forces the user to manually click '-' and
/// '+' in System Settings.
func resetOwnStaleTCCEntry(service: String) {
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

func writeAllFD(_ fd: Int32, _ data: Data) -> Bool {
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
