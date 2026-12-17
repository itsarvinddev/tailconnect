import AppKit
import CoreGraphics
import Foundation

enum WindowProbe {
    private static let none: [String: String] = ["kind": "none", "label": ""]

    static func reply(x: Double?, y: Double?, captureID: String?) -> Data {
        var result = none
        if let x, let y, let bounds = pointerBounds(captureID), let pt = pointerPoint(x, y, in: bounds) {
            result = probe(at: pt)
        }
        var data = (try? JSONSerialization.data(withJSONObject: result)) ?? Data(#"{"kind":"none","label":""}"#.utf8)
        data.append(0x0A)
        return data
    }

    static func probe(at pt: CGPoint) -> [String: String] {
        var displayID: CGDirectDisplayID = 0
        var count: UInt32 = 0
        guard CGGetDisplaysWithPoint(pt, 1, &displayID, &count) == .success, count > 0 else { return none }
        let display = CGDisplayBounds(displayID)

        let ownPID = Int(ProcessInfo.processInfo.processIdentifier)
        var passThrough = Set<Int>()
        var usable = display
        let collect = {
            passThrough = Set(NSApp.windows.filter { $0.ignoresMouseEvents }.map { $0.windowNumber })
            let key = NSDeviceDescriptionKey("NSScreenNumber")
            if let screen = NSScreen.screens.first(where: { ($0.deviceDescription[key] as? NSNumber)?.uint32Value == displayID }),
               let primary = NSScreen.screens.first {
                // NSScreen.visibleFrame uses a bottom-left primary-screen origin while CGWindowBounds uses top-left.
                let v = screen.visibleFrame
                usable = CGRect(x: v.minX, y: primary.frame.height - v.maxY, width: v.width, height: v.height)
            }
        }
        if Thread.isMainThread { collect() } else { DispatchQueue.main.sync(execute: collect) }
        guard usable.contains(pt) else { return none }

        let options: CGWindowListOption = [.optionOnScreenOnly, .excludeDesktopElements]
        guard let list = CGWindowListCopyWindowInfo(options, kCGNullWindowID) as? [[String: Any]] else {
            return none
        }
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
                if owner == "loginwindow" || owner == "ScreenSaverEngine" { return none }
                // Dock and Notification Center create full-display non-zero-layer windows that pass clicks through.
                if frame.width >= display.width && frame.height >= display.height { continue }
                return none
            }
            return ["kind": "app", "label": String(owner.prefix(64))]
        }
        return ["kind": "desktop", "label": ""]
    }
}
