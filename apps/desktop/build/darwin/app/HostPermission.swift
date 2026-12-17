import ApplicationServices
import CoreGraphics
import Foundation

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
