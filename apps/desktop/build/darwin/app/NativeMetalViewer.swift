import Cocoa
import CoreMedia
import CoreVideo
import Darwin
import Foundation
import Metal
import QuartzCore
import simd
import VideoToolbox

// MARK: - Native Zero-Copy VideoToolbox + Metal Viewer Plane (macOS)
//
// Decodes H.264 High, HEVC Main/Main10 HDR, and HEVC 4:4:4 Annex-B access units
// directly on Apple Silicon / Intel Media Engine via VTDecompressionSession and
// presents the decoded IOSurface-backed CVPixelBuffer onto a CAMetalLayer via
// CVMetalTextureCache with zero CPU pixel copies and zero WebKit jitter buffer.
//
// Sits directly underneath a transparent WKWebView inside the session NSWindow
// so React keeps rendering the control dock, chat, annotations, and overlays
// while the remote screen runs on a native low-latency GPU plane.

struct TAWFViewerFrameHeader {
    let codecID: UInt8      // 1 = H.264, 2 = HEVC, 3 = AV1
    let flags: UInt8        // bit 0 = keyframe, bit 1 = HDR10, bit 2 = chroma 4:4:4
    let encodeLatencyUs: UInt32
    let durationUs: UInt32
    let payloadLength: UInt32

    var isKeyframe: Bool { (flags & 0x01) != 0 }
    var isHDR: Bool { (flags & 0x02) != 0 }
    var isChroma444: Bool { (flags & 0x04) != 0 }

    static let byteSize = 16
    static let maxPayload: UInt32 = 8 * 1024 * 1024

    static func parse(_ data: Data) -> TAWFViewerFrameHeader? {
        guard data.count >= byteSize else { return nil }
        return data.withUnsafeBytes { raw -> TAWFViewerFrameHeader? in
            let p = raw.bindMemory(to: UInt8.self)
            guard p[0] == 0x54, p[1] == 0x41, p[2] == 0x57, p[3] == 0x46 else { return nil } // "TAWF"
            let codec = p[4]
            guard codec == 1 || codec == 2 || codec == 3 else { return nil }
            let flags = p[5]
            let latUnits = (UInt32(p[6]) << 8) | UInt32(p[7])
            let durUs = (UInt32(p[8]) << 24) | (UInt32(p[9]) << 16) | (UInt32(p[10]) << 8) | UInt32(p[11])
            let len = (UInt32(p[12]) << 24) | (UInt32(p[13]) << 16) | (UInt32(p[14]) << 8) | UInt32(p[15])
            guard len > 0 && len <= maxPayload else { return nil }
            return TAWFViewerFrameHeader(
                codecID: codec,
                flags: flags,
                encodeLatencyUs: latUnits * 100,
                durationUs: durUs,
                payloadLength: len
            )
        }
    }
}

/// Splits an Annex-B bitstream into raw NAL unit byte slices (stripped of 3/4-byte start codes).
func splitAnnexBNALUnits(_ data: Data) -> [Data] {
    var units: [Data] = []
    let count = data.count
    guard count >= 4 else { return units }
    data.withUnsafeBytes { raw in
        guard let ptr = raw.bindMemory(to: UInt8.self).baseAddress else { return }
        var i = 0
        var nalStart = -1
        while i < count {
            var scLen = 0
            if i + 3 <= count && ptr[i] == 0 && ptr[i + 1] == 0 {
                if ptr[i + 2] == 1 {
                    scLen = 3
                } else if i + 4 <= count && ptr[i + 2] == 0 && ptr[i + 3] == 1 {
                    scLen = 4
                }
            }
            if scLen > 0 {
                if nalStart >= 0 && i > nalStart {
                    units.append(Data(bytes: ptr.advanced(by: nalStart), count: i - nalStart))
                }
                i += scLen
                nalStart = i
            } else {
                i += 1
            }
        }
        if nalStart >= 0 && count > nalStart {
            units.append(Data(bytes: ptr.advanced(by: nalStart), count: count - nalStart))
        }
    }
    return units
}

/// Packs non-parameter NAL units into length-prefixed AVCC/HVCC format for VideoToolbox.
func packLengthPrefixedNALs(_ nals: [Data]) -> Data {
    var total = 0
    for n in nals { total += 4 + n.count }
    var out = Data(capacity: total)
    for n in nals {
        var lenBE = UInt32(n.count).bigEndian
        withUnsafeBytes(of: &lenBE) { out.append(contentsOf: $0) }
        out.append(n)
    }
    return out
}

// Embedded Metal shader converting bi-planar YCbCr (NV12 8-bit, P010 10-bit,
// or 4:4:4 bi-planar) directly to linear/sRGB on the GPU with zero CPU copies.
private let kMetalYCbCrShaderSource = """
#include <metal_stdlib>
using namespace metal;

struct VertexOut {
    float4 position [[position]];
    float2 texCoord;
};

struct DisplayUniforms {
    float4x4 colorMatrix;
    float3 offset;
    float aspectScaleX;
    float aspectScaleY;
    uint isHDR;
};

vertex VertexOut tcVideoVertex(uint vid [[vertex_id]], constant DisplayUniforms &u [[buffer(0)]]) {
    const float2 pos[4] = {
        float2(-1.0, -1.0),
        float2( 1.0, -1.0),
        float2(-1.0,  1.0),
        float2( 1.0,  1.0)
    };
    const float2 uv[4] = {
        float2(0.0, 1.0),
        float2(1.0, 1.0),
        float2(0.0, 0.0),
        float2(1.0, 0.0)
    };
    VertexOut out;
    out.position = float4(pos[vid].x * u.aspectScaleX, pos[vid].y * u.aspectScaleY, 0.0, 1.0);
    out.texCoord = uv[vid];
    return out;
}

fragment float4 tcVideoFragment(
    VertexOut in [[stage_in]],
    texture2d<float, access::sample> yTex [[texture(0)]],
    texture2d<float, access::sample> uvTex [[texture(1)]],
    constant DisplayUniforms &u [[buffer(0)]]
) {
    constexpr sampler s(mag_filter::linear, min_filter::linear, address::clamp_to_edge);
    float y = yTex.sample(s, in.texCoord).r;
    float2 uv = uvTex.sample(s, in.texCoord).rg;
    float3 ycbcr = float3(y, uv.x, uv.y) - u.offset;
    float3 rgb = (u.colorMatrix * float4(ycbcr, 1.0)).rgb;
    return float4(saturate(rgb), 1.0);
}
"""

private struct MetalDisplayUniforms {
    var colorMatrix: simd_float4x4
    var offset: SIMD3<Float>
    var aspectScaleX: Float
    var aspectScaleY: Float
    var isHDR: UInt32
}

/// Hardware-decoded zero-copy CAMetalLayer NSView rendered beneath a transparent WKWebView.
final class NativeMetalVideoView: NSView {
    private let metalDevice: MTLDevice?
    private let commandQueue: MTLCommandQueue?
    private let pipelineState: MTLRenderPipelineState?
    private var textureCache: CVMetalTextureCache?
    private let metalLayer = CAMetalLayer()

    private var lastWidth: Int = 0
    private var lastHeight: Int = 0

    override init(frame frameRect: NSRect) {
        self.metalDevice = MTLCreateSystemDefaultDevice()
        self.commandQueue = self.metalDevice?.makeCommandQueue()
        var builtPipeline: MTLRenderPipelineState?
        if let dev = self.metalDevice,
           let library = try? dev.makeLibrary(source: kMetalYCbCrShaderSource, options: nil),
           let vfn = library.makeFunction(name: "tcVideoVertex"),
           let ffn = library.makeFunction(name: "tcVideoFragment") {
            let desc = MTLRenderPipelineDescriptor()
            desc.vertexFunction = vfn
            desc.fragmentFunction = ffn
            desc.colorAttachments[0].pixelFormat = .bgra8Unorm
            builtPipeline = try? dev.makeRenderPipelineState(descriptor: desc)
        }
        self.pipelineState = builtPipeline
        super.init(frame: frameRect)
        wantsLayer = true
        metalLayer.device = metalDevice
        metalLayer.pixelFormat = .bgra8Unorm
        metalLayer.framebufferOnly = true
        metalLayer.presentsWithTransaction = false
        if #available(macOS 10.13, *) {
            // Immediate presentation with minimal swapchain latency.
            metalLayer.displaySyncEnabled = false
        }
        metalLayer.maximumDrawableCount = 2
        layer = metalLayer
        if let dev = metalDevice {
            CVMetalTextureCacheCreate(kCFAllocatorDefault, nil, dev, nil, &textureCache)
        }
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) not supported")
    }

    override func layout() {
        super.layout()
        let scale = window?.backingScaleFactor ?? NSScreen.main?.backingScaleFactor ?? 2.0
        metalLayer.contentsScale = scale
        metalLayer.drawableSize = CGSize(width: max(1, bounds.width * scale), height: max(1, bounds.height * scale))
    }

    func present(pixelBuffer: CVPixelBuffer, isHDR: Bool) {
        guard let queue = commandQueue,
              let pipeline = pipelineState,
              let cache = textureCache else { return }

        let w = CVPixelBufferGetWidth(pixelBuffer)
        let h = CVPixelBufferGetHeight(pixelBuffer)
        guard w > 0 && h > 0 else { return }
        lastWidth = w
        lastHeight = h

        let pixFmt = CVPixelBufferGetPixelFormatType(pixelBuffer)
        let is10Bit = (pixFmt == kCVPixelFormatType_420YpCbCr10BiPlanarVideoRange ||
                       pixFmt == kCVPixelFormatType_444YpCbCr10BiPlanarVideoRange)
        let yFmt: MTLPixelFormat = is10Bit ? .r16Unorm : .r8Unorm
        let uvFmt: MTLPixelFormat = is10Bit ? .rg16Unorm : .rg8Unorm

        let yW = CVPixelBufferGetWidthOfPlane(pixelBuffer, 0)
        let yH = CVPixelBufferGetHeightOfPlane(pixelBuffer, 0)
        let uvW = CVPixelBufferGetWidthOfPlane(pixelBuffer, 1)
        let uvH = CVPixelBufferGetHeightOfPlane(pixelBuffer, 1)

        var yRef: CVMetalTexture?
        var uvRef: CVMetalTexture?
        guard CVMetalTextureCacheCreateTextureFromImage(kCFAllocatorDefault, cache, pixelBuffer, nil, yFmt, yW, yH, 0, &yRef) == kCVReturnSuccess,
              CVMetalTextureCacheCreateTextureFromImage(kCFAllocatorDefault, cache, pixelBuffer, nil, uvFmt, uvW, uvH, 1, &uvRef) == kCVReturnSuccess,
              let yTex = yRef.flatMap({ CVMetalTextureGetTexture($0) }),
              let uvTex = uvRef.flatMap({ CVMetalTextureGetTexture($0) }),
              let drawable = metalLayer.nextDrawable(),
              let cmdBuf = queue.makeCommandBuffer() else { return }

        let pass = MTLRenderPassDescriptor()
        pass.colorAttachments[0].texture = drawable.texture
        pass.colorAttachments[0].loadAction = .clear
        pass.colorAttachments[0].storeAction = .store
        pass.colorAttachments[0].clearColor = MTLClearColor(red: 0.012, green: 0.039, blue: 0.09, alpha: 1.0)

        guard let enc = cmdBuf.makeRenderCommandEncoder(descriptor: pass) else { return }
        enc.setRenderPipelineState(pipeline)
        enc.setFragmentTexture(yTex, index: 0)
        enc.setFragmentTexture(uvTex, index: 1)

        let drawW = Float(drawable.texture.width)
        let drawH = Float(drawable.texture.height)
        let videoAspect = Float(w) / Float(h)
        let viewAspect = drawW / max(1.0, drawH)
        let scaleX: Float = videoAspect < viewAspect ? (videoAspect / viewAspect) : 1.0
        let scaleY: Float = videoAspect > viewAspect ? (viewAspect / videoAspect) : 1.0

        // BT.709 video-range YCbCr -> RGB matrix.
        let bt709 = simd_float4x4(columns: (
            SIMD4<Float>(1.164384,  1.164384, 1.164384, 0),
            SIMD4<Float>(0.0,      -0.213249, 2.112402, 0),
            SIMD4<Float>(1.792741, -0.532909, 0.0,      0),
            SIMD4<Float>(0,         0,        0,        1)
        ))
        var uniforms = MetalDisplayUniforms(
            colorMatrix: bt709,
            offset: SIMD3<Float>(16.0 / 255.0, 0.5, 0.5),
            aspectScaleX: scaleX,
            aspectScaleY: scaleY,
            isHDR: isHDR ? 1 : 0
        )
        enc.setVertexBytes(&uniforms, length: MemoryLayout<MetalDisplayUniforms>.stride, index: 0)
        enc.setFragmentBytes(&uniforms, length: MemoryLayout<MetalDisplayUniforms>.stride, index: 0)
        enc.drawPrimitives(type: .triangleStrip, vertexStart: 0, vertexCount: 4)
        enc.endEncoding()

        cmdBuf.present(drawable)
        cmdBuf.commit()
    }
}

/// Hardware VideoToolbox decoder pushing decoded IOSurfaces straight to NativeMetalVideoView.
final class NativeVideoToolboxDecoder {
    private let decodeQueue = DispatchQueue(label: "dev.itsarvind.tailassist.native-decode", qos: .userInteractive)
    private weak var targetView: NativeMetalVideoView?
    private var session: VTDecompressionSession?
    private var formatDesc: CMVideoFormatDescription?
    private var activeCodecID: UInt8 = 0
    private var activeChroma444 = false
    private var activeHDR = false

    private var h264SPS: Data?
    private var h264PPS: Data?
    private var hevcVPS: Data?
    private var hevcSPS: Data?
    private var hevcPPS: Data?

    private(set) var framesDecoded: UInt64 = 0
    private(set) var lastDecodeUs: UInt64 = 0

    init(view: NativeMetalVideoView) {
        self.targetView = view
    }

    deinit {
        invalidate()
    }

    func invalidate() {
        decodeQueue.sync {
            if let s = session {
                VTDecompressionSessionInvalidate(s)
                session = nil
            }
            formatDesc = nil
        }
    }

    func enqueue(header: TAWFViewerFrameHeader, annexB: Data) {
        decodeQueue.async { [weak self] in
            self?.decodeLocked(header: header, annexB: annexB)
        }
    }

    private func decodeLocked(header: TAWFViewerFrameHeader, annexB: Data) {
        guard header.codecID == 1 || header.codecID == 2 else { return }
        let isHEVC = header.codecID == 2
        let nals = splitAnnexBNALUnits(annexB)
        guard !nals.isEmpty else { return }

        var paramsChanged = (activeCodecID != header.codecID) ||
                            (activeHDR != header.isHDR) ||
                            (activeChroma444 != header.isChroma444)
        var sliceNALs: [Data] = []
        sliceNALs.reserveCapacity(nals.count)

        for nal in nals where !nal.isEmpty {
            if isHEVC {
                let nalType = (nal[0] >> 1) & 0x3F
                switch nalType {
                case 32: if hevcVPS != nal { hevcVPS = nal; paramsChanged = true }
                case 33: if hevcSPS != nal { hevcSPS = nal; paramsChanged = true }
                case 34: if hevcPPS != nal { hevcPPS = nal; paramsChanged = true }
                default: sliceNALs.append(nal)
                }
            } else {
                let nalType = nal[0] & 0x1F
                switch nalType {
                case 7: if h264SPS != nal { h264SPS = nal; paramsChanged = true }
                case 8: if h264PPS != nal { h264PPS = nal; paramsChanged = true }
                default: sliceNALs.append(nal)
                }
            }
        }
        guard !sliceNALs.isEmpty else { return }

        if paramsChanged || session == nil {
            if !rebuildSessionLocked(codecID: header.codecID, isHDR: header.isHDR, isChroma444: header.isChroma444) {
                return
            }
        }
        guard let sess = session, let fmt = formatDesc else { return }

        let avcc = packLengthPrefixedNALs(sliceNALs)
        var blockBuf: CMBlockBuffer?
        let status = avcc.withUnsafeBytes { raw -> OSStatus in
            guard let base = raw.baseAddress else { return kCMBlockBufferBadLengthParameterErr }
            var bb: CMBlockBuffer?
            let st1 = CMBlockBufferCreateWithMemoryBlock(
                allocator: kCFAllocatorDefault, memoryBlock: nil, blockLength: avcc.count,
                blockAllocator: kCFAllocatorDefault, customBlockSource: nil,
                offsetToData: 0, dataLength: avcc.count, flags: 0, blockBufferOut: &bb
            )
            guard st1 == noErr, let buf = bb else { return st1 }
            let st2 = CMBlockBufferReplaceDataBytes(with: base, blockBuffer: buf, offsetIntoDestination: 0, dataLength: avcc.count)
            if st2 == noErr { blockBuf = buf }
            return st2
        }
        guard status == noErr, let dataBuffer = blockBuf else { return }

        var sampleBuf: CMSampleBuffer?
        var sampleSize = avcc.count
        let sbStatus = CMSampleBufferCreateReady(
            allocator: kCFAllocatorDefault, dataBuffer: dataBuffer, formatDescription: fmt,
            sampleCount: 1, sampleTimingEntryCount: 0, sampleTimingArray: nil,
            sampleSizeEntryCount: 1, sampleSizeArray: &sampleSize, sampleBufferOut: &sampleBuf
        )
        guard sbStatus == noErr, let sbuf = sampleBuf else { return }

        let t0 = DispatchTime.now().uptimeNanoseconds
        let decodeFlags: VTDecodeFrameFlags = [._EnableAsynchronousDecompression]
        let hdrFlag = header.isHDR
        VTDecompressionSessionDecodeFrame(sess, sampleBuffer: sbuf, flags: decodeFlags, infoFlagsOut: nil) { [weak self] decStatus, _, imageBuffer, _, _ in
            guard let self, decStatus == noErr, let pb = imageBuffer else { return }
            let dt = (DispatchTime.now().uptimeNanoseconds &- t0) / 1_000
            self.framesDecoded &+= 1
            self.lastDecodeUs = dt
            self.targetView?.present(pixelBuffer: pb, isHDR: hdrFlag)
        }
    }

    private func rebuildSessionLocked(codecID: UInt8, isHDR: Bool, isChroma444: Bool) -> Bool {
        var newDesc: CMVideoFormatDescription?
        let st: OSStatus
        if codecID == 2 {
            guard let vps = hevcVPS, let sps = hevcSPS, let pps = hevcPPS else { return false }
            st = vps.withUnsafeBytes { vp in
                sps.withUnsafeBytes { sp in
                    pps.withUnsafeBytes { pp in
                        let ptrs: [UnsafePointer<UInt8>] = [
                            vp.bindMemory(to: UInt8.self).baseAddress!,
                            sp.bindMemory(to: UInt8.self).baseAddress!,
                            pp.bindMemory(to: UInt8.self).baseAddress!,
                        ]
                        let sizes = [vps.count, sps.count, pps.count]
                        return CMVideoFormatDescriptionCreateFromHEVCParameterSets(
                            allocator: kCFAllocatorDefault, parameterSetCount: 3,
                            parameterSetPointers: ptrs, parameterSetSizes: sizes,
                            nalUnitHeaderLength: 4, extensions: nil, formatDescriptionOut: &newDesc
                        )
                    }
                }
            }
        } else {
            guard let sps = h264SPS, let pps = h264PPS else { return false }
            st = sps.withUnsafeBytes { sp in
                pps.withUnsafeBytes { pp in
                    let ptrs: [UnsafePointer<UInt8>] = [
                        sp.bindMemory(to: UInt8.self).baseAddress!,
                        pp.bindMemory(to: UInt8.self).baseAddress!,
                    ]
                    let sizes = [sps.count, pps.count]
                    return CMVideoFormatDescriptionCreateFromH264ParameterSets(
                        allocator: kCFAllocatorDefault, parameterSetCount: 2,
                        parameterSetPointers: ptrs, parameterSetSizes: sizes,
                        nalUnitHeaderLength: 4, formatDescriptionOut: &newDesc
                    )
                }
            }
        }
        guard st == noErr, let desc = newDesc else { return false }

        let pixFmt: OSType
        if isHDR {
            pixFmt = isChroma444 ? kCVPixelFormatType_444YpCbCr10BiPlanarVideoRange : kCVPixelFormatType_420YpCbCr10BiPlanarVideoRange
        } else {
            pixFmt = isChroma444 ? kCVPixelFormatType_444YpCbCr8BiPlanarVideoRange : kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
        }
        let dstAttrs: [CFString: Any] = [
            kCVPixelBufferPixelFormatTypeKey: pixFmt,
            kCVPixelBufferMetalCompatibilityKey: true,
            kCVPixelBufferIOSurfacePropertiesKey: [:] as CFDictionary,
        ]
        let decoderSpec: [CFString: Any] = [
            kVTVideoDecoderSpecification_EnableHardwareAcceleratedVideoDecoder: true,
        ]
        var newSess: VTDecompressionSession?
        let createSt = VTDecompressionSessionCreate(
            allocator: kCFAllocatorDefault,
            formatDescription: desc,
            decoderSpecification: decoderSpec as CFDictionary,
            imageBufferAttributes: dstAttrs as CFDictionary,
            outputCallback: nil,
            decompressionSessionOut: &newSess
        )
        guard createSt == noErr, let sess = newSess else { return false }
        VTSessionSetProperty(sess, key: kVTDecompressionPropertyKey_RealTime, value: kCFBooleanTrue)

        if let prev = session { VTDecompressionSessionInvalidate(prev) }
        session = sess
        formatDesc = desc
        activeCodecID = codecID
        activeHDR = isHDR
        activeChroma444 = isChroma444
        return true
    }
}

/// Local Unix socket server allowing the Go engine's Phase 3 fast-path client
/// to stream TAWF frames directly into a macOS viewer window's Metal plane.
final class NativeViewerSocketServer {
    private let socketPath: String
    private var listenFD: Int32 = -1
    private var running = false
    private let decoderLock = NSLock()
    private weak var activeDecoder: NativeVideoToolboxDecoder?
    var onPlaneState: ((Bool, String, Bool, Bool) -> Void)?

    init(socketPath: String) {
        self.socketPath = socketPath
    }

    func attach(decoder: NativeVideoToolboxDecoder?) {
        decoderLock.lock()
        activeDecoder = decoder
        decoderLock.unlock()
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
                for (i, b) in pathBytes.enumerated() { dst[i] = CChar(bitPattern: b) }
                dst[pathBytes.count] = 0
            }
        }
        let bound = withUnsafePointer(to: &addr) { ptr in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sa in
                Darwin.bind(fd, sa, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard bound == 0 else { Darwin.close(fd); return false }
        chmod(socketPath, 0o600)
        guard Darwin.listen(fd, 4) == 0 else { Darwin.close(fd); unlink(socketPath); return false }
        listenFD = fd
        running = true
        DispatchQueue.global(qos: .userInteractive).async { [weak self] in
            self?.acceptLoop()
        }
        return true
    }

    func stop() {
        running = false
        if listenFD >= 0 { Darwin.close(listenFD); listenFD = -1 }
        unlink(socketPath)
    }

    private func acceptLoop() {
        while running && listenFD >= 0 {
            let clientFD = Darwin.accept(listenFD, nil, nil)
            if clientFD < 0 { continue }
            DispatchQueue.global(qos: .userInteractive).async { [weak self] in
                self?.serveClient(clientFD)
            }
        }
    }

    private func readExact(_ fd: Int32, count: Int) -> Data? {
        var buf = Data(count: count)
        var got = 0
        let ok = buf.withUnsafeMutableBytes { raw -> Bool in
            guard let base = raw.baseAddress else { return false }
            while got < count {
                let n = Darwin.read(fd, base.advanced(by: got), count - got)
                if n <= 0 { return false }
                got += n
            }
            return true
        }
        return ok ? buf : nil
    }

    private func serveClient(_ fd: Int32) {
        var announcedActive = false
        var lastCodec = ""
        var lastHDR = false
        var lastChroma444 = false
        defer {
            Darwin.close(fd)
            if announcedActive {
                let cb = onPlaneState
                DispatchQueue.main.async {
                    cb?(false, "", false, false)
                }
            }
        }
        while running {
            guard let hdrData = readExact(fd, count: TAWFViewerFrameHeader.byteSize),
                  let hdr = TAWFViewerFrameHeader.parse(hdrData),
                  let payload = readExact(fd, count: Int(hdr.payloadLength)) else { break }
            decoderLock.lock()
            let dec = activeDecoder
            decoderLock.unlock()
            dec?.enqueue(header: hdr, annexB: payload)
            let codecName = hdr.codecID == 3 ? "av1" : (hdr.codecID == 2 ? (hdr.isHDR ? "h265_hdr" : "h265") : "h264")
            if !announcedActive || codecName != lastCodec || hdr.isHDR != lastHDR || hdr.isChroma444 != lastChroma444 {
                announcedActive = true
                lastCodec = codecName
                lastHDR = hdr.isHDR
                lastChroma444 = hdr.isChroma444
                let cb = onPlaneState
                DispatchQueue.main.async {
                    cb?(true, codecName, hdr.isHDR, hdr.isChroma444)
                }
            }
        }
    }
}

#if TAILASSIST_RUNTIME_TEST
func testNativeMetalViewerProtocol() {
    var hdr = Data([0x54, 0x41, 0x57, 0x46, 0x02, 0x07, 0x00, 0x37, 0x00, 0x00, 0x41, 0x1B, 0x00, 0x00, 0x00, 0x0C])
    guard let parsed = TAWFViewerFrameHeader.parse(hdr) else { preconditionFailure("TAWF header parse failed") }
    precondition(parsed.codecID == 2 && parsed.isKeyframe && parsed.isHDR && parsed.isChroma444)
    precondition(parsed.encodeLatencyUs == 5500 && parsed.durationUs == 16667 && parsed.payloadLength == 12)

    hdr[0] = 0x00
    precondition(TAWFViewerFrameHeader.parse(hdr) == nil)

    let annexB = Data([0, 0, 0, 1, 0x67, 0x64, 0x00, 0x34, 0, 0, 1, 0x68, 0xEE, 0, 0, 0, 1, 0x65, 0x88, 0x99])
    let nals = splitAnnexBNALUnits(annexB)
    precondition(nals.count == 3 && nals[0][0] == 0x67 && nals[1][0] == 0x68 && nals[2][0] == 0x65)
    let packed = packLengthPrefixedNALs([nals[2]])
    precondition(packed == Data([0, 0, 0, 3, 0x65, 0x88, 0x99]))
}
#endif
