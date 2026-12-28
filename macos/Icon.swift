import AppKit

// Build-time vector artwork, exported to the resolutions iconutil expects.
let dir = URL(fileURLWithPath: CommandLine.arguments[1])
for size in [16, 32, 128, 256, 512] {
    for scale in [1, 2] {
        let n = size * scale
        let image = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: n, pixelsHigh: n, bitsPerSample: 8,
                                     samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB,
                                     bytesPerRow: 0, bitsPerPixel: 0)!
        let context = NSGraphicsContext(bitmapImageRep: image)!
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = context
        context.cgContext.scaleBy(x: CGFloat(n) / 100, y: CGFloat(n) / 100)
        let rect = NSRect(x: 8, y: 8, width: 84, height: 84)
        let tile = NSBezierPath(roundedRect: rect, xRadius: 19, yRadius: 19)
        let gradient = NSGradient(starting: NSColor(srgbRed: 0.06, green: 0.78, blue: 0.66, alpha: 1),
                                  ending: NSColor(srgbRed: 0.02, green: 0.25, blue: 0.35, alpha: 1))!
        gradient.draw(in: tile, angle: -70)
        for turn in 0...1 {
            let arrow = NSBezierPath()
            arrow.move(to: NSPoint(x: 27, y: 61))
            arrow.line(to: NSPoint(x: 73, y: 61))
            arrow.line(to: NSPoint(x: 61, y: 73))
            arrow.lineWidth = 7
            arrow.lineCapStyle = .round
            arrow.lineJoinStyle = .round
            (turn == 0 ? NSColor.white : NSColor(srgbRed: 0.59, green: 1, blue: 0.83, alpha: 1)).setStroke()
            arrow.stroke()
            context.cgContext.translateBy(x: 100, y: 100)
            context.cgContext.scaleBy(x: -1, y: -1)
        }
        NSGraphicsContext.restoreGraphicsState()
        let suffix = scale == 1 ? "" : "@2x"
        try image.representation(using: .png, properties: [:])!.write(to: dir.appendingPathComponent("icon_\(size)x\(size)\(suffix).png"))
    }
}
