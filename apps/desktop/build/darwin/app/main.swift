import Cocoa
import Foundation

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
// Verify macOS Spaces / Mission Control arrow + fn + numpad classification flags.
for arrow: UInt16 in [0x7B, 0x7C, 0x7D, 0x7E] {
    let flags = darwinKeyClassificationFlags(for: arrow)
    precondition(flags.contains(.maskNumericPad) && flags.contains(.maskSecondaryFn))
}
precondition(darwinKeyClassificationFlags(for: 0x73) == .maskSecondaryFn) // Home
precondition(darwinKeyClassificationFlags(for: 0x7A) == .maskSecondaryFn) // F1
precondition(darwinKeyClassificationFlags(for: 0x57) == .maskNumericPad)  // Numpad 5
precondition(darwinKeyClassificationFlags(for: 0x00).isEmpty)             // A
print("native runtime configuration tests passed")
#else
let app = NSApplication.shared
let delegate = TailAssistAppDelegate()
app.delegate = delegate
app.setActivationPolicy(.regular)
app.run()
#endif
