import Cocoa
import Foundation
import VideoToolbox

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
// Verify 3-tier VideoToolbox encoder fallback specifications (H.264 & HEVC).
let hevcTiers = videoToolboxEncoderTiers(isHEVC: true)
precondition(hevcTiers.count == 3)
precondition(!hevcTiers[0].isSoftwareFallback && !hevcTiers[1].isSoftwareFallback && hevcTiers[2].isSoftwareFallback)
precondition((hevcTiers[0].specification?[kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder] as? Bool) == true)
precondition((hevcTiers[0].specification?[kVTVideoEncoderSpecification_EnableLowLatencyRateControl] as? Bool) == true)
precondition((hevcTiers[1].specification?[kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder] as? Bool) == false)
precondition(hevcTiers[1].specification?[kVTVideoEncoderSpecification_EnableLowLatencyRateControl] == nil)
precondition(hevcTiers[2].specification == nil)

let h264Tiers = videoToolboxEncoderTiers(isHEVC: false)
precondition(h264Tiers.count == 3)
precondition((h264Tiers[0].specification?[kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder] as? Bool) == false)
precondition(h264Tiers[2].specification == nil)

// Verify Privacy Screen local Ctrl+Option+Cmd+Escape matcher ignores remote-injected keys.
precondition(PrivacyScreenController.isLocalEscapeShortcut(keyCode: 0x35, modifierFlags: [.control, .option, .command], eventSourceUserData: 0))
precondition(!PrivacyScreenController.isLocalEscapeShortcut(keyCode: 0x35, modifierFlags: [.control, .option, .command], eventSourceUserData: LocalMouseTracker.injectedEventTag))
precondition(!PrivacyScreenController.isLocalEscapeShortcut(keyCode: 0x35, modifierFlags: [.option, .command], eventSourceUserData: 0))
precondition(!PrivacyScreenController.isLocalEscapeShortcut(keyCode: 0x00, modifierFlags: [.control, .option, .command], eventSourceUserData: 0))

// Verify OverlayBridgeCommand decodes both "cmd" and "kind" privacy_screen messages.
let testDecoder = JSONDecoder()
if let psCmd = try? testDecoder.decode(OverlayBridgeCommand.self, from: Data("{\"cmd\":\"privacy_screen\",\"enabled\":true}".utf8)) {
    precondition(psCmd.commandName == "privacy_screen" && psCmd.enabled == true)
} else {
    preconditionFailure("Failed to decode cmd privacy_screen")
}
if let statusCmd = try? testDecoder.decode(OverlayBridgeCommand.self, from: Data("{\"cmd\":\"privacy_screen_status\"}".utf8)) {
    precondition(statusCmd.commandName == "privacy_screen_status")
} else {
    preconditionFailure("Failed to decode cmd privacy_screen_status")
}
if let hudCmd = try? testDecoder.decode(OverlayBridgeCommand.self, from: Data("{\"kind\":\"hud\",\"active\":true}".utf8)) {
    precondition(hudCmd.commandName == "hud" && hudCmd.active == true)
} else {
    preconditionFailure("Failed to decode kind hud")
}
print("native runtime configuration tests passed")
#else
let app = NSApplication.shared
let delegate = TailAssistAppDelegate()
app.delegate = delegate
app.setActivationPolicy(.regular)
app.run()
#endif
