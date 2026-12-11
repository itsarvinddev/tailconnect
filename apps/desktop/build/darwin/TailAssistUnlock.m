// Optional macOS lock-screen input helper. Compiled as two executables:
// TAILASSIST_UNLOCK_SERVICE=1 creates the SMAppService launch daemon; otherwise
// this is the signed, parent-validated JSON-to-XPC bridge. ScreenCaptureKit
// stays in the GUI application; launch daemons cannot access the WindowServer.
#import <ApplicationServices/ApplicationServices.h>
#import <CoreGraphics/CoreGraphics.h>
#import <Foundation/Foundation.h>
#import <IOKit/IOKitLib.h>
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
// Match the normal AppKit bridge's primary-first, CG display-id ordering.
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
        if (CGDisplayIsActive(ids[i]) || ids[i] == main)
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
            @"id" : [NSString stringWithFormat:@"display-%lu", (unsigned long)index],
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
static __attribute__((unused)) CGRect desktopBounds(void) {
    CGRect bounds = CGRectNull;
    for (NSNumber *n in displayIDs())
        bounds = CGRectUnion(bounds, CGDisplayBounds(n.unsignedIntValue));
    return CGRectIsNull(bounds) ? CGDisplayBounds(CGMainDisplayID()) : bounds;
}
typedef struct {
    BOOL known;
    BOOL locked;
} ConsoleLockState;
// IOConsoleLocked is kernel-published observational metadata, not a guaranteed
// property on every OS release. Accept only real CFBooleans and retain an
// explicit unknown state instead of treating absent Session0 data as unlocked.
static ConsoleLockState consoleStateFromValues(id registryValue, id sessionValue) {
    for (id value in @[registryValue ?: NSNull.null, sessionValue ?: NSNull.null]) {
        if (CFGetTypeID((__bridge CFTypeRef)value) == CFBooleanGetTypeID())
            return (ConsoleLockState){YES, [value boolValue]};
    }
    return (ConsoleLockState){NO, YES};
}
static ConsoleLockState consoleLockState(void) {
    io_registry_entry_t root = IORegistryGetRootEntry(kIOMainPortDefault);
    CFTypeRef value = NULL;
    if (root) {
        value = IORegistryEntryCreateCFProperty(root, CFSTR("IOConsoleLocked"), kCFAllocatorDefault, 0);
        IOObjectRelease(root);
    }
    ConsoleLockState state = consoleStateFromValues((__bridge id)value, nil);
    if (value) CFRelease(value);
    if (state.known) return state;
    // This fallback is meaningful only when Quartz actually supplies a boolean
    // for the caller's GUI session. A NULL daemon session stays unknown.
    NSDictionary *session = CFBridgingRelease(CGSessionCopyCurrentDictionary());
    return consoleStateFromValues(nil, session[@"CGSSessionScreenIsLocked"]);
}
static BOOL consoleOwnerAuthorized(NSString *name, uid_t consoleUID, uid_t peerUID) {
    return name.length && ![name isEqual:@"loginwindow"] && consoleUID > 0 && peerUID == consoleUID;
}
static __attribute__((unused)) BOOL consoleClient(xpc_connection_t peer) {
    uid_t uid = 0;
    gid_t gid = 0;
    NSString *name = CFBridgingRelease(SCDynamicStoreCopyConsoleUser(NULL, &uid, &gid));
    return peer && consoleOwnerAuthorized(name, uid, xpc_connection_get_euid(peer));
}

#if TAILASSIST_UNLOCK_SERVICE
static xpc_connection_t leaseOwner;
static NSString *leaseToken;
static double leaseExpiry;
static NSMutableSet<NSNumber *> *keys, *buttons;
static NSMutableSet<NSValue *> *authorizedPeers;
static CGPoint pointerPoint;
static CGEventFlags modifierFlags;
static CGEventFlags keyClassificationFlags(CGKeyCode code) {
    switch (code) {
    case 0x7B: case 0x7C: case 0x7D: case 0x7E: // Left, Right, Down, Up arrows (Spaces / Mission Control)
        return kCGEventFlagMaskNumericPad | kCGEventFlagMaskSecondaryFn;
    case 0x7A: case 0x78: case 0x63: case 0x76: case 0x60: case 0x61: // F1-F6
    case 0x62: case 0x64: case 0x65: case 0x6D: case 0x67: case 0x6F: // F7-F12
    case 0x69: case 0x6B: case 0x71: case 0x6A: case 0x40: case 0x4F: case 0x50: case 0x5A: // F13-F20
    case 0x72: case 0x73: case 0x74: case 0x75: case 0x77: case 0x79: // Help, Home, PgUp, FwdDel, End, PgDn
        return kCGEventFlagMaskSecondaryFn;
    case 0x41: case 0x43: case 0x45: case 0x47: case 0x4B: case 0x4C: case 0x4E: case 0x51:
    case 0x52: case 0x53: case 0x54: case 0x55: case 0x56: case 0x57: case 0x58: case 0x59:
    case 0x5B: case 0x5C: // Numeric keypad
        return kCGEventFlagMaskNumericPad;
    default:
        return 0;
    }
}
static CGEventRef keyboardEvent(CGKeyCode code, bool pressed, CGEventFlags flags) {
    CGEventRef event = CGEventCreateKeyboardEvent(NULL, code, pressed);
    if (!event) return NULL;
    switch (code) {
    case 0x37: case 0x36: case 0x38: case 0x3c:
    case 0x3b: case 0x3e: case 0x3a: case 0x3d:
    case 0x39: case 0x3f:
        CGEventSetType(event, kCGEventFlagsChanged);
        break;
    default: break;
    }
    CGEventSetFlags(event, flags | keyClassificationFlags(code));
    return event;
}
static void releaseAll(void) {
    for (NSNumber *key in keys) {
        CGEventRef ev = keyboardEvent(key.unsignedShortValue, false, 0);
        if (ev) {
            CGEventPost(kCGHIDEventTap, ev);
            CFRelease(ev);
        }
    }
    for (NSNumber *button in buttons) {
        int b = button.intValue;
        CGEventType type =
            b == 0 ? kCGEventLeftMouseUp : (b == 1 ? kCGEventRightMouseUp : kCGEventOtherMouseUp);
        CGEventRef ev = CGEventCreateMouseEvent(NULL, type, pointerPoint, (CGMouseButton)b);
        if (ev) {
            CGEventSetFlags(ev, 0);
            CGEventPost(kCGHIDEventTap, ev);
            CFRelease(ev);
        }
    }
    [keys removeAllObjects];
    [buttons removeAllObjects];
    modifierFlags = 0;
}
static void revokeLease(void) {
    releaseAll();
    leaseToken = nil;
    leaseOwner = nil;
    leaseExpiry = 0;
}
static BOOL leaseAuthorized(const void *peer, const void *owner, id supplied, NSString *expected,
                            double expiry, double now) {
    return peer && owner && peer == owner && [supplied isKindOfClass:NSString.class] && expected &&
           [expected isEqual:supplied] && now < expiry;
}
static BOOL validLease(xpc_connection_t peer, NSDictionary *request) {
    double now = monotonicNow();
    if (leaseToken && now >= leaseExpiry)
        revokeLease();
    return leaseAuthorized((__bridge const void *)peer, (__bridge const void *)leaseOwner, request[@"token"],
                           leaseToken, leaseExpiry, now);
}
static NSDictionary *serviceStatus(void) {
    ConsoleLockState lockState = consoleLockState();
    BOOL input = AXIsProcessTrusted();
    NSString *hint = @"";
    if (!lockState.known)
        hint = @"Console lock state is unavailable; privileged control is disabled.";
    else if (!input)
        hint = @"Grant Accessibility to the signed TailAssist unlock helper in System Settings.";
    return @{
        @"supported" : @YES,
        @"signed" : @(signedIdentity),
        @"connected" : @YES,
        @"registration" : @"enabled",
        @"locked" : @(lockState.locked),
        @"lock_state_known" : @(lockState.known),
        @"input_ready" : @(input),
        @"capture_ready" : @NO,
        @"lease_active" : (leaseToken != nil) ? @YES : @NO,
        @"streaming" : @NO,
        @"hint" : hint,
        @"displays" : displayInfo()
    };
}
static CGEventFlags flagsFor(NSArray *modifiers) {
    CGEventFlags flags = 0;
    for (NSString *m in modifiers) {
        if (![m isKindOfClass:NSString.class])
            continue;
        NSString *s = m.lowercaseString;
        if ([s isEqual:@"shift"])
            flags |= kCGEventFlagMaskShift;
        if ([@[ @"ctrl", @"control" ] containsObject:s])
            flags |= kCGEventFlagMaskControl;
        if ([@[ @"alt", @"option" ] containsObject:s])
            flags |= kCGEventFlagMaskAlternate;
        if ([@[ @"meta", @"cmd", @"command", @"super" ] containsObject:s])
            flags |= kCGEventFlagMaskCommand;
    }
    for (NSNumber *n in keys) {
        switch (n.intValue) {
        case 56:
        case 60:
            flags |= kCGEventFlagMaskShift;
            break;
        case 59:
        case 62:
            flags |= kCGEventFlagMaskControl;
            break;
        case 58:
        case 61:
            flags |= kCGEventFlagMaskAlternate;
            break;
        case 55:
        case 54:
            flags |= kCGEventFlagMaskCommand;
            break;
        }
    }
    return flags;
}
static NSString *inject(NSDictionary *event) {
    if (!AXIsProcessTrusted())
        return @"Accessibility permission is required";
    NSString *kind = event[@"kind"];
    if ([kind isEqual:@"release_all"]) {
        releaseAll();
        return nil;
    }
    CGEventRef ev = NULL;
    CGEventFlags extraFlags = 0;
    if ([kind isEqual:@"key_down"] || [kind isEqual:@"key_up"]) {
        if (!event[@"keycode"])
            return @"missing macOS keycode";
        int key = [event[@"keycode"] intValue];
        if (key < 0 || key > 127)
            return @"invalid macOS keycode";
        BOOL down = [kind isEqual:@"key_down"];
        if (down)
            [keys addObject:@(key)];
        else
            [keys removeObject:@(key)];
        extraFlags = keyClassificationFlags((CGKeyCode)key);
        ev = keyboardEvent(key, down, 0);
    } else if ([kind isEqual:@"type_text"]) {
        NSString *text = event[@"text"];
        if (![text isKindOfClass:NSString.class] || text.length > 4096)
            return @"invalid text";
        UniChar chars[20];
        for (NSUInteger offset = 0; offset < text.length;) {
            NSUInteger count = MIN((NSUInteger)20, text.length - offset);
            [text getCharacters:chars range:NSMakeRange(offset, count)];
            CGEventRef down = CGEventCreateKeyboardEvent(NULL, 0, true),
                       up = CGEventCreateKeyboardEvent(NULL, 0, false);
            if (!down || !up) {
                if (down)
                    CFRelease(down);
                if (up)
                    CFRelease(up);
                return @"cannot allocate keyboard event";
            }
            CGEventKeyboardSetUnicodeString(down, count, chars);
            CGEventKeyboardSetUnicodeString(up, count, chars);
            CGEventPost(kCGHIDEventTap, down);
            CGEventPost(kCGHIDEventTap, up);
            CFRelease(down);
            CFRelease(up);
            offset += count;
        }
        return nil;
    } else if ([kind isEqual:@"mouse_wheel"]) {
        double dx = [event[@"delta_x"] doubleValue], dy = [event[@"delta_y"] doubleValue];
        if (!isfinite(dx) || !isfinite(dy))
            return @"invalid scroll delta";
        ev = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitPixel, 2, (int)MAX(-2000, MIN(2000, -dy)),
                                           (int)MAX(-2000, MIN(2000, dx)));
    } else if ([kind isEqual:@"mouse_move"] || [kind isEqual:@"mouse_button"]) {
        double x = [event[@"x"] doubleValue], y = [event[@"y"] doubleValue];
        if (!isfinite(x) || !isfinite(y) || x < 0 || x > 1 || y < 0 || y > 1)
            return @"invalid normalized point";
        if ([kind isEqual:@"mouse_move"] || x > 0 || y > 0) {
            CGRect bounds = desktopBounds();
            pointerPoint =
                CGPointMake(bounds.origin.x + x * bounds.size.width, bounds.origin.y + y * bounds.size.height);
        }
        int b = 0;
        NSString *button = event[@"button"];
        if ([button isEqual:@"right"])
            b = 1;
        else if ([button isEqual:@"middle"])
            b = 2;
        else if ([button isEqual:@"back"])
            b = 3;
        else if ([button isEqual:@"forward"])
            b = 4;
        CGEventType type = kCGEventMouseMoved;
        if ([kind isEqual:@"mouse_button"]) {
            BOOL down = [event[@"pressed"] boolValue];
            if (down)
                [buttons addObject:@(b)];
            else
                [buttons removeObject:@(b)];
            type = b == 0 ? (down ? kCGEventLeftMouseDown : kCGEventLeftMouseUp)
                          : (b == 1 ? (down ? kCGEventRightMouseDown : kCGEventRightMouseUp)
                                    : (down ? kCGEventOtherMouseDown : kCGEventOtherMouseUp));
        } else if (buttons.count) {
            b = buttons.anyObject.intValue;
            type = b == 0 ? kCGEventLeftMouseDragged
                          : (b == 1 ? kCGEventRightMouseDragged : kCGEventOtherMouseDragged);
        }
        ev = CGEventCreateMouseEvent(NULL, type, pointerPoint, (CGMouseButton)b);
    } else
        return @"unsupported input operation";
    if (!ev)
        return @"CoreGraphics could not create the input event";
    modifierFlags = flagsFor([event[@"modifiers"] isKindOfClass:NSArray.class] ? event[@"modifiers"] : @[]);
    CGEventSetFlags(ev, modifierFlags | extraFlags);
    CGEventPost(kCGHIDEventTap, ev);
    CFRelease(ev);
    return nil;
}
// XPC's JSON envelope admits only Foundation JSON primitives. Validate their
// types before invoking selectors; malformed authenticated requests fail closed.
static BOOL fieldsHaveTypes(NSDictionary *value, NSArray *numbers, NSArray *strings) {
    if (![value isKindOfClass:NSDictionary.class] || value.count > 24)
        return NO;
    for (NSString *key in numbers)
        if (value[key] && ![value[key] isKindOfClass:NSNumber.class])
            return NO;
    for (NSString *key in strings)
        if (value[key] && ![value[key] isKindOfClass:NSString.class])
            return NO;
    return YES;
}
static BOOL requestValid(NSDictionary *request) {
    if (!fieldsHaveTypes(request, @[ @"id", @"ttl_ms", @"generation" ], @[ @"operation", @"token" ]) ||
        ![request[@"operation"] isKindOfClass:NSString.class])
        return NO;
    NSDictionary *event = request[@"event"];
    if (event) {
        if (!fieldsHaveTypes(event, @[ @"x", @"y", @"pressed", @"delta_x", @"delta_y", @"keycode" ],
                             @[ @"kind", @"button", @"text" ]) ||
            ![event[@"kind"] isKindOfClass:NSString.class])
            return NO;
        id modifiers = event[@"modifiers"];
        if (modifiers && modifiers != NSNull.null) {
            if (![modifiers isKindOfClass:NSArray.class] || [modifiers count] > 16)
                return NO;
            for (id item in modifiers)
                if (![item isKindOfClass:NSString.class] || [item length] > 16)
                    return NO;
        }
    }
    return YES;
}
static void handleRequest(xpc_connection_t peer, xpc_object_t message) {
    if (xpc_get_type(message) != XPC_TYPE_DICTIONARY)
        return;
    NSValue *peerKey = [NSValue valueWithPointer:(__bridge const void *)peer];
    if (!consoleClient(peer) ||
        (![authorizedPeers containsObject:peerKey] && !verifyMessage(message, TAClientID))) {
        xpc_connection_cancel(peer);
        return;
    }
    [authorizedPeers addObject:peerKey];
    NSDictionary *request = decodeMessage(message);
    if (!requestValid(request)) {
        replyTo(message, @{@"id" : @0, @"ok" : @NO, @"error" : @"malformed helper request"});
        return;
    }
    id ident = request[@"id"] ?: @0;
    NSString *op = request[@"operation"];
    NSString *error = nil;
    NSMutableDictionary *out = [@{@"id" : ident, @"ok" : @YES} mutableCopy];
    if ([op isEqual:@"status"]) {
        out[@"status"] = serviceStatus();
    } else if ([op isEqual:@"acquire"]) {
        ConsoleLockState lockState = consoleLockState();
        if (leaseToken && monotonicNow() >= leaseExpiry)
            revokeLease();
        if (!lockState.known)
            error = @"console lock state is unknown; privileged control is disabled";
        else if (leaseToken)
            error = @"another control lease is active";
        else if (!AXIsProcessTrusted())
            error = @"helper Accessibility permission is required before control is granted";
        else {
            uint8_t bytes[32];
            if (SecRandomCopyBytes(kSecRandomDefault, sizeof(bytes), bytes) != errSecSuccess)
                error = @"secure random generator failed";
            else {
                leaseToken = [[NSData dataWithBytes:bytes
                                             length:sizeof(bytes)] base64EncodedStringWithOptions:0];
                leaseOwner = peer;
                leaseExpiry = monotonicNow() + 15;
                out[@"token"] = leaseToken;
                out[@"ttl_ms"] = @15000;
            }
        }
    } else if (!validLease(peer, request))
        error = @"control lease is absent, expired, or belongs to another connection";
    else if ([op isEqual:@"renew"]) {
        leaseExpiry = monotonicNow() + 15;
        out[@"ttl_ms"] = @15000;
    } else if ([op isEqual:@"revoke"]) {
        revokeLease();
    } else if ([op isEqual:@"input"]) {
        if (![request[@"event"] isKindOfClass:NSDictionary.class])
            error = @"missing input event";
        else
            error = inject(request[@"event"]);
    } else
        error = @"unsupported helper operation";
    if (error) {
        out[@"ok"] = @NO;
        out[@"error"] = error;
    }
    replyTo(message, out);
}
static int serviceMain(void) {
    if (geteuid() != 0 || !initializeIdentity(TAServiceID))
        return 77;
    keys = [NSMutableSet new];
    buttons = [NSMutableSet new];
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
            if (peer == leaseOwner)
                revokeLease();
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
      if (leaseToken && (monotonicNow() >= leaseExpiry || !consoleClient(leaseOwner)))
          revokeLease();
    });
    dispatch_resume(timer);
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
    ConsoleLockState lockState = consoleLockState();
    SMAppService *service =
        [SMAppService daemonServiceWithPlistName:[TAService stringByAppendingString:@".plist"]];
    return @{
        @"bundle_path" : NSBundle.mainBundle.bundlePath ?: @"",
        @"bundle_identifier" : NSBundle.mainBundle.bundleIdentifier ?: @"",
        @"supported" : @YES,
        @"signed" : @(signedIdentity),
        @"registration" : registrationName(service.status),
        @"connected" : @NO,
        @"input_ready" : @NO,
        @"capture_ready" : @NO,
        @"locked" : @(lockState.locked),
        @"lock_state_known" : @(lockState.known),
        @"hint" : signedIdentity ? @"Enable the optional helper and approve it in System Settings; input "
                                   @"readiness requires Accessibility permission."
                                 : @"Remote unlock requires a Developer ID signed, notarized TailAssist.app "
                                   @"with matching signed helper identities."
    };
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
        size_t length = strlen(line);
        @autoreleasepool {
            if (length == 0 || length > 64 * 1024 || line[length - 1] != '\n')
                break;
            id parsed = [NSJSONSerialization JSONObjectWithData:[NSData dataWithBytes:line length:length]
                                                        options:0
                                                          error:NULL];
            if (![parsed isKindOfClass:NSDictionary.class])
                break;
            NSDictionary *request = parsed;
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

static int selfTest(void) {
    // Pure policy tests. Do not register a service, connect to launchd, capture,
    // post input, or access user content. Ad-hoc/native test binaries fail closed.
    if (![appRoot(@"/Applications/TailAssist.app/Contents/MacOS/helper")
            isEqual:@"/Applications/TailAssist.app"])
        return 1;
    if (appRoot(@"/tmp/helper") != nil)
        return 2;
    ConsoleLockState unlocked = consoleStateFromValues(@NO, @YES);
    ConsoleLockState locked = consoleStateFromValues(@YES, @NO);
    ConsoleLockState fallback = consoleStateFromValues(nil, @NO);
    ConsoleLockState unknown = consoleStateFromValues(nil, nil);
    if (!unlocked.known || unlocked.locked || !locked.known || !locked.locked ||
        !fallback.known || fallback.locked || unknown.known || !unknown.locked)
        return 11;
    for (id malformed in @[@"false", @"true", @0, @1, @[], @{}, NSNull.null]) {
        ConsoleLockState state = consoleStateFromValues(malformed, nil);
        if (state.known || !state.locked) return 12;
    }
    if (!consoleOwnerAuthorized(@"console-user", 501, 501) ||
        consoleOwnerAuthorized(@"console-user", 501, 502) ||
        consoleOwnerAuthorized(@"loginwindow", 501, 501) ||
        consoleOwnerAuthorized(nil, 501, 501) ||
        consoleOwnerAuthorized(@"root", 0, 0))
        return 13;
    signedIdentity = NO;
    if (sameIdentity(@{}, TAClientID))
        return 3;
    xpc_object_t forged = encodeMessage(@{@"operation" : @"acquire"});
    if (verifyMessage(forged, TAClientID))
        return 4;
#if TAILASSIST_UNLOCK_SERVICE
    keys = [NSMutableSet new];
    buttons = [NSMutableSet new];
    // Construct events only: no HID posting or user-session modification.
    CGEventRef modifier = keyboardEvent(0x37, true, kCGEventFlagMaskCommand);
    CGEventRef release = keyboardEvent(0x37, false, 0);
    CGEventRef letter = keyboardEvent(0, true, 0);
    CGEventRef spacesLeft = keyboardEvent(0x7B, true, kCGEventFlagMaskControl);
    CGEventRef fnHome = keyboardEvent(0x73, true, 0);
    CGEventRef numpad5 = keyboardEvent(0x57, true, 0);
    CGEventFlags expectedSpaces = kCGEventFlagMaskControl | kCGEventFlagMaskNumericPad | kCGEventFlagMaskSecondaryFn;
    BOOL eventsValid = modifier && release && letter && spacesLeft && fnHome && numpad5 &&
        CGEventGetType(modifier) == kCGEventFlagsChanged &&
        CGEventGetFlags(modifier) == kCGEventFlagMaskCommand &&
        CGEventGetType(release) == kCGEventFlagsChanged && CGEventGetFlags(release) == 0 &&
        CGEventGetType(letter) == kCGEventKeyDown &&
        CGEventGetType(spacesLeft) == kCGEventKeyDown &&
        (CGEventGetFlags(spacesLeft) & expectedSpaces) == expectedSpaces &&
        (CGEventGetFlags(fnHome) & kCGEventFlagMaskSecondaryFn) == kCGEventFlagMaskSecondaryFn &&
        (CGEventGetFlags(numpad5) & kCGEventFlagMaskNumericPad) == kCGEventFlagMaskNumericPad;
    if (modifier) CFRelease(modifier);
    if (release) CFRelease(release);
    if (letter) CFRelease(letter);
    if (spacesLeft) CFRelease(spacesLeft);
    if (fnHome) CFRelease(fnHome);
    if (numpad5) CFRelease(numpad5);
    if (!eventsValid) return 10;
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
    if (!requestValid(@{
            @"operation" : @"input",
            @"event" : @{@"kind" : @"key_down", @"keycode" : @0, @"modifiers" : NSNull.null}
        }))
        return 9;
    NSData *statusJSON = jsonData(serviceStatus());
    NSString *statusText = statusJSON ? [[NSString alloc] initWithData:statusJSON encoding:NSUTF8StringEncoding] : @"";
    if (![statusText containsString:@"\"lease_active\":false"] ||
        [statusText containsString:@"\"primary\":0"] ||
        [statusText containsString:@"\"primary\":1"])
        return 14;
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
