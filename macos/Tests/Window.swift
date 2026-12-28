// macOS smoke test: render only the SwiftUI view of this test process.
import AppKit
import SwiftUI

@main
struct RenderWindow {
    @MainActor static func main() throws {
        let app = NSApplication.shared
        app.setActivationPolicy(.accessory)
        app.finishLaunching()
        let model = Model()
        let fp = String(repeating: "3a", count: 32)
        model.node = "demo-studio"
        model.fp = fp
        model.peers = [
            Peer(id: "demo-phone", name: "Pixel 9 Pro", trusted: true, online: true, fp: fp),
            Peer(id: "demo-desktop", name: "Studio PC", trusted: false, online: true, fp: nil)
        ]
        model.recipient = "demo-phone"
        model.draft = "Привет! Альбом с поездки уже готов.\nСкину папку целиком."
        model.note = "Готов к обмену"
        let frames = [
            #"{"type":"offer","id":"demo","peer":"demo-phone","kind":"batch","count":24,"total":12456712002}"#,
            #"{"type":"progress","outgoing":true,"id":"upload","name":"Travel.mov","peer":"demo-phone","kind":"file","done":1446127942,"total":3215678945,"speed":13456789,"eta":130}"#,
            #"{"type":"started","id":"test","kind":"file","name":"Project.zip","peer":"demo-phone","outgoing":true}"#,
            #"{"type":"finished","id":"test","outgoing":true,"message":"rejected"}"#,
            #"{"type":"offer","id":"doc","peer":"demo-phone","kind":"file","name":"Guide.pdf","total":3400}"#,
            #"{"type":"progress","id":"doc","done":3400}"#,
            #"{"type":"received","id":"link","peer":"demo-phone","kind":"link","total":20,"value":"https://example.org/"}"#
        ]
        for frame in frames {
            model.inbox.update(try JSONDecoder().decode(Message.self, from: Data(frame.utf8)))
        }
        let view = NSHostingView(rootView: MainPane(model: model))
        let w = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 940, height: 650),
                         styleMask: [.titled, .closable, .resizable], backing: .buffered, defer: false)
        w.contentView = view
        w.title = "TailShare · Demo"
        w.center()
        w.orderFrontRegardless()
        defer { w.orderOut(nil) }
        for (page, file) in [(Page.send, "send"), (.inbox, "inbox"), (.pair, "pair"), (.network, "network")] {
            model.page = page
            RunLoop.main.run(until: Date().addingTimeInterval(1))
            view.layoutSubtreeIfNeeded()
            guard let bitmap = view.bitmapImageRepForCachingDisplay(in: view.bounds) else { fatalError("no image") }
            view.cacheDisplay(in: view.bounds, to: bitmap)
            guard let png = bitmap.representation(using: .png, properties: [:]), png.count > 5000 else {
                fatalError("empty view")
            }
            try png.write(to: URL(fileURLWithPath: "macos-\(file).png"))
            print("Rendered", file, bitmap.pixelsWide, bitmap.pixelsHigh, png.count)
        }
    }
}
