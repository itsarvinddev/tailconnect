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
    let audio_enabled: Bool?
    let exclude_self_audio: Bool?
    let show_cursor: Bool?
}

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

private func enumerateBridgeDisplays() -> [(BridgeDisplayInfo, CGDirectDisplayID)] {
    let mainID = CGMainDisplayID()
    var activeCount: UInt32 = 0
    CGGetOnlineDisplayList(0, nil, &activeCount)
    var ids = [CGDirectDisplayID](repeating: 0, count: Int(max(activeCount, 1)))
    if activeCount > 0 {
        CGGetOnlineDisplayList(activeCount, &ids, &activeCount)
    } else {
        ids = [mainID]
        activeCount = 1
    }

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
        if CGDisplayIsActive(did) == 0 && did != mainID { continue }
        rawList.append((did, did == mainID))
    }
    if rawList.isEmpty {
        rawList.append((mainID, true))
    }
    // Primary display always comes first as display-0.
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
            id: "display-\(idx)",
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
    private final class FeedBox {
        var ptr: UnsafeMutableRawPointer?
        var byteSize: UInt32 = 0
        var fed = false
    }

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
        var bitrate: UInt32 = 96_000
        _ = AudioConverterSetProperty(c, kAudioConverterEncodeBitRate, UInt32(MemoryLayout<UInt32>.size), &bitrate)
        converter = c
        pcmRing.reserveCapacity(framesPerPacket * channels * 4)
    }

    deinit {
        dispose()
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
        guard numFrames > 0, asbd.mFormatID == kAudioFormatLinearPCM, (asbd.mFormatFlags & kAudioFormatFlagIsFloat) != 0 else {
            return
        }

        // Allocate sufficient space for up to 2 AudioBuffers (planar stereo or interleaved).
        let maxBuffers = max(Int(asbd.mChannelsPerFrame), 2)
        let listSize = MemoryLayout<AudioBufferList>.size + max(0, maxBuffers - 1) * MemoryLayout<AudioBuffer>.size
        let rawList = UnsafeMutableRawPointer.allocate(byteCount: listSize, alignment: MemoryLayout<AudioBufferList>.alignment)
        defer { rawList.deallocate() }
        let ablPtr = rawList.bindMemory(to: AudioBufferList.self, capacity: 1)

        var blockBuf: CMBlockBuffer?
        let status = CMSampleBufferGetAudioBufferListWithRetainedBlockBuffer(
            sampleBuffer,
            bufferListSizeNeededOut: nil,
            bufferListOut: ablPtr,
            bufferListSize: listSize,
            blockBufferAllocator: nil,
            blockBufferMemoryAllocator: nil,
            flags: kCMSampleBufferFlag_AudioBufferList_Assure16ByteAlignment,
            blockBufferOut: &blockBuf
        )
        guard status == noErr else { return }

        let buffers = UnsafeMutableAudioBufferListPointer(ablPtr)
        let isNonInterleaved = (asbd.mFormatFlags & kAudioFormatFlagIsNonInterleaved) != 0
        if isNonInterleaved {
            guard let buf0 = buffers.first, let raw0 = buf0.mData else { return }
            let left = raw0.bindMemory(to: Float.self, capacity: numFrames)
            let right: UnsafeMutablePointer<Float>
            if buffers.count >= 2, let raw1 = buffers[1].mData {
                right = raw1.bindMemory(to: Float.self, capacity: numFrames)
            } else {
                right = left
            }
            for i in 0..<numFrames {
                pcmRing.append(left[i])
                pcmRing.append(right[i])
            }
        } else {
            guard let buf0 = buffers.first, let raw0 = buf0.mData else { return }
            let ch = max(Int(asbd.mChannelsPerFrame), 1)
            let floats = raw0.bindMemory(to: Float.self, capacity: numFrames * ch)
            if ch >= 2 {
                for i in 0..<numFrames {
                    pcmRing.append(floats[i * ch])
                    pcmRing.append(floats[i * ch + 1])
                }
            } else {
                for i in 0..<numFrames {
                    let v = floats[i]
                    pcmRing.append(v)
                    pcmRing.append(v)
                }
            }
        }

        let neededFloats = framesPerPacket * channels
        // Cap ring backlog at ~200ms so audio never drifts behind live video.
        if pcmRing.count > neededFloats * 10 {
            pcmRing.removeFirst(pcmRing.count - neededFloats * 2)
        }

        while pcmRing.count >= neededFloats {
            let chunk = Array(pcmRing.prefix(neededFloats))
            pcmRing.removeFirst(neededFloats)
            if let opus = encodeChunk(chunk) {
                onPacket(opus)
            }
        }
    }

    private func encodeChunk(_ chunk: [Float]) -> Data? {
        guard let conv = converter else { return nil }
        var local = chunk
        let box = FeedBox()
        var outDesc = AudioStreamPacketDescription()
        var outPackets: UInt32 = 1
        let byteLen = local.count * MemoryLayout<Float>.size

        let st: OSStatus = local.withUnsafeMutableBytes { inRaw in
            box.ptr = inRaw.baseAddress
            box.byteSize = UInt32(byteLen)
            box.fed = false
            let userData = Unmanaged.passUnretained(box).toOpaque()

            return outBuf.withUnsafeMutableBytes { outRaw in
                var outABL = AudioBufferList(
                    mNumberBuffers: 1,
                    mBuffers: AudioBuffer(
                        mNumberChannels: 2,
                        mDataByteSize: UInt32(outRaw.count),
                        mData: outRaw.baseAddress
                    )
                )
                let proc: AudioConverterComplexInputDataProc = { _, ioNumberDataPackets, ioData, _, inUserData in
                    guard let inUserData else {
                        ioNumberDataPackets.pointee = 0
                        return noErr
                    }
                    let fb = Unmanaged<FeedBox>.fromOpaque(inUserData).takeUnretainedValue()
                    if fb.fed || fb.ptr == nil {
                        ioNumberDataPackets.pointee = 0
                        return noErr
                    }
                    fb.fed = true
                    ioNumberDataPackets.pointee = 960
                    ioData.pointee.mNumberBuffers = 1
                    ioData.pointee.mBuffers.mNumberChannels = 2
                    ioData.pointee.mBuffers.mDataByteSize = fb.byteSize
                    ioData.pointee.mBuffers.mData = fb.ptr
                    return noErr
                }
                return AudioConverterFillComplexBuffer(conv, proc, userData, &outPackets, &outABL, &outDesc)
            }
        }
        guard st == noErr, outPackets > 0, outDesc.mDataByteSize > 0 else { return nil }
        let start = Int(outDesc.mStartOffset)
        let size = Int(outDesc.mDataByteSize)
        guard start >= 0, start + size <= outBuf.count else { return nil }
        return Data(outBuf[start..<(start + size)])
    }
}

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
    private let clientFD: Int32
    private var fdClosed = false
    private var headerSent = false
    private let targetDisplayID: CGDirectDisplayID
    private(set) var videoCodec: String
    private(set) var isHDR: Bool
    private var targetFPS: Int
    private var maxWidth: Int
    private var maxHeight: Int
    private var nativeWidth: Int = 1920
    private var nativeHeight: Int = 1080
    private var bitrateKbps: Int
    private let captureAudio: Bool
    private let excludeSelfAudio: Bool
    private var showCursor: Bool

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
    private var idleKeepaliveTimer: DispatchSourceTimer?
    private var outWidth: Int = 1920
    private var outHeight: Int = 1080
    private var audioActive = false
    private var onStopped: (() -> Void)?

    private var isHEVC: Bool {
        return videoCodec == "h265" || videoCodec == "h265_hdr"
    }

    init(
        clientFD: Int32,
        displayID: CGDirectDisplayID,
        fps: Int,
        maxWidth: Int,
        maxHeight: Int,
        bitrateKbps: Int,
        codec: String,
        hdr: Bool,
        captureAudio: Bool,
        excludeSelfAudio: Bool,
        showCursor: Bool,
        onStopped: @escaping () -> Void
    ) {
        self.clientFD = clientFD
        self.targetDisplayID = displayID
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
        self.targetFPS = max(5, min(fps, 120))
        self.maxWidth = max(640, min(maxWidth > 0 ? maxWidth : 3840, 7680))
        self.maxHeight = max(360, min(maxHeight > 0 ? maxHeight : 2160, 4320))
        self.bitrateKbps = max(300, min(bitrateKbps, 40000))
        self.captureAudio = captureAudio
        self.excludeSelfAudio = excludeSelfAudio
        self.showCursor = showCursor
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
            guard let self else { return }
            if let err {
                completion(.failure(err))
                return
            }
            guard let content else {
                completion(.failure(NSError(domain: "TailAssistCapture", code: 1, userInfo: [NSLocalizedDescriptionKey: "ScreenCaptureKit returned empty shareable content"])))
                return
            }
            guard let chosen = content.displays.first(where: { $0.displayID == self.targetDisplayID }) else {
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
                    cfg.pixelFormat = kCVPixelFormatType_420YpCbCr10BiPlanarVideoRange
                    cfg.colorSpaceName = CGColorSpace.itur_2100_PQ
                    if #available(macOS 15.0, *) {
                        cfg.captureDynamicRange = .hdrCanonicalDisplay
                    }
                } else {
                    cfg.pixelFormat = kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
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
                    if let startErr {
                        self.stop()
                        completion(.failure(startErr))
                        return
                    }
                    self.queue.async { [weak self] in
                        guard let self, !self.stopped else { return }
                        self.forceNextKeyframe = true
                        self.installOverlayWindowsObserverLocked()
                        self.startIdleKeepaliveLocked()
                        if OverlayWindowRegistry.shared.activeWindowNumbers() != initialExcludedIDs {
                            self.refreshContentFilterLocked(retryIfMissing: true)
                        }
                    }
                    completion(.success((w, h, self.targetFPS, self.audioActive)))
                }
            } catch {
                self.stop()
                completion(.failure(error))
            }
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
            if effectiveHDR {
                let profileStatus = VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_HEVC_Main10_AutoLevel)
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
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_HEVC_Main_AutoLevel)
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ColorPrimaries, value: kCVImageBufferColorPrimaries_ITU_R_709_2)
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_TransferFunction, value: kCVImageBufferTransferFunction_ITU_R_709_2)
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_YCbCrMatrix, value: kCVImageBufferYCbCrMatrix_ITU_R_709_2)
            } else {
                // Use a stream decodable by every negotiated Baseline/High receiver;
                // profile changes require a separate global encoder compatibility check.
                if VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel) != noErr {
                    VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_H264_Baseline_AutoLevel)
                }
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ColorPrimaries, value: kCVImageBufferColorPrimaries_ITU_R_709_2)
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_TransferFunction, value: kCVImageBufferTransferFunction_ITU_R_709_2)
                VTSessionSetProperty(session, key: kVTCompressionPropertyKey_YCbCrMatrix, value: kCVImageBufferYCbCrMatrix_ITU_R_709_2)
            }
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ExpectedFrameRate, value: NSNumber(value: targetFPS))
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameInterval, value: NSNumber(value: min(max(targetFPS, 30), 120)))
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameIntervalDuration, value: NSNumber(value: 1.5))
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
                self.encodeBufferLocked(buf, pts: nowPts, forceKey: true)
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
                    VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameInterval, value: NSNumber(value: min(max(clampedFPS, 30), 120)))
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
        timer.setEventHandler { [weak self] in
            guard let self, !self.stopped, let buf = self.lastPixelBuffer else { return }
            let nowNs = DispatchTime.now().uptimeNanoseconds
            let floorFPS = max(5, min(self.targetFPS, 30))
            let idleGapNs = UInt64(1_000_000_000 / floorFPS)
            if self.lastEncodeUptimeNs > 0 && nowNs > self.lastEncodeUptimeNs && (nowNs - self.lastEncodeUptimeNs) >= idleGapNs {
                let nowPts = CMClockGetTime(CMClockGetHostTimeClock())
                self.encodeBufferLocked(buf, pts: nowPts, forceKey: false)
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
        return writeAllFD(clientFD, packet)
    }

    func stream(_ stream: SCStream, didStopWithError error: Error) {
        queue.async { [weak self] in
            self?.stopLocked()
        }
    }

    func stream(_ stream: SCStream, didOutputSampleBuffer sampleBuffer: CMSampleBuffer, of type: SCStreamOutputType) {
        guard !stopped else { return }
        if type == .audio {
            guard let opus = opusEncoder else { return }
            opus.appendSampleBuffer(sampleBuffer) { [weak self] opusPacket in
                self?.emitEncodedAudio(opusPacket)
            }
            return
        }
        guard type == .screen else { return }
        if let attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, createIfNecessary: false) as? [[SCStreamFrameInfo: Any]],
           let statusRaw = attachments.first?[.status] as? Int,
           let status = SCFrameStatus(rawValue: statusRaw),
           status != .complete {
            return
        }
        guard let pixelBuffer = CMSampleBufferGetImageBuffer(sampleBuffer) else { return }
        lastPixelBuffer = pixelBuffer
        let pts = CMSampleBufferGetPresentationTimeStamp(sampleBuffer)
        let force = forceNextKeyframe
        forceNextKeyframe = false
        encodeBufferLocked(pixelBuffer, pts: pts, forceKey: force)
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

    private func encodeBufferLocked(_ pixelBuffer: CVPixelBuffer, pts: CMTime, forceKey: Bool) {
        guard !stopped, let session = compressionSession else { return }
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
            if encodeStatus == noErr, infoFlags.contains(.frameDropped) {
                if forceKey {
                    self.queue.async { [weak self] in self?.forceNextKeyframe = true }
                }
                return
            }
            guard encodeStatus == noErr, let sbuf = sampleBuffer, CMSampleBufferDataIsReady(sbuf) else { return }
            self.emitEncodedSample(sbuf, durationNs: durNs)
        }
        if status != noErr {
            stopLocked()
        }
    }

    private func emitEncodedSample(_ sampleBuffer: CMSampleBuffer, durationNs: UInt64) {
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

        var packet = Data(capacity: 13 + annexB.count)
        var lenBE = UInt32(annexB.count).bigEndian
        var durBE = durationNs.bigEndian
        let flags: UInt8 = isKeyFrame ? 0x01 : 0x00
        withUnsafeBytes(of: &lenBE) { packet.append(contentsOf: $0) }
        withUnsafeBytes(of: &durBE) { packet.append(contentsOf: $0) }
        packet.append(flags)
        packet.append(annexB)

        if !writeFramePacket(packet) {
            stop()
        }
    }
}

final class NativeCaptureSocketServer {
    private let socketPath: String
    private var listenFD: Int32 = -1
    private var running = false
    private let sessionLock = NSLock()
    private var activeSession: ScreenKitVideoSession?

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
            var ready = CGPreflightScreenCaptureAccess()
            if !ready {
                resetOwnStaleTCCEntry(service: "ScreenCapture")
                Thread.sleep(forTimeInterval: 0.12)
                let sem = DispatchSemaphore(value: 0)
                DispatchQueue.main.async {
                    // ScreenCaptureKit content query reliably registers TailAssist.app
                    // in System Settings -> Screen & System Audio Recording on macOS 15+.
                    SCShareableContent.getExcludingDesktopWindows(false, onScreenWindowsOnly: true) { _, _ in }
                    ready = CGRequestScreenCaptureAccess()
                    sem.signal()
                }
                _ = sem.wait(timeout: .now() + 2.0)
            }
            sendJSONLine(fd, ready ? "{\"screen_ready\":true}" : "{\"screen_ready\":false}")
            Darwin.close(fd)

        case "list_displays":
            let displays = enumerateBridgeDisplays().map { $0.0 }
            let payload: [String: [BridgeDisplayInfo]] = ["displays": displays]
            if let encoded = try? JSONEncoder().encode(payload),
               let str = String(data: encoded, encoding: .utf8) {
                sendJSONLine(fd, str)
            } else {
                sendJSONLine(fd, "{\"displays\":[]}")
            }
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
            let allDisplays = enumerateBridgeDisplays()
            let requested = cmd.display_id == "primary" ? "display-0" : (cmd.display_id ?? "display-0")
            guard let targetCGID = allDisplays.first(where: { $0.0.id == requested })?.1 else {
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
                clientFD: fd,
                displayID: targetCGID,
                fps: fps,
                maxWidth: maxW,
                maxHeight: maxH,
                bitrateKbps: bitrate,
                codec: cmd.codec ?? "h264",
                hdr: hdr,
                captureAudio: audioEnabled,
                excludeSelfAudio: excludeSelfAudio,
                showCursor: showCursor,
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
                    _ = session.sendControlHeader("{\"ok\":true,\"width\":\(w),\"height\":\(h),\"fps\":\(actualFPS),\"audio\":\(audioOK ? "true" : "false"),\"codec\":\"\(session.videoCodec)\",\"hdr\":\(session.isHDR ? "true" : "false")}\n")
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
