import AudioToolbox
import Cocoa
import CoreGraphics
import CoreMedia
import CoreVideo
import Darwin
import Foundation
import ScreenCaptureKit
import VideoToolbox

// MARK: - In-Process ScreenCaptureKit + VideoToolbox Hardware H.264 Capture Bridge
// Captures macOS displays directly via GPU-backed SCStream (NV12) and encodes
// zero-B-frame realtime H.264 on Apple Silicon Media Engine (VTCompressionSession),
// streaming framed Annex-B Access Units over ~/Library/Caches/TailAssist/capture.sock.

private struct CaptureBridgeCommand: Decodable {
    let kind: String
    let display_id: String?
    let fps: Int?
    let max_width: Int?
    let max_height: Int?
    let bitrate_kbps: Int?
    let codec: String?
    let hdr: Bool?
    let chroma_444: Bool?
    let audio_enabled: Bool?
    let exclude_self_audio: Bool?
    let show_cursor: Bool?
    let frame_timing: Bool?
}

// Every access unit is framed as a payload length, a 64-bit duration in
// nanoseconds and one flag byte. A duration fits its low 32 bits, so a host
// that asked for frame timing gets capture to encoder output, in
// microseconds, in the high 32 bits, marked by flag bit 2. A host that did
// not ask reads exactly the stream it always has.
func captureFrameHeader(length: Int, durationNs: UInt64, keyFrame: Bool, encodeLatencyNs: UInt64?) -> Data {
    var flags: UInt8 = keyFrame ? 0x01 : 0x00
    var duration = durationNs
    if let latency = encodeLatencyNs {
        flags |= 0x04
        // Zero means unknown to the host. A real latency is at least 1 µs.
        let micros = min(max(latency / 1_000, 1), UInt64(UInt32.max))
        duration = (micros << 32) | (durationNs & 0xFFFF_FFFF)
    }
    var header = Data(capacity: 13)
    var lenBE = UInt32(length).bigEndian
    var durBE = duration.bigEndian
    withUnsafeBytes(of: &lenBE) { header.append(contentsOf: $0) }
    withUnsafeBytes(of: &durBE) { header.append(contentsOf: $0) }
    header.append(flags)
    return header
}

// ScreenCaptureKit stamps a frame with its display time on the host clock,
// the same clock as DispatchTime uptime. Use it when it is plausible, so the
// reported latency includes delivery from the compositor. Otherwise count
// from the moment the frame reached this process.
func captureTimeNs(presentation pts: CMTime, arrivalNs: UInt64) -> UInt64 {
    guard pts.isNumeric else { return arrivalNs }
    let value = CMTimeConvertScale(pts, timescale: 1_000_000_000, method: .default).value
    guard value > 0 else { return arrivalNs }
    let ptsNs = UInt64(value)
    return ptsNs <= arrivalNs && arrivalNs - ptsNs < 1_000_000_000 ? ptsNs : arrivalNs
}

// The longest the encoder goes without a keyframe nobody asked for.
let keyframeSafetySeconds: Double = 20

func keyframeSafetyFrames(fps: Int) -> Int {
    Int(Double(min(max(fps, 1), 240)) * keyframeSafetySeconds)
}

// In low-latency mode VideoToolbox encodes one frame at a time. At a large
// size one frame can take longer than the frame interval (about 26 ms for
// 3342x2160 on an M1 Pro), and frames submitted faster than that wait inside
// the encoder: the delay grew past 100 ms. The gate lets two frames into the
// encoder, one encoding and one ready, and holds only the newest of the rest.
// That frame is encoded as soon as a slot frees, so the last change on screen
// is never lost and a forced keyframe is never dropped.
struct EncodeGate<Frame> {
    static var limit: Int { 2 }
    private(set) var inFlight = 0
    private(set) var generation: UInt64 = 0
    private var waiting: (frame: Frame, forceKey: Bool)?

    // A new encoder session: frames still inside the old one no longer count.
    mutating func reset() {
        generation &+= 1
        inFlight = 0
        waiting = nil
    }

    // Returns the frame to encode now, or nil when it was held.
    mutating func submit(_ frame: Frame, forceKey: Bool) -> (frame: Frame, forceKey: Bool)? {
        if inFlight < Self.limit {
            inFlight += 1
            return (frame, forceKey)
        }
        waiting = (frame, forceKey || (waiting?.forceKey ?? false))
        return nil
    }

    // One frame left the encoder. Returns the held frame, if any, to encode next.
    mutating func finished(generation finishedGeneration: UInt64) -> (frame: Frame, forceKey: Bool)? {
        guard finishedGeneration == generation, inFlight > 0 else { return nil }
        inFlight -= 1
        guard let next = waiting else { return nil }
        waiting = nil
        inFlight += 1
        return next
    }
}

#if TAILASSIST_RUNTIME_TEST
func testCaptureFrameTiming() {
    precondition(keyframeSafetyFrames(fps: 60) == 1200 && keyframeSafetyFrames(fps: 0) == 20)
    let frame: UInt64 = 16_666_667
    let plain = [UInt8](captureFrameHeader(length: 900, durationNs: frame, keyFrame: true, encodeLatencyNs: nil))
    precondition(plain == [0, 0, 0x03, 0x84, 0, 0, 0, 0, 0x00, 0xFE, 0x50, 0x2B, 0x01])
    // 11.4 ms rides in the high half and leaves the duration intact.
    let timed = [UInt8](captureFrameHeader(length: 900, durationNs: frame, keyFrame: false, encodeLatencyNs: 11_400_000))
    precondition(timed == [0, 0, 0x03, 0x84, 0, 0, 0x2C, 0x88, 0x00, 0xFE, 0x50, 0x2B, 0x04])
    // Sub-microsecond still reads as measured, and nothing wraps.
    let tiny = [UInt8](captureFrameHeader(length: 1, durationNs: frame, keyFrame: false, encodeLatencyNs: 10))
    precondition(Array(tiny[4..<8]) == [0, 0, 0, 1])
    let huge = [UInt8](captureFrameHeader(length: 1, durationNs: frame, keyFrame: false, encodeLatencyNs: .max))
    precondition(Array(huge[4..<8]) == [0xFF, 0xFF, 0xFF, 0xFF] && Array(huge[8..<12]) == [0x00, 0xFE, 0x50, 0x2B])

    let now: UInt64 = 90_000_000_000_000
    func capture(_ ptsNs: Int64) -> UInt64 {
        captureTimeNs(presentation: CMTime(value: ptsNs, timescale: 1_000_000_000), arrivalNs: now)
    }
    precondition(capture(Int64(now) - 6_000_000) == now - 6_000_000)
    // A timestamp from the future, from another clock or far in the past is not a display time.
    precondition(capture(Int64(now) + 1) == now && capture(1_000) == now && capture(0) == now)
    precondition(captureTimeNs(presentation: .invalid, arrivalNs: now) == now)

    var gate = EncodeGate<Int>()
    precondition(gate.submit(1, forceKey: false)! == (1, false))
    precondition(gate.submit(2, forceKey: false)! == (2, false))
    // The encoder is full: hold the newest frame and keep a forced keyframe.
    precondition(gate.submit(3, forceKey: true) == nil && gate.submit(4, forceKey: false) == nil)
    let generation = gate.generation
    precondition(gate.finished(generation: generation)! == (4, true) && gate.inFlight == 2)
    precondition(gate.finished(generation: generation) == nil && gate.inFlight == 1)
    // Callbacks from a replaced session do not free slots in the new one.
    gate.reset()
    precondition(gate.submit(5, forceKey: false) != nil && gate.finished(generation: generation) == nil && gate.inFlight == 1)
    precondition(gate.finished(generation: gate.generation) == nil && gate.inFlight == 0)
}
#endif

private struct BridgeDisplayInfo: Encodable {
    let id: String
    let name: String
    let x: Int
    let y: Int
    let width: Int
    let height: Int
    let scale: Double
    let primary: Bool
}

// A desktop display is useful only when the current app session can share
// it. A sleeping built-in panel may still be online and even be the CG main.
private struct BridgeDisplaySnapshot: Encodable {
    let state: String
    var displays: [BridgeDisplayInfo] = []
}

// The socket handlers, ScreenCaptureKit and the encoder callbacks run on
// different queues. Keep the opt-in window local to this capture server.
private final class CaptureSessionPolicy {
    private let lock = NSLock()
    private let now: () -> UInt64
    private var deadline: UInt64?
    private var lastSeq: Int64 = -1
    private var lastDesktopCheck: UInt64?
    private var lastDesktopOK = false

    init(now: @escaping () -> UInt64 = { clock_gettime_nsec_np(CLOCK_MONOTONIC_RAW) }) {
        self.now = now
    }

    func setLockedCapture(_ line: Data) -> Bool {
        // Decode separately so malformed TTLs also get an explicit refusal.
        guard let command = try? JSONSerialization.jsonObject(with: line) as? [String: Any],
              let ttl = command["ttl_ms"] as? NSNumber,
              CFGetTypeID(ttl) == CFNumberGetTypeID(), !CFNumberIsFloatType(ttl),
              (0...15_000).contains(ttl.int64Value) else { return false }
        var seq: Int64?
        if let raw = command["seq"] {
            guard let number = raw as? NSNumber, CFGetTypeID(number) == CFNumberGetTypeID(),
                  !CFNumberIsFloatType(number), number.int64Value >= 0 else { return false }
            seq = number.int64Value
        }
        lock.lock()
        defer { lock.unlock() }
        if let seq {
            // The sender numbers its commands. A grant that arrives behind a
            // newer command is refused, so it cannot reopen capture after a
            // later clear. A clear is always applied.
            if ttl.int64Value != 0, seq <= lastSeq { return false }
            lastSeq = max(lastSeq, seq)
        }
        deadline = ttl.int64Value == 0 ? 0 : now() + ttl.uint64Value * 1_000_000
        return true
    }

    func allows(_ state: ConsoleSessionState) -> Bool {
        switch state {
        case .desktop: return true
        case .unavailable: return false
        case .locked:
            lock.lock()
            defer { lock.unlock() }
            guard let deadline else { return false }
            return now() < deadline
        }
    }

    func displayCaptureBlocker() -> String? {
        guard allows(currentConsoleSessionState()) else { return "session_unavailable" }
        guard CGPreflightScreenCaptureAccess() else { return "permission_required" }
        return nil
    }

    // Decides, per packet, whether buffered audio or video may leave. Inside
    // a locked-capture window the grant covers it. Otherwise the console must
    // be the owner's ordinary desktop right now: the periodic session check
    // runs only twice a second, and packets captured before a lock or user
    // switch must not be sent after it. The session is asked at most every
    // 50 ms, so the answer is never older than that.
    func canWritePacket(desktop: @autoclosure () -> Bool) -> Bool {
        lock.lock()
        defer { lock.unlock() }
        let t = now()
        if let deadline, t < deadline { return true }
        if deadline == nil, let last = lastDesktopCheck, t &- last < 50_000_000 {
            return lastDesktopOK
        }
        lastDesktopOK = desktop()
        lastDesktopCheck = t
        if lastDesktopOK { deadline = nil }
        return lastDesktopOK
    }
}

#if TAILASSIST_RUNTIME_TEST
func testLockedCapturePolicy() {
    var time: UInt64 = 1_000_000
    let policy = CaptureSessionPolicy(now: { time })
    func set(_ ttl: String) -> Bool {
        policy.setLockedCapture(Data("{\"kind\":\"locked_capture\",\"ttl_ms\":\(ttl)}".utf8))
    }
    var session: [String: Any] = [
        kCGSessionUserIDKey as String: 501, kCGSessionOnConsoleKey as String: true,
        kCGSessionLoginDoneKey as String: true
    ]
    func allowed(_ registry: Any?, uid: uid_t = 501) -> Bool {
        policy.allows(consoleSessionState(session, uid: uid, registryLock: registry))
    }
    precondition(allowed(false) && !allowed(true))
    for ttl in ["-1", "15001", "true", "null", "1.5", "\"1\""] {
        precondition(!set(ttl) && !allowed(true))
    }
    precondition(!policy.setLockedCapture(Data("{}".utf8)))
    precondition(set("15000") && allowed(true) && allowed(false))
    precondition(!allowed(nil) && !allowed(true, uid: 502) && !allowed(true, uid: 0))
    precondition(!policy.allows(consoleSessionState(nil, uid: 501, registryLock: true)))
    session["CGSSessionScreenIsLocked"] = true
    precondition(allowed(nil) && allowed(true) && !allowed(false) && !allowed(1))
    precondition(!ordinarySessionAllowed(session, uid: 501, registryLock: true))
    for key in [kCGSessionOnConsoleKey as String, kCGSessionLoginDoneKey as String] {
        session[key] = false
        precondition(!allowed(true))
        session[key] = true
    }
    session["CGSSessionScreenIsLocked"] = 1
    precondition(!allowed(true))
    session["CGSSessionScreenIsLocked"] = true
    time += 14_999_999_999
    precondition(allowed(true) && policy.canWritePacket(desktop: false))
    time += 1
    precondition(!allowed(true) && !policy.canWritePacket(desktop: false))
    precondition(set("1") && allowed(true))
    precondition(set("15000"))
    time += 1_000_000
    precondition(allowed(true) && set("0") && !allowed(true))
    precondition(!policy.canWritePacket(desktop: false) && policy.canWritePacket(desktop: true))
    precondition(policy.allows(.desktop))
    // With no locked-capture window every packet needs the ordinary desktop.
    // A lock is noticed within 50 ms, not at the next half-second check.
    time += 50_000_000
    precondition(!policy.canWritePacket(desktop: false))
    precondition(!policy.canWritePacket(desktop: true))
    time += 50_000_000
    precondition(policy.canWritePacket(desktop: true))
    time += 50_000_000
    // Numbered commands: a late grant never overtakes a newer clear.
    func setSeq(_ ttl: Int, _ seq: String) -> Bool {
        policy.setLockedCapture(Data("{\"kind\":\"locked_capture\",\"ttl_ms\":\(ttl),\"seq\":\(seq)}".utf8))
    }
    for seq in ["-1", "1.5", "true", "\"7\"", "null"] {
        precondition(!setSeq(15000, seq) && !allowed(true))
    }
    precondition(setSeq(15000, "1840000000000010") && allowed(true))
    precondition(setSeq(0, "1840000000000012") && !allowed(true))
    precondition(!setSeq(15000, "1840000000000011") && !allowed(true))
    precondition(!setSeq(15000, "1840000000000012") && !allowed(true))
    precondition(setSeq(15000, "1840000000000013") && allowed(true))
    // A clear is applied whatever its number, and does not lower the mark.
    precondition(setSeq(0, "5") && !allowed(true))
    precondition(!setSeq(15000, "1840000000000013") && !allowed(true))
    precondition(setSeq(15000, "1840000000000014") && allowed(true) && set("0") && !allowed(true))
    NativeCaptureSocketServer(socketPath: "").testLockedCaptureCommand()
}
#endif

private func captureDisplayID(_ id: CGDirectDisplayID) -> String {
    // Keep selection stable when WindowServer changes the primary display.
    "cg-\(id)-\(CGDisplaySerialNumber(id))"
}

private func displayUsable(_ id: CGDirectDisplayID) -> Bool {
    guard id != 0, CGDisplayIsActive(id) != 0, CGDisplayIsAsleep(id) == 0,
          !CGDisplayBounds(id).isEmpty else { return false }
    // TailAssistDisplay.m marks its temporary outputs with vendor ID TA.
    // A mirrored virtual output could share the physical desktop.
    return CGDisplayVendorNumber(id) != 0x5441 || CGDisplayIsInMirrorSet(id) == 0
}

private func enumerateBridgeDisplays() -> [(BridgeDisplayInfo, CGDirectDisplayID)]? {
    let mainID = CGMainDisplayID()
    var activeCount: UInt32 = 0
    guard CGGetActiveDisplayList(0, nil, &activeCount) == .success, activeCount <= 128 else { return nil }
    if activeCount == 0 { return [] }
    var ids = [CGDirectDisplayID](repeating: 0, count: Int(activeCount))
    guard CGGetActiveDisplayList(activeCount, &ids, &activeCount) == .success,
          activeCount <= ids.count else { return nil }

    // Build NSScreen lookup map on main thread safely if needed, or read screen info directly.
    var screenNames: [CGDirectDisplayID: (String, Double)] = [:]
    let readScreens = {
        for screen in NSScreen.screens {
            if let num = screen.deviceDescription[NSDeviceDescriptionKey("NSScreenNumber")] as? NSNumber {
                let did = CGDirectDisplayID(num.uint32Value)
                let label = screen.localizedName.isEmpty ? "Display" : screen.localizedName
                screenNames[did] = (label, Double(screen.backingScaleFactor))
            }
        }
    }
    if Thread.isMainThread {
        readScreens()
    } else {
        DispatchQueue.main.sync(execute: readScreens)
    }

    var rawList: [(CGDirectDisplayID, Bool)] = []
    for idx in 0..<Int(activeCount) {
        let did = ids[idx]
        guard displayUsable(did) else { continue }
        rawList.append((did, did == mainID))
    }
    // Index zero is a legacy primary alias. Never promote an unrelated
    // secondary display when the system main display is unavailable.
    rawList.sort { a, b in
        if a.1 != b.1 { return a.1 }
        return a.0 < b.0
    }

    var result: [(BridgeDisplayInfo, CGDirectDisplayID)] = []
    for (idx, item) in rawList.enumerated() {
        let did = item.0
        let isPrimary = item.1
        let bounds = CGDisplayBounds(did)
        let infoPair = screenNames[did]
        let name = infoPair?.0 ?? (isPrimary ? "Main Display" : "Display \(idx + 1)")
        let scale = infoPair?.1 ?? 1.0
        let info = BridgeDisplayInfo(
            id: captureDisplayID(did),
            name: name,
            x: Int(bounds.origin.x.rounded()),
            y: Int(bounds.origin.y.rounded()),
            width: max(Int(bounds.size.width.rounded()), 1),
            height: max(Int(bounds.size.height.rounded()), 1),
            scale: scale,
            primary: isPrimary
        )
        result.append((info, did))
    }
    return result
}

// Encodes 48kHz stereo Float32 interleaved PCM from ScreenCaptureKit directly
// into 20ms (960-sample) Opus frames using macOS built-in AudioToolbox (zero
// external drivers like BlackHole and zero ffmpeg required).
private final class NativeOpusAudioEncoder {
    // Lives on the stack for one synchronous AudioConverter call.
    private struct Feed {
        var ptr: UnsafeMutableRawPointer
        var remaining: UInt32
    }
    private static let needMorePCM: OSStatus = 0x70636D3F // 'pcm?'
    private let inputBuffers: UnsafeMutableAudioBufferListPointer
    private var converter: AudioConverterRef?
    private var pcmRing: [Float] = []
    private var outBuf = [UInt8](repeating: 0, count: 4096)
    private let framesPerPacket = 960 // 20ms @ 48kHz
    private let channels = 2

    init?() {
        var inDesc = AudioStreamBasicDescription(
            mSampleRate: 48000,
            mFormatID: kAudioFormatLinearPCM,
            mFormatFlags: kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked,
            mBytesPerPacket: 8,
            mFramesPerPacket: 1,
            mBytesPerFrame: 8,
            mChannelsPerFrame: 2,
            mBitsPerChannel: 32,
            mReserved: 0
        )
        var outDesc = AudioStreamBasicDescription(
            mSampleRate: 48000,
            mFormatID: kAudioFormatOpus,
            mFormatFlags: 0,
            mBytesPerPacket: 0,
            mFramesPerPacket: 960,
            mBytesPerFrame: 0,
            mChannelsPerFrame: 2,
            mBitsPerChannel: 0,
            mReserved: 0
        )
        var conv: AudioConverterRef?
        let st = AudioConverterNew(&inDesc, &outDesc, &conv)
        guard st == noErr, let c = conv else { return nil }
        inputBuffers = AudioBufferList.allocate(maximumBuffers: 2)
        var bitrate: UInt32 = 96_000
        _ = AudioConverterSetProperty(c, kAudioConverterEncodeBitRate, UInt32(MemoryLayout<UInt32>.size), &bitrate)
        converter = c
        pcmRing.reserveCapacity(framesPerPacket * channels * 4)
    }

    deinit {
        dispose()
        free(inputBuffers.unsafeMutablePointer)
    }

    func dispose() {
        if let c = converter {
            converter = nil
            AudioConverterDispose(c)
        }
        pcmRing.removeAll(keepingCapacity: false)
    }

    func appendSampleBuffer(_ sampleBuffer: CMSampleBuffer, onPacket: (Data) -> Void) {
        guard converter != nil,
              let fmtDesc = CMSampleBufferGetFormatDescription(sampleBuffer),
              let asbdPtr = CMAudioFormatDescriptionGetStreamBasicDescription(fmtDesc) else {
            return
        }
        let asbd = asbdPtr.pointee
        let numFrames = CMSampleBufferGetNumSamples(sampleBuffer)
        let planar = (asbd.mFormatFlags & kAudioFormatFlagIsNonInterleaved) != 0
        let count = Int(asbd.mChannelsPerFrame)
        guard (1...2).contains(count), (1...framesPerPacket * 10).contains(numFrames),
              asbd.mFormatID == kAudioFormatLinearPCM, asbd.mSampleRate == 48000,
              asbd.mBitsPerChannel == 32, asbd.mBytesPerFrame == (planar ? 4 : 4 * asbd.mChannelsPerFrame),
              (asbd.mFormatFlags & (kAudioFormatFlagIsFloat | kAudioFormatFlagIsBigEndian)) == kAudioFormatFlagIsFloat else {
            return
        }

        // Core Media expects the exact size for this layout. Passing the
        // two-plane capacity for interleaved PCM can return ArrayTooSmall.
        let listSize = MemoryLayout<AudioBufferList>.size + (planar && count == 2 ? MemoryLayout<AudioBuffer>.stride : 0)
        var blockBuf: CMBlockBuffer?
        let status = CMSampleBufferGetAudioBufferListWithRetainedBlockBuffer(
            sampleBuffer,
            bufferListSizeNeededOut: nil,
            bufferListOut: inputBuffers.unsafeMutablePointer,
            bufferListSize: listSize,
            blockBufferAllocator: nil,
            blockBufferMemoryAllocator: nil,
            flags: kCMSampleBufferFlag_AudioBufferList_Assure16ByteAlignment,
            blockBufferOut: &blockBuf
        )
        guard status == noErr, let blockBuf else { return }
        // The AudioBuffer pointers borrow their backing storage from blockBuf.
        withExtendedLifetime(blockBuf) {
            let buffers = inputBuffers
            let expectedChannels = planar ? 1 : count
            let bytes = numFrames * Int(asbd.mBytesPerFrame)
            guard buffers.count == (planar ? count : 1),
                  buffers.allSatisfy({ $0.mData != nil && $0.mNumberChannels == expectedChannels && Int($0.mDataByteSize) >= bytes }) else { return }
            let left = buffers[0].mData!.assumingMemoryBound(to: Float.self)
            if !planar && count == 2 {
                pcmRing.append(contentsOf: UnsafeBufferPointer(start: left, count: numFrames * 2))
            } else {
                let right = count == 2 ? buffers[1].mData!.assumingMemoryBound(to: Float.self) : left
                for i in 0..<numFrames {
                    pcmRing.append(left[i])
                    pcmRing.append(right[i])
                }
            }
        }
        drainPCM(onPacket: onPacket)
    }

    private func drainPCM(onPacket: (Data) -> Void) {
        guard let conv = converter else { return }
        let needed = framesPerPacket * channels
        guard pcmRing.count >= needed else { return }
        // Bound queued PCM to 200 ms, even if the converter stalls.
        var offset = pcmRing.count > needed * 10 ? pcmRing.count - needed * 2 : 0
        while pcmRing.count - offset >= needed {
            var desc = AudioStreamPacketDescription()
            var packets: UInt32 = 1
            let before = offset
            let status: OSStatus = pcmRing.withUnsafeMutableBufferPointer { input in
                var feed = Feed(ptr: UnsafeMutableRawPointer(input.baseAddress! + offset), remaining: UInt32(framesPerPacket))
                let result = outBuf.withUnsafeMutableBytes { raw in
                    var output = AudioBufferList(mNumberBuffers: 1, mBuffers: AudioBuffer(
                        mNumberChannels: 2, mDataByteSize: UInt32(raw.count), mData: raw.baseAddress
                    ))
                    return AudioConverterFillComplexBuffer(conv, Self.supplyPCM, &feed, &packets, &output, &desc)
                }
                offset += (framesPerPacket - Int(feed.remaining)) * channels
                return result
            }
            let start = Int(desc.mStartOffset)
            let size = Int(desc.mDataByteSize)
            if (status == noErr || status == Self.needMorePCM), packets == 1,
               start >= 0, start <= outBuf.count, size > 0, size <= outBuf.count - start {
                onPacket(Data(outBuf[start..<(start + size)]))
            }
            if offset == before || (status != noErr && status != Self.needMorePCM) { break }
        }
        // Retain partial frames. Compact only once per input buffer.
        pcmRing.removeFirst(offset)
    }

    private static let supplyPCM: AudioConverterComplexInputDataProc = { _, requested, data, _, context in
        guard let context else { return kAudio_ParamError }
        let feed = context.assumingMemoryBound(to: Feed.self)
        let frames = min(requested.pointee, feed.pointee.remaining)
        requested.pointee = frames
        // Zero packets with noErr means permanent EOF to AudioToolbox.
        guard frames > 0 else { return NativeOpusAudioEncoder.needMorePCM }
        let bytes = frames * 8
        data.pointee = AudioBufferList(mNumberBuffers: 1, mBuffers: AudioBuffer(
            mNumberChannels: 2, mDataByteSize: bytes, mData: feed.pointee.ptr
        ))
        feed.pointee.ptr = feed.pointee.ptr.advanced(by: Int(bytes))
        feed.pointee.remaining -= frames
        return noErr
    }
}

#if TAILASSIST_RUNTIME_TEST
// Exercise AudioToolbox without a desktop or any capture permissions.
func testNativeOpusAudioEncoder() {
    for (channels, planar) in [(1, false), (2, false), (2, true)] {
        guard let encoder = NativeOpusAudioEncoder() else { preconditionFailure("Opus unavailable") }
        let width = UInt32(planar ? 4 : 4 * channels)
        var format = AudioStreamBasicDescription(
            mSampleRate: 48000, mFormatID: kAudioFormatLinearPCM,
            mFormatFlags: kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked | (planar ? kAudioFormatFlagIsNonInterleaved : 0),
            mBytesPerPacket: width, mFramesPerPacket: 1, mBytesPerFrame: width,
            mChannelsPerFrame: UInt32(channels), mBitsPerChannel: 32, mReserved: 0
        )
        var desc: CMAudioFormatDescription?
        precondition(CMAudioFormatDescriptionCreate(allocator: nil, asbd: &format, layoutSize: 0, layout: nil,
            magicCookieSize: 0, magicCookie: nil, extensions: nil, formatDescriptionOut: &desc) == noErr)
        let planes = planar ? channels : 1
        let buffers = AudioBufferList.allocate(maximumBuffers: planes)
        defer { free(buffers.unsafeMutablePointer) }
        var received = 0
        let frames = 512 // crosses 960-frame packet boundaries
        var pcm = (0..<frames * channels).map { Float(sin(Double($0) * 0.1) * 0.1) }
        pcm.withUnsafeMutableBytes { raw in
            for i in 0..<planes {
                buffers[i] = AudioBuffer(mNumberChannels: UInt32(channels / planes), mDataByteSize: UInt32(frames) * width,
                                         mData: raw.baseAddress! + i * frames * Int(width))
            }
            var sample: CMSampleBuffer?
            precondition(CMAudioSampleBufferCreateWithPacketDescriptions(allocator: nil, dataBuffer: nil, dataReady: false,
                makeDataReadyCallback: nil, refcon: nil, formatDescription: desc!, sampleCount: frames,
                presentationTimeStamp: .zero, packetDescriptions: nil, sampleBufferOut: &sample) == noErr)
            precondition(CMSampleBufferSetDataBufferFromAudioBufferList(sample!, blockBufferAllocator: nil,
                blockBufferMemoryAllocator: nil, flags: 0, bufferList: buffers.unsafePointer) == noErr)
            precondition(CMSampleBufferSetDataReady(sample!) == noErr)
            for _ in 0..<90 {
                encoder.appendSampleBuffer(sample!) { packet in
                    precondition(!packet.isEmpty && packet.count <= 1275)
                    received += 1
                }
            }
        }
        precondition(received == 48, "expected 48 Opus packets, got \(received)")
    }
}
#endif

struct VideoToolboxEncoderTier {
    let label: String
    let specification: [CFString: Any]?
    let isSoftwareFallback: Bool
}

func videoToolboxEncoderTiers(isHEVC: Bool) -> [VideoToolboxEncoderTier] {
    return [
        // Tier 1: Hardware acceleration + low-latency rate control (Apple Silicon / modern Intel QuickSync)
        VideoToolboxEncoderTier(
            label: "hardware+low-latency",
            specification: [
                kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder: true,
                kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder: isHEVC,
                kVTVideoEncoderSpecification_EnableLowLatencyRateControl: true
            ],
            isSoftwareFallback: false
        ),
        // Tier 2: Hardware preferred without low-latency rate control (older Intel Macs)
        VideoToolboxEncoderTier(
            label: "hardware-preferred",
            specification: [
                kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder: true,
                kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder: false
            ],
            isSoftwareFallback: false
        ),
        // Tier 3: Software fallback (Apple's built-in VideoToolbox software encoder for H.264 & HEVC)
        VideoToolboxEncoderTier(
            label: "software",
            specification: nil,
            isSoftwareFallback: true
        )
    ]
}

private final class ScreenKitVideoSession: NSObject, SCStreamOutput, SCStreamDelegate {
    private let queue = DispatchQueue(label: "dev.itsarvind.tailassist.capture", qos: .userInteractive)
    private let audioQueue = DispatchQueue(label: "dev.itsarvind.tailassist.capture.audio", qos: .userInteractive)
    private let writeLock = NSLock()
    private let policy: CaptureSessionPolicy
    private let clientFD: Int32
    private var fdClosed = false
    private var headerSent = false
    private let targetDisplayID: CGDirectDisplayID
    private let targetIdentity: String
    private(set) var videoCodec: String
    private(set) var isHDR: Bool
    private(set) var isChroma444: Bool
    private let h264HighProfile: Bool
    private var targetFPS: Int
    private var maxWidth: Int
    private var maxHeight: Int
    private var nativeWidth: Int = 1920
    private var nativeHeight: Int = 1080
    private var bitrateKbps: Int
    private let captureAudio: Bool
    private let excludeSelfAudio: Bool
    private var showCursor: Bool
    private let frameTiming: Bool

    private var stream: SCStream?
    private var streamConfig: SCStreamConfiguration?
    private var compressionSession: VTCompressionSession?
    private var opusEncoder: NativeOpusAudioEncoder?
    private var overlayWindowsObserver: NSObjectProtocol?
    private var filterRefreshGen: UInt64 = 0
    private var stopped = false
    private var forceNextKeyframe = true
    private var lastKeyframeUptimeNs: UInt64 = 0
    private var lastPixelBuffer: CVPixelBuffer?
    private var lastEncodeUptimeNs: UInt64 = 0
    private var encodeGate = EncodeGate<(pixelBuffer: CVPixelBuffer, pts: CMTime, capturedNs: UInt64)>()
    private var idleKeepaliveTimer: DispatchSourceTimer?
    private var outWidth: Int = 1920
    private var outHeight: Int = 1080
    private var audioActive = false
    private var onStopped: (() -> Void)?

    private var isHEVC: Bool {
        return videoCodec == "h265" || videoCodec == "h265_hdr"
    }

    init(
        policy: CaptureSessionPolicy,
        clientFD: Int32,
        displayID: CGDirectDisplayID,
        displayIdentity: String,
        fps: Int,
        maxWidth: Int,
        maxHeight: Int,
        bitrateKbps: Int,
        codec: String,
        hdr: Bool,
        chroma444: Bool = false,
        captureAudio: Bool,
        excludeSelfAudio: Bool,
        showCursor: Bool,
        frameTiming: Bool,
        onStopped: @escaping () -> Void
    ) {
        self.policy = policy
        self.clientFD = clientFD
        self.targetDisplayID = displayID
        self.targetIdentity = displayIdentity
        let normCodec = codec.lowercased()
        let wantHDR = hdr || normCodec == "h265_hdr" || normCodec == "hevc_hdr"
        if wantHDR {
            if #available(macOS 15.0, *) {
                self.isHDR = true
                self.videoCodec = "h265_hdr"
            } else {
                self.isHDR = false
                self.videoCodec = "h265"
            }
        } else if normCodec == "h265" || normCodec == "hevc" {
            self.isHDR = false
            self.videoCodec = "h265"
        } else {
            self.isHDR = false
            self.videoCodec = "h264"
        }
        self.isChroma444 = chroma444 && (self.videoCodec == "h265" || self.videoCodec == "h265_hdr")
        self.h264HighProfile = normCodec == "h264_high"
        self.targetFPS = max(5, min(fps, 120))
        self.maxWidth = max(640, min(maxWidth > 0 ? maxWidth : 3840, 7680))
        self.maxHeight = max(360, min(maxHeight > 0 ? maxHeight : 2160, 4320))
        self.bitrateKbps = max(300, min(bitrateKbps, 40000))
        self.captureAudio = captureAudio
        self.excludeSelfAudio = excludeSelfAudio
        self.showCursor = showCursor
        self.frameTiming = frameTiming
        self.onStopped = onStopped
        super.init()
    }

    deinit {
        if let obs = overlayWindowsObserver {
            NotificationCenter.default.removeObserver(obs)
        }
    }

    private func computeScaledDimensions(srcW: Int, srcH: Int, boundW: Int, boundH: Int) -> (Int, Int) {
        var w = max(srcW, 2)
        var h = max(srcH, 2)
        if w > boundW || h > boundH {
            let scale = min(Double(boundW) / Double(w), Double(boundH) / Double(h))
            w = max(2, Int((Double(w) * scale).rounded()) & ~1)
            h = max(2, Int((Double(h) * scale).rounded()) & ~1)
        } else {
            w = max(2, w & ~1)
            h = max(2, h & ~1)
        }
        return (w, h)
    }

    func start(completion: @escaping (Result<(Int, Int, Int, Bool), Error>) -> Void) {
        SCShareableContent.getExcludingDesktopWindows(false, onScreenWindowsOnly: true) { [weak self] content, err in
            self?.queue.async { [weak self] in
                guard let self, !self.stopped else { return }
                self.configureCapture(content, err, completion: completion)
            }
        }
    }

    private func configureCapture(_ content: SCShareableContent?, _ err: Error?,
                                  completion: @escaping (Result<(Int, Int, Int, Bool), Error>) -> Void) {
        if let err {
            completion(.failure(err))
            return
        }
        guard let content else {
            completion(.failure(NSError(domain: "TailAssistCapture", code: 1, userInfo: [NSLocalizedDescriptionKey: "ScreenCaptureKit returned empty shareable content"])))
            return
        }
        guard self.policy.displayCaptureBlocker() == nil, captureDisplayID(targetDisplayID) == targetIdentity,
              displayUsable(targetDisplayID),
              let chosen = content.displays.first(where: { $0.displayID == self.targetDisplayID }) else {
            completion(.failure(NSError(domain: "TailAssistCapture", code: 2, userInfo: [NSLocalizedDescriptionKey: "Selected display is unavailable for ScreenCaptureKit"])))
            return
        }

        // Capture up to native Retina pixel dimensions bounded by maxWidth x maxHeight
        // (default 3840x2160), preserving aspect ratio and even pixel alignment.
        var srcW = max(chosen.width, 2)
        var srcH = max(chosen.height, 2)
        if let mode = CGDisplayCopyDisplayMode(chosen.displayID) {
            let pw = mode.pixelWidth
            let ph = mode.pixelHeight
            if pw > 0 && ph > 0 {
                srcW = pw
                srcH = ph
            }
        }
        self.nativeWidth = srcW
        self.nativeHeight = srcH
        let (w, h) = self.computeScaledDimensions(srcW: srcW, srcH: srcH, boundW: self.maxWidth, boundH: self.maxHeight)
        self.outWidth = w
        self.outHeight = h

        do {
            try self.setupEncoder(width: w, height: h)
            let initialExcludedIDs = OverlayWindowRegistry.shared.activeWindowNumbers()
            let excludedWins = content.windows.filter { initialExcludedIDs.contains(Int($0.windowID)) }
            let filter = SCContentFilter(display: chosen, excludingWindows: excludedWins)
            let cfg = SCStreamConfiguration()
            cfg.width = w
            cfg.height = h
            if self.isHDR {
                cfg.pixelFormat = self.isChroma444
                    ? kCVPixelFormatType_444YpCbCr10BiPlanarVideoRange
                    : kCVPixelFormatType_420YpCbCr10BiPlanarVideoRange
                cfg.colorSpaceName = CGColorSpace.itur_2100_PQ
                if #available(macOS 15.0, *) {
                    cfg.captureDynamicRange = .hdrCanonicalDisplay
                }
            } else {
                cfg.pixelFormat = self.isChroma444
                    ? kCVPixelFormatType_444YpCbCr8BiPlanarVideoRange
                    : kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
                cfg.colorSpaceName = CGColorSpace.itur_709
                if #available(macOS 15.0, *) {
                    // Hardware HDR->SDR tone-mapping when streaming an XDR display to SDR viewers.
                    cfg.captureDynamicRange = .SDR
                }
            }
            cfg.minimumFrameInterval = CMTime(value: 1, timescale: CMTimeScale(self.targetFPS))
            cfg.queueDepth = 3
            cfg.showsCursor = self.showCursor
            if #available(macOS 14.0, *) {
                cfg.scalesToFit = true
            }
            if self.captureAudio {
                if let opus = NativeOpusAudioEncoder() {
                    self.opusEncoder = opus
                    cfg.capturesAudio = true
                    cfg.excludesCurrentProcessAudio = self.excludeSelfAudio
                    cfg.sampleRate = 48000
                    cfg.channelCount = 2
                    self.audioActive = true
                }
            }

            self.streamConfig = cfg
            let scStream = SCStream(filter: filter, configuration: cfg, delegate: self)
            try scStream.addStreamOutput(self, type: .screen, sampleHandlerQueue: self.queue)
            if self.audioActive {
                try scStream.addStreamOutput(self, type: .audio, sampleHandlerQueue: self.audioQueue)
            }
            self.stream = scStream
            scStream.startCapture { [weak self] startErr in
                guard let self else { return }
                self.queue.async { [weak self] in
                    guard let self, !self.stopped else { return }
                    if let startErr {
                        completion(.failure(startErr))
                        self.stopLocked()
                        return
                    }
                    // The deadline can pass during asynchronous stream startup.
                    if let blocker = self.policy.displayCaptureBlocker() {
                        completion(.failure(NSError(domain: "TailAssistCapture", code: 2,
                            userInfo: [NSLocalizedDescriptionKey: blocker])))
                        self.stopLocked()
                        return
                    }
                    self.forceNextKeyframe = true
                    self.installOverlayWindowsObserverLocked()
                    self.startIdleKeepaliveLocked()
                    if OverlayWindowRegistry.shared.activeWindowNumbers() != initialExcludedIDs {
                        self.refreshContentFilterLocked(retryIfMissing: true)
                    }
                    completion(.success((w, h, self.targetFPS, self.audioActive)))
                }
            }
        } catch {
            self.stop()
            completion(.failure(error))
        }
    }

    private func installOverlayWindowsObserverLocked() {
        guard overlayWindowsObserver == nil else { return }
        overlayWindowsObserver = NotificationCenter.default.addObserver(
            forName: .tailAssistOverlayWindowsDidChange,
            object: nil,
            queue: nil
        ) { [weak self] _ in
            self?.queue.async { [weak self] in
                self?.refreshContentFilterLocked(retryIfMissing: true)
            }
        }
    }

    private func refreshContentFilterLocked(retryIfMissing: Bool) {
        guard !stopped, stream != nil else { return }
        filterRefreshGen &+= 1
        let gen = filterRefreshGen
        let displayID = targetDisplayID

        SCShareableContent.getExcludingDesktopWindows(false, onScreenWindowsOnly: true) { [weak self] content, err in
            guard let self else { return }
            self.queue.async { [weak self] in
                guard let self, !self.stopped, let activeStream = self.stream else { return }
                guard gen == self.filterRefreshGen else { return }
                guard err == nil, let content else { return }
                guard let chosen = content.displays.first(where: { $0.displayID == displayID }) else { return }

                let excludedIDs = OverlayWindowRegistry.shared.activeWindowNumbers()
                let excludedWins = content.windows.filter { excludedIDs.contains(Int($0.windowID)) }
                let newFilter = SCContentFilter(display: chosen, excludingWindows: excludedWins)
                activeStream.updateContentFilter(newFilter) { updateErr in
                    if let updateErr {
                        let msg = "[tailassist-capture] SCStream updateContentFilter failed: \(updateErr.localizedDescription)\n"
                        try? FileHandle.standardError.write(contentsOf: Data(msg.utf8))
                    }
                }

                // If a newly shown overlay/privacy curtain window has not yet appeared in
                // WindowServer's on-screen snapshot, perform one brief follow-up refresh.
                if retryIfMissing && !excludedIDs.isEmpty && excludedWins.count < excludedIDs.count {
                    self.queue.asyncAfter(deadline: .now() + .milliseconds(150)) { [weak self] in
                        guard let self, !self.stopped, gen == self.filterRefreshGen else { return }
                        self.refreshContentFilterLocked(retryIfMissing: false)
                    }
                }
            }
        }
    }

    private func setupEncoder(width: Int, height: Int) throws {
        let codecType: CMVideoCodecType = isHEVC ? kCMVideoCodecType_HEVC : kCMVideoCodecType_H264
        let tiers = videoToolboxEncoderTiers(isHEVC: isHEVC)
        var lastStatus: OSStatus = noErr
        var lastFailureReason = "VTCompressionSessionCreate failed"

        for tier in tiers {
            var sess: VTCompressionSession?
            let specDict: CFDictionary? = tier.specification.map { $0 as CFDictionary }
            let createStatus = VTCompressionSessionCreate(
                allocator: nil,
                width: Int32(width),
                height: Int32(height),
                codecType: codecType,
                encoderSpecification: specDict,
                imageBufferAttributes: nil,
                compressedDataAllocator: nil,
                outputCallback: nil,
                refcon: nil,
                compressionSessionOut: &sess
            )
            guard createStatus == noErr, let session = sess else {
                lastStatus = createStatus
                lastFailureReason = "VTCompressionSessionCreate failed on \(tier.label) (\(createStatus))"
                continue
            }

            // If hardware tiers fail and we fall back to Apple's software VideoToolbox
            // encoder, gracefully downgrade HDR Main10 to SDR Main so software encode
            // never rejects Main10/PQ profile properties.
            let effectiveHDR = self.isHDR && !tier.isSoftwareFallback

            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_RealTime, value: kCFBooleanTrue)
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AllowFrameReordering, value: kCFBooleanFalse)
            if #available(macOS 14.0, *) {
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_PrioritizeEncodingSpeedOverQuality, value: kCFBooleanTrue)
            }
            var effective444 = self.isChroma444 && !tier.isSoftwareFallback
            if effectiveHDR {
                let targetProfile = effective444 ? kVTProfileLevel_HEVC_Main42210_AutoLevel : kVTProfileLevel_HEVC_Main10_AutoLevel
                var profileStatus = VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: targetProfile)
                if profileStatus != noErr && effective444 {
                    effective444 = false
                    profileStatus = VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_HEVC_Main10_AutoLevel)
                }
                if profileStatus != noErr {
                    VTCompressionSessionInvalidate(session)
                    lastStatus = profileStatus
                    lastFailureReason = "Encoder rejected HEVC Main10 HDR on \(tier.label) (\(profileStatus))"
                    continue
                }
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ColorPrimaries, value: kCVImageBufferColorPrimaries_ITU_R_2020)
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_TransferFunction, value: kCVImageBufferTransferFunction_SMPTE_ST_2084_PQ)
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_YCbCrMatrix, value: kCVImageBufferYCbCrMatrix_ITU_R_2020)
            } else if isHEVC {
                if effective444 {
                    let st444 = VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: "HEVC_Main444_AutoLevel" as CFString)
                    if st444 != noErr {
                        effective444 = false
                        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_HEVC_Main_AutoLevel)
                    }
                } else {
                    VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_HEVC_Main_AutoLevel)
                }
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ColorPrimaries, value: kCVImageBufferColorPrimaries_ITU_R_709_2)
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_TransferFunction, value: kCVImageBufferTransferFunction_ITU_R_709_2)
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_YCbCrMatrix, value: kCVImageBufferYCbCrMatrix_ITU_R_709_2)
            } else {
                // Match the negotiated WebRTC SDP profile: use Constrained
                // Baseline (42e034) by default so every browser/decoder matches
                // RFC 6184 strictly, and High (640034) when explicitly requested.
                effective444 = false
                if self.h264HighProfile {
                    if VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_H264_High_AutoLevel) != noErr {
                        if VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel) != noErr {
                            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_H264_Baseline_AutoLevel)
                        }
                    }
                } else {
                    if VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel) != noErr {
                        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_H264_Baseline_AutoLevel)
                    }
                }
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ColorPrimaries, value: kCVImageBufferColorPrimaries_ITU_R_709_2)
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_TransferFunction, value: kCVImageBufferTransferFunction_ITU_R_709_2)
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_YCbCrMatrix, value: kCVImageBufferYCbCrMatrix_ITU_R_709_2)
            }
            self.isChroma444 = effective444
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ExpectedFrameRate, value: NSNumber(value: targetFPS))
            // Keyframes come on request: a viewer joining, a PLI or a dropped
            // frame. A scheduled one is only a safety net, since each is many
            // times the size of a normal frame and delays the frames behind it.
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameInterval, value: NSNumber(value: keyframeSafetyFrames(fps: targetFPS)))
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameIntervalDuration, value: NSNumber(value: keyframeSafetySeconds))
            let avgBits = bitrateKbps * 1000
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AverageBitRate, value: NSNumber(value: avgBits))
            let maxBytesPerSec = Int(Double(avgBits) * 1.5 / 8.0)
            let dataRateLimits: [NSNumber] = [NSNumber(value: maxBytesPerSec), NSNumber(value: 1)]
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_DataRateLimits, value: dataRateLimits as CFArray)

            let prepareStatus = VTCompressionSessionPrepareToEncodeFrames(session)
            guard prepareStatus == noErr else {
                VTCompressionSessionInvalidate(session)
                lastStatus = prepareStatus
                lastFailureReason = "Encoder preparation failed on \(tier.label) (\(prepareStatus))"
                continue
            }

            if self.isHDR && !effectiveHDR {
                self.isHDR = false
                if self.videoCodec == "h265_hdr" {
                    self.videoCodec = "h265"
                }
            }

            if tier.isSoftwareFallback {
                let msg = "[tailassist-capture] VideoToolbox using software encoder fallback (codec=\(self.videoCodec), \(width)x\(height))\n"
                try? FileHandle.standardError.write(contentsOf: Data(msg.utf8))
            }

            if let prev = compressionSession {
                VTCompressionSessionInvalidate(prev)
            }
            compressionSession = session
            encodeGate.reset()
            return
        }

        throw NSError(domain: "TailAssistCapture", code: Int(lastStatus), userInfo: [NSLocalizedDescriptionKey: lastFailureReason])
    }

    func requestKeyframe() {
        queue.async { [weak self] in
            guard let self, !self.stopped else { return }
            let nowNs = DispatchTime.now().uptimeNanoseconds
            if self.lastKeyframeUptimeNs > 0 && nowNs > self.lastKeyframeUptimeNs && (nowNs - self.lastKeyframeUptimeNs) < 150_000_000 {
                return
            }
            self.lastKeyframeUptimeNs = nowNs
            self.forceNextKeyframe = true
            if let buf = self.lastPixelBuffer {
                let nowPts = CMClockGetTime(CMClockGetHostTimeClock())
                self.encodeBufferLocked(buf, pts: nowPts, capturedNs: nowNs, forceKey: true)
            }
        }
    }

    func setShowCursor(_ show: Bool) {
        queue.async { [weak self] in
            guard let self, !self.stopped, self.showCursor != show else { return }
            self.showCursor = show
            guard let activeStream = self.stream, let cfg = self.streamConfig else { return }
            cfg.showsCursor = show
            activeStream.updateConfiguration(cfg) { _ in }
        }
    }

    func tune(fps: Int, bitrateKbps: Int, maxWidth: Int? = nil, maxHeight: Int? = nil) {
        queue.async { [weak self] in
            guard let self, !self.stopped else { return }
            let clampedFPS = max(5, min(fps, 120))
            let clampedKbps = max(300, min(bitrateKbps, 40000))
            let fpsChanged = clampedFPS != self.targetFPS
            let brChanged = clampedKbps != self.bitrateKbps
            self.targetFPS = clampedFPS
            self.bitrateKbps = clampedKbps

            let previousWidth = self.outWidth
            let previousHeight = self.outHeight
            let previousMaxWidth = self.maxWidth
            let previousMaxHeight = self.maxHeight
            var resChanged = false
            if let mw = maxWidth, let mh = maxHeight, mw > 0, mh > 0 {
                let boundW = max(640, min(mw, 7680))
                let boundH = max(360, min(mh, 4320))
                self.maxWidth = boundW
                self.maxHeight = boundH
                let (newW, newH) = self.computeScaledDimensions(srcW: self.nativeWidth, srcH: self.nativeHeight, boundW: boundW, boundH: boundH)
                if newW != self.outWidth || newH != self.outHeight {
                    self.outWidth = newW
                    self.outHeight = newH
                    resChanged = true
                }
            }

            if resChanged {
                self.lastPixelBuffer = nil
                self.forceNextKeyframe = true
                let wasHDR = self.isHDR
                do {
                    try self.setupEncoder(width: self.outWidth, height: self.outHeight)
                } catch {
                    // setupEncoder retains the previous session until the new
                    // encoder is fully prepared; keep its capture dimensions.
                    self.outWidth = previousWidth
                    self.outHeight = previousHeight
                    self.maxWidth = previousMaxWidth
                    self.maxHeight = previousMaxHeight
                    return
                }
                if let activeStream = self.stream, let cfg = self.streamConfig {
                    cfg.width = self.outWidth
                    cfg.height = self.outHeight
                    if wasHDR && !self.isHDR {
                        cfg.pixelFormat = kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
                        cfg.colorSpaceName = CGColorSpace.itur_709
                        if #available(macOS 15.0, *) {
                            cfg.captureDynamicRange = .SDR
                        }
                    }
                    cfg.minimumFrameInterval = CMTime(value: 1, timescale: CMTimeScale(clampedFPS))
                    activeStream.updateConfiguration(cfg) { _ in }
                }
                return
            }

            if let session = self.compressionSession, (fpsChanged || brChanged) {
                let avgBits = clampedKbps * 1000
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AverageBitRate, value: NSNumber(value: avgBits))
                let maxBytesPerSec = Int(Double(avgBits) * 1.5 / 8.0)
                let dataRateLimits: [NSNumber] = [NSNumber(value: maxBytesPerSec), NSNumber(value: 1)]
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_DataRateLimits, value: dataRateLimits as CFArray)
                if fpsChanged {
                    VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ExpectedFrameRate, value: NSNumber(value: clampedFPS))
                    VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameInterval, value: NSNumber(value: keyframeSafetyFrames(fps: clampedFPS)))
                }
            }
            if fpsChanged, let activeStream = self.stream, let cfg = self.streamConfig {
                cfg.minimumFrameInterval = CMTime(value: 1, timescale: CMTimeScale(clampedFPS))
                activeStream.updateConfiguration(cfg) { _ in }
            }
        }
    }

    private func startIdleKeepaliveLocked() {
        idleKeepaliveTimer?.cancel()
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + .milliseconds(33), repeating: .milliseconds(33))
        let startedAt = DispatchTime.now().uptimeNanoseconds
        var lastCheck: UInt64 = 0
        timer.setEventHandler { [weak self] in
            guard let self, !self.stopped else { return }
            let nowNs = DispatchTime.now().uptimeNanoseconds
            // ScreenCaptureKit can stop producing frames without an error
            // when the lid closes. Never sustain a disconnected output by
            // repeating its final frame. Avoid probing TCC on every frame.
            if nowNs - lastCheck >= 500_000_000 {
                lastCheck = nowNs
                guard self.policy.displayCaptureBlocker() == nil,
                      displayUsable(self.targetDisplayID),
                      captureDisplayID(self.targetDisplayID) == self.targetIdentity,
                      self.lastEncodeUptimeNs > 0 || nowNs - startedAt < 5_000_000_000 else {
                    self.stopLocked()
                    return
                }
            }
            guard let buf = self.lastPixelBuffer else { return }
            let floorFPS = max(5, min(self.targetFPS, 30))
            let idleGapNs = UInt64(1_000_000_000 / floorFPS)
            if self.lastEncodeUptimeNs > 0 && nowNs > self.lastEncodeUptimeNs && (nowNs - self.lastEncodeUptimeNs) >= idleGapNs {
                let nowPts = CMClockGetTime(CMClockGetHostTimeClock())
                self.encodeBufferLocked(buf, pts: nowPts, capturedNs: nowNs, forceKey: false)
            }
        }
        idleKeepaliveTimer = timer
        timer.resume()
    }

    func stop() {
        queue.async { [weak self] in
            self?.stopLocked()
        }
    }

    private func stopLocked() {
        guard !stopped else { return }
        stopped = true
        if let obs = overlayWindowsObserver {
            NotificationCenter.default.removeObserver(obs)
            overlayWindowsObserver = nil
        }
        idleKeepaliveTimer?.cancel()
        idleKeepaliveTimer = nil
        let activeStream = stream
        stream = nil
        if let activeStream {
            activeStream.stopCapture { _ in }
        }
        if let sess = compressionSession {
            compressionSession = nil
            VTCompressionSessionInvalidate(sess)
        }
        encodeGate.reset()
        audioQueue.async { [weak self] in
            self?.opusEncoder?.dispose()
            self?.opusEncoder = nil
        }
        lastPixelBuffer = nil
        closeFDOnce()
        let cb = onStopped
        onStopped = nil
        cb?()
    }

    private func closeFDOnce() {
        writeLock.lock()
        let shouldClose = !fdClosed
        fdClosed = true
        if shouldClose {
            Darwin.shutdown(clientFD, SHUT_RDWR)
            Darwin.close(clientFD)
        }
        writeLock.unlock()
    }

    func sendControlHeader(_ line: String) -> Bool {
        writeLock.lock()
        let ok: Bool
        if fdClosed {
            ok = false
        } else {
            ok = writeAllFD(clientFD, Data(line.utf8))
            if ok {
                headerSent = true
            }
        }
        writeLock.unlock()
        if ok {
            requestKeyframe()
        }
        return ok
    }

    private func writeFramePacket(_ packet: Data) -> Bool {
        writeLock.lock()
        defer { writeLock.unlock() }
        if fdClosed { return false }
        if !headerSent { return true }
        guard policy.canWritePacket(desktop: ordinarySessionAvailable()) else { return false }
        return writeAllFD(clientFD, packet)
    }

    func stream(_ stream: SCStream, didStopWithError error: Error) {
        queue.async { [weak self] in
            self?.stopLocked()
        }
    }

    func stream(_ stream: SCStream, didOutputSampleBuffer sampleBuffer: CMSampleBuffer, of type: SCStreamOutputType) {
        // Audio callbacks and encoder teardown share audioQueue. Only the
        // video queue owns stopped and the compression session.
        if type == .audio {
            guard let opus = opusEncoder else { return }
            opus.appendSampleBuffer(sampleBuffer) { [weak self] opusPacket in
                self?.emitEncodedAudio(opusPacket)
            }
            return
        }
        guard type == .screen, !stopped else { return }
        if let attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, createIfNecessary: false) as? [[SCStreamFrameInfo: Any]],
           let statusRaw = attachments.first?[.status] as? Int,
           let status = SCFrameStatus(rawValue: statusRaw),
           status != .complete {
            if status == .blank || status == .suspended || status == .stopped {
                stopLocked()
            }
            return
        }
        guard let pixelBuffer = CMSampleBufferGetImageBuffer(sampleBuffer) else { return }
        lastPixelBuffer = pixelBuffer
        let pts = CMSampleBufferGetPresentationTimeStamp(sampleBuffer)
        let force = forceNextKeyframe
        forceNextKeyframe = false
        let capturedNs = captureTimeNs(presentation: pts, arrivalNs: DispatchTime.now().uptimeNanoseconds)
        encodeBufferLocked(pixelBuffer, pts: pts, capturedNs: capturedNs, forceKey: force)
    }

    private func emitEncodedAudio(_ opusData: Data) {
        guard !opusData.isEmpty else { return }
        var packet = Data(capacity: 13 + opusData.count)
        var lenBE = UInt32(opusData.count).bigEndian
        var durBE = UInt64(20_000_000).bigEndian // 20ms @ 48kHz
        let flags: UInt8 = 0x02 // bit 1 = Opus audio packet
        withUnsafeBytes(of: &lenBE) { packet.append(contentsOf: $0) }
        withUnsafeBytes(of: &durBE) { packet.append(contentsOf: $0) }
        packet.append(flags)
        packet.append(opusData)
        if !writeFramePacket(packet) {
            stop()
        }
    }

    private func encodeBufferLocked(_ pixelBuffer: CVPixelBuffer, pts: CMTime, capturedNs: UInt64, forceKey: Bool) {
        guard !stopped, compressionSession != nil else { return }
        guard let next = encodeGate.submit((pixelBuffer, pts, capturedNs), forceKey: forceKey) else { return }
        submitToEncoderLocked(next.frame.pixelBuffer, pts: next.frame.pts, capturedNs: next.frame.capturedNs, forceKey: next.forceKey)
    }

    private func encodeFinishedLocked(generation: UInt64) {
        guard !stopped, let next = encodeGate.finished(generation: generation) else { return }
        submitToEncoderLocked(next.frame.pixelBuffer, pts: next.frame.pts, capturedNs: next.frame.capturedNs, forceKey: next.forceKey)
    }

    private func submitToEncoderLocked(_ pixelBuffer: CVPixelBuffer, pts: CMTime, capturedNs: UInt64, forceKey: Bool) {
        guard let session = compressionSession else { return }
        let generation = encodeGate.generation
        let nowNs = DispatchTime.now().uptimeNanoseconds
        let defaultDurNs = UInt64(1_000_000_000 / max(targetFPS, 1))
        var durNs = defaultDurNs
        if lastEncodeUptimeNs > 0 && nowNs > lastEncodeUptimeNs {
            let delta = nowNs - lastEncodeUptimeNs
            durNs = min(max(delta, 4_000_000), 250_000_000)
        }
        lastEncodeUptimeNs = nowNs

        let frameProps: CFDictionary? = forceKey
            ? ([kVTEncodeFrameOptionKey_ForceKeyFrame: true] as CFDictionary)
            : nil
        let frameDur = CMTime(value: 1, timescale: CMTimeScale(targetFPS))

        let status = VTCompressionSessionEncodeFrame(
            session,
            imageBuffer: pixelBuffer,
            presentationTimeStamp: pts,
            duration: frameDur,
            frameProperties: frameProps,
            infoFlagsOut: nil
        ) { [weak self] encodeStatus, infoFlags, sampleBuffer in
            guard let self else { return }
            self.queue.async { [weak self] in self?.encodeFinishedLocked(generation: generation) }
            if encodeStatus == noErr, infoFlags.contains(.frameDropped) {
                if forceKey {
                    self.queue.async { [weak self] in self?.forceNextKeyframe = true }
                }
                return
            }
            guard encodeStatus == noErr, let sbuf = sampleBuffer, CMSampleBufferDataIsReady(sbuf) else { return }
            self.emitEncodedSample(sbuf, durationNs: durNs, capturedNs: capturedNs)
        }
        if status != noErr {
            stopLocked()
        }
    }

    private func emitEncodedSample(_ sampleBuffer: CMSampleBuffer, durationNs: UInt64, capturedNs: UInt64) {
        var isKeyFrame = true
        if let attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, createIfNecessary: false) as? [[CFString: Any]],
           let first = attachments.first,
           let notSync = first[kCMSampleAttachmentKey_NotSync] as? Bool {
            isKeyFrame = !notSync
        }

        var annexB = Data()
        let startCode: [UInt8] = [0x00, 0x00, 0x00, 0x01]

        var nalHeaderLen: Int32 = 4
        if let fmtDesc = CMSampleBufferGetFormatDescription(sampleBuffer) {
            var paramCount = 0
            let getParameterSet = isHEVC
                ? CMVideoFormatDescriptionGetHEVCParameterSetAtIndex
                : CMVideoFormatDescriptionGetH264ParameterSetAtIndex
            _ = getParameterSet(
                fmtDesc,
                0, nil, nil, &paramCount, &nalHeaderLen
            )
            if isKeyFrame && paramCount > 0 {
                for idx in 0..<paramCount {
                    var ptr: UnsafePointer<UInt8>?
                    var size = 0
                    let st = getParameterSet(
                        fmtDesc,
                        idx, &ptr, &size, nil, nil
                    )
                    if st == noErr, let p = ptr, size > 0 {
                        annexB.append(contentsOf: startCode)
                        annexB.append(p, count: size)
                    }
                }
            }
        }

        guard let blockBuf = CMSampleBufferGetDataBuffer(sampleBuffer) else { return }
        let totalLen = CMBlockBufferGetDataLength(blockBuf)
        guard totalLen > 0 else { return }

        var rawData = Data(count: totalLen)
        let copyStatus = rawData.withUnsafeMutableBytes { dst -> OSStatus in
            guard let base = dst.baseAddress else { return kCMBlockBufferBadLengthParameterErr }
            return CMBlockBufferCopyDataBytes(blockBuf, atOffset: 0, dataLength: totalLen, destination: base)
        }
        guard copyStatus == noErr else { return }

        let hdrLen = max(Int(nalHeaderLen), 1)
        var offset = 0
        rawData.withUnsafeBytes { raw in
            guard let bytes = raw.bindMemory(to: UInt8.self).baseAddress else { return }
            while offset + hdrLen <= totalLen {
                var nalLen = 0
                for b in 0..<hdrLen {
                    nalLen = (nalLen << 8) | Int(bytes[offset + b])
                }
                offset += hdrLen
                if nalLen <= 0 || offset + nalLen > totalLen { break }
                annexB.append(contentsOf: startCode)
                annexB.append(bytes.advanced(by: offset), count: nalLen)
                offset += nalLen
            }
        }
        guard !annexB.isEmpty else { return }

        var latencyNs: UInt64?
        if frameTiming {
            let nowNs = DispatchTime.now().uptimeNanoseconds
            if nowNs >= capturedNs { latencyNs = nowNs - capturedNs }
        }
        var packet = captureFrameHeader(
            length: annexB.count, durationNs: durationNs, keyFrame: isKeyFrame, encodeLatencyNs: latencyNs)
        packet.append(annexB)

        if !writeFramePacket(packet) {
            stop()
        }
    }
}

final class NativeCaptureSocketServer {
    private let policy = CaptureSessionPolicy()
    private let socketPath: String
    private var listenFD: Int32 = -1
    private var running = false
    private let sessionLock = NSLock()
    private var activeSession: ScreenKitVideoSession?
    private let displayCacheLock = NSLock()
    private var cachedActiveDisplayIDs: [CGDirectDisplayID] = []
    private var cachedVisibleDisplayIDs: Set<CGDirectDisplayID> = []
    private var cachedVisibleDisplaysAt: Date = .distantPast
    private let displayCacheTTL: TimeInterval = 10.0

    init(socketPath: String) {
        self.socketPath = socketPath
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
        stopActiveSession()
        if listenFD >= 0 {
            Darwin.close(listenFD)
            listenFD = -1
        }
        unlink(socketPath)
    }

    private func stopActiveSession() {
        sessionLock.lock()
        let prev = activeSession
        activeSession = nil
        sessionLock.unlock()
        prev?.stop()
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

    private func readCommandLine(_ fd: Int32) -> Data? {
        var buf = Data()
        var chunk = [UInt8](repeating: 0, count: 1024)
        while buf.count < 8192 {
            let n = Darwin.read(fd, &chunk, chunk.count)
            if n <= 0 { break }
            buf.append(chunk, count: n)
            if let nl = buf.firstIndex(of: 0x0A) {
                return buf.subdata(in: 0..<nl)
            }
        }
        return buf.isEmpty ? nil : buf
    }

    private func sendJSONLine(_ fd: Int32, _ text: String) {
        _ = writeAllFD(fd, Data((text + "\n").utf8))
    }

    #if TAILASSIST_RUNTIME_TEST
    fileprivate func testLockedCaptureCommand() {
        // Exercise the actual line parser, reply and EOF with no listener.
        for (ttl, ok) in [("15000", true), ("15001", false), ("true", false), ("0", true)] {
            var pair = [Int32](repeating: -1, count: 2)
            precondition(Darwin.socketpair(AF_UNIX, SOCK_STREAM, 0, &pair) == 0)
            defer { Darwin.close(pair[0]) }
            let line = "{\"kind\":\"locked_capture\",\"ttl_ms\":\(ttl)}\n"
            precondition(writeAllFD(pair[0], Data(line.utf8)))
            handleClient(pair[1])
            var bytes = [UInt8](repeating: 0, count: 64)
            let count = Darwin.recv(pair[0], &bytes, bytes.count, MSG_DONTWAIT)
            precondition(count > 0 && String(decoding: bytes.prefix(count), as: UTF8.self) == "{\"ok\":\(ok)}\n")
            precondition(Darwin.recv(pair[0], &bytes, bytes.count, MSG_DONTWAIT) == 0)
            precondition(policy.allows(.locked) == (ttl != "0"))
        }
    }
    #endif

    private func handleClient(_ fd: Int32) {
        guard let line = readCommandLine(fd),
              let cmd = try? JSONDecoder().decode(CaptureBridgeCommand.self, from: line) else {
            Darwin.close(fd)
            return
        }

        switch cmd.kind {
        case "probe_screen":
            let ready = CGPreflightScreenCaptureAccess()
            sendJSONLine(fd, ready ? "{\"screen_ready\":true}" : "{\"screen_ready\":false}")
            Darwin.close(fd)

        case "request_screen":
            let ready = HostPermission.screenRecording.requestFromBridge()
            displayCacheLock.lock()
            cachedVisibleDisplaysAt = .distantPast
            cachedVisibleDisplayIDs.removeAll()
            displayCacheLock.unlock()
            sendJSONLine(fd, ready ? "{\"screen_ready\":true}" : "{\"screen_ready\":false}")
            Darwin.close(fd)

        case "list_displays":
            func reply(_ snapshot: BridgeDisplaySnapshot) {
                defer { Darwin.close(fd) }
                if let data = try? JSONEncoder().encode(snapshot) {
                    self.sendJSONLine(fd, String(decoding: data, as: UTF8.self))
                }
            }
            if let blocker = self.policy.displayCaptureBlocker() {
                displayCacheLock.lock()
                cachedVisibleDisplaysAt = .distantPast
                displayCacheLock.unlock()
                reply(BridgeDisplaySnapshot(state: blocker))
                return
            }
            guard let active = enumerateBridgeDisplays() else {
                reply(BridgeDisplaySnapshot(state: "probe_failed"))
                return
            }
            if active.isEmpty {
                reply(BridgeDisplaySnapshot(state: "no_display"))
                return
            }
            let activeIDs = active.map { $0.1 }
            let now = Date()
            displayCacheLock.lock()
            let cacheHit = (activeIDs == cachedActiveDisplayIDs) &&
                !cachedVisibleDisplayIDs.isEmpty &&
                now.timeIntervalSince(cachedVisibleDisplaysAt) < displayCacheTTL
            let cachedVisible = cachedVisibleDisplayIDs
            displayCacheLock.unlock()
            if cacheHit {
                let displays = active.filter { cachedVisible.contains($0.1) }.map { $0.0 }
                if !displays.isEmpty {
                    reply(BridgeDisplaySnapshot(state: "ready", displays: displays))
                    return
                }
            }
            SCShareableContent.getExcludingDesktopWindows(false, onScreenWindowsOnly: true) { content, error in
                if let blocker = self.policy.displayCaptureBlocker() {
                    reply(BridgeDisplaySnapshot(state: blocker))
                    return
                }
                guard error == nil, let content else {
                    reply(BridgeDisplaySnapshot(state: "probe_failed"))
                    return
                }
                let visible = Set(content.displays.map { $0.displayID })
                let displays = active.filter { visible.contains($0.1) }.map { $0.0 }
                if !displays.isEmpty {
                    self.displayCacheLock.lock()
                    self.cachedActiveDisplayIDs = activeIDs
                    self.cachedVisibleDisplayIDs = visible
                    self.cachedVisibleDisplaysAt = Date()
                    self.displayCacheLock.unlock()
                }
                reply(BridgeDisplaySnapshot(state: displays.isEmpty ? "no_display" : "ready", displays: displays))
            }

        case "locked_capture":
            let ok = policy.setLockedCapture(line)
            sendJSONLine(fd, ok ? "{\"ok\":true}" : "{\"ok\":false}")
            Darwin.close(fd)

        case "keyframe":
            sessionLock.lock()
            let cur = activeSession
            sessionLock.unlock()
            cur?.requestKeyframe()
            sendJSONLine(fd, "{\"ok\":true}")
            Darwin.close(fd)

        case "set_cursor_visible":
            sessionLock.lock()
            let cur = activeSession
            sessionLock.unlock()
            cur?.setShowCursor(cmd.show_cursor ?? true)
            sendJSONLine(fd, "{\"ok\":true}")
            Darwin.close(fd)

        case "tune":
            sessionLock.lock()
            let cur = activeSession
            sessionLock.unlock()
            if let cur {
                cur.tune(
                    fps: cmd.fps ?? 60,
                    bitrateKbps: cmd.bitrate_kbps ?? 12000,
                    maxWidth: cmd.max_width,
                    maxHeight: cmd.max_height
                )
                sendJSONLine(fd, "{\"ok\":true}")
            } else {
                sendJSONLine(fd, "{\"ok\":false,\"error\":\"no active session\"}")
            }
            Darwin.close(fd)

        case "stop":
            stopActiveSession()
            sendJSONLine(fd, "{\"ok\":true}")
            Darwin.close(fd)

        case "start":
            guard self.policy.displayCaptureBlocker() == nil, let allDisplays = enumerateBridgeDisplays() else {
                sendJSONLine(fd, "{\"ok\":false,\"error\":\"Selected display requires an active user session and Screen Recording permission\"}")
                Darwin.close(fd)
                return
            }
            let requested = cmd.display_id ?? "primary"
            let wantsMain = requested == "primary" || requested == "display-0"
            guard let target = allDisplays.first(where: { wantsMain ? $0.0.primary : $0.0.id == requested }) else {
                sendJSONLine(fd, "{\"ok\":false,\"error\":\"Selected display is no longer active\"}")
                Darwin.close(fd)
                return
            }
            stopActiveSession()
            let fps = cmd.fps ?? 60
            let maxW = cmd.max_width ?? 3840
            let maxH = cmd.max_height ?? 2160
            let bitrate = cmd.bitrate_kbps ?? 12000
            let hdr = cmd.hdr ?? false
            let audioEnabled = cmd.audio_enabled ?? true
            let excludeSelfAudio = cmd.exclude_self_audio ?? true
            let showCursor = cmd.show_cursor ?? true

            var sessionRef: ScreenKitVideoSession?
            let session = ScreenKitVideoSession(
                policy: policy,
                clientFD: fd,
                displayID: target.1,
                displayIdentity: target.0.id,
                fps: fps,
                maxWidth: maxW,
                maxHeight: maxH,
                bitrateKbps: bitrate,
                codec: cmd.codec ?? "h264",
                hdr: hdr,
                chroma444: cmd.chroma_444 ?? false,
                captureAudio: audioEnabled,
                excludeSelfAudio: excludeSelfAudio,
                showCursor: showCursor,
                frameTiming: cmd.frame_timing ?? false,
                onStopped: { [weak self] in
                    guard let self else { return }
                    self.sessionLock.lock()
                    if let ref = sessionRef, self.activeSession === ref {
                        self.activeSession = nil
                    }
                    self.sessionLock.unlock()
                }
            )
            sessionRef = session
            sessionLock.lock()
            activeSession = session
            sessionLock.unlock()

            session.start { [weak self] result in
                switch result {
                case .success(let (w, h, actualFPS, audioOK)):
                    _ = session.sendControlHeader("{\"ok\":true,\"width\":\(w),\"height\":\(h),\"fps\":\(actualFPS),\"audio\":\(audioOK ? "true" : "false"),\"codec\":\"\(session.videoCodec)\",\"hdr\":\(session.isHDR ? "true" : "false"),\"chroma_444\":\(session.isChroma444 ? "true" : "false")}\n")
                case .failure(let err):
                    let escaped = err.localizedDescription
                        .replacingOccurrences(of: "\\", with: "\\\\")
                        .replacingOccurrences(of: "\"", with: "\\\"")
                        .replacingOccurrences(of: "\n", with: " ")
                    _ = session.sendControlHeader("{\"ok\":false,\"error\":\"\(escaped)\"}\n")
                    session.stop()
                }
                _ = self
            }

        default:
            sendJSONLine(fd, "{\"ok\":false,\"error\":\"unknown command\"}")
            Darwin.close(fd)
        }
    }
}
