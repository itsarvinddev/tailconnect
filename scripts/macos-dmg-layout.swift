#!/usr/bin/env swift

import Cocoa
import CoreGraphics
import Darwin
import Foundation

enum DMGLayout {
    static let canvasWidth: Int = 660
    static let canvasHeight: Int = 400
    static let titleBarHeight: Int = 28
    static let windowX: Int = 240
    static let windowY: Int = 180
    static let iconSize: Double = 112.0
    static let textSize: Double = 13.0
    static let appIconPos: (UInt32, UInt32) = (180, 204)
    static let appsIconPos: (UInt32, UInt32) = (480, 204)
}

func srgb(_ r: CGFloat, _ g: CGFloat, _ b: CGFloat, _ a: CGFloat = 1.0) -> NSColor {
    return NSColor(srgbRed: r / 255.0, green: g / 255.0, blue: b / 255.0, alpha: a)
}

func renderBackgroundPNG(
    scale: Int,
    iconPath: String,
    title: String,
    footer: String,
    appearance: String,
    outputPath: String
) throws {
    let wPt = CGFloat(DMGLayout.canvasWidth)
    let hPt = CGFloat(DMGLayout.canvasHeight)
    let wPx = DMGLayout.canvasWidth * scale
    let hPx = DMGLayout.canvasHeight * scale

    guard let rep = NSBitmapImageRep(
        bitmapDataPlanes: nil,
        pixelsWide: wPx,
        pixelsHigh: hPx,
        bitsPerSample: 8,
        samplesPerPixel: 4,
        hasAlpha: true,
        isPlanar: false,
        colorSpaceName: .calibratedRGB,
        bytesPerRow: 0,
        bitsPerPixel: 0
    ) else {
        throw NSError(domain: "DMGLayout", code: 1, userInfo: [NSLocalizedDescriptionKey: "Failed to allocate NSBitmapImageRep"])
    }
    rep.size = NSSize(width: wPt, height: hPt)

    guard let nsCtx = NSGraphicsContext(bitmapImageRep: rep) else {
        throw NSError(domain: "DMGLayout", code: 2, userInfo: [NSLocalizedDescriptionKey: "Failed to create NSGraphicsContext"])
    }
    NSGraphicsContext.saveGraphicsState()
    // Flip CGContext to top-left origin to match macOS Finder Iloc coordinates.
    let cgCtx = nsCtx.cgContext
    cgCtx.translateBy(x: 0, y: hPt)
    cgCtx.scaleBy(x: 1.0, y: -1.0)
    let flippedCtx = NSGraphicsContext(cgContext: cgCtx, flipped: true)
    NSGraphicsContext.current = flippedCtx

    let fullRect = NSRect(x: 0, y: 0, width: wPt, height: hPt)
    cgCtx.clear(fullRect)

    let opaqueDark = (appearance == "dark")
    if opaqueDark {
        if let bgGrad = NSGradient(colors: [srgb(8, 22, 46), srgb(5, 16, 36)]) {
            bgGrad.draw(in: fullRect, angle: 90)
        }
    }

    func drawRadialGlow(cx: CGFloat, cy: CGFloat, radius: CGFloat, inner: NSColor, outer: NSColor) {
        let cs = CGColorSpaceCreateDeviceRGB()
        let colors = [inner.cgColor, outer.cgColor] as CFArray
        let locs: [CGFloat] = [0.0, 1.0]
        if let grad = CGGradient(colorsSpace: cs, colors: colors, locations: locs) {
            cgCtx.drawRadialGradient(
                grad,
                startCenter: CGPoint(x: cx, y: cy),
                startRadius: 0,
                endCenter: CGPoint(x: cx, y: cy),
                endRadius: radius,
                options: [.drawsBeforeStartLocation]
            )
        }
    }

    drawRadialGlow(cx: 330, cy: 10, radius: 340, inner: srgb(43, 139, 255, opaqueDark ? 0.22 : 0.16), outer: srgb(18, 84, 252, 0))
    drawRadialGlow(cx: 180, cy: 210, radius: 155, inner: srgb(43, 139, 255, opaqueDark ? 0.24 : 0.17), outer: srgb(43, 139, 255, 0))
    drawRadialGlow(cx: 480, cy: 210, radius: 155, inner: srgb(32, 224, 186, opaqueDark ? 0.18 : 0.14), outer: srgb(32, 224, 186, 0))

    let titleFont = NSFont.systemFont(ofSize: 14.5, weight: .semibold)
    let bodyFont = NSFont.systemFont(ofSize: 13.0, weight: .regular)
    let accentFont = NSFont.systemFont(ofSize: 13.0, weight: .semibold)

    let titleAttr = NSAttributedString(
        string: title,
        attributes: [.font: titleFont, .foregroundColor: srgb(241, 249, 255)]
    )
    let instrAttr = NSMutableAttributedString(
        string: "Drag to ",
        attributes: [.font: bodyFont, .foregroundColor: srgb(184, 204, 236)]
    )
    instrAttr.append(NSAttributedString(
        string: "Applications",
        attributes: [.font: accentFont, .foregroundColor: srgb(134, 255, 223)]
    ))
    instrAttr.append(NSAttributedString(
        string: " to install",
        attributes: [.font: bodyFont, .foregroundColor: srgb(184, 204, 236)]
    ))

    let iconSizePt: CGFloat = 24
    let padLeft: CGFloat = 14
    let padRight: CGFloat = 18
    let gapIconTitle: CGFloat = 9
    let gapDivider: CGFloat = 13
    let titleSize = titleAttr.size()
    let instrSize = instrAttr.size()
    let pillW = ceil(padLeft + iconSizePt + gapIconTitle + titleSize.width + gapDivider * 2 + 1 + instrSize.width + padRight)
    let pillH: CGFloat = 46
    let pillX = floor((wPt - pillW) / 2.0)
    let pillY: CGFloat = 34
    let pillRect = NSRect(x: pillX, y: pillY, width: pillW, height: pillH)
    let pillPath = NSBezierPath(roundedRect: pillRect, xRadius: pillH / 2.0, yRadius: pillH / 2.0)

    cgCtx.saveGState()
    cgCtx.setShadow(offset: CGSize(width: 0, height: 8), blur: 18, color: srgb(2, 8, 22, 0.30).cgColor)
    if let pillGrad = NSGradient(colors: [srgb(14, 35, 70, 0.95), srgb(8, 22, 46, 0.95)]) {
        pillGrad.draw(in: pillPath, angle: 90)
    }
    cgCtx.restoreGState()

    srgb(134, 201, 255, 0.30).setStroke()
    pillPath.lineWidth = 1.0
    pillPath.stroke()

    var cursorX = pillX + padLeft
    if let iconImg = NSImage(contentsOfFile: iconPath) {
        let iconRect = NSRect(x: cursorX, y: pillY + (pillH - iconSizePt) / 2.0, width: iconSizePt, height: iconSizePt)
        iconImg.draw(in: iconRect, from: .zero, operation: .sourceOver, fraction: 1.0, respectFlipped: true, hints: [.interpolation: NSImageInterpolation.high])
    }
    cursorX += iconSizePt + gapIconTitle

    titleAttr.draw(at: NSPoint(x: cursorX, y: pillY + (pillH - titleSize.height) / 2.0 - 0.5))
    cursorX += titleSize.width + gapDivider

    let divPath = NSBezierPath()
    divPath.move(to: NSPoint(x: cursorX + 0.5, y: pillY + 13))
    divPath.line(to: NSPoint(x: cursorX + 0.5, y: pillY + pillH - 13))
    srgb(206, 222, 255, 0.22).setStroke()
    divPath.lineWidth = 1.0
    divPath.stroke()
    cursorX += 1 + gapDivider

    instrAttr.draw(at: NSPoint(x: cursorX, y: pillY + (pillH - instrSize.height) / 2.0 - 0.5))

    let cardW: CGFloat = 176
    let cardH: CGFloat = 190
    let cardY: CGFloat = 122
    let leftCardRect = NSRect(x: CGFloat(DMGLayout.appIconPos.0) - cardW / 2.0, y: cardY, width: cardW, height: cardH)
    let rightCardRect = NSRect(x: CGFloat(DMGLayout.appsIconPos.0) - cardW / 2.0, y: cardY, width: cardW, height: cardH)

    let leftCard = NSBezierPath(roundedRect: leftCardRect, xRadius: 28, yRadius: 28)
    srgb(43, 139, 255, 0.068).setFill()
    leftCard.fill()
    srgb(100, 168, 255, 0.30).setStroke()
    leftCard.lineWidth = 1.25
    leftCard.stroke()

    let rightCard = NSBezierPath(roundedRect: rightCardRect, xRadius: 28, yRadius: 28)
    srgb(24, 200, 168, 0.062).setFill()
    rightCard.fill()
    srgb(32, 214, 178, 0.48).setStroke()
    rightCard.lineWidth = 1.5
    let dashPattern: [CGFloat] = [7.0, 6.0]
    rightCard.setLineDash(dashPattern, count: 2, phase: 0)
    rightCard.stroke()

    let centerX: CGFloat = 330
    let centerY: CGFloat = CGFloat(DMGLayout.appIconPos.1)

    let leftGuide = NSBezierPath()
    leftGuide.move(to: NSPoint(x: 280, y: centerY))
    leftGuide.line(to: NSPoint(x: 296, y: centerY))
    srgb(43, 139, 255, 0.42).setStroke()
    leftGuide.lineWidth = 2.0
    leftGuide.lineCapStyle = .round
    leftGuide.stroke()

    let rightGuide = NSBezierPath()
    rightGuide.move(to: NSPoint(x: 364, y: centerY))
    rightGuide.line(to: NSPoint(x: 380, y: centerY))
    srgb(58, 249, 206, 0.50).setStroke()
    rightGuide.lineWidth = 2.0
    rightGuide.lineCapStyle = .round
    rightGuide.stroke()

    let badgeR: CGFloat = 24
    let badgeRect = NSRect(x: centerX - badgeR, y: centerY - badgeR, width: badgeR * 2, height: badgeR * 2)
    let badgePath = NSBezierPath(ovalIn: badgeRect)

    cgCtx.saveGState()
    cgCtx.setShadow(offset: CGSize(width: 0, height: 6), blur: 14, color: srgb(2, 10, 26, 0.28).cgColor)
    srgb(11, 29, 59, 0.94).setFill()
    badgePath.fill()
    cgCtx.restoreGState()

    cgCtx.saveGState()
    cgCtx.addEllipse(in: badgeRect)
    cgCtx.setLineWidth(1.5)
    cgCtx.replacePathWithStrokedPath()
    cgCtx.clip()
    let cs = CGColorSpaceCreateDeviceRGB()
    if let ringGrad = CGGradient(
        colorsSpace: cs,
        colors: [srgb(43, 139, 255).cgColor, srgb(58, 249, 206).cgColor] as CFArray,
        locations: [0.0, 1.0]
    ) {
        cgCtx.drawLinearGradient(
            ringGrad,
            start: CGPoint(x: badgeRect.minX, y: centerY),
            end: CGPoint(x: badgeRect.maxX, y: centerY),
            options: []
        )
    }
    cgCtx.restoreGState()

    cgCtx.saveGState()
    let arrowPath = CGMutablePath()
    arrowPath.move(to: CGPoint(x: centerX - 8.5, y: centerY))
    arrowPath.addLine(to: CGPoint(x: centerX + 7.5, y: centerY))
    arrowPath.move(to: CGPoint(x: centerX + 1.5, y: centerY - 6.5))
    arrowPath.addLine(to: CGPoint(x: centerX + 8.5, y: centerY))
    arrowPath.addLine(to: CGPoint(x: centerX + 1.5, y: centerY + 6.5))
    cgCtx.addPath(arrowPath)
    cgCtx.setLineWidth(2.4)
    cgCtx.setLineCap(.round)
    cgCtx.setLineJoin(.round)
    cgCtx.replacePathWithStrokedPath()
    cgCtx.clip()
    if let arrowGrad = CGGradient(
        colorsSpace: cs,
        colors: [srgb(70, 165, 255).cgColor, srgb(95, 255, 222).cgColor] as CFArray,
        locations: [0.0, 1.0]
    ) {
        cgCtx.drawLinearGradient(
            arrowGrad,
            start: CGPoint(x: centerX - 10, y: centerY),
            end: CGPoint(x: centerX + 10, y: centerY),
            options: []
        )
    }
    cgCtx.restoreGState()

    if !footer.isEmpty {
        let footerFont = NSFont.systemFont(ofSize: 11.5, weight: .medium)
        let footerColor = opaqueDark ? srgb(138, 160, 192) : srgb(116, 134, 158)
        let footerAttr = NSAttributedString(
            string: footer,
            attributes: [.font: footerFont, .foregroundColor: footerColor, .kern: 0.25]
        )
        let fSize = footerAttr.size()
        footerAttr.draw(at: NSPoint(x: floor((wPt - fSize.width) / 2.0), y: 354))
    }

    NSGraphicsContext.restoreGraphicsState()

    guard let pngData = rep.representation(using: .png, properties: [:]) else {
        throw NSError(domain: "DMGLayout", code: 3, userInfo: [NSLocalizedDescriptionKey: "Failed to encode PNG"])
    }
    try pngData.write(to: URL(fileURLWithPath: outputPath))
}

extension Data {
    mutating func appendBE16(_ v: UInt16) {
        var be = v.bigEndian
        Swift.withUnsafeBytes(of: &be) { append(contentsOf: $0) }
    }
    mutating func appendBE32(_ v: UInt32) {
        var be = v.bigEndian
        Swift.withUnsafeBytes(of: &be) { append(contentsOf: $0) }
    }
    mutating func appendASCII(_ s: String) {
        append(contentsOf: s.utf8)
    }
    mutating func appendUTF16BE(_ s: String) {
        for cu in s.utf16 {
            appendBE16(cu)
        }
    }
    mutating func appendFixedPadded(_ s: String, length: Int) {
        let raw = Array(s.utf8.prefix(length))
        append(contentsOf: raw)
        if raw.count < length {
            append(Data(count: length - raw.count))
        }
    }
}

private enum CarbonAliasV2 {
    static let hfsEpochOffset: Int64 = 2_082_844_800
    static let version: UInt16 = 2
    static let kindFile: UInt16 = 0
    static let diskTypeEjectableImage: UInt16 = 5
    static let levelUnknown: UInt16 = 0xFFFF
    static let volumeAttrs: UInt32 = 0x0000_0D02
    static let reservedHeaderBytes = 10
    static let tagParentDirName: Int16 = 0
    static let tagCNIDPath: Int16 = 1
    static let tagCarbonColonPath: Int16 = 2
    static let tagUnicodeFileName: Int16 = 14
    static let tagUnicodeVolumeName: Int16 = 15
    static let tagPOSIXRelativePath: Int16 = 18
    static let tagPOSIXVolumePath: Int16 = 19
    static let tagEndMarker: UInt16 = 0xFFFF
}

func buildCarbonAliasV2(
    volumeName: String,
    volumeCreatedUnix: Int64,
    parentDirName: String,
    parentCNID: UInt32,
    fileName: String,
    fileCNID: UInt32,
    fileCreatedUnix: Int64
) -> Data {
    let volHFS = UInt32(truncatingIfNeeded: max(0, volumeCreatedUnix + CarbonAliasV2.hfsEpochOffset))
    let fileHFS = UInt32(truncatingIfNeeded: max(0, fileCreatedUnix + CarbonAliasV2.hfsEpochOffset))

    var d = Data()
    d.appendBE32(0)
    d.appendBE16(0)
    d.appendBE16(CarbonAliasV2.version)
    d.appendBE16(CarbonAliasV2.kindFile)
    let volShort = String(volumeName.prefix(27))
    d.append(UInt8(volShort.utf8.count))
    d.appendFixedPadded(volShort, length: 27)
    d.appendBE32(volHFS)
    d.appendASCII("H+")
    d.appendBE16(CarbonAliasV2.diskTypeEjectableImage)
    d.appendBE32(parentCNID)
    let fileShort = String(fileName.prefix(63))
    d.append(UInt8(fileShort.utf8.count))
    d.appendFixedPadded(fileShort, length: 63)
    d.appendBE32(fileCNID)
    d.appendBE32(fileHFS)
    d.appendBE32(0)
    d.appendBE32(0)
    d.appendBE16(CarbonAliasV2.levelUnknown)
    d.appendBE16(CarbonAliasV2.levelUnknown)
    d.appendBE32(CarbonAliasV2.volumeAttrs)
    d.appendBE16(0)
    d.append(Data(count: CarbonAliasV2.reservedHeaderBytes))

    func appendTag(_ tag: Int16, payload: Data) {
        d.appendBE16(UInt16(bitPattern: tag))
        d.appendBE16(UInt16(payload.count))
        d.append(payload)
        if payload.count % 2 == 1 {
            d.append(0)
        }
    }

    appendTag(CarbonAliasV2.tagParentDirName, payload: Data(parentDirName.utf8))
    var cnidPath = Data()
    cnidPath.appendBE32(parentCNID)
    appendTag(CarbonAliasV2.tagCNIDPath, payload: cnidPath)
    appendTag(CarbonAliasV2.tagCarbonColonPath, payload: Data("\(volumeName):\(parentDirName):\(fileName)".utf8))
    var uniFile = Data()
    uniFile.appendBE16(UInt16(fileName.utf16.count))
    uniFile.appendUTF16BE(fileName)
    appendTag(CarbonAliasV2.tagUnicodeFileName, payload: uniFile)
    var uniVol = Data()
    uniVol.appendBE16(UInt16(volumeName.utf16.count))
    uniVol.appendUTF16BE(volumeName)
    appendTag(CarbonAliasV2.tagUnicodeVolumeName, payload: uniVol)
    appendTag(CarbonAliasV2.tagPOSIXRelativePath, payload: Data("/\(parentDirName)/\(fileName)".utf8))
    appendTag(CarbonAliasV2.tagPOSIXVolumePath, payload: Data("/Volumes/\(volumeName)".utf8))
    d.appendBE16(CarbonAliasV2.tagEndMarker)
    d.appendBE16(0)

    let totalLen = UInt16(d.count)
    d[4] = UInt8((totalLen >> 8) & 0xFF)
    d[5] = UInt8(totalLen & 0xFF)
    return d
}

struct DSStoreRecord {
    enum Value {
        case blob(Data)
        case long(UInt32)
        case type4(String)
    }
    let filename: String
    let code: String
    let value: Value

    func encoded() -> Data {
        var out = Data()
        out.appendBE32(UInt32(filename.utf16.count))
        out.appendUTF16BE(filename)
        out.appendASCII(code)
        switch value {
        case .blob(let data):
            out.appendASCII("blob")
            out.appendBE32(UInt32(data.count))
            out.append(data)
        case .long(let v):
            out.appendASCII("long")
            out.appendBE32(v)
        case .type4(let s):
            out.appendASCII("type")
            out.appendASCII(s)
        }
        return out
    }
}

// macOS .DS_Store Bud1 buddy-allocator B-tree format requires case-insensitive UTF-16 record ordering, 4-byte alignment prefix, DSDB superblock, root TOC, and exact power-of-2 free lists.
func encodeDSStore(records: [DSStoreRecord]) throws -> Data {
    let sorted = records.sorted { a, b in
        let la = Array(a.filename.lowercased().utf16)
        let lb = Array(b.filename.lowercased().utf16)
        if la != lb {
            return la.lexicographicallyPrecedes(lb)
        }
        return a.code < b.code
    }

    var leaf = Data()
    leaf.appendBE32(0)
    leaf.appendBE32(UInt32(sorted.count))
    for rec in sorted {
        leaf.append(rec.encoded())
    }

    let minLeafExp: UInt32 = 12
    var leafExp = minLeafExp
    while (1 << leafExp) < leaf.count {
        leafExp += 1
    }
    let leafSize = 1 << Int(leafExp)
    let leafOffset = leafSize
    let totalAllocSize = leafOffset + leafSize

    let rootOffset = 0x0800
    let rootSize = 0x0800
    let rootExp: UInt32 = 11
    let dsdbOffset = 0x0040
    let dsdbExp: UInt32 = 6
    let dsdbBlockID: UInt32 = 1
    let leafBlockID: UInt32 = 2
    let leafOnlyTreeHeight: UInt32 = 0
    let singleNodeCount: UInt32 = 1
    let allocatedBlockCount: UInt32 = 3
    let alignmentMagic: UInt32 = 1

    var alloc = Data(count: totalAllocSize)

    var hdr = Data()
    hdr.appendASCII("Bud1")
    hdr.appendBE32(UInt32(rootOffset))
    hdr.appendBE32(UInt32(rootSize))
    hdr.appendBE32(UInt32(rootOffset))
    hdr.append(Data(count: 16))
    alloc.replaceSubrange(0..<32, with: hdr)

    var dsdb = Data()
    dsdb.appendBE32(leafBlockID)
    dsdb.appendBE32(leafOnlyTreeHeight)
    dsdb.appendBE32(UInt32(sorted.count))
    dsdb.appendBE32(singleNodeCount)
    dsdb.appendBE32(UInt32(leafSize))
    alloc.replaceSubrange(dsdbOffset..<(dsdbOffset + dsdb.count), with: dsdb)

    alloc.replaceSubrange(leafOffset..<(leafOffset + leaf.count), with: leaf)

    var toc = Data()
    toc.appendBE32(allocatedBlockCount)
    toc.appendBE32(0)
    toc.appendBE32(UInt32(rootOffset) | rootExp)
    toc.appendBE32(UInt32(dsdbOffset) | dsdbExp)
    toc.appendBE32(UInt32(leafOffset) | leafExp)
    for _ in 3..<256 {
        toc.appendBE32(0)
    }
    toc.appendBE32(1)
    toc.append(4)
    toc.appendASCII("DSDB")
    toc.appendBE32(dsdbBlockID)

    var freeMap: [Int: [UInt32]] = [
        5: [0x0020],
        7: [0x0080],
        8: [0x0100],
        9: [0x0200],
        10: [0x0400],
    ]
    var cursor = 0x1000
    var exp = 12
    while cursor < leafOffset {
        freeMap[exp, default: []].append(UInt32(cursor))
        cursor += (1 << exp)
        exp += 1
    }
    for i in 0..<32 {
        let entries = freeMap[i] ?? []
        toc.appendBE32(UInt32(entries.count))
        for off in entries {
            toc.appendBE32(off)
        }
    }
    guard toc.count <= rootSize else {
        throw NSError(domain: "DMGLayout", code: 4, userInfo: [NSLocalizedDescriptionKey: "DS_Store TOC overflow"])
    }
    alloc.replaceSubrange(rootOffset..<(rootOffset + toc.count), with: toc)

    var fileData = Data(capacity: 4 + alloc.count)
    fileData.appendBE32(alignmentMagic)
    fileData.append(alloc)
    return fileData
}

func makeIlocBlob(x: UInt32, y: UInt32) -> Data {
    var d = Data(capacity: 16)
    d.appendBE32(x)
    d.appendBE32(y)
    d.appendBE32(0xFFFF_FFFF)
    d.appendBE32(0xFFFF_0000)
    return d
}

func writeDMGDSStore(mountPath: String, volName: String, appName: String, bgPath: String) throws {
    func statInfo(_ path: String) throws -> (ino: UInt32, birthSec: Int64) {
        var st = Darwin.stat()
        guard stat(path, &st) == 0 else {
            throw NSError(domain: "DMGLayout", code: 5, userInfo: [NSLocalizedDescriptionKey: "stat failed for \(path): \(String(cString: strerror(errno)))"])
        }
        let birth = st.st_birthtimespec.tv_sec != 0 ? Int64(st.st_birthtimespec.tv_sec) : Int64(st.st_mtimespec.tv_sec)
        return (UInt32(truncatingIfNeeded: st.st_ino), birth)
    }

    let bgURL = URL(fileURLWithPath: bgPath)
    let parentURL = bgURL.deletingLastPathComponent()
    let volStat = try statInfo(mountPath)
    let parentStat = try statInfo(parentURL.path)
    let bgStat = try statInfo(bgURL.path)

    let aliasData = buildCarbonAliasV2(
        volumeName: volName,
        volumeCreatedUnix: volStat.birthSec,
        parentDirName: parentURL.lastPathComponent,
        parentCNID: parentStat.ino,
        fileName: bgURL.lastPathComponent,
        fileCNID: bgStat.ino,
        fileCreatedUnix: bgStat.birthSec
    )

    let bookmarkData = try? bgURL.bookmarkData(
        options: [.suitableForBookmarkFile],
        includingResourceValuesForKeys: nil,
        relativeTo: nil
    )

    let winW = DMGLayout.canvasWidth
    let winH = DMGLayout.canvasHeight + DMGLayout.titleBarHeight
    let bwspDict: [String: Any] = [
        "ContainerShowSidebar": false,
        "ShowPathbar": false,
        "ShowSidebar": false,
        "ShowStatusBar": false,
        "ShowTabView": false,
        "ShowToolbar": false,
        "SidebarWidth": 0,
        "WindowBounds": "{{\(DMGLayout.windowX), \(DMGLayout.windowY)}, {\(winW), \(winH)}}",
    ]
    let bwspPlist = try PropertyListSerialization.data(fromPropertyList: bwspDict, format: .binary, options: 0)

    let icvpDict: [String: Any] = [
        "arrangeBy": "none",
        "backgroundColorBlue": 1.0,
        "backgroundColorGreen": 1.0,
        "backgroundColorRed": 1.0,
        "backgroundImageAlias": aliasData,
        "backgroundType": 2,
        "gridOffsetX": 0.0,
        "gridOffsetY": 0.0,
        "gridSpacing": 100.0,
        "iconSize": DMGLayout.iconSize,
        "labelOnBottom": true,
        "showIconPreview": true,
        "showItemInfo": false,
        "textSize": DMGLayout.textSize,
        "viewOptionsVersion": 1,
    ]
    let icvpPlist = try PropertyListSerialization.data(fromPropertyList: icvpDict, format: .binary, options: 0)

    var records: [DSStoreRecord] = [
        DSStoreRecord(filename: ".", code: "bwsp", value: .blob(bwspPlist)),
        DSStoreRecord(filename: ".", code: "icvl", value: .type4("icnv")),
        DSStoreRecord(filename: ".", code: "icvp", value: .blob(icvpPlist)),
        DSStoreRecord(filename: ".", code: "vSrn", value: .long(1)),
        DSStoreRecord(filename: "Applications", code: "Iloc", value: .blob(makeIlocBlob(x: DMGLayout.appsIconPos.0, y: DMGLayout.appsIconPos.1))),
        DSStoreRecord(filename: appName, code: "Iloc", value: .blob(makeIlocBlob(x: DMGLayout.appIconPos.0, y: DMGLayout.appIconPos.1))),
    ]
    if let bm = bookmarkData, !bm.isEmpty {
        records.append(DSStoreRecord(filename: ".", code: "pBBk", value: .blob(bm)))
    }

    let dsData = try encodeDSStore(records: records)
    let outURL = URL(fileURLWithPath: mountPath).appendingPathComponent(".DS_Store")
    try dsData.write(to: outURL, options: .atomic)
}

func runSelfTest() throws {
    let alias = buildCarbonAliasV2(
        volumeName: "TailConnect",
        volumeCreatedUnix: 1_750_000_000,
        parentDirName: ".background",
        parentCNID: 42,
        fileName: "background.tiff",
        fileCNID: 43,
        fileCreatedUnix: 1_750_000_000
    )
    let declaredLen = (UInt16(alias[4]) << 8) | UInt16(alias[5])
    precondition(Int(declaredLen) == alias.count, "Alias length mismatch: \(declaredLen) vs \(alias.count)")
    precondition(alias[7] == 2, "Alias version must be 2")

    let plist = try PropertyListSerialization.data(fromPropertyList: ["backgroundType": 2, "backgroundImageAlias": alias], format: .binary, options: 0)
    let ds = try encodeDSStore(records: [
        DSStoreRecord(filename: "TailConnect.app", code: "Iloc", value: .blob(makeIlocBlob(x: 180, y: 204))),
        DSStoreRecord(filename: ".", code: "icvp", value: .blob(plist)),
        DSStoreRecord(filename: ".", code: "icvl", value: .type4("icnv")),
        DSStoreRecord(filename: "Applications", code: "Iloc", value: .blob(makeIlocBlob(x: 480, y: 204))),
    ])
    precondition(ds.count == 4 + 8192, "Unexpected DS_Store size: \(ds.count)")
    precondition(String(decoding: ds[4..<8], as: UTF8.self) == "Bud1", "Missing Bud1 header")
    print("macos-dmg-layout self-test OK (alias=\(alias.count)B, dsstore=\(ds.count)B)")
}

func argValue(_ flag: String, in args: [String]) -> String? {
    guard let idx = args.firstIndex(of: flag), idx + 1 < args.count else { return nil }
    return args[idx + 1]
}

let args = Array(CommandLine.arguments.dropFirst())
guard let subcmd = args.first else {
    fputs("Usage: macos-dmg-layout.swift <render|dsstore|self-test> [options]\n", stderr)
    exit(2)
}

do {
    switch subcmd {
    case "self-test":
        try runSelfTest()
    case "render":
        guard let iconPath = argValue("--icon", in: args),
              let out1x = argValue("--out-1x", in: args),
              let out2x = argValue("--out-2x", in: args) else {
            fputs("render requires --icon, --out-1x, and --out-2x\n", stderr)
            exit(2)
        }
        let title = argValue("--title", in: args) ?? "TailConnect"
        let footer = argValue("--footer", in: args) ?? "Universal 2  ·  Apple Silicon & Intel  ·  macOS 13+"
        let appearance = argValue("--appearance", in: args) ?? "adaptive"
        try renderBackgroundPNG(scale: 1, iconPath: iconPath, title: title, footer: footer, appearance: appearance, outputPath: out1x)
        try renderBackgroundPNG(scale: 2, iconPath: iconPath, title: title, footer: footer, appearance: appearance, outputPath: out2x)
    case "dsstore":
        guard let mountPath = argValue("--mount", in: args),
              let volName = argValue("--volname", in: args),
              let appName = argValue("--app", in: args),
              let bgPath = argValue("--bg", in: args) else {
            fputs("dsstore requires --mount, --volname, --app, and --bg\n", stderr)
            exit(2)
        }
        try writeDMGDSStore(mountPath: mountPath, volName: volName, appName: appName, bgPath: bgPath)
    default:
        fputs("Unknown subcommand: \(subcmd)\n", stderr)
        exit(2)
    }
} catch {
    fputs("macos-dmg-layout error: \(error.localizedDescription)\n", stderr)
    exit(1)
}
