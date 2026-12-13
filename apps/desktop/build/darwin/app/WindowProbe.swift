import AppKit
import CoreGraphics
import Foundation

// Answers the engine's "window_probe" overlay command: what a file dropped at
// a remote pointer position would land on. The reply is exactly
// {"kind": "app" | "desktop" | "none", "label": String}.
enum WindowProbe {
    private static let none: [String: String] = ["kind": "none", "label": ""]

    // x and y are normalized within the captured display, mapped the same way
    // NativeHIDServer maps injected pointer events.
    static func reply(x: Double?, y: Double?, captureID: String?) -> Data {
        var result = none
        if let x, let y, let bounds = pointerBounds(captureID), let pt = pointerPoint(x, y, in: bounds) {
            result = probe(at: pt)
        }
        var data = (try? JSONSerialization.data(withJSONObject: result)) ?? Data(#"{"kind":"none","label":""}"#.utf8)
        data.append(0x0A)
        return data
    }

    // pt is in global display coordinates (top-left origin), the space of
    // kCGWindowBounds.
    static func probe(at pt: CGPoint) -> [String: String] {
        var displayID: CGDirectDisplayID = 0
        var count: UInt32 = 0
        guard CGGetDisplaysWithPoint(pt, 1, &displayID, &count) == .success, count > 0 else { return none }
        let display = CGDisplayBounds(displayID)

        let ownPID = Int(ProcessInfo.processInfo.processIdentifier)
        // Our overlays ignore the mouse, so a click passes through them.
        var passThrough = Set<Int>()
        // The part of the display outside the menu bar and the Dock.
        var usable = display
        let collect = {
            passThrough = Set(NSApp.windows.filter { $0.ignoresMouseEvents }.map { $0.windowNumber })
            let key = NSDeviceDescriptionKey("NSScreenNumber")
            if let screen = NSScreen.screens.first(where: { ($0.deviceDescription[key] as? NSNumber)?.uint32Value == displayID }),
               let primary = NSScreen.screens.first {
                // AppKit measures from the bottom of the primary screen.
                let v = screen.visibleFrame
                usable = CGRect(x: v.minX, y: primary.frame.height - v.maxY, width: v.width, height: v.height)
            }
        }
        if Thread.isMainThread { collect() } else { DispatchQueue.main.sync(execute: collect) }
        // The menu bar and the Dock take the click themselves.
        guard usable.contains(pt) else { return none }

        let options: CGWindowListOption = [.optionOnScreenOnly, .excludeDesktopElements]
        guard let list = CGWindowListCopyWindowInfo(options, kCGNullWindowID) as? [[String: Any]] else {
            return none
        }
        // Front to back.
        for info in list {
            guard let boundsDict = info[kCGWindowBounds as String] as? [String: Any],
                  let frame = CGRect(dictionaryRepresentation: boundsDict as CFDictionary),
                  frame.contains(pt) else { continue }
            let alpha = (info[kCGWindowAlpha as String] as? NSNumber)?.doubleValue ?? 0
            if alpha <= 0.01 || frame.width < 2 || frame.height < 2 { continue }
            let pid = (info[kCGWindowOwnerPID as String] as? NSNumber)?.intValue ?? -1
            if pid == ownPID {
                let number = (info[kCGWindowNumber as String] as? NSNumber)?.intValue ?? -1
                if passThrough.contains(number) { continue }
                return none
            }
            let owner = (info[kCGWindowOwnerName as String] as? String) ?? ""
            if (info[kCGWindowLayer as String] as? NSNumber)?.intValue != 0 {
                // The lock curtain and the screen saver cover everything.
                if owner == "loginwindow" || owner == "ScreenSaverEngine" { return none }
                // System layers that span the whole display (the Dock's and
                // Notification Center's containers) let clicks through to
                // the windows below.
                if frame.width >= display.width && frame.height >= display.height { continue }
                // Menus, popovers and floating panels would take the click.
                return none
            }
            return ["kind": "app", "label": String(owner.prefix(64))]
        }
        return ["kind": "desktop", "label": ""]
    }
}
