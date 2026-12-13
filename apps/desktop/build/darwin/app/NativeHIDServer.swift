import ApplicationServices
import Cocoa
import CoreGraphics
import Darwin
import Foundation
import Security

// MARK: - In-Process CoreGraphics HID Unix Socket Bridge
// Check Accessibility trust and post events inside the same app bundle
// that the user authorized in System Settings.

private struct HIDBridgeCommand: Decodable {
    let kind: String
    let capture_id: String?
    let x: Double?
    let y: Double?
    let button: String?
    let pressed: Bool?
    let delta_x: Double?
    let delta_y: Double?
    let keycode: UInt16?
    let modifiers: [String]?
    let text: String?
}

// Local bridge identities are pinned by the capture session. A layout change
// can move a display or promote it to primary without changing its identity.
func pointerBounds(_ identity: String?) -> CGRect? {
    guard let identity else { return CGDisplayBounds(CGMainDisplayID()) }
    let parts = identity.split(separator: "-")
    guard parts.count == 3, let id = UInt32(parts[1]), id != 0,
          CGDisplayIsActive(id) != 0, CGDisplayIsAsleep(id) == 0,
          CGDisplayVendorNumber(id) != 0x5441 || CGDisplayIsInMirrorSet(id) == 0,
          identity == "cg-\(id)-\(CGDisplaySerialNumber(id))" else { return nil }
    let bounds = CGDisplayBounds(id)
    return bounds.isEmpty ? nil : bounds
}

func pointerPoint(_ x: Double, _ y: Double, in bounds: CGRect) -> CGPoint? {
    guard !bounds.isEmpty, x.isFinite, y.isFinite else { return nil }
    // Display bounds are in logical points. The far edge is exclusive and
    // may be the first point of the adjacent display.
    return CGPoint(
        x: bounds.minX + min(max(x, 0) * bounds.width, bounds.width - 1),
        y: bounds.minY + min(max(y, 0) * bounds.height, bounds.height - 1)
    )
}

#if TAILASSIST_RUNTIME_TEST
func testNativePointerMapping() {
    let extended = CGRect(x: -1280, y: -200, width: 1280, height: 720)
    precondition(pointerPoint(0, 0, in: extended) == CGPoint(x: -1280, y: -200))
    precondition(pointerPoint(0.5, 0.5, in: extended) == CGPoint(x: -640, y: 160))
    precondition(pointerPoint(1, 1, in: extended) == CGPoint(x: -1, y: 519))
    precondition(pointerPoint(0.5, 0.5, in: CGRect(x: 0, y: 0, width: 1280, height: 720)) == CGPoint(x: 640, y: 360))
    precondition(pointerPoint(0.5, 0.5, in: .zero) == nil)
    precondition(pointerBounds("cg-0-99") == nil && pointerBounds("primary") == nil)
}
#endif

private let darwinKeyCodeToHIDMap: [UInt16: UInt16] = [
    0x00: 4, 0x0B: 5, 0x08: 6, 0x02: 7, 0x0E: 8, 0x03: 9, 0x05: 10, 0x04: 11, 0x22: 12, 0x26: 13,
    0x28: 14, 0x25: 15, 0x2E: 16, 0x2D: 17, 0x1F: 18, 0x23: 19, 0x0C: 20, 0x0F: 21, 0x01: 22, 0x11: 23,
    0x20: 24, 0x09: 25, 0x0D: 26, 0x07: 27, 0x10: 28, 0x06: 29,
    0x12: 30, 0x13: 31, 0x14: 32, 0x15: 33, 0x17: 34, 0x16: 35, 0x1A: 36, 0x1C: 37, 0x19: 38, 0x1D: 39,
    0x24: 40, 0x35: 41, 0x33: 42, 0x30: 43, 0x31: 44,
    0x1B: 45, 0x18: 46, 0x21: 47, 0x1E: 48, 0x2A: 49,
    0x29: 51, 0x27: 52, 0x32: 53, 0x2B: 54, 0x2F: 55, 0x2C: 56, 0x39: 57,
    0x7A: 58, 0x78: 59, 0x63: 60, 0x76: 61, 0x60: 62, 0x61: 63, 0x62: 64, 0x64: 65, 0x65: 66, 0x6D: 67, 0x67: 68, 0x6F: 69,
    0x73: 74, 0x74: 75, 0x75: 76, 0x77: 77, 0x79: 78,
    0x7C: 79, 0x7B: 80, 0x7D: 81, 0x7E: 82,
    0x4B: 84, 0x43: 85, 0x4E: 86, 0x45: 87, 0x4C: 88,
    0x53: 89, 0x54: 90, 0x55: 91, 0x56: 92, 0x57: 93, 0x58: 94, 0x59: 95, 0x5B: 96, 0x5C: 97, 0x52: 98,
    0x41: 99, 0x0A: 100,
    0x3B: 224, 0x38: 225, 0x3A: 226, 0x37: 227,
    0x3E: 228, 0x3C: 229, 0x3D: 230, 0x36: 231,
]

func darwinKeyCodeToHID(_ keyCode: UInt16) -> UInt16? {
    return darwinKeyCodeToHIDMap[keyCode]
}

func darwinModifierFlag(for keyCode: UInt16) -> NSEvent.ModifierFlags? {
    switch keyCode {
    case 0x3B, 0x3E: return .control
    case 0x38, 0x3C: return .shift
    case 0x3A, 0x3D: return .option
    case 0x37, 0x36: return .command
    case 0x39: return .capsLock
    default: return nil
    }
}

private func isDarwinModifierKeyCode(_ keyCode: UInt16) -> Bool {
    return darwinModifierFlag(for: keyCode) != nil
}

/// Returns the macOS HID classification flags required by WindowServer/AppKit
/// for arrow, navigation, function, and numeric keypad virtual keycodes.
/// In particular, Mission Control & Spaces shortcuts (`Ctrl+Left/Right/Up/Down`)
/// require both `.maskNumericPad` and `.maskSecondaryFn` on arrow key events.
func darwinKeyClassificationFlags(for keyCode: UInt16) -> CGEventFlags {
    switch keyCode {
    case 0x7B, 0x7C, 0x7D, 0x7E: // Left, Right, Down, Up arrows
        return [.maskNumericPad, .maskSecondaryFn]
    case 0x7A, 0x78, 0x63, 0x76, 0x60, 0x61, 0x62, 0x64, 0x65, 0x6D, 0x67, 0x6F, // F1-F12
         0x69, 0x6B, 0x71, 0x6A, 0x40, 0x4F, 0x50, 0x5A, // F13-F20
         0x72, 0x73, 0x74, 0x75, 0x77, 0x79: // Help/Insert, Home, PageUp, ForwardDelete, End, PageDown
        return .maskSecondaryFn
    case 0x41, 0x43, 0x45, 0x47, 0x4B, 0x4C, 0x4E, 0x51,
         0x52, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58, 0x59, 0x5B, 0x5C: // Numeric keypad
        return .maskNumericPad
    default:
        return []
    }
}

// MARK: - Code Signature Inspection

private struct SelfCodeSignatureInfo {
    let signed: Bool
    let adhoc: Bool
    let teamID: String
}

private let cachedSelfCodeSignature: SelfCodeSignatureInfo = {
    var code: SecCode?
    guard SecCodeCopySelf([], &code) == errSecSuccess, let selfCode = code else {
        return SelfCodeSignatureInfo(signed: false, adhoc: true, teamID: "")
    }
    var staticCode: SecStaticCode?
    guard SecCodeCopyStaticCode(selfCode, [], &staticCode) == errSecSuccess, let sc = staticCode else {
        return SelfCodeSignatureInfo(signed: false, adhoc: true, teamID: "")
    }
    var infoCF: CFDictionary?
    let flags = SecCSFlags(rawValue: kSecCSSigningInformation)
    guard SecCodeCopySigningInformation(sc, flags, &infoCF) == errSecSuccess,
          let info = infoCF as? [String: Any] else {
        return SelfCodeSignatureInfo(signed: false, adhoc: true, teamID: "")
    }
    let teamID = (info[kSecCodeInfoTeamIdentifier as String] as? String) ?? ""
    let csFlags = (info[kSecCodeInfoFlags as String] as? UInt32) ?? 0
    let isAdhoc = ((csFlags & SecCodeSignatureFlags.adhoc.rawValue) != 0) || teamID.isEmpty
    return SelfCodeSignatureInfo(signed: !isAdhoc, adhoc: isAdhoc, teamID: teamID)
}()

final class NativeHIDSocketServer {
    private let socketPath: String
    private var listenFD: Int32 = -1
    private var running = false
    private let stateLock = NSLock()
    private var cachedEventSource: CGEventSource?
    private var lastX: Double = 0.5
    private var lastY: Double = 0.5
    private var lastPointerDisplay: String?
    private var pressedButtons = Set<String>()
    private var pressedKeys = Set<UInt16>()

    init(socketPath: String) {
        self.socketPath = socketPath
    }

    private func activeEventSource() -> CGEventSource? {
        stateLock.lock()
        defer { stateLock.unlock() }
        if let src = cachedEventSource {
            return src
        }
        let src = CGEventSource(stateID: .hidSystemState)
        if AXIsProcessTrusted() || CGPreflightPostEventAccess() {
            cachedEventSource = src
        }
        return src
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
        if cmd.kind != "probe" && cmd.kind != "prompt" && !ordinarySessionAvailable() {
            // Never replay held GUI state into another session.
            stateLock.lock()
            pressedKeys.removeAll()
            pressedButtons.removeAll()
            stateLock.unlock()
            return nil
        }
        switch cmd.kind {
        case "probe":
            let ax = AXIsProcessTrusted()
            let post = CGPreflightPostEventAccess()
            let trusted = ax || post
            let sig = cachedSelfCodeSignature
            let safeTeam = sig.teamID.replacingOccurrences(of: "\"", with: "")
            return "{\"trusted\":\(trusted ? "true" : "false"),\"ax\":\(ax ? "true" : "false"),\"post_event\":\(post ? "true" : "false"),\"signed\":\(sig.signed ? "true" : "false"),\"adhoc\":\(sig.adhoc ? "true" : "false"),\"team_id\":\"\(safeTeam)\"}"
        case "prompt":
            let trusted = HostPermission.accessibility.requestFromBridge()
            return trusted ? "{\"trusted\":true}" : "{\"trusted\":false}"
        case "mouse_move":
            postMouseMove(cmd.x, cmd.y, cmd.modifiers, cmd.capture_id)
            return nil
        case "mouse_button":
            postMouseButton(cmd.x, cmd.y, cmd.button ?? "left", cmd.pressed ?? false, cmd.modifiers, cmd.capture_id)
            return nil
        case "mouse_wheel":
            if let id = cmd.capture_id {
                guard let bounds = pointerBounds(id), let position = CGEvent(source: nil)?.location,
                      bounds.contains(position) else { return nil }
            }
            postScroll(cmd.delta_x ?? 0, cmd.delta_y ?? 0)
            return nil
        case "key_down":
            if let kc = cmd.keycode { postKey(kc, true, cmd.modifiers) }
            return nil
        case "key_up":
            if let kc = cmd.keycode { postKey(kc, false, cmd.modifiers) }
            return nil
        case "type_text":
            if let text = cmd.text { postUnicodeText(text) }
            return nil
        case "release_all":
            releaseAll()
            return nil
        default:
            return nil
        }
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

    private func postMouseMove(_ nx: Double?, _ ny: Double?, _ modifiers: [String]?, _ identity: String?) {
        guard let bounds = pointerBounds(identity) else { return }
        stateLock.lock()
        lastPointerDisplay = identity
        if let nx { lastX = nx }
        if let ny { lastY = ny }
        guard let pt = pointerPoint(lastX, lastY, in: bounds) else {
            stateLock.unlock()
            return
        }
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
        let isDragging = !pressedButtons.isEmpty
        stateLock.unlock()

        // Simultaneous dual-cursor protection: when the local user is physically
        // moving their own mouse/trackpad, do not yank the hardware cursor on
        // remote hover moves (the named virtual cursor glides on ScreenOverlayWindow).
        if !isDragging && LocalMouseTracker.shared.isLocalMouseActive() {
            return
        }

        if let ev = CGEvent(mouseEventSource: activeEventSource(), mouseType: etype, mouseCursorPosition: pt, mouseButton: cbtn) {
            ev.setIntegerValueField(.eventSourceUserData, value: LocalMouseTracker.injectedEventTag)
            ev.flags = flags
            LocalMouseTracker.shared.recordInjectedMouse(pt)
            ev.post(tap: .cghidEventTap)
        }
    }

    private func postMouseButton(_ nx: Double?, _ ny: Double?, _ button: String, _ pressed: Bool, _ modifiers: [String]?, _ identity: String?) {
        guard let bounds = pointerBounds(identity) else { return }
        stateLock.lock()
        lastPointerDisplay = identity
        if let nx, let ny, (nx > 0 || ny > 0) {
            lastX = nx
            lastY = ny
        }
        guard let pt = pointerPoint(lastX, lastY, in: bounds) else {
            stateLock.unlock()
            return
        }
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
        if let ev = CGEvent(mouseEventSource: activeEventSource(), mouseType: etype, mouseCursorPosition: pt, mouseButton: cbtn) {
            // Never let remote-injected clicks hit the local-only Floating HUD
            // (which is excluded from ScreenCaptureKit capture): temporarily pass
            // mouse events straight through the HUD to the window underneath.
            OverlayWindowRegistry.shared.passThroughHUDIfNeeded(atCGPoint: pt)
            // The HUD call can wait on the main thread. If the Mac locked or
            // the user switched meanwhile, this click must not be posted.
            guard stillOrdinarySession() else { return }
            ev.setIntegerValueField(.eventSourceUserData, value: LocalMouseTracker.injectedEventTag)
            ev.flags = flags
            LocalMouseTracker.shared.recordInjectedMouse(pt)
            ev.post(tap: .cghidEventTap)
        }
    }

    /// Rechecks the console session right before posting. On a lock or user
    /// switch it forgets held keys and buttons, so nothing is replayed into
    /// the other session later, and tells the caller to stop.
    private func stillOrdinarySession() -> Bool {
        if ordinarySessionAvailable() { return true }
        stateLock.lock()
        pressedKeys.removeAll()
        pressedButtons.removeAll()
        stateLock.unlock()
        return false
    }

    private func postScroll(_ dx: Double, _ dy: Double) {
        let wy = Int32(max(min(-dy, 2000), -2000))
        let wx = Int32(max(min(dx, 2000), -2000))
        if let curPos = CGEvent(source: nil)?.location {
            OverlayWindowRegistry.shared.passThroughHUDIfNeeded(atCGPoint: curPos)
        }
        guard stillOrdinarySession() else { return }
        if let ev = CGEvent(scrollWheelEvent2Source: nil, units: .pixel, wheelCount: 2, wheel1: wy, wheel2: wx, wheel3: 0) {
            ev.setIntegerValueField(.eventSourceUserData, value: LocalMouseTracker.injectedEventTag)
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
        let flags = buildFlagsLocked(modifiers).union(darwinKeyClassificationFlags(for: keycode))
        stateLock.unlock()

        if let ev = CGEvent(keyboardEventSource: activeEventSource(), virtualKey: CGKeyCode(keycode), keyDown: pressed) {
            // macOS requires .flagsChanged for standalone modifier virtual keys
            // and requires ALWAYS setting ev.flags (even empty) so stale system
            // modifier state never leaks into subsequent keystrokes.
            if isDarwinModifierKeyCode(keycode) {
                ev.type = .flagsChanged
            }
            ev.setIntegerValueField(.eventSourceUserData, value: LocalMouseTracker.injectedEventTag)
            ev.flags = flags
            ev.post(tap: .cghidEventTap)
        }
    }

    private func postUnicodeText(_ text: String) {
        guard !text.isEmpty, text.utf8.count <= 4096 else { return }
        let src = activeEventSource()
        var pending: [UniChar] = []

        // Returns false when the session is no longer the ordinary desktop.
        // The caller then abandons the whole text, including any Return or
        // Tab that would have followed.
        func flushPending() -> Bool {
            guard !pending.isEmpty else { return stillOrdinarySession() }
            var offset = 0
            while offset < pending.count {
                guard stillOrdinarySession() else {
                    pending.removeAll(keepingCapacity: false)
                    return false
                }
                let end = min(offset + 20, pending.count)
                var chunk = Array(pending[offset..<end])
                if let down = CGEvent(keyboardEventSource: src, virtualKey: 0, keyDown: true),
                   let up = CGEvent(keyboardEventSource: src, virtualKey: 0, keyDown: false) {
                    down.setIntegerValueField(.eventSourceUserData, value: LocalMouseTracker.injectedEventTag)
                    up.setIntegerValueField(.eventSourceUserData, value: LocalMouseTracker.injectedEventTag)
                    down.flags = []
                    up.flags = []
                    chunk.withUnsafeMutableBufferPointer { buf in
                        if let base = buf.baseAddress {
                            down.keyboardSetUnicodeString(stringLength: buf.count, unicodeString: base)
                            up.keyboardSetUnicodeString(stringLength: buf.count, unicodeString: base)
                        }
                    }
                    down.post(tap: .cghidEventTap)
                    up.post(tap: .cghidEventTap)
                }
                offset = end
            }
            pending.removeAll(keepingCapacity: true)
            return true
        }

        let scalars = Array(text.unicodeScalars)
        var idx = 0
        while idx < scalars.count {
            let s = scalars[idx]
            if s == "\r" {
                if idx + 1 < scalars.count && scalars[idx + 1] == "\n" {
                    idx += 1
                }
                guard flushPending() else { return }
                postKey(0x24, true, nil)
                postKey(0x24, false, nil)
            } else if s == "\n" {
                guard flushPending() else { return }
                postKey(0x24, true, nil)
                postKey(0x24, false, nil)
            } else if s == "\t" {
                guard flushPending() else { return }
                postKey(0x30, true, nil)
                postKey(0x30, false, nil)
            } else if s.value >= 0x20 {
                for unit in s.utf16 {
                    pending.append(unit)
                }
            }
            idx += 1
        }
        _ = flushPending()
    }

    private func releaseAll() {
        stateLock.lock()
        let keys = Array(pressedKeys)
        let buttons = Array(pressedButtons)
        let identity = lastPointerDisplay
        let x = lastX, y = lastY
        pressedKeys.removeAll()
        pressedButtons.removeAll()
        stateLock.unlock()

        guard ordinarySessionAvailable() else { return }
        for code in keys {
            if let ev = CGEvent(keyboardEventSource: activeEventSource(), virtualKey: CGKeyCode(code), keyDown: false) {
                if isDarwinModifierKeyCode(code) {
                    ev.type = .flagsChanged
                }
                ev.setIntegerValueField(.eventSourceUserData, value: LocalMouseTracker.injectedEventTag)
                ev.flags = []
                ev.post(tap: .cghidEventTap)
            }
        }
        guard !buttons.isEmpty, let bounds = pointerBounds(identity),
              let pt = pointerPoint(x, y, in: bounds) else { return }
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
                ev.setIntegerValueField(.eventSourceUserData, value: LocalMouseTracker.injectedEventTag)
                ev.post(tap: .cghidEventTap)
            }
        }
    }
}
