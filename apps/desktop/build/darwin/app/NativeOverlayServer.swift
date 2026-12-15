import Cocoa
import CoreGraphics
import Darwin
import Foundation

// MARK: - Simultaneous Dual-Cursor Local Mouse Tracker + Native Screen Overlay & Floating HUD

private final class RemoteSafeHUDPanel: NSPanel {
    override func sendEvent(_ event: NSEvent) {
        // Drop any mouse/scroll event tagged as injected by TailConnect's remote HID server
        // so remote viewers can never accidentally click local-only HUD buttons.
        if let cgEv = event.cgEvent,
           cgEv.getIntegerValueField(.eventSourceUserData) == LocalMouseTracker.injectedEventTag {
            return
        }
        super.sendEvent(event)
    }

    override func setFrame(_ frameRect: NSRect, display flag: Bool) {
        super.setFrame(frameRect, display: flag)
        OverlayWindowRegistry.shared.updateHUD(panel: self, visible: isVisible)
    }

    override func setFrameOrigin(_ point: NSPoint) {
        super.setFrameOrigin(point)
        OverlayWindowRegistry.shared.updateHUD(panel: self, visible: isVisible)
    }
}

extension Notification.Name {
    static let tailAssistOverlayWindowsDidChange = Notification.Name("dev.itsarvind.tailassist.overlayWindowsDidChange")
}

final class OverlayWindowRegistry {
    static let shared = OverlayWindowRegistry()
    private let lock = NSLock()
    private var windowNumbers = Set<Int>()
    private weak var hudPanelRef: NSPanel?
    private var hudVisible = false
    private var hudCGRect: CGRect = .zero
    private var restoreWorkItem: DispatchWorkItem?

    func register(_ num: Int) {
        guard num > 0 else { return }
        lock.lock()
        windowNumbers.insert(num)
        lock.unlock()
    }

    func unregister(_ num: Int) {
        lock.lock()
        windowNumbers.remove(num)
        lock.unlock()
    }

    func activeWindowNumbers() -> Set<Int> {
        lock.lock()
        defer { lock.unlock() }
        return windowNumbers
    }

    func updateHUD(panel: NSPanel?, visible: Bool) {
        var cgRect: CGRect = .zero
        if visible, let panel {
            let f = panel.frame
            let primaryH = CGDisplayBounds(CGMainDisplayID()).height
            cgRect = CGRect(x: f.origin.x, y: primaryH - f.maxY, width: f.width, height: f.height)
        }
        lock.lock()
        hudPanelRef = panel
        hudVisible = visible
        hudCGRect = cgRect
        lock.unlock()
    }

    /// Temporarily makes the Floating HUD click-through whenever a remote HID
    /// click lands over its screen bounds, so the remote click passes cleanly
    /// through to the browser tab or app window underneath.
    func passThroughHUDIfNeeded(atCGPoint pt: CGPoint) {
        lock.lock()
        let panel = hudPanelRef
        let vis = hudVisible
        let rect = hudCGRect
        lock.unlock()
        guard vis, let panel, !rect.isEmpty, rect.insetBy(dx: -10, dy: -10).contains(pt) else {
            return
        }
        let apply = { [weak self, weak panel] in
            guard let panel, ordinarySessionAvailable() else { return }
            panel.ignoresMouseEvents = true
            self?.restoreWorkItem?.cancel()
            let item = DispatchWorkItem { [weak panel] in
                panel?.ignoresMouseEvents = false
            }
            self?.restoreWorkItem = item
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.16, execute: item)
        }
        if Thread.isMainThread {
            apply()
        } else {
            DispatchQueue.main.sync(execute: apply)
        }
    }
}

final class LocalMouseTracker {
    static let shared = LocalMouseTracker()
    static let injectedEventTag: Int64 = 0x5441494C // "TAIL"
    private let holdWindowSec: TimeInterval = 1.2

    private let lock = NSLock()
    private var activeUntil: TimeInterval = 0
    private var lastNotifyAt: TimeInterval = 0
    private var lastInjectedPoint: CGPoint = .zero
    private var lastInjectedAt: TimeInterval = 0
    private var onLocalActivity: (() -> Void)?
    private var globalMonitor: Any?
    private var localMonitor: Any?

    func recordInjectedMouse(_ pt: CGPoint) {
        let now = ProcessInfo.processInfo.systemUptime
        lock.lock()
        lastInjectedPoint = pt
        lastInjectedAt = now
        lock.unlock()
    }

    private func handleObservedMouseEvent(_ event: NSEvent) {
        let cg = event.cgEvent
        if let cg, cg.getIntegerValueField(.eventSourceUserData) == LocalMouseTracker.injectedEventTag {
            return
        }
        let now = ProcessInfo.processInfo.systemUptime
        let isMove = event.type == .mouseMoved || event.type == .leftMouseDragged || event.type == .rightMouseDragged
        if isMove {
            // Require genuine physical motion so synthetic hover/focus refreshes never trigger dual mode.
            let deltaMag = hypot(Double(event.deltaX), Double(event.deltaY))
            if deltaMag < 1.5 {
                return
            }
            lock.lock()
            let injAge = now - lastInjectedAt
            let injPt = lastInjectedPoint
            lock.unlock()
            if injAge < 0.12, let loc = cg?.location {
                let dist = hypot(Double(loc.x - injPt.x), Double(loc.y - injPt.y))
                if dist <= 8.0 {
                    return
                }
            }
        }
        markLocalActivity()
    }

    func start(onActivity: @escaping () -> Void) {
        lock.lock()
        onLocalActivity = onActivity
        lock.unlock()
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            let mask: NSEvent.EventTypeMask = [.mouseMoved, .leftMouseDragged, .rightMouseDragged, .leftMouseDown, .rightMouseDown]
            if self.globalMonitor == nil {
                self.globalMonitor = NSEvent.addGlobalMonitorForEvents(matching: mask) { [weak self] event in
                    self?.handleObservedMouseEvent(event)
                }
            }
            if self.localMonitor == nil {
                self.localMonitor = NSEvent.addLocalMonitorForEvents(matching: mask) { [weak self] event in
                    self?.handleObservedMouseEvent(event)
                    return event
                }
            }
        }
    }

    func stop() {
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            if let mon = self.globalMonitor {
                NSEvent.removeMonitor(mon)
                self.globalMonitor = nil
            }
            if let mon = self.localMonitor {
                NSEvent.removeMonitor(mon)
                self.localMonitor = nil
            }
        }
    }

    func markLocalActivity() {
        let now = ProcessInfo.processInfo.systemUptime
        var cb: (() -> Void)?
        lock.lock()
        activeUntil = now + holdWindowSec
        if now - lastNotifyAt > 0.25 {
            lastNotifyAt = now
            cb = onLocalActivity
        }
        lock.unlock()
        cb?()
    }

    func isLocalMouseActive() -> Bool {
        let now = ProcessInfo.processInfo.systemUptime
        lock.lock()
        let active = now < activeUntil
        lock.unlock()
        return active
    }
}

struct OverlayDisplayPayload: Decodable {
    let x: Int
    let y: Int
    let width: Int
    let height: Int
}

struct OverlayAnnotationPayload: Decodable {
    let kind: String
    let stroke_id: String?
    let actor_id: String?
    let actor_name: String?
    let color: String?
    let x: Double?
    let y: Double?
}

struct OverlayCursorPayload: Decodable {
    let actor_id: String
    let actor_name: String?
    let color: String?
    let x: Double
    let y: Double
    let clicking: Bool?
    let dual_mode: Bool?
    let visible: Bool?
}

struct OverlayBridgeCommand: Decodable {
    let kind: String?
    let cmd: String?
    let enabled: Bool?
    let nonce: String?
    let action: String?
    let active: Bool?
    let paused: Bool?
    let controllers: [String]?
    let direct_remote: Bool?
    let annotation: OverlayAnnotationPayload?
    let cursor: OverlayCursorPayload?
    let display: OverlayDisplayPayload?
    let viewer_url: String?
    let viewer_title: String?
    let x: Double?
    let y: Double?
    let capture_id: String?

    var commandName: String {
        return kind ?? cmd ?? ""
    }
}

private func parseHexNSColor(_ hex: String?, alpha: CGFloat = 1.0) -> NSColor {
    let raw = (hex ?? "#38BDF8").trimmingCharacters(in: CharacterSet(charactersIn: "#"))
    guard raw.count == 6, let val = UInt32(raw, radix: 16) else {
        return NSColor(calibratedRed: 0.22, green: 0.74, blue: 0.97, alpha: alpha)
    }
    let r = CGFloat((val >> 16) & 0xFF) / 255.0
    let g = CGFloat((val >> 8) & 0xFF) / 255.0
    let b = CGFloat(val & 0xFF) / 255.0
    return NSColor(calibratedRed: r, green: g, blue: b, alpha: alpha)
}

private final class ScreenOverlayCanvasView: NSView {
    struct Stroke {
        let id: String
        let actorId: String
        let color: String
        var points: [CGPoint]
    }
    struct LaserTrail {
        var name: String
        var color: String
        var points: [(CGPoint, TimeInterval)]
    }
    struct VirtualCursor {
        var name: String
        var color: String
        var point: CGPoint
        var clicking: Bool
        var dualMode: Bool
        var updatedAt: TimeInterval
    }

    var strokes: [Stroke] = []
    var lasers: [String: LaserTrail] = [:]
    var cursors: [String: VirtualCursor] = [:]

    override var isFlipped: Bool { true }
    override var isOpaque: Bool { false }

    func hasDynamicContent() -> Bool {
        return !lasers.isEmpty || !cursors.isEmpty
    }

    func hasAnyContent() -> Bool {
        return !strokes.isEmpty || !lasers.isEmpty || !cursors.isEmpty
    }

    func prune(now: TimeInterval) {
        for (aid, var trail) in lasers {
            trail.points.removeAll { now - $0.1 > 1.4 }
            if trail.points.isEmpty {
                lasers.removeValue(forKey: aid)
            } else {
                lasers[aid] = trail
            }
        }
        for (aid, cur) in cursors {
            if now - cur.updatedAt > 1.5 {
                cursors.removeValue(forKey: aid)
            }
        }
    }

    override func draw(_ dirtyRect: NSRect) {
        NSColor.clear.setFill()
        dirtyRect.fill()
        guard let ctx = NSGraphicsContext.current?.cgContext else { return }

        let w = bounds.width
        let h = bounds.height
        guard w > 1, h > 1 else { return }
        let now = ProcessInfo.processInfo.systemUptime

        ctx.setLineCap(.round)
        ctx.setLineJoin(.round)

        // 1. Freehand strokes
        for stroke in strokes where !stroke.points.isEmpty {
            let drawPath = {
                ctx.beginPath()
                let p0 = stroke.points[0]
                ctx.move(to: CGPoint(x: p0.x * w, y: p0.y * h))
                if stroke.points.count == 1 {
                    ctx.addLine(to: CGPoint(x: p0.x * w + 0.2, y: p0.y * h + 0.2))
                } else {
                    for pt in stroke.points.dropFirst() {
                        ctx.addLine(to: CGPoint(x: pt.x * w, y: pt.y * h))
                    }
                }
            }
            drawPath()
            ctx.setStrokeColor(NSColor(calibratedWhite: 0, alpha: 0.48).cgColor)
            ctx.setLineWidth(6.5)
            ctx.strokePath()

            drawPath()
            ctx.setStrokeColor(parseHexNSColor(stroke.color, alpha: 0.96).cgColor)
            ctx.setLineWidth(3.4)
            ctx.strokePath()
        }

        // 2. Fading laser trails
        for trail in lasers.values where !trail.points.isEmpty {
            for i in 1..<trail.points.count {
                let a = trail.points[i - 1]
                let b = trail.points[i]
                let alpha = max(0.0, 1.0 - (now - b.1) / 1.4)
                if alpha <= 0.02 { continue }
                ctx.beginPath()
                ctx.move(to: CGPoint(x: a.0.x * w, y: a.0.y * h))
                ctx.addLine(to: CGPoint(x: b.0.x * w, y: b.0.y * h))
                ctx.setStrokeColor(parseHexNSColor(trail.color, alpha: CGFloat(alpha * 0.72)).cgColor)
                ctx.setLineWidth(CGFloat(2.0 + alpha * 4.5))
                ctx.strokePath()
            }
            if let head = trail.points.last {
                let ha = max(0.0, 1.0 - (now - head.1) / 1.4)
                if ha > 0.02 {
                    let px = head.0.x * w
                    let py = head.0.y * h
                    ctx.setFillColor(parseHexNSColor(trail.color, alpha: CGFloat(ha * 0.30)).cgColor)
                    ctx.fillEllipse(in: CGRect(x: px - 14, y: py - 14, width: 28, height: 28))
                    ctx.setFillColor(parseHexNSColor(trail.color, alpha: CGFloat(ha)).cgColor)
                    ctx.fillEllipse(in: CGRect(x: px - 5.5, y: py - 5.5, width: 11, height: 11))
                    ctx.setFillColor(NSColor(calibratedWhite: 1, alpha: CGFloat(ha)).cgColor)
                    ctx.fillEllipse(in: CGRect(x: px - 2.2, y: py - 2.2, width: 4.4, height: 4.4))
                    drawPill(ctx: ctx, x: px + 14, y: py - 10, label: trail.name, colorHex: trail.color, alpha: CGFloat(ha))
                }
            }
        }

        // 3. Named virtual remote cursors
        for cur in cursors.values {
            let px = cur.point.x * w
            let py = cur.point.y * h
            let accent = parseHexNSColor(cur.color, alpha: 0.98)

            if cur.clicking {
                ctx.setFillColor(parseHexNSColor(cur.color, alpha: 0.32).cgColor)
                ctx.fillEllipse(in: CGRect(x: px - 16, y: py - 16, width: 32, height: 32))
                ctx.setStrokeColor(accent.cgColor)
                ctx.setLineWidth(1.8)
                ctx.strokeEllipse(in: CGRect(x: px - 16, y: py - 16, width: 32, height: 32))
            }

            let arrow = CGMutablePath()
            arrow.move(to: CGPoint(x: px, y: py))
            arrow.addLine(to: CGPoint(x: px, y: py + 19))
            arrow.addLine(to: CGPoint(x: px + 5.0, y: py + 14.5))
            arrow.addLine(to: CGPoint(x: px + 8.8, y: py + 21.5))
            arrow.addLine(to: CGPoint(x: px + 11.6, y: py + 20.0))
            arrow.addLine(to: CGPoint(x: px + 7.8, y: py + 13.0))
            arrow.addLine(to: CGPoint(x: px + 14.0, y: py + 12.6))
            arrow.closeSubpath()

            ctx.addPath(arrow)
            ctx.setFillColor(accent.cgColor)
            ctx.fillPath()
            ctx.addPath(arrow)
            ctx.setStrokeColor(NSColor.white.cgColor)
            ctx.setLineWidth(1.6)
            ctx.strokePath()

            drawPill(ctx: ctx, x: px + 15, y: py + 15, label: cur.name, colorHex: cur.color, alpha: 0.96)
        }
    }

    private func drawPill(ctx: CGContext, x: CGFloat, y: CGFloat, label: String, colorHex: String, alpha: CGFloat) {
        let text = String(label.prefix(22)) as NSString
        let attrs: [NSAttributedString.Key: Any] = [
            .font: NSFont.systemFont(ofSize: 11.5, weight: .semibold),
            .foregroundColor: NSColor(calibratedWhite: 0.97, alpha: alpha)
        ]
        let sz = text.size(withAttributes: attrs)
        let padX: CGFloat = 7
        let padY: CGFloat = 3
        let bw = sz.width + padX * 2
        let bh = sz.height + padY * 2
        let bx = min(max(6, x), max(6, bounds.width - bw - 6))
        let by = min(max(6, y), max(6, bounds.height - bh - 6))
        let rect = CGRect(x: bx, y: by, width: bw, height: bh)
        let path = CGPath(roundedRect: rect, cornerWidth: 6, cornerHeight: 6, transform: nil)
        ctx.addPath(path)
        ctx.setFillColor(NSColor(calibratedRed: 0.06, green: 0.07, blue: 0.10, alpha: 0.88 * alpha).cgColor)
        ctx.fillPath()
        ctx.addPath(path)
        ctx.setStrokeColor(parseHexNSColor(colorHex, alpha: 0.9 * alpha).cgColor)
        ctx.setLineWidth(1.2)
        ctx.strokePath()
        text.draw(at: CGPoint(x: bx + padX, y: by + padY), withAttributes: attrs)
    }
}

private final class NativeOverlayUIController {
    private var canvasWindow: NSWindow?
    private var canvasView: ScreenOverlayCanvasView?
    private var hudPanel: NSPanel?
    private var hudContainer: NSVisualEffectView?
    private var hudDot: NSTextField?
    private var hudBadge: NSTextField?
    private var hudLabel: NSTextField?
    private var hudTimerLabel: NSTextField?
    private var hudSep: NSView?
    private var hudPauseBtn: NSButton?
    private var hudClearBtn: NSButton?
    private var hudAppBtn: NSButton?
    private var hudHideBtn: NSButton?
    private var hudStopBtn: NSButton?
    private var hudStack: NSStackView?

    private var hudActive = false
    private var hudPaused = false
    private var hudHidden = false
    private var hudControllers: [String] = []
    private var hudDirectRemote = false
    private var hudStartedAt: TimeInterval = 0
    private var hudElapsedTimer: Timer?
    private var cursorShapeTimer: Timer?
    private var lastCursorSeed: Int32 = -1
    private var lastCursorHash: UInt64 = 0
    private var cursorSeedCache: [Int32: String] = [:]
    private var cursorJSONCache: [UInt64: String] = [:]
    private var standardCursorShapes: [UInt64: String]?
    private var reportedLockedCursor = false
    private var animTimer: Timer?
    private var onAction: ((String) -> Void)?
    private var onRawEvent: ((String) -> Void)?

    private static let cgsCurrentCursorSeedFn: (@convention(c) () -> Int32)? = {
        guard let h = dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", RTLD_LAZY),
              let sym = dlsym(h, "CGSCurrentCursorSeed") else {
            return nil
        }
        return unsafeBitCast(sym, to: (@convention(c) () -> Int32).self)
    }()

    init(onAction: @escaping (String) -> Void, onRawEvent: @escaping (String) -> Void) {
        self.onAction = onAction
        self.onRawEvent = onRawEvent
    }

    func shutdown() {
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            self.animTimer?.invalidate()
            self.animTimer = nil
            self.hudElapsedTimer?.invalidate()
            self.hudElapsedTimer = nil
            self.cursorShapeTimer?.invalidate()
            self.cursorShapeTimer = nil
            var removedOverlayWindow = false
            if let win = self.canvasWindow {
                OverlayWindowRegistry.shared.unregister(win.windowNumber)
                win.orderOut(nil)
                removedOverlayWindow = true
            }
            if let panel = self.hudPanel {
                OverlayWindowRegistry.shared.unregister(panel.windowNumber)
                OverlayWindowRegistry.shared.updateHUD(panel: nil, visible: false)
                panel.orderOut(nil)
                removedOverlayWindow = true
            }
            if removedOverlayWindow {
                NotificationCenter.default.post(name: .tailAssistOverlayWindowsDidChange, object: nil)
            }
        }
    }

    func apply(_ cmd: OverlayBridgeCommand) {
        DispatchQueue.main.async { [weak self] in
            self?.applyOnMain(cmd)
        }
    }

    private func ensureCanvasWindow() -> (NSWindow, ScreenOverlayCanvasView) {
        if let w = canvasWindow, let v = canvasView {
            return (w, v)
        }
        let frame = NSScreen.main?.frame ?? NSRect(x: 0, y: 0, width: 1440, height: 900)
        let win = NSWindow(contentRect: frame, styleMask: [.borderless], backing: .buffered, defer: false)
        win.backgroundColor = .clear
        win.isOpaque = false
        win.hasShadow = false
        win.ignoresMouseEvents = true
        win.level = .screenSaver
        win.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .stationary, .ignoresCycle]
        win.isReleasedWhenClosed = false
        let view = ScreenOverlayCanvasView(frame: NSRect(origin: .zero, size: frame.size))
        view.autoresizingMask = [.width, .height]
        win.contentView = view
        OverlayWindowRegistry.shared.register(win.windowNumber)
        NotificationCenter.default.post(name: .tailAssistOverlayWindowsDidChange, object: nil)
        canvasWindow = win
        canvasView = view
        return (win, view)
    }

    private func makePillButton(title: String, action: Selector, fill: NSColor, text: NSColor, border: NSColor? = nil) -> NSButton {
        let btn = NSButton(title: title, target: self, action: action)
        btn.isBordered = false
        btn.wantsLayer = true
        btn.layer?.cornerRadius = 11
        btn.layer?.backgroundColor = fill.cgColor
        if let border {
            btn.layer?.borderWidth = 1.0
            btn.layer?.borderColor = border.cgColor
        }
        btn.font = NSFont.systemFont(ofSize: 11, weight: .semibold)
        btn.attributedTitle = NSAttributedString(
            string: title,
            attributes: [
                .font: NSFont.systemFont(ofSize: 11, weight: .semibold),
                .foregroundColor: text
            ]
        )
        btn.setContentHuggingPriority(.required, for: .horizontal)
        btn.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            btn.heightAnchor.constraint(equalToConstant: 22),
            btn.widthAnchor.constraint(greaterThanOrEqualToConstant: 44),
        ])
        return btn
    }

    private func stylePillButton(_ btn: NSButton?, title: String, fill: NSColor, text: NSColor, border: NSColor? = nil) {
        guard let btn else { return }
        btn.layer?.backgroundColor = fill.cgColor
        btn.layer?.borderWidth = border != nil ? 1.0 : 0.0
        btn.layer?.borderColor = border?.cgColor
        btn.attributedTitle = NSAttributedString(
            string: title,
            attributes: [
                .font: NSFont.systemFont(ofSize: 11, weight: .semibold),
                .foregroundColor: text
            ]
        )
    }

    private func ensureHUDPanel() -> NSPanel {
        if let p = hudPanel {
            return p
        }
        let panel = RemoteSafeHUDPanel(
            contentRect: NSRect(x: 0, y: 0, width: 490, height: 38),
            styleMask: [.borderless, .nonactivatingPanel],
            backing: .buffered,
            defer: false
        )
        panel.backgroundColor = .clear
        panel.isOpaque = false
        panel.hasShadow = true
        panel.sharingType = .none
        panel.level = .statusBar
        panel.isMovableByWindowBackground = true
        panel.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .stationary, .ignoresCycle]
        panel.isReleasedWhenClosed = false
        panel.appearance = NSAppearance(named: .darkAqua)

        let glass = NSVisualEffectView()
        glass.material = .hudWindow
        glass.blendingMode = .behindWindow
        glass.state = .active
        glass.wantsLayer = true
        glass.layer?.cornerRadius = 19
        glass.layer?.masksToBounds = true
        glass.layer?.backgroundColor = NSColor(calibratedRed: 0.05, green: 0.06, blue: 0.09, alpha: 0.84).cgColor
        glass.layer?.borderWidth = 1.0
        glass.layer?.borderColor = NSColor(calibratedRed: 0.96, green: 0.62, blue: 0.04, alpha: 0.58).cgColor

        let grip = NSTextField(labelWithString: "⋮⋮")
        grip.font = NSFont.systemFont(ofSize: 11, weight: .medium)
        grip.textColor = NSColor(calibratedWhite: 1.0, alpha: 0.34)

        let dot = NSTextField(labelWithString: "●")
        dot.font = NSFont.systemFont(ofSize: 10, weight: .bold)
        dot.textColor = NSColor(calibratedRed: 0.96, green: 0.62, blue: 0.04, alpha: 1.0)

        let badge = NSTextField(labelWithString: "REMOTE")
        badge.font = NSFont.monospacedSystemFont(ofSize: 9.5, weight: .bold)
        badge.textColor = NSColor(calibratedRed: 0.99, green: 0.83, blue: 0.30, alpha: 1.0)
        badge.wantsLayer = true
        badge.layer?.cornerRadius = 8
        badge.layer?.backgroundColor = NSColor(calibratedRed: 0.96, green: 0.62, blue: 0.04, alpha: 0.18).cgColor
        badge.alignment = .center
        badge.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            badge.widthAnchor.constraint(greaterThanOrEqualToConstant: 52),
        ])

        let label = NSTextField(labelWithString: "Remote Control")
        label.font = NSFont.systemFont(ofSize: 12, weight: .semibold)
        label.textColor = NSColor(calibratedWhite: 0.97, alpha: 1.0)
        label.lineBreakMode = .byTruncatingTail
        label.maximumNumberOfLines = 1

        let timerLbl = NSTextField(labelWithString: "00:00")
        timerLbl.font = NSFont.monospacedDigitSystemFont(ofSize: 11, weight: .medium)
        timerLbl.textColor = NSColor(calibratedWhite: 0.68, alpha: 1.0)

        let sep = NSView()
        sep.wantsLayer = true
        sep.layer?.backgroundColor = NSColor(calibratedWhite: 1.0, alpha: 0.16).cgColor
        sep.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            sep.widthAnchor.constraint(equalToConstant: 1),
            sep.heightAnchor.constraint(equalToConstant: 16),
        ])

        let subtleFill = NSColor(calibratedWhite: 1.0, alpha: 0.10)
        let subtleBorder = NSColor(calibratedWhite: 1.0, alpha: 0.16)
        let subtleText = NSColor(calibratedWhite: 0.93, alpha: 1.0)

        let pauseBtn = makePillButton(title: " Pause ", action: #selector(clickPauseControl), fill: subtleFill, text: subtleText, border: subtleBorder)
        pauseBtn.toolTip = "Temporarily pause/resume remote input without disconnecting"

        let clearBtn = makePillButton(title: " Clear ", action: #selector(clickClearAnnotations), fill: subtleFill, text: subtleText, border: subtleBorder)
        clearBtn.toolTip = "Clear on-screen drawings and laser pointer"

        let appBtn = makePillButton(title: " App ", action: #selector(clickFocusApp), fill: subtleFill, text: subtleText, border: subtleBorder)
        appBtn.toolTip = "Bring TailConnect window to front"

        let hideBtn = makePillButton(title: " Hide ", action: #selector(toggleHUDHidden), fill: subtleFill, text: subtleText, border: subtleBorder)
        hideBtn.toolTip = "Collapse indicator into a compact chip"

        let stopBtn = makePillButton(
            title: " Stop ",
            action: #selector(clickStopControl),
            fill: NSColor(calibratedRed: 0.86, green: 0.15, blue: 0.15, alpha: 0.95),
            text: .white
        )
        stopBtn.toolTip = "Revoke remote control immediately"

        let stack = NSStackView(views: [grip, dot, badge, label, timerLbl, sep, pauseBtn, clearBtn, appBtn, hideBtn, stopBtn])
        stack.orientation = .horizontal
        stack.alignment = .centerY
        stack.spacing = 7
        stack.edgeInsets = NSEdgeInsets(top: 7, left: 12, bottom: 7, right: 9)
        stack.translatesAutoresizingMaskIntoConstraints = false

        glass.addSubview(stack)
        NSLayoutConstraint.activate([
            stack.leadingAnchor.constraint(equalTo: glass.leadingAnchor),
            stack.trailingAnchor.constraint(equalTo: glass.trailingAnchor),
            stack.topAnchor.constraint(equalTo: glass.topAnchor),
            stack.bottomAnchor.constraint(equalTo: glass.bottomAnchor),
        ])

        panel.contentView = glass
        OverlayWindowRegistry.shared.register(panel.windowNumber)
        NotificationCenter.default.post(name: .tailAssistOverlayWindowsDidChange, object: nil)
        hudPanel = panel
        hudContainer = glass
        hudDot = dot
        hudBadge = badge
        hudLabel = label
        hudTimerLabel = timerLbl
        hudSep = sep
        hudPauseBtn = pauseBtn
        hudClearBtn = clearBtn
        hudAppBtn = appBtn
        hudHideBtn = hideBtn
        hudStopBtn = stopBtn
        hudStack = stack
        positionHUDTopCenter(panel)
        return panel
    }

    private func positionHUDTopCenter(_ panel: NSPanel) {
        let screenFrame = NSScreen.main?.visibleFrame ?? NSRect(x: 0, y: 0, width: 1440, height: 900)
        let sz = panel.contentView?.fittingSize ?? NSSize(width: 490, height: 38)
        let w = max(sz.width, 96)
        let h = max(sz.height, 36)
        let x = screenFrame.midX - w / 2
        let y = screenFrame.maxY - h - 10
        panel.setFrame(NSRect(x: x, y: y, width: w, height: h), display: true)
    }

    private func formattedElapsed() -> String {
        guard hudActive, hudStartedAt > 0 else { return "00:00" }
        let total = max(0, Int(ProcessInfo.processInfo.systemUptime - hudStartedAt))
        return String(format: "%02d:%02d", total / 60, total % 60)
    }

    private func ensureHUDTimerRunning(_ running: Bool) {
        if running {
            if hudElapsedTimer == nil {
                hudElapsedTimer = Timer.scheduledTimer(withTimeInterval: 1.0, repeats: true) { [weak self] _ in
                    guard let self, self.hudActive else { return }
                    self.hudTimerLabel?.stringValue = self.formattedElapsed()
                }
            }
            if cursorShapeTimer == nil {
                let timer = Timer(timeInterval: 0.06, repeats: true) { [weak self] _ in
                    self?.pollSystemCursorShape(force: false)
                }
                RunLoop.main.add(timer, forMode: .common)
                cursorShapeTimer = timer
            }
            pollSystemCursorShape(force: true)
        } else {
            hudElapsedTimer?.invalidate()
            hudElapsedTimer = nil
            cursorShapeTimer?.invalidate()
            cursorShapeTimer = nil
            lastCursorSeed = -1
            lastCursorHash = 0
            cursorSeedCache.removeAll()
            reportedLockedCursor = false
        }
    }

    private func renderCursorCGImage(_ img: NSImage, outW: Int, outH: Int) -> (pngB64: String, pixelHash: UInt64)? {
        let cs = CGColorSpaceCreateDeviceRGB()
        guard let ctx = CGContext(
            data: nil,
            width: outW,
            height: outH,
            bitsPerComponent: 8,
            bytesPerRow: outW * 4,
            space: cs,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ) else {
            return nil
        }
        ctx.interpolationQuality = .high
        var proposed = NSRect(x: 0, y: 0, width: outW, height: outH)
        if let cg = img.cgImage(forProposedRect: &proposed, context: nil, hints: nil) {
            ctx.draw(cg, in: CGRect(x: 0, y: 0, width: outW, height: outH))
        } else {
            NSGraphicsContext.saveGraphicsState()
            NSGraphicsContext.current = NSGraphicsContext(cgContext: ctx, flipped: false)
            img.draw(in: NSRect(x: 0, y: 0, width: outW, height: outH), from: .zero, operation: .sourceOver, fraction: 1.0)
            NSGraphicsContext.restoreGraphicsState()
        }
        var h: UInt64 = 14695981039346656037
        var nonZeroAlpha = 0
        if let ptr = ctx.data?.assumingMemoryBound(to: UInt8.self) {
            let totalBytes = outW * outH * 4
            for i in 0..<totalBytes {
                let b = ptr[i]
                h ^= UInt64(b)
                h = h &* 1099511628211
                if (i & 3) == 3 && b > 0 {
                    nonZeroAlpha += 1
                }
            }
        }
        guard nonZeroAlpha > 0, let outCG = ctx.makeImage() else {
            return nil
        }
        let rep = NSBitmapImageRep(cgImage: outCG)
        guard let pngData = rep.representation(using: .png, properties: [:]), !pngData.isEmpty else {
            return nil
        }
        return (pngData.base64EncodedString(), h)
    }

    private func ensureStandardCursorTable() -> [UInt64: String] {
        if let table = standardCursorShapes {
            return table
        }
        var table: [UInt64: String] = [:]
        let pairs: [(NSCursor, String)] = [
            (.arrow, "default"),
            (.iBeam, "text"),
            (.pointingHand, "pointer"),
            (.crosshair, "crosshair"),
            (.openHand, "grab"),
            (.closedHand, "grabbing"),
            (.resizeLeftRight, "ew-resize"),
            (.resizeUpDown, "ns-resize"),
            (.operationNotAllowed, "not-allowed"),
            (.dragCopy, "copy"),
            (.dragLink, "alias"),
            (.contextualMenu, "context-menu"),
            (.iBeamCursorForVerticalLayout, "vertical-text"),
        ]
        for (c, css) in pairs {
            let img = c.image
            let srcW = max(img.size.width, 1.0)
            let srcH = max(img.size.height, 1.0)
            let scale = min(1.0, min(28.0 / srcW, 28.0 / srcH))
            let outW = max(1, Int((srcW * scale).rounded()))
            let outH = max(1, Int((srcH * scale).rounded()))
            if let rendered = renderCursorCGImage(img, outW: outW, outH: outH) {
                table[rendered.pixelHash] = css
            }
        }
        standardCursorShapes = table
        return table
    }

    private func pollSystemCursorShape(force: Bool = false) {
        guard hudActive, !hudPaused else { return }

        // The Go policy may have been evaluated before a lock or user switch.
        // Recheck before sampling the cursor or replaying cached shape data.
        guard ordinarySessionAvailable() else {
            lastCursorSeed = -1
            lastCursorHash = 0
            cursorSeedCache.removeAll()
            cursorJSONCache.removeAll()
            if canvasView?.cursors.isEmpty == false {
                canvasView?.cursors.removeAll()
                updateCanvasVisibility()
            }
            // Viewers fall back to the arrow; the locked cursor is never read.
            if !reportedLockedCursor {
                reportedLockedCursor = true
                onRawEvent?("{\"event\":\"cursor_shape\",\"shape\":\"default\"}")
            }
            return
        }
        reportedLockedCursor = false

        // Fast zero-allocation WindowServer check: CGSCurrentCursorSeed() returns
        // a 32-bit integer that increments ONLY when the active OS cursor changes.
        var seed: Int32 = -1
        if let seedFn = NativeOverlayUIController.cgsCurrentCursorSeedFn {
            seed = seedFn()
            if !force && seed == lastCursorSeed {
                return
            }
            lastCursorSeed = seed
            if let cachedBySeed = cursorSeedCache[seed] {
                onRawEvent?(cachedBySeed)
                return
            }
        }

        guard let cur = NSCursor.currentSystem else { return }
        let img = cur.image
        let hot = cur.hotSpot
        let srcW = max(img.size.width, 1.0)
        let srcH = max(img.size.height, 1.0)
        let maxDim: CGFloat = 28.0
        let scale = min(1.0, min(maxDim / srcW, maxDim / srcH))
        let outW = max(1, Int((srcW * scale).rounded()))
        let outH = max(1, Int((srcH * scale).rounded()))
        let hotX = max(0, min(outW - 1, Int((hot.x * scale).rounded())))
        let hotY = max(0, min(outH - 1, Int((hot.y * scale).rounded())))

        guard let rendered = renderCursorCGImage(img, outW: outW, outH: outH) else {
            return
        }
        var contentKey = rendered.pixelHash
        contentKey ^= UInt64(hotX & 0xffff) << 16
        contentKey ^= UInt64(hotY & 0xffff)
        if !force && contentKey == lastCursorHash {
            if seed >= 0, let existing = cursorJSONCache[contentKey] {
                cursorSeedCache[seed] = existing
            }
            return
        }
        lastCursorHash = contentKey

        if let cached = cursorJSONCache[contentKey] {
            if seed >= 0 { cursorSeedCache[seed] = cached }
            onRawEvent?(cached)
            return
        }

        let stdTable = ensureStandardCursorTable()
        let semanticShape = stdTable[rendered.pixelHash] ?? "default"
        let payload = "{\"event\":\"cursor_shape\",\"shape\":\"\(semanticShape)\",\"image_png\":\"\(rendered.pngB64)\",\"hotspot_x\":\(hotX),\"hotspot_y\":\(hotY),\"width\":\(outW),\"height\":\(outH)}"
        if cursorJSONCache.count > 64 {
            cursorJSONCache.removeAll()
        }
        if cursorSeedCache.count > 128 {
            cursorSeedCache.removeAll()
        }
        cursorJSONCache[contentKey] = payload
        if seed >= 0 {
            cursorSeedCache[seed] = payload
        }
        onRawEvent?(payload)
    }

    @objc private func toggleHUDHidden() {
        hudHidden.toggle()
        refreshHUD()
    }

    @objc private func clickPauseControl() {
        onAction?("pause_control")
    }

    @objc private func clickClearAnnotations() {
        onAction?("clear_annotations")
    }

    @objc private func clickFocusApp() {
        NSApp.activate(ignoringOtherApps: true)
        for win in NSApp.windows where win !== hudPanel && win !== canvasWindow && !PrivacyScreenController.shared.isCurtainWindow(win) {
            win.makeKeyAndOrderFront(nil)
        }
        onAction?("focus_app")
    }

    @objc private func clickStopControl() {
        onAction?("stop_control")
    }

    private func refreshHUD() {
        guard hudActive else {
            ensureHUDTimerRunning(false)
            hudPanel?.orderOut(nil)
            OverlayWindowRegistry.shared.updateHUD(panel: hudPanel, visible: false)
            return
        }
        ensureHUDTimerRunning(true)
        let panel = ensureHUDPanel()
        hudTimerLabel?.stringValue = formattedElapsed()

        let accentColor = hudPaused
            ? NSColor(calibratedRed: 0.22, green: 0.74, blue: 0.97, alpha: 1.0)
            : NSColor(calibratedRed: 0.96, green: 0.62, blue: 0.04, alpha: 1.0)
        hudDot?.textColor = accentColor
        hudContainer?.layer?.borderColor = accentColor.withAlphaComponent(0.60).cgColor

        let subtleFill = NSColor(calibratedWhite: 1.0, alpha: 0.10)
        let subtleBorder = NSColor(calibratedWhite: 1.0, alpha: 0.16)
        let subtleText = NSColor(calibratedWhite: 0.93, alpha: 1.0)

        if hudHidden {
            hudBadge?.isHidden = true
            hudLabel?.isHidden = true
            hudSep?.isHidden = true
            hudPauseBtn?.isHidden = true
            hudClearBtn?.isHidden = true
            hudAppBtn?.isHidden = true
            hudStopBtn?.isHidden = true
            stylePillButton(hudHideBtn, title: " Show ", fill: subtleFill, text: subtleText, border: subtleBorder)
        } else {
            let names = hudControllers.prefix(2).joined(separator: ", ")
            hudBadge?.stringValue = hudPaused ? "PAUSED" : (hudDirectRemote ? "DIRECT" : "REMOTE")
            hudBadge?.textColor = hudPaused
                ? NSColor(calibratedRed: 0.49, green: 0.83, blue: 0.99, alpha: 1.0)
                : NSColor(calibratedRed: 0.99, green: 0.83, blue: 0.30, alpha: 1.0)
            hudBadge?.layer?.backgroundColor = accentColor.withAlphaComponent(0.18).cgColor
            hudLabel?.stringValue = names.isEmpty ? "Remote Control" : names

            if hudPaused {
                stylePillButton(
                    hudPauseBtn,
                    title: " Resume ",
                    fill: NSColor(calibratedRed: 0.22, green: 0.74, blue: 0.97, alpha: 0.24),
                    text: NSColor(calibratedRed: 0.73, green: 0.90, blue: 0.99, alpha: 1.0),
                    border: NSColor(calibratedRed: 0.22, green: 0.74, blue: 0.97, alpha: 0.55)
                )
            } else {
                stylePillButton(hudPauseBtn, title: " Pause ", fill: subtleFill, text: subtleText, border: subtleBorder)
            }
            stylePillButton(hudHideBtn, title: " Hide ", fill: subtleFill, text: subtleText, border: subtleBorder)

            hudBadge?.isHidden = false
            hudLabel?.isHidden = false
            hudSep?.isHidden = false
            hudPauseBtn?.isHidden = false
            hudClearBtn?.isHidden = false
            hudAppBtn?.isHidden = false
            hudStopBtn?.isHidden = false
        }
        panel.layoutIfNeeded()
        if let sz = panel.contentView?.fittingSize {
            var f = panel.frame
            let oldMidX = f.midX
            let oldMaxY = f.maxY
            f.size = NSSize(width: max(sz.width, 108), height: max(sz.height, 36))
            f.origin.x = oldMidX - f.size.width / 2
            f.origin.y = oldMaxY - f.size.height
            panel.setFrame(f, display: true)
        }
        panel.orderFrontRegardless()
        OverlayWindowRegistry.shared.updateHUD(panel: panel, visible: true)
    }

    private func updateCanvasVisibility() {
        guard let view = canvasView, let win = canvasWindow else { return }
        if view.hasAnyContent() {
            if !win.isVisible {
                win.orderFrontRegardless()
            }
            view.needsDisplay = true
            if view.hasDynamicContent() && animTimer == nil {
                animTimer = Timer.scheduledTimer(withTimeInterval: 1.0 / 30.0, repeats: true) { [weak self] _ in
                    self?.tickAnimation()
                }
            }
        } else {
            win.orderOut(nil)
            animTimer?.invalidate()
            animTimer = nil
        }
    }

    private func tickAnimation() {
        guard let view = canvasView else { return }
        view.prune(now: ProcessInfo.processInfo.systemUptime)
        view.needsDisplay = true
        if !view.hasDynamicContent() {
            animTimer?.invalidate()
            animTimer = nil
            if !view.hasAnyContent() {
                canvasWindow?.orderOut(nil)
            }
        }
    }

    private func applyOnMain(_ cmd: OverlayBridgeCommand) {
        switch cmd.commandName {
        case "hud":
            let wasActive = hudActive
            hudActive = cmd.active ?? false
            hudPaused = cmd.paused ?? false
            hudControllers = cmd.controllers ?? []
            hudDirectRemote = cmd.direct_remote ?? false
            if hudActive && !wasActive {
                hudStartedAt = ProcessInfo.processInfo.systemUptime
            }
            if !hudActive {
                hudHidden = false
                hudPaused = false
                hudStartedAt = 0
            }
            refreshHUD()

        case "display":
            if let d = cmd.display, d.width > 0, d.height > 0 {
                let matched = NSScreen.screens.first { s in
                    Int(s.frame.width.rounded()) == d.width && Int(s.frame.height.rounded()) == d.height
                } ?? NSScreen.main
                if let frame = matched?.frame, let win = canvasWindow {
                    win.setFrame(frame, display: false)
                }
            }

        case "annotation":
            guard let ev = cmd.annotation else { return }
            let (_, view) = ensureCanvasWindow()
            let aid = ev.actor_id ?? "peer"
            let aname = ev.actor_name ?? aid
            let color = ev.color ?? "#F43F5E"
            let pt = CGPoint(x: min(max(ev.x ?? 0, 0), 1), y: min(max(ev.y ?? 0, 0), 1))
            let now = ProcessInfo.processInfo.systemUptime

            switch ev.kind {
            case "laser":
                var trail = view.lasers[aid] ?? ScreenOverlayCanvasView.LaserTrail(name: aname, color: color, points: [])
                trail.name = aname
                trail.color = color
                trail.points.append((pt, now))
                if trail.points.count > 28 {
                    trail.points.removeFirst(trail.points.count - 28)
                }
                view.lasers[aid] = trail
            case "stroke_start":
                if let sid = ev.stroke_id, !sid.isEmpty {
                    view.strokes.append(ScreenOverlayCanvasView.Stroke(id: sid, actorId: aid, color: color, points: [pt]))
                    if view.strokes.count > 80 {
                        view.strokes.removeFirst(view.strokes.count - 80)
                    }
                }
            case "stroke_point":
                if let sid = ev.stroke_id {
                    for i in stride(from: view.strokes.count - 1, through: 0, by: -1) {
                        if view.strokes[i].id == sid && view.strokes[i].actorId == aid {
                            if view.strokes[i].points.count < 600 {
                                view.strokes[i].points.append(pt)
                            }
                            break
                        }
                    }
                }
            case "undo":
                for i in stride(from: view.strokes.count - 1, through: 0, by: -1) {
                    if view.strokes[i].actorId == aid {
                        view.strokes.remove(at: i)
                        break
                    }
                }
            case "clear":
                view.strokes.removeAll()
                view.lasers.removeAll()
            default:
                break
            }
            updateCanvasVisibility()

        case "cursor":
            guard let c = cmd.cursor else { return }
            let (_, view) = ensureCanvasWindow()
            if c.visible == false || c.dual_mode != true || !ordinarySessionAvailable() {
                view.cursors.removeValue(forKey: c.actor_id)
            } else {
                view.cursors[c.actor_id] = ScreenOverlayCanvasView.VirtualCursor(
                    name: c.actor_name ?? c.actor_id,
                    color: c.color ?? "#38BDF8",
                    point: CGPoint(x: min(max(c.x, 0), 1), y: min(max(c.y, 0), 1)),
                    clicking: c.clicking ?? false,
                    dualMode: true,
                    updatedAt: ProcessInfo.processInfo.systemUptime
                )
            }
            updateCanvasVisibility()

        case "clear_cursors":
            canvasView?.cursors.removeAll()
            updateCanvasVisibility()

        case "clear_all":
            hudActive = false
            hudHidden = false
            refreshHUD()
            canvasView?.strokes.removeAll()
            canvasView?.lasers.removeAll()
            canvasView?.cursors.removeAll()
            updateCanvasVisibility()

        default:
            break
        }
    }
}

final class NativeOverlaySocketServer {
    private let socketPath: String
    private let updateNonce: String
    private let onUpdateShutdown: (() -> Void)?
    private let secureSetup: ((String, @escaping (Bool, String?) -> Void) -> Void)?
    private let openViewer: ((URL, String) -> Bool)?

    private final class SetupReply {
        let lock = NSLock()
        var data: Data?
        func store(ok: Bool, error: String?) {
            var response: [String: Any] = ["ok": ok]
            if let error { response["error"] = error }
            let encoded = try? JSONSerialization.data(withJSONObject: response)
            lock.lock(); data = encoded; lock.unlock()
        }
        func read() -> Data? { lock.lock(); defer { lock.unlock() }; return data }
    }
    private var listenFD: Int32 = -1
    private var running = false
    private let clientsLock = NSLock()
    private let writeLock = NSLock()
    // Overlay subscribers that receive broadcast events (never one-shot control/update sockets).
    private var clientFDs = Set<Int32>()
    // All currently accepted sockets; stop() uses shutdown() so handleClient() remains the sole closer.
    private var activeFDs = Set<Int32>()
    private var uiController: NativeOverlayUIController?

    init(socketPath: String, updateNonce: String = "", secureSetup: ((String, @escaping (Bool, String?) -> Void) -> Void)? = nil, openViewer: ((URL, String) -> Bool)? = nil, onUpdateShutdown: (() -> Void)? = nil) {
        self.socketPath = socketPath
        self.updateNonce = updateNonce
        self.onUpdateShutdown = onUpdateShutdown
        self.secureSetup = secureSetup
        self.openViewer = openViewer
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

        uiController = NativeOverlayUIController(
            onAction: { [weak self] action in
                self?.broadcastEvent(action)
            },
            onRawEvent: { [weak self] rawJSON in
                self?.broadcastRawJSON(rawJSON)
            }
        )
        LocalMouseTracker.shared.start { [weak self] in
            self?.broadcastEvent("local_mouse_active")
        }
        PrivacyScreenController.shared.setStateChangeHandler { [weak self] enabled in
            self?.broadcastRawJSON("{\"event\":\"privacy_screen_changed\",\"enabled\":\(enabled ? "true" : "false")}")
        }

        listenFD = fd
        clientsLock.lock()
        running = true
        clientsLock.unlock()
        DispatchQueue.global(qos: .userInteractive).async { [weak self] in
            self?.acceptLoop()
        }
        return true
    }

    private func isRunning() -> Bool {
        clientsLock.lock()
        defer { clientsLock.unlock() }
        return running
    }

    func stop() {
        clientsLock.lock()
        running = false
        clientFDs.removeAll()
        for cfd in activeFDs {
            Darwin.shutdown(cfd, SHUT_RDWR)
        }
        clientsLock.unlock()
        LocalMouseTracker.shared.stop()
        PrivacyScreenController.shared.setStateChangeHandler(nil)
        PrivacyScreenController.shared.setEnabled(false)
        uiController?.shutdown()
        uiController = nil
        if listenFD >= 0 {
            Darwin.close(listenFD)
            listenFD = -1
        }
        unlink(socketPath)
    }

    private func broadcastEvent(_ name: String) {
        broadcastRawJSON("{\"event\":\"\(name)\"}")
    }

    private func sendRawJSON(_ line: String, to fd: Int32) {
        let data = Data((line + "\n").utf8)
        writeLock.lock()
        _ = writeAllFD(fd, data)
        writeLock.unlock()
    }

    private func broadcastRawJSON(_ line: String) {
        let data = Data((line + "\n").utf8)
        clientsLock.lock()
        let fds = Array(clientFDs)
        clientsLock.unlock()
        writeLock.lock()
        for cfd in fds {
            _ = writeAllFD(cfd, data)
        }
        writeLock.unlock()
    }

    private func acceptLoop() {
        while isRunning() && listenFD >= 0 {
            let clientFD = Darwin.accept(listenFD, nil, nil)
            if clientFD < 0 {
                if !isRunning() { break }
                continue
            }
            var noSigPipe: Int32 = 1
            setsockopt(clientFD, SOL_SOCKET, SO_NOSIGPIPE, &noSigPipe, socklen_t(MemoryLayout<Int32>.size))
            clientsLock.lock()
            if !running {
                clientsLock.unlock()
                Darwin.close(clientFD)
                break
            }
            activeFDs.insert(clientFD)
            clientsLock.unlock()
            DispatchQueue.global(qos: .userInteractive).async { [weak self] in
                self?.handleClient(clientFD)
            }
        }
    }

    private func handleClient(_ fd: Int32) {
        var isOverlayClient = false
        defer {
            var shouldDisablePrivacyScreen = false
            clientsLock.lock()
            clientFDs.remove(fd)
            activeFDs.remove(fd)
            if isOverlayClient && clientFDs.isEmpty {
                shouldDisablePrivacyScreen = true
            }
            clientsLock.unlock()
            Darwin.close(fd)
            if shouldDisablePrivacyScreen {
                DispatchQueue.main.async {
                    PrivacyScreenController.shared.setEnabled(false)
                }
            }
        }
        let maxLineBytes = 1024 * 1024
        let decoder = JSONDecoder()
        var buffer = Data()
        var chunk = [UInt8](repeating: 0, count: 8192)
        while isRunning() {
            let n = Darwin.read(fd, &chunk, chunk.count)
            if n <= 0 { break }
            buffer.append(chunk, count: n)
            var exceededLimit = false
            while let nlIndex = buffer.firstIndex(of: 0x0A) {
                if nlIndex > maxLineBytes {
                    exceededLimit = true
                    break
                }
                let lineData = buffer.subdata(in: 0..<nlIndex)
                buffer.removeSubrange(0...nlIndex)
                if lineData.isEmpty { continue }
                guard let cmd = try? decoder.decode(OverlayBridgeCommand.self, from: lineData) else {
                    continue
                }
                let name = cmd.commandName
                if name == "quit_for_update" {
                    guard !updateNonce.isEmpty, cmd.nonce == updateNonce else { return }
                    DispatchQueue.main.sync { self.onUpdateShutdown?() }
                    let ack = Array("update-shutdown-ready\n".utf8)
                    _ = ack.withUnsafeBytes { Darwin.write(fd, $0.baseAddress, $0.count) }
                    return
                }
                if name == "secure_desktop_setup" {
                    guard !updateNonce.isEmpty, cmd.nonce == updateNonce,
                          let action = cmd.action, ["register", "unregister", "open_settings"].contains(action),
                          let secureSetup else { return }
                    let done = DispatchSemaphore(value: 0)
                    let reply = SetupReply()
                    DispatchQueue.main.async {
                        secureSetup(action) { ok, error in reply.store(ok: ok, error: error); done.signal() }
                    }
                    guard done.wait(timeout: .now() + 120) == .success, var data = reply.read() else { return }
                    data.append(0x0A)
                    data.withUnsafeBytes { bytes in
                        var offset = 0
                        while offset < bytes.count {
                            let count = Darwin.write(fd, bytes.baseAddress!.advanced(by: offset), bytes.count - offset)
                            if count <= 0 { break }
                            offset += count
                        }
                    }
                    return
                }
                if name == "open_viewer_window" {
                    guard !updateNonce.isEmpty, cmd.nonce == updateNonce,
                          let raw = cmd.viewer_url, let url = URL(string: raw),
                          let openViewer else { return }
                    let title = String((cmd.viewer_title ?? "").prefix(128))
                    var opened = false
                    DispatchQueue.main.sync { opened = openViewer(url, title) }
                    let reply = SetupReply()
                    reply.store(ok: opened, error: opened ? nil : "viewer window refused")
                    if var data = reply.read() {
                        data.append(0x0A)
                        _ = writeAllFD(fd, data)
                    }
                    return
                }
                if name == "window_probe" {
                    guard !updateNonce.isEmpty, cmd.nonce == updateNonce else { return }
                    _ = writeAllFD(fd, WindowProbe.reply(x: cmd.x, y: cmd.y, captureID: cmd.capture_id))
                    return
                }
                if name == "privacy_screen_status" {
                    let enabled = PrivacyScreenController.shared.isEnabled
                    sendRawJSON("{\"event\":\"privacy_screen_status\",\"enabled\":\(enabled ? "true" : "false")}", to: fd)
                    continue
                }
                if name == "privacy_screen" {
                    guard isRunning() else { break }
                    let desired = cmd.enabled ?? cmd.active ?? false
                    let changed = PrivacyScreenController.shared.setEnabled(desired)
                    if desired && !isRunning() {
                        PrivacyScreenController.shared.setEnabled(false)
                        break
                    }
                    // Persistent overlay clients in clientFDs already received the broadcast
                    // from onStateChanged when `changed == true`; send directly when unchanged
                    // or for one-shot control clients (such as internal/privacy/privacy_darwin.go).
                    if !changed || !isOverlayClient {
                        let actual = PrivacyScreenController.shared.isEnabled
                        sendRawJSON("{\"event\":\"privacy_screen_changed\",\"enabled\":\(actual ? "true" : "false")}", to: fd)
                    }
                    continue
                }
                if !isOverlayClient {
                    isOverlayClient = true
                    clientsLock.lock()
                    if running {
                        clientFDs.insert(fd)
                    }
                    clientsLock.unlock()
                }
                uiController?.apply(cmd)
            }
            if exceededLimit || buffer.count > maxLineBytes {
                break
            }
        }
    }
}
