import Cocoa
import CoreGraphics
import Foundation

// MARK: - macOS Privacy Screen / Curtain Mode
// Covers every attached display with a borderless black window at .screenSaver
// level that ignores mouse events (so remote CGEvent input still drives the real
// desktop underneath), excludes itself from ScreenCaptureKit via
// OverlayWindowRegistry + sharingType = .none, dynamically rebuilds on screen
// topology changes, and provides a guaranteed local Ctrl+Option+Cmd+Escape
// escape hatch.

private final class PrivacyCurtainWindow: NSWindow {
    override var canBecomeKey: Bool { false }
    override var canBecomeMain: Bool { false }

    override func constrainFrameRect(_ frameRect: NSRect, to screen: NSScreen?) -> NSRect {
        // Allow borderless curtain windows to cover the full screen including menu bar & dock.
        return frameRect
    }
}

final class PrivacyScreenController {
    static let shared = PrivacyScreenController()

    private let stateLock = NSLock()
    private var _isEnabled = false
    private var onStateChanged: ((Bool) -> Void)?

    // Accessed strictly on the main thread.
    private var curtainWindows: [NSWindow] = []
    private var screenObserver: NSObjectProtocol?
    private var globalKeyMonitor: Any?
    private var localKeyMonitor: Any?

    private init() {}

    var isEnabled: Bool {
        stateLock.lock()
        defer { stateLock.unlock() }
        return _isEnabled
    }

    func setStateChangeHandler(_ handler: ((Bool) -> Void)?) {
        stateLock.lock()
        onStateChanged = handler
        stateLock.unlock()
    }

    func isCurtainWindow(_ window: NSWindow) -> Bool {
        return window is PrivacyCurtainWindow
    }

    /// Evaluates whether a keyDown event matches the local-only Ctrl+Option+Cmd+Escape
    /// emergency escape shortcut, ignoring any event injected by TailConnect's remote HID server.
    static func isLocalEscapeShortcut(
        keyCode: UInt16,
        modifierFlags: NSEvent.ModifierFlags,
        eventSourceUserData: Int64
    ) -> Bool {
        if eventSourceUserData == LocalMouseTracker.injectedEventTag {
            return false
        }
        guard keyCode == 0x35 else { return false } // kVK_Escape
        let mods = modifierFlags.intersection([.control, .option, .command, .shift])
        return mods.contains([.control, .option, .command])
    }

    /// Main-thread safe and idempotent toggle for macOS Privacy Screen / Curtain Mode.
    /// Returns true if the enabled state actually changed.
    @discardableResult
    func setEnabled(_ enabled: Bool) -> Bool {
        if Thread.isMainThread {
            return applyOnMain(enabled)
        }
        return DispatchQueue.main.sync {
            self.applyOnMain(enabled)
        }
    }

    private func applyOnMain(_ enabled: Bool) -> Bool {
        stateLock.lock()
        if _isEnabled == enabled {
            stateLock.unlock()
            return false
        }
        _isEnabled = enabled
        let handler = onStateChanged
        stateLock.unlock()

        if enabled {
            installScreenObserver()
            installEscapeKeyMonitors()
            showCurtainWindows()
        } else {
            removeEscapeKeyMonitors()
            removeScreenObserver()
            hideCurtainWindows()
        }

        handler?(enabled)
        return true
    }

    private func makeCurtainWindow(for screen: NSScreen) -> NSWindow {
        let frame = screen.frame
        let win = PrivacyCurtainWindow(
            contentRect: frame,
            styleMask: [.borderless],
            backing: .buffered,
            defer: false
        )
        win.level = .screenSaver
        win.ignoresMouseEvents = true
        win.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .stationary, .ignoresCycle]
        win.isReleasedWhenClosed = false
        win.backgroundColor = .black
        win.isOpaque = true
        win.hasShadow = false
        win.sharingType = .none
        win.hidesOnDeactivate = false
        win.animationBehavior = .none

        let container = NSView(frame: NSRect(origin: .zero, size: frame.size))
        container.wantsLayer = true
        container.layer?.backgroundColor = NSColor.black.cgColor
        container.autoresizingMask = [.width, .height]

        let label = NSTextField(
            labelWithString: "TailConnect Privacy Screen Active — Remote session in progress · Press ⌃⌥⌘Esc locally to restore"
        )
        label.font = NSFont.systemFont(ofSize: 14, weight: .medium)
        label.textColor = NSColor(calibratedWhite: 0.30, alpha: 1.0)
        label.alignment = .center
        label.lineBreakMode = .byWordWrapping
        label.maximumNumberOfLines = 2
        label.translatesAutoresizingMaskIntoConstraints = false

        container.addSubview(label)
        NSLayoutConstraint.activate([
            label.centerXAnchor.constraint(equalTo: container.centerXAnchor),
            label.centerYAnchor.constraint(equalTo: container.centerYAnchor),
            label.leadingAnchor.constraint(greaterThanOrEqualTo: container.leadingAnchor, constant: 32),
            label.trailingAnchor.constraint(lessThanOrEqualTo: container.trailingAnchor, constant: -32),
        ])

        win.contentView = container
        win.setFrame(frame, display: true)
        return win
    }

    private func showCurtainWindows() {
        let oldWindows = curtainWindows
        var newWindows: [NSWindow] = []
        newWindows.reserveCapacity(NSScreen.screens.count)

        for screen in NSScreen.screens {
            let win = makeCurtainWindow(for: screen)
            OverlayWindowRegistry.shared.register(win.windowNumber)
            win.orderFrontRegardless()
            newWindows.append(win)
        }

        // Remove any previous windows AFTER showing replacements to prevent desktop flashes
        // when rebuilding on display topology changes.
        for old in oldWindows {
            OverlayWindowRegistry.shared.unregister(old.windowNumber)
            old.orderOut(nil)
            old.close()
        }

        curtainWindows = newWindows
        NotificationCenter.default.post(name: .tailAssistOverlayWindowsDidChange, object: nil)
    }

    private func hideCurtainWindows() {
        guard !curtainWindows.isEmpty else {
            NotificationCenter.default.post(name: .tailAssistOverlayWindowsDidChange, object: nil)
            return
        }
        for win in curtainWindows {
            OverlayWindowRegistry.shared.unregister(win.windowNumber)
            win.orderOut(nil)
            win.close()
        }
        curtainWindows.removeAll()
        NotificationCenter.default.post(name: .tailAssistOverlayWindowsDidChange, object: nil)
    }

    private func rebuildCurtainsIfEnabled() {
        guard isEnabled else { return }
        showCurtainWindows()
    }

    private func installScreenObserver() {
        guard screenObserver == nil else { return }
        screenObserver = NotificationCenter.default.addObserver(
            forName: NSApplication.didChangeScreenParametersNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            self?.rebuildCurtainsIfEnabled()
        }
    }

    private func removeScreenObserver() {
        if let obs = screenObserver {
            NotificationCenter.default.removeObserver(obs)
            screenObserver = nil
        }
    }

    private func installEscapeKeyMonitors() {
        if globalKeyMonitor == nil {
            globalKeyMonitor = NSEvent.addGlobalMonitorForEvents(matching: .keyDown) { [weak self] event in
                _ = self?.handleEscapeKeyEvent(event)
            }
        }
        if localKeyMonitor == nil {
            localKeyMonitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] event in
                if self?.handleEscapeKeyEvent(event) == true {
                    return nil
                }
                return event
            }
        }
    }

    private func removeEscapeKeyMonitors() {
        if let mon = globalKeyMonitor {
            NSEvent.removeMonitor(mon)
            globalKeyMonitor = nil
        }
        if let mon = localKeyMonitor {
            NSEvent.removeMonitor(mon)
            localKeyMonitor = nil
        }
    }

    @discardableResult
    private func handleEscapeKeyEvent(_ event: NSEvent) -> Bool {
        let userData = event.cgEvent?.getIntegerValueField(.eventSourceUserData) ?? 0
        guard Self.isLocalEscapeShortcut(
            keyCode: event.keyCode,
            modifierFlags: event.modifierFlags,
            eventSourceUserData: userData
        ) else {
            return false
        }
        setEnabled(false)
        return true
    }
}
