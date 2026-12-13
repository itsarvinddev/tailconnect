import ApplicationServices
import CoreGraphics
import Foundation

// Requests run in the installed app so macOS identifies the correct bundle.
// A failed preflight may be an intentional denial. Never erase that decision.
enum HostPermission: String, CaseIterable {
    case screenRecording = "ScreenCapture"
    case accessibility = "Accessibility"

    var title: String {
        switch self {
        case .screenRecording: return "Screen Recording Settings…"
        case .accessibility: return "Accessibility Settings…"
        }
    }

    var settingsURL: URL {
        URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_\(rawValue)")!
    }

    private var granted: Bool {
        switch self {
        case .screenRecording: return CGPreflightScreenCaptureAccess()
        case .accessibility: return AXIsProcessTrusted() || CGPreflightPostEventAccess()
        }
    }

    // Called only by a menu selection or a host dashboard settings action.
    func requestIfNeeded() {
        guard !granted else { return }
        switch self {
        case .screenRecording:
            _ = CGRequestScreenCaptureAccess()
        case .accessibility:
            let options = [kAXTrustedCheckOptionPrompt.takeUnretainedValue() as String: true] as CFDictionary
            _ = AXIsProcessTrustedWithOptions(options)
        }
    }

    // The dashboard opens the matching Settings pane itself. Its socket
    // deadline is two seconds. If an OS prompt outlives this request, return
    // the current status and let subsequent probes observe the user's choice.
    func requestFromBridge() -> Bool {
        if granted { return true }
        let done = DispatchSemaphore(value: 0)
        DispatchQueue.main.async {
            self.requestIfNeeded()
            done.signal()
        }
        _ = done.wait(timeout: .now() + 1)
        return granted
    }
}
