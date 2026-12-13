import CoreGraphics
import Darwin
import Foundation
import IOKit

// The GUI and the standalone HID shim run as the desktop user. A valid
// Accessibility grant alone does not establish current console ownership.
enum ConsoleSessionState {
    case desktop, locked, unavailable
}

func consoleSessionState(_ session: [String: Any]?, uid: uid_t, registryLock: Any?) -> ConsoleSessionState {
    func boolean(_ value: Any?) -> Bool? {
        guard let n = value as? NSNumber, CFGetTypeID(n) == CFBooleanGetTypeID() else { return nil }
        return n.boolValue
    }
    guard uid != 0, let session,
          let owner = session[kCGSessionUserIDKey as String] as? NSNumber,
          CFGetTypeID(owner) == CFNumberGetTypeID(), owner.compare(NSNumber(value: uid)) == .orderedSame,
          boolean(session[kCGSessionOnConsoleKey as String]) == true,
          boolean(session[kCGSessionLoginDoneKey as String]) == true else { return .unavailable }

    // Either source may be absent. All published values must be real
    // booleans and agree, including during lock and user transitions.
    let flag = session["CGSSessionScreenIsLocked"]
    guard let locked = boolean(flag ?? registryLock),
          registryLock == nil || boolean(registryLock) == locked else { return .unavailable }
    return locked ? .locked : .desktop
}

func ordinarySessionAllowed(_ session: [String: Any]?, uid: uid_t, registryLock: Any?) -> Bool {
    consoleSessionState(session, uid: uid, registryLock: registryLock) == .desktop
}

func currentConsoleSessionState() -> ConsoleSessionState {
    let session = CGSessionCopyCurrentDictionary() as? [String: Any]
    let root = IORegistryGetRootEntry(kIOMainPortDefault)
    var lock: CFTypeRef?
    if root != 0 {
        defer { IOObjectRelease(root) }
        lock = IORegistryEntryCreateCFProperty(root, "IOConsoleLocked" as CFString, kCFAllocatorDefault, 0)?.takeRetainedValue()
    }
    return consoleSessionState(session, uid: getuid(), registryLock: lock)
}

func ordinarySessionAvailable() -> Bool {
    currentConsoleSessionState() == .desktop
}

#if TAILASSIST_RUNTIME_TEST
func testOrdinarySessionPolicy() {
    var session: [String: Any] = [
        kCGSessionUserIDKey as String: 501,
        kCGSessionOnConsoleKey as String: true,
        kCGSessionLoginDoneKey as String: true
    ]
    precondition(ordinarySessionAllowed(session, uid: 501, registryLock: false))
    precondition(!ordinarySessionAllowed(session, uid: 501, registryLock: nil))
    precondition(!ordinarySessionAllowed(session, uid: 502, registryLock: false))
    precondition(!ordinarySessionAllowed(nil, uid: 501, registryLock: false))
    session["CGSSessionScreenIsLocked"] = false
    precondition(ordinarySessionAllowed(session, uid: 501, registryLock: nil))
    precondition(!ordinarySessionAllowed(session, uid: 501, registryLock: true))
    for value: Any in [true, "false", 0, NSNull()] {
        session["CGSSessionScreenIsLocked"] = value
        precondition(!ordinarySessionAllowed(session, uid: 501, registryLock: false))
    }
    session["CGSSessionScreenIsLocked"] = false
    session[kCGSessionLoginDoneKey as String] = false
    precondition(!ordinarySessionAllowed(session, uid: 501, registryLock: false))
}
#endif
