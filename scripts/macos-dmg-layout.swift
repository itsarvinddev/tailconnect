#!/usr/bin/env swift
// Deterministic macOS DMG installer artwork (HiDPI @1x/@2x) & binary .DS_Store
// layout generator using only built-in macOS frameworks (Cocoa/CoreGraphics/Foundation).
//
// Zero AppleScript / Finder GUI automation required — safe on headless CI runners
// (GitHub Actions macos-15) and modern macOS 13–27+ alike.
//
// Usage:
//   swift scripts/macos-dmg-layout.swift render \
//     --icon apps/desktop/build/icons/tailassist-256.png \
//     --out-1x /tmp/bg.png --out-2x /tmp/bg@2x.png \
//     [--title "TailConnect"] [--subtitle "Universal 2  ·  Apple Silicon & Intel  ·  macOS 13+"] \
//     [--appearance adaptive|dark]
//
//   swift scripts/macos-dmg-layout.swift dsstore \
//     --mount "/Volumes/TailConnect" \
//     --volname "TailConnect" \
//     --app "TailConnect.app" \
//     --bg "/Volumes/TailConnect/.background/background.tiff"
//
//   swift scripts/macos-dmg-layout.swift self-test

import Cocoa
import CoreGraphics
import Darwin
import Foundation

// MARK: - Shared Geometry Constants (660 x 400 pt content canvas)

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

// MARK: - Retina Background Artwork Renderer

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
    // Flip to top-left origin matching Finder Iloc coordinates (0..660, 0..400).
    let cgCtx = nsCtx.cgContext
    cgCtx.translateBy(x: 0, y: hPt)
    cgCtx.scaleBy(x: 1.0, y: -1.0)
    let flippedCtx = NSGraphicsContext(cgContext: cgCtx, flipped: true)
    NSGraphicsContext.current = flippedCtx

    let fullRect = NSRect(x: 0, y: 0, width: wPt, height: hPt)
    cgCtx.clear(fullRect)

    let opaqueDark = (appearance == "dark")
    if opaqueDark {
        // Rich Pointer-T Dark canvas for solid-dark builds.
        if let bgGrad = NSGradient(colors: [srgb(8, 22, 46), srgb(5, 16, 36)]) {
            bgGrad.draw(in: fullRect, angle: 90)
        }
    }

    // Helper: draw soft radial glow centered at (cx, cy) with radius r.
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

    // Subtle atmospheric glows (work on both native Dark #1E1E1E and Light #FFFFFF).
    drawRadialGlow(cx: 330, cy: 10, radius: 340, inner: srgb(43, 139, 255, opaqueDark ? 0.22 : 0.16), outer: srgb(18, 84, 252, 0))
    drawRadialGlow(cx: 180, cy: 210, radius: 155, inner: srgb(43, 139, 255, opaqueDark ? 0.24 : 0.17), outer: srgb(43, 139, 255, 0))
    drawRadialGlow(cx: 480, cy: 210, radius: 155, inner: srgb(32, 224, 186, opaqueDark ? 0.18 : 0.14), outer: srgb(32, 224, 186, 0))

    // MARK: Top Pointer-T Header Pill (auto-centered, symmetrically padded)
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

    // Draw mini TailConnect icon inside pill
    var cursorX = pillX + padLeft
    if let iconImg = NSImage(contentsOfFile: iconPath) {
        let iconRect = NSRect(x: cursorX, y: pillY + (pillH - iconSizePt) / 2.0, width: iconSizePt, height: iconSizePt)
        iconImg.draw(in: iconRect, from: .zero, operation: .sourceOver, fraction: 1.0, respectFlipped: true, hints: [.interpolation: NSImageInterpolation.high])
    }
    cursorX += iconSizePt + gapIconTitle

    titleAttr.draw(at: NSPoint(x: cursorX, y: pillY + (pillH - titleSize.height) / 2.0 - 0.5))
    cursorX += titleSize.width + gapDivider

    // Hairline divider
    let divPath = NSBezierPath()
    divPath.move(to: NSPoint(x: cursorX + 0.5, y: pillY + 13))
    divPath.line(to: NSPoint(x: cursorX + 0.5, y: pillY + pillH - 13))
    srgb(206, 222, 255, 0.22).setStroke()
    divPath.lineWidth = 1.0
    divPath.stroke()
    cursorX += 1 + gapDivider

    instrAttr.draw(at: NSPoint(x: cursorX, y: pillY + (pillH - instrSize.height) / 2.0 - 0.5))

    // MARK: Left Cradle (TailConnect.app) & Right Drop Target (Applications)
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

    // MARK: Center Directional Drag Arrow (aligned with icon centers at y = 204)
    let centerX: CGFloat = 330
    let centerY: CGFloat = CGFloat(DMGLayout.appIconPos.1)

    // Subtle flanking guide bars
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

    // Circular glass arrow badge
    let badgeR: CGFloat = 24
    let badgeRect = NSRect(x: centerX - badgeR, y: centerY - badgeR, width: badgeR * 2, height: badgeR * 2)
    let badgePath = NSBezierPath(ovalIn: badgeRect)

    cgCtx.saveGState()
    cgCtx.setShadow(offset: CGSize(width: 0, height: 6), blur: 14, color: srgb(2, 10, 26, 0.28).cgColor)
    srgb(11, 29, 59, 0.94).setFill()
    badgePath.fill()
    cgCtx.restoreGState()

    // Gradient ring stroke around badge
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

    // Crisp right-pointing arrow inside badge with cobalt -> mint gradient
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

    // MARK: Subtle Bottom Footer Caption (readable on both Light & Dark canvases)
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

// MARK: - Big-Endian Binary Helpers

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

// MARK: - Carbon Alias v2 Builder (matches macOS Finder icvp["backgroundImageAlias"])

func buildCarbonAliasV2(
    volumeName: String,
    volumeCreatedUnix: Int64,
    parentDirName: String,
    parentCNID: UInt32,
    fileName: String,
    fileCNID: UInt32,
    fileCreatedUnix: Int64
) -> Data {
    let hfsEpochOffset: Int64 = 2_082_844_800
    let volHFS = UInt32(truncatingIfNeeded: max(0, volumeCreatedUnix + hfsEpochOffset))
    let fileHFS = UInt32(truncatingIfNeeded: max(0, fileCreatedUnix + hfsEpochOffset))

    var d = Data()
    d.appendBE32(0)                                          // app info / creator
    d.appendBE16(0)                                          // recordSize (patched below)
    d.appendBE16(2)                                          // version = 2
    d.appendBE16(0)                                          // kind = 0 (file)
    let volShort = String(volumeName.prefix(27))
    d.append(UInt8(volShort.utf8.count))
    d.appendFixedPadded(volShort, length: 27)
    d.appendBE32(volHFS)                                     // volume creation date
    d.appendASCII("H+")                                      // HFS+ filesystem signature
    d.appendBE16(5)                                          // diskType = 5 (ejectable disk image)
    d.appendBE32(parentCNID)                                 // parent directory CNID
    let fileShort = String(fileName.prefix(63))
    d.append(UInt8(fileShort.utf8.count))
    d.appendFixedPadded(fileShort, length: 63)
    d.appendBE32(fileCNID)                                   // target file CNID
    d.appendBE32(fileHFS)                                    // target creation date
    d.appendBE32(0)                                          // target file type
    d.appendBE32(0)                                          // target file creator
    d.appendBE16(0xFFFF)                                     // nlvlFrom = -1
    d.appendBE16(0xFFFF)                                     // nlvlTo = -1
    d.appendBE32(0x0000_0D02)                                // volAttrs
    d.appendBE16(0)                                          // volFSID
    d.append(Data(count: 10))                                // reserved (header = 150 bytes)

    func appendTag(_ tag: Int16, payload: Data) {
        d.appendBE16(UInt16(bitPattern: tag))
        d.appendBE16(UInt16(payload.count))
        d.append(payload)
        if payload.count % 2 == 1 {
            d.append(0)
        }
    }

    // Tag 0: Parent directory name
    appendTag(0, payload: Data(parentDirName.utf8))
    // Tag 1: CNID path (excluding root CNID 2)
    var cnidPath = Data()
    cnidPath.appendBE32(parentCNID)
    appendTag(1, payload: cnidPath)
    // Tag 2: Carbon colon path
    appendTag(2, payload: Data("\(volumeName):\(parentDirName):\(fileName)".utf8))
    // Tag 14: Unicode target filename
    var uniFile = Data()
    uniFile.appendBE16(UInt16(fileName.utf16.count))
    uniFile.appendUTF16BE(fileName)
    appendTag(14, payload: uniFile)
    // Tag 15: Unicode volume name
    var uniVol = Data()
    uniVol.appendBE16(UInt16(volumeName.utf16.count))
    uniVol.appendUTF16BE(volumeName)
    appendTag(15, payload: uniVol)
    // Tag 18: POSIX path relative to volume root
    appendTag(18, payload: Data("/\(parentDirName)/\(fileName)".utf8))
    // Tag 19: POSIX volume mount path
    appendTag(19, payload: Data("/Volumes/\(volumeName)".utf8))
    // End of extra tags marker (-1, length 0)
    d.appendBE16(0xFFFF)
    d.appendBE16(0)

    // Back-patch recordSize at bytes 4..5
    let totalLen = UInt16(d.count)
    d[4] = UInt8((totalLen >> 8) & 0xFF)
    d[5] = UInt8(totalLen & 0xFF)
    return d
}

// MARK: - Deterministic .DS_Store Buddy-Allocator B-Tree Writer

struct DSStoreRecord {
    enum Value {
        case blob(Data)
        case long(UInt32)
        case type4(String)
    }
    let filename: String
    let code: String // 4-byte ASCII record code (Iloc, bwsp, icvl, icvp, pBBk, vSrn)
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

func encodeDSStore(records: [DSStoreRecord]) throws -> Data {
    // Finder expects records sorted by case-insensitive UTF-16 filename, then 4-byte code.
    let sorted = records.sorted { a, b in
        let la = Array(a.filename.lowercased().utf16)
        let lb = Array(b.filename.lowercased().utf16)
        if la != lb {
            return la.lexicographicallyPrecedes(lb)
        }
        return a.code < b.code
    }

    // Build single B-tree leaf node (P = 0, count = N, records...)
    var leaf = Data()
    leaf.appendBE32(0)
    leaf.appendBE32(UInt32(sorted.count))
    for rec in sorted {
        leaf.append(rec.encoded())
    }

    // Pick power-of-2 leaf block size (>= 4096) so the entire leaf fits cleanly.
    var leafExp: UInt32 = 12 // 4096 bytes
    while (1 << leafExp) < leaf.count {
        leafExp += 1
    }
    let leafSize = 1 << Int(leafExp)
    let leafOffset = leafSize // aligned to leafSize! (0x1000 for 4096, 0x2000 for 8192)
    let totalAllocSize = leafOffset + leafSize

    // Root TOC block sits at 0x0800 (2048 bytes, 2^11).
    let rootOffset = 0x0800
    let rootSize = 0x0800
    let rootExp: UInt32 = 11

    // DSDB superblock sits at 0x0040 (64 bytes, 2^6).
    let dsdbOffset = 0x0040
    let dsdbExp: UInt32 = 6

    var alloc = Data(count: totalAllocSize)

    // 1. Buddy Allocator Header at alloc[0..31]
    var hdr = Data()
    hdr.appendASCII("Bud1")
    hdr.appendBE32(UInt32(rootOffset))
    hdr.appendBE32(UInt32(rootSize))
    hdr.appendBE32(UInt32(rootOffset))
    hdr.append(Data(count: 16))
    alloc.replaceSubrange(0..<32, with: hdr)

    // 2. Block 1 (DSDB B-tree superblock) at alloc[0x0040..0x0054]
    var dsdb = Data()
    dsdb.appendBE32(2)                      // root node block ID = 2
    dsdb.appendBE32(0)                      // tree height = 0 (leaf only)
    dsdb.appendBE32(UInt32(sorted.count))   // record count
    dsdb.appendBE32(1)                      // node count = 1
    dsdb.appendBE32(UInt32(leafSize))       // page size
    alloc.replaceSubrange(dsdbOffset..<(dsdbOffset + dsdb.count), with: dsdb)

    // 3. Block 2 (B-tree leaf) at alloc[leafOffset...]
    alloc.replaceSubrange(leafOffset..<(leafOffset + leaf.count), with: leaf)

    // 4. Block 0 (Root TOC + free lists) at alloc[0x0800...]
    var toc = Data()
    toc.appendBE32(3) // 3 allocated blocks (IDs 0, 1, 2)
    toc.appendBE32(0) // reserved
    toc.appendBE32(UInt32(rootOffset) | rootExp)  // Block 0: Root TOC
    toc.appendBE32(UInt32(dsdbOffset) | dsdbExp)  // Block 1: DSDB
    toc.appendBE32(UInt32(leafOffset) | leafExp)  // Block 2: Leaf node
    for _ in 3..<256 {
        toc.appendBE32(0)
    }
    // Directory TOC: 1 entry ("DSDB" -> block 1)
    toc.appendBE32(1)
    toc.append(4)
    toc.appendASCII("DSDB")
    toc.appendBE32(1)

    // Free buddy lists covering exact unallocated gaps in [0..totalAllocSize):
    // Used: [0x0000..0x0020) header, [0x0040..0x0080) DSDB, [0x0800..0x1000) TOC, [leafOffset..leafOffset+leafSize) leaf.
    // Free gaps below 0x1000: 0x0020 (2^5), 0x0080 (2^7), 0x0100 (2^8), 0x0200 (2^9), 0x0400 (2^10).
    // Plus any free power-of-2 blocks between 0x1000 and leafOffset if leafExp > 12.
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

    // Prepend 4-byte alignment magic 0x00000001
    var fileData = Data(capacity: 4 + alloc.count)
    fileData.appendBE32(1)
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
        guard Darwin.stat(path, &st) == 0 else {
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

// MARK: - Self-Test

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

// MARK: - CLI Entrypoint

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
