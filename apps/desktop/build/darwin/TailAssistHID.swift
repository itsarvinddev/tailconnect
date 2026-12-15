import ApplicationServices
import CoreGraphics
import Foundation

// Native macOS CoreGraphics HID helper bundled inside TailConnect.app/Contents/MacOS/tailassist-hid.
// Enables live mouse move, drag, click, scroll, and keyboard injection from a CGO_ENABLED=0 Go binary.

private struct HIDCommand: Decodable {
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

private var lastX: Double = 0.5
private var lastY: Double = 0.5
private var pressedButtons = Set<String>()
private var pressedKeys = Set<UInt16>()

private func displayPoint(_ nx: Double, _ ny: Double) -> CGPoint {
    let bounds = CGDisplayBounds(CGMainDisplayID())
    let cx = min(max(nx, 0.0), 1.0)
    let cy = min(max(ny, 0.0), 1.0)
    return CGPoint(
        x: bounds.origin.x + cx * bounds.size.width,
        y: bounds.origin.y + cy * bounds.size.height
    )
}

private func buildFlags(_ modifiers: [String]?) -> CGEventFlags {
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

private func postMouseMove(_ nx: Double, _ ny: Double, _ modifiers: [String]?) {
    lastX = nx
    lastY = ny
    let pt = displayPoint(nx, ny)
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
    if let ev = CGEvent(mouseEventSource: nil, mouseType: etype, mouseCursorPosition: pt, mouseButton: cbtn) {
        let flags = buildFlags(modifiers)
        if !flags.isEmpty { ev.flags = flags }
        ev.post(tap: .cghidEventTap)
    }
}

private func postMouseButton(_ nx: Double?, _ ny: Double?, _ button: String, _ pressed: Bool, _ modifiers: [String]?) {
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
        let flags = buildFlags(modifiers)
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

private func isDarwinModifierKeyCode(_ keyCode: UInt16) -> Bool {
    switch keyCode {
    case 0x36, 0x37, 0x38, 0x39, 0x3A, 0x3B, 0x3C, 0x3D, 0x3E, 0x3F:
        return true
    default:
        return false
    }
}

private func darwinKeyClassificationFlags(for keyCode: UInt16) -> CGEventFlags {
    switch keyCode {
    case 0x7B, 0x7C, 0x7D, 0x7E: // Left, Right, Down, Up arrows (Spaces / Mission Control)
        return [.maskNumericPad, .maskSecondaryFn]
    case 0x7A, 0x78, 0x63, 0x76, 0x60, 0x61, 0x62, 0x64, 0x65, 0x6D, 0x67, 0x6F,
         0x69, 0x6B, 0x71, 0x6A, 0x40, 0x4F, 0x50, 0x5A,
         0x72, 0x73, 0x74, 0x75, 0x77, 0x79:
        return .maskSecondaryFn
    case 0x41, 0x43, 0x45, 0x47, 0x4B, 0x4C, 0x4E, 0x51,
         0x52, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58, 0x59, 0x5B, 0x5C:
        return .maskNumericPad
    default:
        return []
    }
}

private func postKey(_ keycode: UInt16, _ pressed: Bool, _ modifiers: [String]?) {
    if pressed {
        pressedKeys.insert(keycode)
    } else {
        pressedKeys.remove(keycode)
    }
    if let ev = CGEvent(keyboardEventSource: nil, virtualKey: CGKeyCode(keycode), keyDown: pressed) {
        if isDarwinModifierKeyCode(keycode) {
            ev.type = .flagsChanged
        }
        ev.flags = buildFlags(modifiers).union(darwinKeyClassificationFlags(for: keycode))
        ev.post(tap: .cghidEventTap)
    }
}

private func releaseAll() {
    guard ordinarySessionAvailable() else {
        pressedKeys.removeAll()
        pressedButtons.removeAll()
        return
    }
    for code in pressedKeys {
        if let ev = CGEvent(keyboardEventSource: nil, virtualKey: CGKeyCode(code), keyDown: false) {
            ev.post(tap: .cghidEventTap)
        }
    }
    pressedKeys.removeAll()
    for btn in Array(pressedButtons) {
        postMouseButton(nil, nil, btn, false, nil)
    }
    pressedButtons.removeAll()
}

@main
private struct HIDMain {
    static func main() {
        let args = CommandLine.arguments
        if args.contains("--probe") {
            let trusted = AXIsProcessTrusted()
            print(trusted ? "{\"trusted\":true}" : "{\"trusted\":false}")
            exit(0)
        }
        if args.contains("--prompt") {
            let opts = [kAXTrustedCheckOptionPrompt.takeUnretainedValue() as String: true] as CFDictionary
            let trusted = AXIsProcessTrustedWithOptions(opts)
            print(trusted ? "{\"trusted\":true}" : "{\"trusted\":false}")
            exit(0)
        }

        let decoder = JSONDecoder()
        while let line = readLine(strippingNewline: true) {
            if line.isEmpty { continue }
            guard let data = line.data(using: .utf8),
                  let cmd = try? decoder.decode(HIDCommand.self, from: data) else {
                continue
            }
            guard ordinarySessionAvailable() else {
                pressedKeys.removeAll()
                pressedButtons.removeAll()
                continue
            }
            switch cmd.kind {
            case "mouse_move":
                postMouseMove(cmd.x ?? lastX, cmd.y ?? lastY, cmd.modifiers)
            case "mouse_button":
                postMouseButton(cmd.x, cmd.y, cmd.button ?? "left", cmd.pressed ?? false, cmd.modifiers)
            case "mouse_wheel":
                postScroll(cmd.delta_x ?? 0, cmd.delta_y ?? 0)
            case "key_down":
                if let kc = cmd.keycode { postKey(kc, true, cmd.modifiers) }
            case "key_up":
                if let kc = cmd.keycode { postKey(kc, false, cmd.modifiers) }
            case "release_all":
                releaseAll()
            default:
                break
            }
        }
        releaseAll()
    }
}
