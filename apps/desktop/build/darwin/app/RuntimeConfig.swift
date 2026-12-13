import Darwin
import Foundation

struct NativeRuntimeConfiguration {
    static let testBundleIdentifier = "dev.itsarvind.tailassist.test"
    let isTestApp: Bool
    let daemonEnvironment: [String: String]
    let dashboardURL: URL
    let bridgeDirectory: URL
    let logsDirectory: URL

    init(environment: [String: String] = ProcessInfo.processInfo.environment,
         bundleIdentifier: String? = Bundle.main.bundleIdentifier) {
        isTestApp = bundleIdentifier == Self.testBundleIdentifier
        var dashboard = URL(string: isTestApp ? "http://127.0.0.1:17445" : "http://127.0.0.1:7443")!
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
        var env = environment
        if isTestApp {
            // Finder launches without the packaging environment. Derive isolation
            // from this bundle's identity and keep harness port and data overrides.
            let address = "127.0.0.1:\(dashboard.port ?? 17445)"
            dashboard = URL(string: "http://" + address)!
            env["TAILASSIST_ADDR"] = address
            let dataDir = (env["TAILASSIST_DATA_DIR"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            env["TAILASSIST_DATA_DIR"] = dataDir.isEmpty
                ? (NSHomeDirectory() as NSString).appendingPathComponent("Library/Application Support/TailAssist Test")
                : (dataDir as NSString).expandingTildeInPath
            env["TAILASSIST_MODE"] = "dev-local"
            env["TAILASSIST_NO_UPDATE_CHECK"] = "1"
            env["TAILASSIST_NO_TELEMETRY"] = "1"
            env["TAILASSIST_ENABLE_FUNNEL"] = "0"
            env["TAILASSIST_TAILCAT"] = "0"
            env["TAILASSIST_TAILCAT_UNATTENDED"] = "0"
            env.removeValue(forKey: "TAILASSIST_DIRECT_ADDR")
        }
        daemonEnvironment = env
        dashboardURL = dashboard
        if let dataDir = env["TAILASSIST_DATA_DIR"], !dataDir.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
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
}

func isLoopbackHost(_ host: String?) -> Bool {
    guard let host else { return false }
    let normalized = host.trimmingCharacters(in: CharacterSet(charactersIn: "[]")).lowercased()
    return normalized == "127.0.0.1" || normalized == "localhost" || normalized == "::1"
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
