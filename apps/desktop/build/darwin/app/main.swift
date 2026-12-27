import Cocoa
import Foundation
import VideoToolbox

#if TAILCONNECT_RUNTIME_TEST
testOrdinarySessionPolicy()
testLockedCapturePolicy()
testNativePointerMapping()
testNativeOpusAudioEncoder()
testCaptureFrameTiming()
testNativeMetalViewerProtocol()
private let defaults = NativeRuntimeConfiguration(environment: [:])
precondition(defaults.dashboardURL.absoluteString == "http://127.0.0.1:7443")
precondition(!defaults.isTestApp && defaults.daemonEnvironment.isEmpty)
private let testID = "dev.itsarvind.tailassist.test"
private let manual = NativeRuntimeConfiguration(environment: [:], bundleIdentifier: testID)
precondition(manual.isTestApp && manual.dashboardURL.absoluteString == "http://127.0.0.1:17445")
precondition(manual.daemonEnvironment["TAILCONNECT_ADDR"] == "127.0.0.1:17445")
precondition(manual.daemonEnvironment["TAILCONNECT_DATA_DIR"] == NSHomeDirectory() + "/Library/Application Support/TailConnect Test")
precondition(manual.bridgeDirectory != defaults.bridgeDirectory && manual.logsDirectory != defaults.logsDirectory)
private let isolated = NativeRuntimeConfiguration(environment: [
    "TAILCONNECT_ADDR": "0.0.0.0:17543", "TAILCONNECT_DATA_DIR": "/tmp/tailconnect-config-test",
    "TAILCONNECT_MODE": "tailnet", "TAILCONNECT_ENABLE_FUNNEL": "1", "TAILCONNECT_TAILCAT": "1",
    "TAILCONNECT_TAILCAT_UNATTENDED": "1", "TAILCONNECT_DIRECT_ADDR": "0.0.0.0:7444"
], bundleIdentifier: testID)
precondition(isolated.dashboardURL.absoluteString == "http://127.0.0.1:17543")
precondition(isolated.daemonEnvironment["TAILCONNECT_ADDR"] == "127.0.0.1:17543")
precondition(isolated.bridgeDirectory.path == "/tmp/tailconnect-config-test/native")
precondition(isolated.logsDirectory.path == "/tmp/tailconnect-config-test/logs")
for config in [manual, isolated] {
    let env = config.daemonEnvironment
    precondition(env["TAILCONNECT_MODE"] == "dev-local")
    precondition(env["TAILCONNECT_NO_UPDATE_CHECK"] == "1" && env["TAILCONNECT_NO_TELEMETRY"] == "1")
    precondition(env["TAILCONNECT_ENABLE_FUNNEL"] == "0" && env["TAILCONNECT_DIRECT_ADDR"] == nil)
    precondition(env["TAILCONNECT_TAILCAT"] == "0" && env["TAILCONNECT_TAILCAT_UNATTENDED"] == "0")
}
for (address, expected) in [("127.0.0.1:17543", "http://127.0.0.1:17543"), ("0.0.0.0:17543", "http://127.0.0.1:17543"), ("[::1]:17543", "http://[::1]:17543"), ("[::]:17543", "http://[::1]:17543")] {
    let value = NativeRuntimeConfiguration(environment: ["TAILCONNECT_ADDR": address, "TAILCONNECT_DATA_DIR": "/tmp/tailconnect-config-test"])
    precondition(value.dashboardURL.absoluteString == expected)
    precondition(value.bridgeDirectory.path == "/tmp/tailconnect-config-test/native")
    precondition(value.logsDirectory.path == "/tmp/tailconnect-config-test/logs")
}
for invalid in ["evil.example:7443", "127.0.0.1:0", "user@localhost:7443", "localhost:7443/unsafe"] {
    precondition(NativeRuntimeConfiguration(environment: ["TAILCONNECT_ADDR": invalid]).dashboardURL == defaults.dashboardURL)
}
precondition(adoptLegacyEnvironment([
    "TAILASSIST_ADDR": "old", "TAILCONNECT_ADDR": "new",
    "TAILASSIST_UPDATE_READY_PATH": "/x/ready", "PATH": "/usr/bin",
]) == ["TAILCONNECT_ADDR": "new", "TAILCONNECT_UPDATE_READY_PATH": "/x/ready", "PATH": "/usr/bin"])
precondition(HostPermission.allCases == [.screenRecording, .accessibility])
precondition(HostPermission.screenRecording.settingsURL.absoluteString == "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture")
precondition(HostPermission.accessibility.settingsURL.absoluteString == "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility")
for arrow: UInt16 in [0x7B, 0x7C, 0x7D, 0x7E] {
    let flags = darwinKeyClassificationFlags(for: arrow)
    precondition(flags.contains(.maskNumericPad) && flags.contains(.maskSecondaryFn))
}
let keyHome: UInt16 = 0x73
let keyF1: UInt16 = 0x7A
let keyNumpad5: UInt16 = 0x57
let keyA: UInt16 = 0x00
precondition(darwinKeyClassificationFlags(for: keyHome) == .maskSecondaryFn)
precondition(darwinKeyClassificationFlags(for: keyF1) == .maskSecondaryFn)
precondition(darwinKeyClassificationFlags(for: keyNumpad5) == .maskNumericPad)
precondition(darwinKeyClassificationFlags(for: keyA).isEmpty)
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

precondition(PrivacyScreenController.isLocalEscapeShortcut(keyCode: 0x35, modifierFlags: [.control, .option, .command], eventSourceUserData: 0))
precondition(!PrivacyScreenController.isLocalEscapeShortcut(keyCode: 0x35, modifierFlags: [.control, .option, .command], eventSourceUserData: LocalMouseTracker.injectedEventTag))
precondition(!PrivacyScreenController.isLocalEscapeShortcut(keyCode: 0x35, modifierFlags: [.option, .command], eventSourceUserData: 0))
precondition(!PrivacyScreenController.isLocalEscapeShortcut(keyCode: 0x00, modifierFlags: [.control, .option, .command], eventSourceUserData: 0))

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
let delegate = TailConnectAppDelegate()
app.delegate = delegate
app.setActivationPolicy(.regular)
app.run()
#endif
