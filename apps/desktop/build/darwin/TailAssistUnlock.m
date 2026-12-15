// Optional macOS lock-screen input helper. Compiled as two executables:
// TAILASSIST_UNLOCK_SERVICE=1 creates the SMAppService launch daemon; otherwise
// this is the signed, parent-validated JSON-to-XPC bridge. ScreenCaptureKit
// stays in the GUI application; launch daemons cannot access the WindowServer.
#import <ApplicationServices/ApplicationServices.h>
#import <CoreGraphics/CoreGraphics.h>
#import <Foundation/Foundation.h>
#import <IOKit/IOKitLib.h>
#import <IOKit/pwr_mgt/IOPMLib.h>
#import <Security/Security.h>
#import <ServiceManagement/ServiceManagement.h>
#import <SystemConfiguration/SystemConfiguration.h>
#import <libproc.h>
#import <mach/mach_time.h>
#import <xpc/xpc.h>

static NSString *const TAService = @"dev.itsarvind.tailassist.unlock";
static NSString *const TAServiceID = @"dev.itsarvind.tailassist.unlock-service";
static NSString *const TAClientID = @"dev.itsarvind.tailassist.unlock-client";
static NSString *const TAAppID = @"dev.itsarvind.tailassist";
static dispatch_queue_t workQueue;
static NSString *ownTeam, *ownBundle;
static BOOL signedIdentity;
static __attribute__((unused)) double monotonicNow(void) {
    return (double)clock_gettime_nsec_np(CLOCK_MONOTONIC_RAW) / 1e9;
}
static NSString *appRoot(NSString *path) {
    NSString *p = [path stringByStandardizingPath];
    while (p.length > 1) {
        if ([p.pathExtension isEqual:@"app"])
            return p;
        p = p.stringByDeletingLastPathComponent;
    }
    return nil;
}
static NSDictionary *codeInfo(SecCodeRef code) {
    if (!code || SecCodeCheckValidity(code, kSecCSStrictValidate, NULL) != errSecSuccess)
        return nil;
    CFDictionaryRef info = NULL;
    if (SecCodeCopySigningInformation(code, kSecCSSigningInformation, &info) != errSecSuccess)
        return nil;
    return CFBridgingRelease(info);
}
static BOOL sameIdentity(NSDictionary *info, NSString *identifier) {
    NSString *team = info[(__bridge id)kSecCodeInfoTeamIdentifier];
    NSString *ident = info[(__bridge id)kSecCodeInfoIdentifier];
    NSURL *url = info[(__bridge id)kSecCodeInfoMainExecutable];
    if (!signedIdentity || ![team isEqual:ownTeam] || ![ident isEqual:identifier] ||
        ![appRoot(url.path) isEqual:ownBundle])
        return NO;
    NSString *reqText =
        [NSString stringWithFormat:
                      @"anchor apple generic and identifier \"%@\" and certificate leaf[subject.OU] = \"%@\"",
                      identifier, ownTeam];
    SecRequirementRef requirement = NULL;
    SecStaticCodeRef staticCode = NULL;
    if (SecRequirementCreateWithString((__bridge CFStringRef)reqText, 0, &requirement) != errSecSuccess)
        return NO;
    OSStatus result = SecStaticCodeCreateWithPath((__bridge CFURLRef)url, 0, &staticCode);
    if (result == errSecSuccess)
        result = SecStaticCodeCheckValidity(staticCode, kSecCSStrictValidate, requirement);
    if (staticCode)
        CFRelease(staticCode);
    CFRelease(requirement);
    return result == errSecSuccess;
}
static BOOL initializeIdentity(NSString *expectedID) {
    SecCodeRef selfCode = NULL;
    if (SecCodeCopySelf(0, &selfCode) != errSecSuccess)
        return NO;
    NSDictionary *info = codeInfo(selfCode);
    CFRelease(selfCode);
    ownTeam = info[(__bridge id)kSecCodeInfoTeamIdentifier];
    NSURL *url = info[(__bridge id)kSecCodeInfoMainExecutable];
    ownBundle = appRoot(url.path);
    if (ownTeam.length == 0 || !ownBundle || ![info[(__bridge id)kSecCodeInfoIdentifier] isEqual:expectedID])
        return NO;
    signedIdentity = YES;
    // Validate the outer application's identity, seal, and signing team as well.
    SecStaticCodeRef outer = NULL;
    CFDictionaryRef outerInfo = NULL;
    BOOL ok = SecStaticCodeCreateWithPath((__bridge CFURLRef)[NSURL fileURLWithPath:ownBundle], 0, &outer) ==
              errSecSuccess;
    if (ok)
        ok = SecStaticCodeCheckValidity(outer, kSecCSStrictValidate | kSecCSCheckNestedCode, NULL) ==
             errSecSuccess;
    if (ok)
        ok = SecCodeCopySigningInformation(outer, kSecCSSigningInformation, &outerInfo) == errSecSuccess;
    NSDictionary *appInfo = CFBridgingRelease(outerInfo);
    ok = ok && [appInfo[(__bridge id)kSecCodeInfoIdentifier] isEqual:TAAppID] &&
         [appInfo[(__bridge id)kSecCodeInfoTeamIdentifier] isEqual:ownTeam];
    if (outer)
        CFRelease(outer);
    signedIdentity = ok;
    return ok;
}
static BOOL enforcePeer(xpc_connection_t connection, NSString *identifier) {
    if (!signedIdentity)
        return NO;
    NSString *text =
        [NSString stringWithFormat:
                      @"anchor apple generic and identifier \"%@\" and certificate leaf[subject.OU] = \"%@\"",
                      identifier, ownTeam];
    return xpc_connection_set_peer_code_signing_requirement(connection, text.UTF8String) == 0;
}
static BOOL verifyMessage(xpc_object_t message, NSString *expectedID) {
    // Security extracts the kernel-supplied audit token from THIS message. A
    // PID lookup cannot substitute for this check (PID reuse/exec races).
    SecCodeRef peer = NULL;
    if (SecCodeCreateWithXPCMessage(message, 0, &peer) != errSecSuccess)
        return NO;
    NSDictionary *info = codeInfo(peer);
    CFRelease(peer);
    return sameIdentity(info, expectedID);
}
static NSData *jsonData(id value) {
    return [NSJSONSerialization dataWithJSONObject:value options:0 error:NULL];
}
static NSDictionary *decodeMessage(xpc_object_t message) {
    size_t size = 0;
    const void *bytes = xpc_dictionary_get_data(message, "json", &size);
    if (!bytes || size > 64 * 1024)
        return nil;
    id value = [NSJSONSerialization JSONObjectWithData:[NSData dataWithBytes:bytes length:size]
                                               options:0
                                                 error:NULL];
    return [value isKindOfClass:NSDictionary.class] ? value : nil;
}
static xpc_object_t encodeMessage(NSDictionary *value) {
    xpc_object_t msg = xpc_dictionary_create(NULL, NULL, 0);
    NSData *data = jsonData(value);
    if (data)
        xpc_dictionary_set_data(msg, "json", data.bytes, data.length);
    return msg;
}
static __attribute__((unused)) void replyTo(xpc_object_t message, NSDictionary *value) {
    xpc_object_t reply = xpc_dictionary_create_reply(message);
    if (!reply)
        return;
    NSData *data = jsonData(value);
    if (data)
        xpc_dictionary_set_data(reply, "json", data.bytes, data.length);
    xpc_connection_send_message(xpc_dictionary_get_remote_connection(message), reply);
}
// The signed host pins a display to the same identity used by the GUI
// capture bridge. Never substitute the main screen during a lid transition.
static BOOL usableOutput(CGDirectDisplayID did) {
    return did && CGDisplayIsActive(did) && !CGDisplayIsAsleep(did) &&
           !CGDisplayIsInMirrorSet(did) && !CGRectIsEmpty(CGDisplayBounds(did));
}
static NSString *displayIdentity(CGDirectDisplayID did) {
    return [NSString stringWithFormat:@"cg-%u-%u", did, CGDisplaySerialNumber(did)];
}
static NSArray<NSNumber *> *displayIDs(void) {
    uint32_t count = 0;
    CGGetOnlineDisplayList(0, NULL, &count);
    if (count > 128)
        return @[];
    CGDirectDisplayID ids[128];
    if (CGGetOnlineDisplayList(128, ids, &count) != kCGErrorSuccess)
        return @[];
    NSMutableArray<NSNumber *> *out = [NSMutableArray new];
    CGDirectDisplayID main = CGMainDisplayID();
    for (uint32_t i = 0; i < count; i++)
        if (usableOutput(ids[i]))
            [out addObject:@(ids[i])];
    [out sortUsingComparator:^NSComparisonResult(NSNumber *a, NSNumber *b) {
      if (a.unsignedIntValue == main)
          return NSOrderedAscending;
      if (b.unsignedIntValue == main)
          return NSOrderedDescending;
      return [a compare:b];
    }];
    return out;
}
static __attribute__((unused)) NSArray<NSDictionary *> *displayInfo(void) {
    NSMutableArray *out = [NSMutableArray new];
    NSUInteger index = 0;
    for (NSNumber *n in displayIDs()) {
        CGDirectDisplayID did = n.unsignedIntValue;
        CGRect bounds = CGDisplayBounds(did);
        double scale = bounds.size.width > 0 ? CGDisplayPixelsWide(did) / bounds.size.width : 1;
        [out addObject:@{
            @"id" : displayIdentity(did),
            @"name" : index == 0 ? @"Main Display" : @"Display",
            @"x" : @((int)bounds.origin.x),
            @"y" : @((int)bounds.origin.y),
            @"width" : @((int)bounds.size.width),
            @"height" : @((int)bounds.size.height),
            @"scale" : @(scale),
            @"primary" : (did == CGMainDisplayID()) ? @YES : @NO
        }];
        index++;
    }
    return out;
}
typedef struct {
    BOOL known;
    BOOL locked;
} ConsoleLockState;
// IOConsoleLocked is kernel-published observational metadata, not a guaranteed
// property on every OS release. Accept only real CFBooleans and retain an
// explicit unknown state instead of treating absent Session0 data as unlocked.
static ConsoleLockState consoleStateFromValues(id registryValue, id sessionValue) {
    if ((registryValue && CFGetTypeID((__bridge CFTypeRef)registryValue) != CFBooleanGetTypeID()) ||
        (sessionValue && CFGetTypeID((__bridge CFTypeRef)sessionValue) != CFBooleanGetTypeID()) ||
        (registryValue && sessionValue && [registryValue boolValue] != [sessionValue boolValue]))
        return (ConsoleLockState){NO, YES};
    id value = registryValue ?: sessionValue;
    return value ? (ConsoleLockState){YES, [value boolValue]} : (ConsoleLockState){NO, YES};
}
static ConsoleLockState consoleLockState(uid_t uid) {
    io_registry_entry_t root = IORegistryGetRootEntry(kIOMainPortDefault);
    CFTypeRef value = NULL;
    if (root) {
        value = IORegistryEntryCreateCFProperty(root, CFSTR("IOConsoleLocked"), kCFAllocatorDefault, 0);
        IOObjectRelease(root);
    }
    // A system job may have no Quartz session. If one supplies a lock
    // signal it must describe the same signed-in console and agree with
    // the registry, including during user switches.
    NSDictionary *session = CFBridgingRelease(CGSessionCopyCurrentDictionary());
    id owner = session[(__bridge NSString *)kCGSessionUserIDKey];
    id flag = session[@"CGSSessionScreenIsLocked"];
    ConsoleLockState state = consoleStateFromValues(CFBridgingRelease(value), flag);
    if (flag && (!owner || CFGetTypeID((__bridge CFTypeRef)owner) != CFNumberGetTypeID() ||
                 [owner longLongValue] != uid ||
                 session[(__bridge NSString *)kCGSessionOnConsoleKey] != (__bridge id)kCFBooleanTrue ||
                 session[(__bridge NSString *)kCGSessionLoginDoneKey] != (__bridge id)kCFBooleanTrue))
        return (ConsoleLockState){NO, YES};
    return state;
}
// Never reveal a session owner's identity on the bridge. A locked user
// desktop is distinct from the login window and from a headless machine.
static NSString *classifyConsole(NSString *name, uid_t uid, uid_t peerUID, ConsoleLockState lock) {
    if (!name.length) return @"no_console_user";
    if ([name isEqual:@"loginwindow"] || [name isEqual:@"_mbsetupuser"]) return @"login_window";
    if (uid == 0 || uid == (uid_t)-1 || uid != peerUID) return @"other_user";
    if (!lock.known) return @"unknown";
    return lock.locked ? @"locked" : @"desktop";
}
static NSString *consoleSession(uid_t peerUID) {
    uid_t uid = 0;
    gid_t gid = 0;
    NSString *name = CFBridgingRelease(SCDynamicStoreCopyConsoleUser(NULL, &uid, &gid));
    return classifyConsole(name, uid, peerUID, consoleLockState(uid));
}
static BOOL ownedSession(NSString *session) {
    return [session isEqual:@"locked"] || [session isEqual:@"desktop"];
}
static NSNumber *sessionLockedFlag(NSString *session) {
    // Boxing the C ! operator yields a JSON number. The Go bridge requires
    // a boolean on both architectures, even when no service is registered.
    return [session isEqual:@"desktop"] ? @NO : @YES;
}
#if TAILASSIST_UNLOCK_SERVICE
// All lease and input state is confined to workQueue. The owner is the
// authenticated XPC connection object itself, compared by identity.
static id leaseOwner;
static uid_t leaseUID;
static NSString *leaseToken, *leaseMode;
static double leaseExpiry;
static NSMutableSet<NSValue *> *authorizedPeers;

typedef CGError (*CursorMover)(CGDirectDisplayID, CGPoint);
static BOOL helperInputReady(void) {
    // The service is a launch daemon that the owner allowed in Login Items.
    // It runs as root, and macOS does not ask root for a separate
    // Accessibility grant before it posts input events. A daemon also has no
    // practical way to be given one in System Settings, so requiring it only
    // kept the helper from ever becoming ready.
    if (geteuid() == 0) return YES;
    return AXIsProcessTrusted() && CGPreflightPostEventAccess();
}
static void declareActivity(void) {
    static IOPMAssertionID assertion = kIOPMNullAssertionID;
    IOPMAssertionDeclareUserActivity(CFSTR("TailConnect remote control"), kIOPMUserActiveLocal, &assertion);
}
static BOOL readDisplay(CGDirectDisplayID did, NSString *identity, CGRect *bounds) {
    if (!did || !CGDisplayIsOnline(did) || !usableOutput(did) || ![displayIdentity(did) isEqual:identity]) return NO;
    *bounds = CGDisplayBounds(did);
    return YES;
}

// Policy tests substitute all system interaction, including wake and post.
typedef struct {
    NSString *(*session)(uid_t);
    BOOL (*ready)(void);
    BOOL (*display)(CGDirectDisplayID, NSString *, CGRect *);
    CursorMover move;
    void (*post)(CGEventTapLocation, CGEventRef);
    void (*activity)(void);
    double (*now)(void);
} InputSystem;
static InputSystem inputSystem = {consoleSession, helperInputReady, readDisplay,
                                  CGDisplayMoveCursorToPoint, CGEventPost, declareActivity, monotonicNow};
static double lastActivity = -1;
static void wakeDisplay(void) {
    double now = inputSystem.now();
    if (now - lastActivity < 1) return;
    lastActivity = now;
    inputSystem.activity();
}

// Prepare a matching release before every press. Cleanup needs neither a
// valid display nor a fresh allocation after an unlock or a user switch.
static CGEventRef keyReleases[128], buttonReleases[3];
static CGPoint lastPointer;
static void postEvent(CGEventRef event) {
    // A prepared release can be much older than the most recent press.
    CGEventSetTimestamp(event, clock_gettime_nsec_np(CLOCK_UPTIME_RAW));
    // LocalMouseTracker.injectedEventTag in the GUI.
    CGEventSetIntegerValueField(event, kCGEventSourceUserData, 0x5441494C);
    inputSystem.post(kCGHIDEventTap, event);
}
static void releaseHeld(void) {
    for (size_t i = 0; i < 128; ++i) {
        if (!keyReleases[i]) continue;
        postEvent(keyReleases[i]);
        CFRelease(keyReleases[i]);
        keyReleases[i] = NULL;
    }
    for (size_t i = 0; i < 3; ++i) {
        if (!buttonReleases[i]) continue;
        CGEventSetLocation(buttonReleases[i], lastPointer);
        postEvent(buttonReleases[i]);
        CFRelease(buttonReleases[i]);
        buttonReleases[i] = NULL;
    }
}
static void revokeLease(void) {
    releaseHeld();
    leaseToken = nil;
    leaseOwner = nil;
    leaseUID = 0;
    leaseMode = nil;
    leaseExpiry = 0;
}
static void peerDisconnected(id peer) {
    if (peer == leaseOwner) revokeLease();
}
static void checkLease(NSString *session) {
    if (!leaseToken) return;
    if (inputSystem.now() >= leaseExpiry || !ownedSession(session))
        revokeLease();
    else if (![session isEqual:@"locked"])
        releaseHeld();
}
static BOOL leaseAuthorized(const void *peer, const void *owner, id supplied, NSString *expected,
                            double expiry, double now) {
    return peer && owner && peer == owner && [supplied isKindOfClass:NSString.class] && expected &&
           [expected isEqual:supplied] && now < expiry;
}
static BOOL validLease(id peer, NSDictionary *request) {
    double now = inputSystem.now();
    if (leaseToken && now >= leaseExpiry)
        revokeLease();
    return leaseAuthorized((__bridge const void *)peer, (__bridge const void *)leaseOwner, request[@"token"],
                           leaseToken, leaseExpiry, now);
}
static NSDictionary *serviceStatus(NSString *session) {
    BOOL input = ownedSession(session) && inputSystem.ready();
    NSString *hint = @"Only explicitly approved pointer moves are allowed while locked. macOS may hide the pointer.";
    if ([leaseMode isEqual:@"full"])
        hint = @"Remote unlock is active for this control lease.";
    if (!ownedSession(session))
        hint = @"No verified signed-in console session is available.";
    else if (!input)
        hint = @"The TailConnect unlock helper cannot post input in this session.";
    return @{
        @"supported" : @YES,
        @"signed" : @(signedIdentity),
        @"connected" : @YES,
        @"registration" : @"enabled",
        @"console_session" : session,
        @"locked" : sessionLockedFlag(session),
        @"lock_state_known" : @(ownedSession(session)),
        @"input_ready" : @(input),
        @"capture_ready" : @NO,
        @"lease_active" : (leaseToken != nil) ? @YES : @NO,
        @"lease_mode" : leaseMode ?: @"none",
        @"streaming" : @NO,
        @"hint" : hint,
        @"displays" : ownedSession(session) ? displayInfo() : @[]
    };
}
static BOOL isNumber(id value) {
    return [value isKindOfClass:NSNumber.class] && CFGetTypeID((__bridge CFTypeRef)value) == CFNumberGetTypeID();
}
static BOOL finiteNumber(id value, double low, double high) {
    if (!isNumber(value)) return NO;
    double n = [value doubleValue];
    return isfinite(n) && n >= low && n <= high;
}
static BOOL integerInRange(id value, int low, int high) {
    return finiteNumber(value, low, high) && !CFNumberIsFloatType((__bridge CFNumberRef)value);
}
static BOOL validPoint(NSDictionary *event) {
    return finiteNumber(event[@"x"], 0, 1) && finiteNumber(event[@"y"], 0, 1);
}
static BOOL validPointer(NSDictionary *event) {
    return [event isKindOfClass:NSDictionary.class] && event.count == 3 &&
           [event[@"kind"] isEqual:@"mouse_move"] && validPoint(event);
}
static CGDirectDisplayID targetDisplayID(id target) {
    if (![target isKindOfClass:NSString.class] || [target length] > 24) return 0;
    NSArray<NSString *> *parts = [target componentsSeparatedByString:@"-"];
    if (parts.count != 3) return 0;
    CGDirectDisplayID did = (uint32_t)parts[1].longLongValue;
    uint32_t serial = (uint32_t)parts[2].longLongValue;
    return [target isEqual:[NSString stringWithFormat:@"cg-%u-%u", did, serial]] ? did : 0;
}
static BOOL validInput(NSDictionary *event, id target, BOOL full) {
    if (![event isKindOfClass:NSDictionary.class]) return NO;
    id kind = event[@"kind"];
    if ([kind isEqual:@"release_all"]) return event.count == 1 && !target;
    if ([kind isEqual:@"mouse_move"]) {
        if (!validPointer(event)) return NO;
        if (full) return targetDisplayID(target) != 0;
        // Preserve the original pointer-only protocol and its display error.
        return [target isKindOfClass:NSString.class] && [target length] <= 24 && [target hasPrefix:@"cg-"];
    }
    if (!full) return NO;
    if ([kind isEqual:@"key_down"] || [kind isEqual:@"key_up"]) {
        const unsigned allowed = 0x10000 | 0x20000 | 0x40000 | 0x80000 | 0x100000 | 0x200000 | 0x800000;
        return !target && event.count == 3 && integerInRange(event[@"keycode"], 0, 127) &&
               integerInRange(event[@"flags"], 0, allowed) && !([event[@"flags"] unsignedIntValue] & ~allowed);
    }
    if (!targetDisplayID(target) || !validPoint(event)) return NO;
    if ([kind isEqual:@"mouse_button"]) {
        id pressed = event[@"pressed"];
        return event.count == 6 && event[@"button"] &&
               [@[@"left", @"right", @"middle"] containsObject:event[@"button"]] &&
               pressed && CFGetTypeID((__bridge CFTypeRef)pressed) == CFBooleanGetTypeID() &&
               integerInRange(event[@"clicks"], 1, 3);
    }
    return [kind isEqual:@"mouse_wheel"] && event.count == 5 &&
           finiteNumber(event[@"delta_x"], -10000, 10000) && finiteNumber(event[@"delta_y"], -10000, 10000);
}
static BOOL requestValid(NSDictionary *request) {
    if (![request isKindOfClass:NSDictionary.class] || request.count > 5 ||
        ![request[@"operation"] isKindOfClass:NSString.class] ||
        (request[@"id"] && !isNumber(request[@"id"])) ||
        (request[@"token"] && ![request[@"token"] isKindOfClass:NSString.class]) ||
        (request[@"ttl_ms"] && !isNumber(request[@"ttl_ms"]))) return NO;
    id mode = request[@"mode"];
    if (mode && (![request[@"operation"] isEqual:@"acquire"] ||
                 (![mode isEqual:@"pointer"] && ![mode isEqual:@"full"]))) return NO;
    if (![request[@"operation"] isEqual:@"input"]) return !request[@"event"] && !request[@"display_id"];
    // Without a lease (it may just have expired) accept either shape here,
    // so the caller is told its lease is gone. Nothing is dispatched.
    return validInput(request[@"event"], request[@"display_id"], !leaseMode || [leaseMode isEqual:@"full"]);
}

// CGDisplayMoveCursorToPoint takes *local* logical points, even when the
// selected display is to the left or above the main display. Do not offset
// by the global origin or multiply by the backing scale.
static BOOL pointerTarget(CGRect bounds, double x, double y, CGPoint *point) {
    if (!isfinite(bounds.origin.x) || !isfinite(bounds.origin.y) ||
        !isfinite(bounds.size.width) || !isfinite(bounds.size.height) ||
        CGRectIsEmpty(bounds) || CGRectIsInfinite(bounds) ||
        bounds.size.width < 1 || bounds.size.height < 1 ||
        !isfinite(x) || !isfinite(y) || x < 0 || x > 1 || y < 0 || y > 1) return NO;
    point->x = MIN(x * bounds.size.width, bounds.size.width - 1);
    point->y = MIN(y * bounds.size.height, bounds.size.height - 1);
    return YES;
}

static NSString *movePointer(CGDirectDisplayID display, CGPoint local, CursorMover move) {
    // A posted event has no result and need not move the displayed cursor.
    // Make exactly one display-scoped request. Never retry via an event tap
    // or alter the foreground application's cursor visibility.
    return move(display, local) == kCGErrorSuccess ? nil : @"macOS rejected the pointer move";
}

// Match the GUI's modifier events. Always set flags, including zero, so
// the helper never borrows modifier state from a physical keyboard.
static CGEventFlags modifierFlag(CGKeyCode code) {
    switch (code) {
    case 0x38: case 0x3C: return kCGEventFlagMaskShift;
    case 0x3B: case 0x3E: return kCGEventFlagMaskControl;
    case 0x3A: case 0x3D: return kCGEventFlagMaskAlternate;
    case 0x37: case 0x36: return kCGEventFlagMaskCommand;
    case 0x39: return kCGEventFlagMaskAlphaShift;
    case 0x3F: return kCGEventFlagMaskSecondaryFn;
    default: return 0;
    }
}
// Keep special keys consistent with darwinKeyClassificationFlags in NativeHIDServer.
static CGEventFlags keyClassification(CGKeyCode code) {
    switch (code) {
    case 0x7B: case 0x7C: case 0x7D: case 0x7E:
        return kCGEventFlagMaskNumericPad | kCGEventFlagMaskSecondaryFn;
    case 0x7A: case 0x78: case 0x63: case 0x76: case 0x60: case 0x61: case 0x62: case 0x64:
    case 0x65: case 0x6D: case 0x67: case 0x6F: case 0x69: case 0x6B: case 0x71: case 0x6A:
    case 0x40: case 0x4F: case 0x50: case 0x5A: case 0x72: case 0x73: case 0x74: case 0x75:
    case 0x77: case 0x79:
        return kCGEventFlagMaskSecondaryFn;
    case 0x41: case 0x43: case 0x45: case 0x47: case 0x4B: case 0x4C: case 0x4E: case 0x51:
    case 0x52: case 0x53: case 0x54: case 0x55: case 0x56: case 0x57: case 0x58: case 0x59:
    case 0x5B: case 0x5C:
        return kCGEventFlagMaskNumericPad;
    default: return 0;
    }
}
static CGEventFlags heldModifiers(void) {
    CGEventFlags flags = 0;
    for (CGKeyCode code = 0x36; code <= 0x3F; ++code)
        if (keyReleases[code]) flags |= modifierFlag(code);
    return flags;
}
static CGEventRef createKey(CGKeyCode code, BOOL down, CGEventFlags flags) {
    CGEventRef event = CGEventCreateKeyboardEvent(NULL, code, down);
    if (event) {
        if (modifierFlag(code)) CGEventSetType(event, kCGEventFlagsChanged);
        CGEventSetFlags(event, flags);
    }
    return event;
}
static CGEventRef createButton(CGMouseButton button, BOOL down, CGPoint point, int clicks, CGEventFlags flags) {
    const CGEventType types[][2] = {
        {kCGEventLeftMouseUp, kCGEventLeftMouseDown},
        {kCGEventRightMouseUp, kCGEventRightMouseDown},
        {kCGEventOtherMouseUp, kCGEventOtherMouseDown}
    };
    CGEventRef event = CGEventCreateMouseEvent(NULL, types[button][down], point, button);
    if (event) {
        CGEventSetIntegerValueField(event, kCGMouseEventClickState, clicks);
        CGEventSetFlags(event, flags);
    }
    return event;
}

typedef struct {
    CGEventRef event;
    CGEventRef *held;
    CGEventRef release;
} PreparedInput;

static PreparedInput prepareInput(NSDictionary *event, CGPoint point) {
    NSString *kind = event[@"kind"];
    if ([kind isEqual:@"key_down"] || [kind isEqual:@"key_up"]) {
        BOOL down = [kind isEqual:@"key_down"];
        CGKeyCode code = [event[@"keycode"] unsignedShortValue];
        CGEventFlags flags = [event[@"flags"] unsignedLongLongValue] | keyClassification(code);
        return (PreparedInput){createKey(code, down, flags), &keyReleases[code],
                               down ? createKey(code, NO, 0) : NULL};
    }
    CGEventFlags flags = heldModifiers();
    if ([kind isEqual:@"mouse_button"]) {
        BOOL down = [event[@"pressed"] boolValue];
        int clicks = [event[@"clicks"] intValue];
        CGMouseButton button = [event[@"button"] isEqual:@"right"] ? kCGMouseButtonRight :
                               [event[@"button"] isEqual:@"middle"] ? kCGMouseButtonCenter : kCGMouseButtonLeft;
        return (PreparedInput){createButton(button, down, point, clicks, flags), &buttonReleases[button],
                               down ? createButton(button, NO, point, clicks, 0) : NULL};
    }
    CGEventRef native = NULL;
    if ([kind isEqual:@"mouse_wheel"]) {
        int32_t dx = [event[@"delta_x"] intValue], dy = [event[@"delta_y"] intValue];
        native = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitPixel, 2, -dy, dx);
        if (native) CGEventSetLocation(native, point);
    } else if ([kind isEqual:@"mouse_move"]) {
        CGMouseButton button = kCGMouseButtonLeft;
        CGEventType type = kCGEventMouseMoved;
        if (buttonReleases[kCGMouseButtonLeft]) {
            type = kCGEventLeftMouseDragged;
        } else if (buttonReleases[kCGMouseButtonRight]) {
            button = kCGMouseButtonRight;
            type = kCGEventRightMouseDragged;
        } else if (buttonReleases[kCGMouseButtonCenter]) {
            button = kCGMouseButtonCenter;
            type = kCGEventOtherMouseDragged;
        }
        native = CGEventCreateMouseEvent(NULL, type, point, button);
    }
    if (native) CGEventSetFlags(native, flags);
    return (PreparedInput){native, NULL, NULL};
}

static NSString *dispatchInput(id peer, NSDictionary *request, NSString *session, BOOL full);
static void releaseOne(CGEventRef *held, BOOL pointer) {
    if (!*held) return;
    if (pointer) CGEventSetLocation(*held, lastPointer);
    postEvent(*held);
    CFRelease(*held);
    *held = NULL;
}
static NSString *inject(id peer, NSDictionary *request, NSString *session) {
    NSDictionary *event = request[@"event"];
    BOOL full = [leaseMode isEqual:@"full"];
    if (!validInput(event, request[@"display_id"], full)) return @"unsupported locked-session event";
    NSString *error = dispatchInput(peer, request, session, full);
    if (error && full) {
        // A release that is refused (the display changed, permission went
        // away) must still end the press this helper made. Use the release
        // prepared with the press; it needs no display.
        NSString *kind = event[@"kind"];
        if ([kind isEqual:@"key_up"]) {
            releaseOne(&keyReleases[[event[@"keycode"] unsignedShortValue]], NO);
        } else if ([kind isEqual:@"mouse_button"] && ![event[@"pressed"] boolValue]) {
            CGMouseButton button = [event[@"button"] isEqual:@"right"] ? kCGMouseButtonRight :
                                   [event[@"button"] isEqual:@"middle"] ? kCGMouseButtonCenter : kCGMouseButtonLeft;
            releaseOne(&buttonReleases[button], YES);
        }
    }
    return error;
}
static NSString *dispatchInput(id peer, NSDictionary *request, NSString *session, BOOL full) {
    NSDictionary *event = request[@"event"];
    NSString *kind = event[@"kind"], *target = request[@"display_id"];
    NSString *unavailable = full ? @"locked-session control unavailable" :
                                   @"locked-session pointer control unavailable";
    if (full && [session isEqual:@"locked"]) wakeDisplay();
    if ([kind isEqual:@"release_all"]) {
        releaseHeld();
        return nil;
    }
    if (full && ![session isEqual:@"locked"]) return unavailable;

    CGDirectDisplayID did = targetDisplayID(target);
    CGRect bounds = CGRectZero, current;
    CGPoint local = CGPointZero;
    if (target) {
        if (!inputSystem.display(did, target, &bounds))
            return full ? unavailable : @"selected display unavailable";
        if (!pointerTarget(bounds, [event[@"x"] doubleValue], [event[@"y"] doubleValue], &local))
            return full ? unavailable : @"invalid pointer target";
    }
    CGPoint global = CGPointMake(bounds.origin.x + local.x, bounds.origin.y + local.y);
    PreparedInput prepared = {0};
    if (full) {
        prepared = prepareInput(event, global);
        BOOL down = [kind isEqual:@"key_down"] || [event[@"pressed"] boolValue];
        if (!prepared.event || (down && !prepared.release)) {
            if (prepared.event) CFRelease(prepared.event);
            if (prepared.release) CFRelease(prepared.release);
            return unavailable;
        }
    }

    // Validate again after wake, geometry resolution and event creation.
    // The work queue is serial, but the console, TCC and displays can change.
    BOOL displayReady = !target || (inputSystem.display(did, target, &current) && CGRectEqualToRect(current, bounds));
    BOOL ready = inputSystem.ready();
    NSString *currentSession = inputSystem.session(leaseUID);
    checkLease(currentSession);
    if (!displayReady || !ready || ![currentSession isEqual:@"locked"] ||
        ![leaseMode isEqual:(full ? @"full" : @"pointer")] || !validLease(peer, request)) {
        if (prepared.event) CFRelease(prepared.event);
        if (prepared.release) CFRelease(prepared.release);
        return unavailable;
    }
    if (!full) return movePointer(did, local, inputSystem.move);

    if (prepared.held && !prepared.release && !*prepared.held) {
        // A release for a key or button this helper is not holding: there
        // is nothing to end, and posting it could end someone else's press.
        CFRelease(prepared.event);
        return nil;
    }
    postEvent(prepared.event);
    CFRelease(prepared.event);
    if (target) lastPointer = global;
    if (prepared.held) {
        if (*prepared.held) CFRelease(*prepared.held);
        *prepared.held = prepared.release;
    }
    return nil;
}

static NSDictionary *serviceReply(id peer, uid_t uid, NSString *session, NSDictionary *request) {
    if (!requestValid(request)) {
        id ident = [request[@"id"] isKindOfClass:NSNumber.class] ? request[@"id"] : @0;
        return @{@"id" : ident, @"ok" : @NO, @"error" : @"malformed helper request"};
    }
    id ident = request[@"id"] ?: @0;
    NSString *op = request[@"operation"];
    NSString *error = nil;
    NSMutableDictionary *out = [@{@"id" : ident, @"ok" : @YES} mutableCopy];
    if ([op isEqual:@"status"]) {
        out[@"status"] = serviceStatus(session);
    } else if ([op isEqual:@"acquire"]) {
        if (leaseToken && inputSystem.now() >= leaseExpiry)
            revokeLease();
        if (leaseToken)
            error = @"another control lease is active";
        else if (!inputSystem.ready())
            error = @"the helper cannot post input, so control is not granted";
        else {
            uint8_t bytes[32];
            if (SecRandomCopyBytes(kSecRandomDefault, sizeof(bytes), bytes) != errSecSuccess)
                error = @"secure random generator failed";
            else {
                leaseToken = [[NSData dataWithBytes:bytes
                                             length:sizeof(bytes)] base64EncodedStringWithOptions:0];
                leaseOwner = peer;
                leaseUID = uid;
                leaseMode = request[@"mode"] ?: @"pointer";
                out[@"mode"] = leaseMode;
                if ([leaseMode isEqual:@"full"]) wakeDisplay();
                leaseExpiry = inputSystem.now() + 15;
                out[@"token"] = leaseToken;
                out[@"ttl_ms"] = @15000;
            }
        }
    } else if (!validLease(peer, request))
        error = @"control lease is absent, expired, or belongs to another connection";
    else if ([op isEqual:@"renew"]) {
        if (!inputSystem.ready()) {
            revokeLease();
            error = @"helper permission unavailable";
        } else if (!validLease(peer, request)) {
            error = @"control lease is absent, expired, or belongs to another connection";
        } else {
            leaseExpiry = inputSystem.now() + 15;
            out[@"mode"] = leaseMode;
            out[@"ttl_ms"] = @15000;
        }
    } else if ([op isEqual:@"revoke"]) {
        revokeLease();
    } else if ([op isEqual:@"input"]) {
        if (![request[@"event"] isKindOfClass:NSDictionary.class])
            error = @"missing input event";
        else
            error = inject(peer, request, session);
    } else
        error = @"unsupported helper operation";
    if (error) {
        out[@"ok"] = @NO;
        out[@"error"] = error;
    }
    return out;
}
static void handleRequest(xpc_connection_t peer, xpc_object_t message) {
    if (xpc_get_type(message) != XPC_TYPE_DICTIONARY)
        return;
    NSValue *peerKey = [NSValue valueWithPointer:(__bridge const void *)peer];
    uid_t uid = xpc_connection_get_euid(peer);
    NSString *session = inputSystem.session(uid);
    if (leaseToken) checkLease(uid == leaseUID ? session : inputSystem.session(leaseUID));
    if (!ownedSession(session) ||
        (![authorizedPeers containsObject:peerKey] && !verifyMessage(message, TAClientID))) {
        if (peer == leaseOwner) revokeLease();
        xpc_connection_cancel(peer);
        return;
    }
    [authorizedPeers addObject:peerKey];
    NSDictionary *request = decodeMessage(message);
    replyTo(message, serviceReply(peer, uid, session, request));
}
static int serviceMain(void) {
    if (geteuid() != 0 || !initializeIdentity(TAServiceID))
        return 77;
    authorizedPeers = [NSMutableSet new];
    workQueue = dispatch_queue_create("dev.itsarvind.tailassist.unlock.control",
                                      dispatch_queue_attr_make_with_autorelease_frequency(
                                          DISPATCH_QUEUE_SERIAL, DISPATCH_AUTORELEASE_FREQUENCY_WORK_ITEM));
    xpc_connection_t listener = xpc_connection_create_mach_service(TAService.UTF8String, workQueue,
                                                                   XPC_CONNECTION_MACH_SERVICE_LISTENER);
    if (!listener || !enforcePeer(listener, TAClientID))
        return 70;
    xpc_connection_set_event_handler(listener, ^(xpc_object_t peer) {
      if (xpc_get_type(peer) != XPC_TYPE_CONNECTION)
          return;
      xpc_connection_set_target_queue(peer, workQueue);
      xpc_connection_set_event_handler(peer, ^(xpc_object_t message) {
        if (xpc_get_type(message) == XPC_TYPE_ERROR) {
            [authorizedPeers removeObject:[NSValue valueWithPointer:(__bridge const void *)peer]];
            peerDisconnected(peer);
            return;
        }
        @autoreleasepool {
            handleRequest(peer, message);
        }
      });
      xpc_connection_resume(peer);
    });
    dispatch_source_t timer = dispatch_source_create(DISPATCH_SOURCE_TYPE_TIMER, 0, 0, workQueue);
    dispatch_source_set_timer(timer, dispatch_time(DISPATCH_TIME_NOW, NSEC_PER_SEC / 4), NSEC_PER_SEC / 4,
                              NSEC_PER_SEC / 20);
    dispatch_source_set_event_handler(timer, ^{
      if (leaseToken) checkLease(inputSystem.session(leaseUID));
    });
    dispatch_resume(timer);
    // launchd stops the daemon with SIGTERM (unregister, update, shutdown).
    // Release anything still pressed before going.
    signal(SIGTERM, SIG_IGN);
    dispatch_source_t term = dispatch_source_create(DISPATCH_SOURCE_TYPE_SIGNAL, SIGTERM, 0, workQueue);
    dispatch_source_set_event_handler(term, ^{
      revokeLease();
      exit(0);
    });
    dispatch_resume(term);
    xpc_connection_resume(listener);
    dispatch_main();
    return 0;
}
#else
static NSLock *outputLock;
static void writeJSON(NSDictionary *value) {
    NSData *data = jsonData(value);
    if (!data)
        return;
    [outputLock lock];
    fwrite(data.bytes, 1, data.length, stdout);
    fputc('\n', stdout);
    fflush(stdout);
    [outputLock unlock];
}
static SecCodeRef parentCode;
static SecRequirementRef parentRequirement;
static pid_t parentPID;
static BOOL verifyParent(void) {
    pid_t pid = getppid();
    if (pid <= 1)
        return NO;
    if (parentCode) {
        return pid == parentPID && SecCodeCheckValidity(parentCode, 0, parentRequirement) == errSecSuccess;
    }
    NSDictionary *attributes = @{(__bridge id)kSecGuestAttributePid : @(pid)};
    SecCodeRef code = NULL;
    if (SecCodeCopyGuestWithAttributes(NULL, (__bridge CFDictionaryRef)attributes, 0, &code) != errSecSuccess)
        return NO;
    NSDictionary *info = codeInfo(code);
    BOOL ok = sameIdentity(info, @"tailassist-desktop") || sameIdentity(info, @"tailassist-agent") ||
              sameIdentity(info, TAAppID);
    if (!ok || getppid() != pid) {
        CFRelease(code);
        return NO;
    }
    NSString *text =
        [NSString stringWithFormat:
                      @"anchor apple generic and identifier \"%@\" and certificate leaf[subject.OU] = \"%@\"",
                      info[(__bridge id)kSecCodeInfoIdentifier], ownTeam];
    if (SecRequirementCreateWithString((__bridge CFStringRef)text, 0, &parentRequirement) != errSecSuccess) {
        CFRelease(code);
        return NO;
    }
    parentCode = code;
    parentPID = pid;
    return YES;
}
static NSString *registrationName(SMAppServiceStatus status) {
    switch (status) {
    case SMAppServiceStatusEnabled:
        return @"enabled";
    case SMAppServiceStatusRequiresApproval:
        return @"requires_approval";
    case SMAppServiceStatusNotFound:
        return @"not_found";
    default:
        return @"not_registered";
    }
}
static NSDictionary *localStatus(void) {
    NSString *session = consoleSession(geteuid());
    SMAppService *service =
        [SMAppService daemonServiceWithPlistName:[TAService stringByAppendingString:@".plist"]];
    return @{
        @"bundle_path" : NSBundle.mainBundle.bundlePath ?: @"",
        @"bundle_identifier" : NSBundle.mainBundle.bundleIdentifier ?: @"",
        @"supported" : @YES,
        @"signed" : @(signedIdentity),
        @"registration" : registrationName(service.status),
        @"connected" : @NO,
        @"lease_mode" : @"none",
        @"input_ready" : @NO,
        @"capture_ready" : @NO,
        @"console_session" : session,
        @"locked" : sessionLockedFlag(session),
        @"lock_state_known" : @(ownedSession(session)),
        @"hint" : signedIdentity ? @"Turn on Remote unlock, then allow TailConnect in System Settings > "
                                   @"General > Login Items & Extensions."
                                 : @"Remote unlock requires a Developer ID signed, notarized TailConnect.app "
                                   @"with matching signed helper identities."
    };
}
static NSDictionary *parseClientLine(const char *line) {
    size_t length = strlen(line);
    if (!length || length > 64 * 1024 || line[length - 1] != '\n') return nil;
    id parsed = [NSJSONSerialization JSONObjectWithData:[NSData dataWithBytes:line length:length]
                                               options:0 error:NULL];
    return [parsed isKindOfClass:NSDictionary.class] ? parsed : nil;
}
static int clientMain(void) {
    outputLock = [NSLock new];
    initializeIdentity(TAClientID);
    if (signedIdentity && !verifyParent())
        return 77;
    dispatch_queue_t queue =
        dispatch_queue_create("dev.itsarvind.tailassist.unlock.client",
                              dispatch_queue_attr_make_with_autorelease_frequency(
                                  DISPATCH_QUEUE_SERIAL, DISPATCH_AUTORELEASE_FREQUENCY_WORK_ITEM));
    xpc_connection_t connection = NULL;
    NSMutableDictionary *authentication = nil;
    char line[65538];
    while (fgets(line, sizeof(line), stdin)) {
        @autoreleasepool {
            NSDictionary *request = parseClientLine(line);
            if (!request) break;
            id ident = request[@"id"] ?: @0;
            NSString *op = request[@"operation"];
            NSMutableDictionary *out = [@{@"id" : ident, @"ok" : @YES} mutableCopy];
            if (!signedIdentity) {
                out[@"status"] = localStatus();
                if (![op isEqual:@"status"]) {
                    out[@"ok"] = @NO;
                    out[@"error"] = @"a valid Developer ID signed application is required";
                }
                writeJSON(out);
                continue;
            }
            if (!verifyParent())
                break;
            SMAppService *service =
                [SMAppService daemonServiceWithPlistName:[TAService stringByAppendingString:@".plist"]];
            if ([op isEqual:@"register"] || [op isEqual:@"unregister"] || [op isEqual:@"open_settings"]) {
                NSError *error = nil;
                BOOL ok = YES;
                if ([op isEqual:@"register"])
                    ok = [service registerAndReturnError:&error];
                else if ([op isEqual:@"unregister"])
                    ok = [service unregisterAndReturnError:&error];
                else
                    [SMAppService openSystemSettingsLoginItems];
                out[@"ok"] = @(ok);
                if (error)
                    out[@"error"] = error.localizedDescription;
                out[@"status"] = localStatus();
                writeJSON(out);
                continue;
            }
            if (service.status != SMAppServiceStatusEnabled) {
                out[@"status"] = localStatus();
                if (![op isEqual:@"status"]) {
                    out[@"ok"] = @NO;
                    out[@"error"] = @"helper registration and host approval are required";
                }
                writeJSON(out);
                continue;
            }
            if (!connection) {
                connection = xpc_connection_create_mach_service(TAService.UTF8String, queue,
                                                                XPC_CONNECTION_MACH_SERVICE_PRIVILEGED);
                if (!enforcePeer(connection, TAServiceID)) {
                    xpc_connection_cancel(connection);
                    connection = NULL;
                    break;
                }
                xpc_connection_t activeConnection = connection;
                NSMutableDictionary *connectionAuthentication = [NSMutableDictionary new];
                authentication = connectionAuthentication;
                xpc_connection_set_event_handler(connection, ^(xpc_object_t message) {
                  if (xpc_get_type(message) != XPC_TYPE_DICTIONARY)
                      return;
                  if (![connectionAuthentication[@"verified"] boolValue] &&
                      !verifyMessage(message, TAServiceID)) {
                      xpc_connection_cancel(activeConnection);
                      return;
                  }
                  connectionAuthentication[@"verified"] = @YES;
                });
                xpc_connection_resume(connection);
            }
            xpc_object_t message = encodeMessage(request);
            dispatch_semaphore_t done = dispatch_semaphore_create(0);
            __block NSDictionary *result = nil;
            NSMutableDictionary *replyAuthentication = authentication;
            xpc_connection_send_message_with_reply(connection, message, queue, ^(xpc_object_t reply) {
              if (xpc_get_type(reply) == XPC_TYPE_DICTIONARY &&
                  ([replyAuthentication[@"verified"] boolValue] || verifyMessage(reply, TAServiceID))) {
                  replyAuthentication[@"verified"] = @YES;
                  result = decodeMessage(reply);
              }
              dispatch_semaphore_signal(done);
            });
            long waitResult = dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 3 * NSEC_PER_SEC));
            if (waitResult != 0 || !result) {
                out[@"ok"] = @NO;
                out[@"error"] = waitResult != 0 ? @"authenticated helper response timed out" :
                    @"helper reply failed identity verification or decoding";
                out[@"status"] = localStatus();
                writeJSON(out);
                xpc_connection_cancel(connection);
                connection = NULL;
            } else {
                NSMutableDictionary *merged = [result mutableCopy];
                if ([op isEqual:@"status"] && [result[@"status"] isKindOfClass:NSDictionary.class]) {
                    NSMutableDictionary *status = [result[@"status"] mutableCopy];
                    status[@"registration"] = registrationName(service.status);
                    merged[@"status"] = status;
                }
                writeJSON(merged);
            }
        }
    }
    if (connection)
        xpc_connection_cancel(connection);
    return 0;
}
#endif

#if TAILASSIST_UNLOCK_SERVICE
static NSDictionary *withField(NSDictionary *original, NSString *field, id value) {
    NSMutableDictionary *changed = [original mutableCopy];
    changed[field] = value;
    return changed;
}
static BOOL testInputShapes(void) {
    NSString *target = @"cg-17-2";
    NSDictionary *move = @{@"kind":@"mouse_move", @"x":@0, @"y":@1};
    NSDictionary *button = @{@"kind":@"mouse_button", @"x":@1, @"y":@0, @"button":@"left",
                             @"pressed":@YES, @"clicks":@1};
    NSDictionary *wheel = @{@"kind":@"mouse_wheel", @"x":@0, @"y":@1, @"delta_x":@-10000, @"delta_y":@10000};
    NSDictionary *down = @{@"kind":@"key_down", @"keycode":@0, @"flags":@0};
    NSDictionary *up = @{@"kind":@"key_up", @"keycode":@127, @"flags":@0xBF0000};
    NSDictionary *release = @{@"kind":@"release_all"};
    if (!requestValid(@{@"operation":@"acquire", @"mode":@"pointer"}) ||
        !requestValid(@{@"operation":@"acquire", @"mode":@"full"}) ||
        requestValid(@{@"operation":@"renew", @"mode":@"full"}) ||
        requestValid(@{@"operation":@"acquire", @"ttl_ms":@YES}) ||
        requestValid(@{@"operation":@"status", @"id":@NO})) return NO;
    for (id value in @[@"", @"FULL", @"other", @1, @YES, NSNull.null, @[]])
        if (requestValid(@{@"operation":@"acquire", @"mode":value})) return NO;

    for (NSDictionary *event in @[move, button, wheel, down, up, release]) {
        NSString *display = event[@"x"] ? target : nil;
        if (!validInput(event, display, YES) || validInput(event, display ? nil : target, YES) ||
            validInput(event, display, NO) != (event == move || event == release) ||
            validInput(withField(event, @"extra", @0), display, YES)) return NO;
        for (NSString *field in event) {
            NSDictionary *missing = withField(event, field, nil);
            if (validInput(missing, display, YES) ||
                validInput(withField(missing, @"extra", @0), display, YES) ||
                validInput(withField(event, field, NSNull.null), display, YES)) return NO;
        }
        if (display) {
            for (id invalid in @[@1, @"cg-", @"cg-0-0", @"cg-17-x", @"cg-1-1-1", @"cg-1-4294967296", @"primary"])
                if (validInput(event, invalid, YES)) return NO;
            for (NSString *axis in @[@"x", @"y"])
                for (id value in @[@NO, @YES, @"0", @-0.1, @1.1, @(NAN), @(INFINITY)])
                    if (validInput(withField(event, axis, value), target, YES)) return NO;
        }
    }
    for (NSDictionary *key in @[down, up]) {
        for (id value in @[@YES, @"1", @-1, @128, @1.5, @(NAN)])
            if (validInput(withField(key, @"keycode", value), nil, YES)) return NO;
        for (id value in @[@NO, @"0", @-1, @1, @0x400000, @0x1000000, @0.5, @(INFINITY), @(1ULL << 32)])
            if (validInput(withField(key, @"flags", value), nil, YES)) return NO;
    }
    for (id value in @[@"LEFT", @"back", @1, @[]])
        if (validInput(withField(button, @"button", value), target, YES)) return NO;
    for (id value in @[@0, @1, @"true"])
        if (validInput(withField(button, @"pressed", value), target, YES)) return NO;
    for (id value in @[@0, @4, @YES, @1.5, @"1"])
        if (validInput(withField(button, @"clicks", value), target, YES)) return NO;
    for (NSString *axis in @[@"delta_x", @"delta_y"])
        for (id value in @[@YES, @"0", @-10000.1, @10000.1, @(NAN), @(INFINITY)])
            if (validInput(withField(wheel, axis, value), target, YES)) return NO;
    return !validInput(@{@"kind":@"type_text"}, nil, YES);
}
#endif

#if TAILASSIST_RUNTIME_TEST && TAILASSIST_UNLOCK_SERVICE
static int testMoves;
static CGError testMove(CGDirectDisplayID display, CGPoint local) {
    ++testMoves;
    return display == 17 && CGPointEqualToPoint(local, CGPointMake(640, 180))
            ? kCGErrorSuccess : kCGErrorFailure;
}
static NSString *testSession;
static double testTime = 30;
static double testNow(void) { return testTime; }
static BOOL testPermission, changeDisplay, expireOnDispatch, badPost;
static int displayReads, wakes, posts, keyUps, buttonUps;
static CGEventType lastType;
static CGPoint lastLocation;
static int64_t lastClicks;
static NSString *testConsole(uid_t uid) {
    if (expireOnDispatch) testTime = leaseExpiry;
    return uid == 501 ? testSession : @"other_user";
}
static BOOL testReady(void) { return testPermission; }
static BOOL testDisplay(CGDirectDisplayID did, NSString *identity, CGRect *bounds) {
    ++displayReads;
    *bounds = CGRectMake(changeDisplay && displayReads > 1 ? 0 : -1280, 50, 1280, 720);
    return did == 17 && [identity isEqual:@"cg-17-2"];
}
static void testActivity(void) {
    if (displayReads) badPost = YES;
    ++wakes;
}
static void testPost(CGEventTapLocation tap, CGEventRef event) {
    ++posts;
    lastType = CGEventGetType(event);
    lastLocation = CGEventGetLocation(event);
    lastClicks = CGEventGetIntegerValueField(event, kCGMouseEventClickState);
    if (tap != kCGHIDEventTap) badPost = YES;
    if (lastType == kCGEventKeyUp) ++keyUps;
    if (lastType == kCGEventLeftMouseUp || lastType == kCGEventRightMouseUp || lastType == kCGEventOtherMouseUp)
        ++buttonUps;
}
static NSDictionary *testInput(id peer, NSDictionary *event) {
    NSMutableDictionary *request = [@{@"operation":@"input", @"token":leaseToken ?: @"", @"event":event} mutableCopy];
    if (event[@"x"]) request[@"display_id"] = @"cg-17-2";
    displayReads = 0;
    return serviceReply(peer, 501, @"locked", request);
}
static int testLeaseDispatch(void) {
    inputSystem = (InputSystem){testConsole, testReady, testDisplay, testMove, testPost, testActivity, testNow};
    testSession = @"locked";
    testPermission = YES;
    NSObject *peer = [NSObject new], *other = [NSObject new];
    NSDictionary *acquire = @{@"operation":@"acquire", @"mode":@"full", @"ttl_ms":@15000};
    NSDictionary *move = @{@"kind":@"mouse_move", @"x":@0.5, @"y":@0.25};
    NSDictionary *button = @{@"kind":@"mouse_button", @"x":@0.5, @"y":@0.25, @"button":@"left",
                             @"pressed":@YES, @"clicks":@3};
    NSDictionary *wheel = @{@"kind":@"mouse_wheel", @"x":@0.5, @"y":@0.25, @"delta_x":@1, @"delta_y":@-2};
    NSDictionary *down = @{@"kind":@"key_down", @"keycode":@36, @"flags":@0};
    NSDictionary *up = withField(down, @"kind", @"key_up");
    NSDictionary *release = @{@"kind":@"release_all"};
    NSString *refused = @"locked-session control unavailable";
    NSDictionary *reply = serviceReply(peer, 501, @"desktop", @{@"operation":@"acquire"});
    int moves = testMoves;
    if (![reply[@"mode"] isEqual:@"pointer"] || ![serviceStatus(@"unknown")[@"lease_mode"] isEqual:@"pointer"] ||
        ![testInput(peer, move)[@"ok"] boolValue] || testMoves != moves + 1 ||
        ![testInput(peer, release)[@"ok"] boolValue]) return 23;
    for (NSDictionary *event in @[button, wheel, down, up])
        if (![testInput(peer, event)[@"error"] isEqual:@"malformed helper request"]) return 24;
    if (wakes || posts || [serviceReply(peer, 501, @"locked", acquire)[@"ok"] boolValue] ||
        ![leaseMode isEqual:@"pointer"]) return 25;
    revokeLease();
    // With no lease a key event is refused as a lease error, not as malformed.
    reply = testInput(peer, down);
    if ([reply[@"ok"] boolValue] || [reply[@"error"] isEqual:@"malformed helper request"] || posts) return 48;

    reply = serviceReply(peer, 501, @"locked", acquire);
    if (![reply[@"mode"] isEqual:@"full"] || wakes != 1 ||
        ![serviceStatus(@"unknown")[@"lease_mode"] isEqual:@"full"]) return 26;
    NSDictionary *renew = @{@"operation":@"renew", @"token":leaseToken};
    if ([serviceReply(peer, 501, @"locked", withField(renew, @"mode", @"pointer"))[@"ok"] boolValue] ||
        ![serviceReply(peer, 501, @"locked", renew)[@"mode"] isEqual:@"full"]) return 27;
    testTime += 0.5;
    if (![testInput(peer, move)[@"ok"] boolValue] || wakes != 1 || lastType != kCGEventMouseMoved ||
        !CGPointEqualToPoint(lastLocation, CGPointMake(-640, 230)) || testMoves != moves + 1) return 28;
    testTime += 0.5;
    if (![testInput(peer, wheel)[@"ok"] boolValue] || wakes != 2 || lastType != kCGEventScrollWheel ||
        !CGPointEqualToPoint(lastLocation, CGPointMake(-640, 230))) return 29;

    CGEventType drags[] = {kCGEventLeftMouseDragged, kCGEventRightMouseDragged, kCGEventOtherMouseDragged};
    int i = 0;
    for (NSString *name in @[@"left", @"right", @"middle"]) {
        NSDictionary *press = withField(button, @"button", name);
        if (![testInput(peer, press)[@"ok"] boolValue] || lastClicks != 3 ||
            ![testInput(peer, move)[@"ok"] boolValue] || lastType != drags[i++] ||
            ![testInput(peer, withField(press, @"pressed", @NO))[@"ok"] boolValue]) return 30;
    }
    if (![testInput(peer, down)[@"ok"] boolValue] || lastType != kCGEventKeyDown ||
        ![testInput(peer, up)[@"ok"] boolValue] || lastType != kCGEventKeyUp ||
        ![testInput(peer, withField(down, @"keycode", @56))[@"ok"] boolValue] || lastType != kCGEventFlagsChanged ||
        ![testInput(peer, withField(up, @"keycode", @56))[@"ok"] boolValue] || lastType != kCGEventFlagsChanged)
        return 31;

    // A refused release still ends the press, exactly once.
    int ups = buttonUps, keys0 = keyUps;
    if (![testInput(peer, button)[@"ok"] boolValue] || ![testInput(peer, down)[@"ok"] boolValue]) return 44;
    changeDisplay = YES;
    if (![testInput(peer, withField(button, @"pressed", @NO))[@"error"] isEqual:refused] ||
        buttonUps != ups + 1) return 45;
    changeDisplay = NO;
    testPermission = NO;
    if (![testInput(peer, up)[@"error"] isEqual:refused] || keyUps != keys0 + 1) return 46;
    testPermission = YES;
    int settled = posts;
    if (![testInput(peer, release)[@"ok"] boolValue] || posts != settled) return 47;
    // A release with no press behind it is accepted and posts nothing.
    if (![testInput(peer, up)[@"ok"] boolValue] ||
        ![testInput(peer, withField(button, @"pressed", @NO))[@"ok"] boolValue] || posts != settled) return 49;

    int before = posts;
    changeDisplay = YES;
    if (![testInput(peer, button)[@"error"] isEqual:refused]) return 32;
    changeDisplay = NO;
    testPermission = NO;
    if (![testInput(peer, down)[@"error"] isEqual:refused]) return 33;
    testPermission = YES;
    if ([testInput(other, down)[@"ok"] boolValue]) return 34;
    for (NSString *state in @[@"desktop", @"login_window", @"unknown", @"other_user", @"no_console_user"]) {
        displayReads = 0;
        if (!leaseToken) serviceReply(peer, 501, @"locked", acquire);
        testSession = state;
        if (![testInput(peer, down)[@"error"] isEqual:refused] || posts != before) return 35;
    }

    // Every path must post exactly the two outstanding releases. Simulate
    // transitions between the first console check and the final dispatch.
    testSession = @"locked";
    for (NSString *cause in @[@"release", @"revoke", @"expiry", @"disconnect", @"desktop", @"other_user",
                              @"login_window", @"unknown", @"late_unlock", @"late_expiry"]) {
        displayReads = 0;
        if (!leaseToken) serviceReply(peer, 501, @"locked", acquire);
        if (![testInput(peer, down)[@"ok"] boolValue] || ![testInput(peer, button)[@"ok"] boolValue]) return 36;
        peerDisconnected(other);
        before = posts;
        int keys = keyUps, buttons = buttonUps;
        if ([cause isEqual:@"release"]) {
            if (![testInput(peer, release)[@"ok"] boolValue]) return 37;
        } else if ([cause isEqual:@"revoke"]) {
            if (![serviceReply(peer, 501, @"locked", @{@"operation":@"revoke", @"token":leaseToken})[@"ok"] boolValue])
                return 38;
        } else if ([cause isEqual:@"expiry"]) {
            testTime = leaseExpiry;
            checkLease(@"locked");
        } else if ([cause isEqual:@"disconnect"]) {
            peerDisconnected(peer);
        } else if ([cause hasPrefix:@"late_"]) {
            expireOnDispatch = [cause isEqual:@"late_expiry"];
            testSession = expireOnDispatch ? @"locked" : @"desktop";
            if (![testInput(peer, button)[@"error"] isEqual:refused]) return 39;
            expireOnDispatch = NO;
            testSession = @"locked";
        } else {
            checkLease(cause);
        }
        if (posts != before + 2 || keyUps != keys + 1 || buttonUps != buttons + 1) return 40;
        BOOL keep = [cause isEqual:@"release"] || [cause isEqual:@"desktop"] || [cause isEqual:@"late_unlock"];
        if ((leaseToken != nil) != keep) return 41;
        revokeLease();
        if (posts != before + 2) return 42;
    }
    return badPost || ![serviceStatus(@"unknown")[@"lease_mode"] isEqual:@"none"] ? 43 : 0;
}
#endif

static int selfTest(void) {
    // Pure policy tests. Do not register a service, connect to launchd, capture,
    // post input, or access user content. Ad-hoc/native test binaries fail closed.
    if (![appRoot(@"/Applications/TailConnect.app/Contents/MacOS/helper")
            isEqual:@"/Applications/TailConnect.app"])
        return 1;
    if (appRoot(@"/tmp/helper") != nil)
        return 2;
    NSData *lockFlags = jsonData(@[sessionLockedFlag(@"desktop"), sessionLockedFlag(@"locked"),
                                   sessionLockedFlag(@"unknown")]);
    if (![lockFlags isEqualToData:[@"[false,true,true]" dataUsingEncoding:NSUTF8StringEncoding]])
        return 17;
    ConsoleLockState unlocked = consoleStateFromValues(@NO, nil);
    ConsoleLockState locked = consoleStateFromValues(@YES, @YES);
    if (consoleStateFromValues(@YES, @NO).known || consoleStateFromValues(@NO, @YES).known ||
        consoleStateFromValues(@YES, @1).known) return 16;
    ConsoleLockState fallback = consoleStateFromValues(nil, @NO);
    ConsoleLockState unknown = consoleStateFromValues(nil, nil);
    if (!unlocked.known || unlocked.locked || !locked.known || !locked.locked ||
        !fallback.known || fallback.locked || unknown.known || !unknown.locked)
        return 11;
    for (id malformed in @[@"false", @"true", @0, @1, @[], @{}, NSNull.null]) {
        ConsoleLockState state = consoleStateFromValues(malformed, nil);
        if (state.known || !state.locked) return 12;
    }
    if (![classifyConsole(@"console-user", 501, 501, locked) isEqual:@"locked"] ||
        ![classifyConsole(@"console-user", 501, 501, unlocked) isEqual:@"desktop"] ||
        ![classifyConsole(@"loginwindow", 501, 501, locked) isEqual:@"login_window"] ||
        ![classifyConsole(nil, 501, 501, locked) isEqual:@"no_console_user"] ||
        ownedSession(classifyConsole(@"console-user", 501, 502, locked)) ||
        ownedSession(classifyConsole(@"console-user", 501, 501, unknown)) ||
        ownedSession(classifyConsole(@"root", 0, 0, locked)))
        return 13;
    signedIdentity = NO;
    if (sameIdentity(@{}, TAClientID))
        return 3;
    xpc_object_t forged = encodeMessage(@{@"operation" : @"acquire"});
    if (verifyMessage(forged, TAClientID))
        return 4;
#if !TAILASSIST_UNLOCK_SERVICE
    for (NSDictionary *request in @[
        @{@"id":@1, @"operation":@"acquire", @"ttl_ms":@15000, @"mode":@"full"},
        @{@"id":@2, @"operation":@"input", @"token":@"test",
          @"event":@{@"kind":@"key_down", @"keycode":@0, @"flags":@0}},
        @{@"id":@3, @"operation":@"input", @"token":@"test", @"display_id":@"cg-4294967295-4294967295",
          @"event":@{@"kind":@"mouse_button", @"x":@0.25, @"y":@1, @"button":@"middle", @"pressed":@YES, @"clicks":@3}}
    ]) {
        NSString *line = [[[NSString alloc] initWithData:jsonData(request) encoding:NSUTF8StringEncoding]
                          stringByAppendingString:@"\n"];
        NSDictionary *parsed = parseClientLine(line.UTF8String);
        if (!parsed || ![decodeMessage(encodeMessage(parsed)) isEqual:request]) return 21;
    }
#else
    // Exercise geometry and message validation without posting any input.
    CGPoint target;
    if (!pointerTarget(CGRectMake(-1280, 50, 1280, 720), 1, 1, &target) ||
        target.x != 1279 || target.y != 719 ||
        !pointerTarget(CGRectMake(1440, -400, 1280, 720), 0, 0, &target) ||
        !CGPointEqualToPoint(target, CGPointZero) ||
        pointerTarget(CGRectMake(0, 0, NAN, 720), 0, 0, &target) ||
        pointerTarget(CGRectMake(-1280, 50, 1280, 720), 0, 1.01, &target) ||
        pointerTarget(CGRectZero, 0, 0, &target) ||
        pointerTarget(CGRectInfinite, 0, 0, &target) ||
        pointerTarget(CGRectMake(0, 0, 1200, 900), NAN, 0, &target)) return 18;
    NSDictionary *motion = @{@"kind":@"mouse_move", @"x":@0.4, @"y":@0.5};
    if (!requestValid(@{@"operation":@"input", @"event":motion, @"display_id":@"cg-1-0"}) ||
        requestValid(@{@"operation":@"input", @"event":motion}) ||
        requestValid(@{@"operation":@"input", @"event":motion, @"display_id":@1}) ||
        requestValid(@{@"operation":@"input", @"event":motion, @"display_id":@"primary"})) return 19;
#if TAILASSIST_RUNTIME_TEST
    // Exercise the exact call shape and rejection path with no real input.
    if (!pointerTarget(CGRectMake(-1280, 50, 1280, 720), 0.5, 0.25, &target) ||
        movePointer(17, target, testMove) || testMoves != 1 ||
        !movePointer(18, target, testMove) || testMoves != 2) return 20;
#endif
    if (!validPointer(@{@"kind": @"mouse_move", @"x": @0.25, @"y": @0.5}) ||
        validPointer(@{@"kind": @"mouse_move", @"x": @YES, @"y": @0.5}) ||
        validPointer(@{@"kind": @"mouse_move", @"x": @2, @"y": @0.5}) ||
        validPointer(@{@"kind": @"mouse_move", @"x": @0, @"y": @0, @"text": @"value"})) return 10;
    int owner = 1, other = 2;
    NSString *token = @"01234567890123456789012345678901234567890123";
    if (!leaseAuthorized(&owner, &owner, token, token, 15, 0))
        return 5;
    if (leaseAuthorized(&other, &owner, token, token, 15, 0) ||
        leaseAuthorized(NULL, &owner, token, token, 15, 0) ||
        leaseAuthorized(&owner, &owner, @"wrong", token, 15, 0) ||
        leaseAuthorized(&owner, &owner, token, token, 15, 15))
        return 6;
    leaseToken = token;
    leaseExpiry = monotonicNow() - 1;
    if (validLease(NULL, @{@"token" : token}) || leaseToken != nil || leaseOwner != nil)
        return 7;
    if (requestValid(@{@"operation" : @"input", @"event" : @{@"kind" : @"key_down", @"keycode" : @[]}}))
        return 8;
    for (NSString *kind in @[@"key_down", @"key_up", @"type_text", @"mouse_button", @"mouse_wheel"]) {
        if (requestValid(@{@"operation": @"input", @"event": @{@"kind": kind, @"x": @0, @"y": @0}}))
            return 9;
    }
    if (!requestValid(@{@"operation": @"input", @"event": @{@"kind": @"release_all"}})) return 15;
    NSData *statusJSON = jsonData(serviceStatus(@"no_console_user"));
    NSString *statusText = statusJSON ? [[NSString alloc] initWithData:statusJSON encoding:NSUTF8StringEncoding] : @"";
    if (![statusText containsString:@"\"lease_active\":false"] ||
        ![statusText containsString:@"\"locked\":true"] ||
        [statusText containsString:@"\"primary\":0"] ||
        [statusText containsString:@"\"primary\":1"])
        return 14;
    if (!testInputShapes()) return 22;
#if TAILASSIST_RUNTIME_TEST
    int result = testLeaseDispatch();
    if (result) return result;
#endif
#endif
    puts("unlock policy self-test passed: unsigned identity and forged XPC rejected; lease expiry fails "
         "closed");
    return 0;
}
int main(int argc, const char *argv[]) {
    @autoreleasepool {
        if (argc == 2 && strcmp(argv[1], "--self-test") == 0)
            return selfTest();
#if TAILASSIST_UNLOCK_SERVICE
        return serviceMain();
#else
        if (argc != 2 || strcmp(argv[1], "--bridge") != 0)
            return 64;
        return clientMain();
#endif
    }
}
