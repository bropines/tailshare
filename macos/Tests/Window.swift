// macOS smoke test: render only the SwiftUI view of this test process.
import AppKit
import SwiftUI

@main
struct RenderWindow {
    @MainActor static func main() throws {
        let app = NSApplication.shared
        app.setActivationPolicy(.accessory)
        app.finishLaunching()
        // Exercise the service with a private pasteboard, without registering
        // a system service or starting the network helper.
        let finder = FinderDelegate()
        Language.current = CommandLine.arguments.last == "en" ? .en : .ru
        let model = FinderDelegate.model
        let board = NSPasteboard.withUniqueName()
        defer { board.releaseGlobally() }
        // Foundation can abbreviate /private/var back to /var on macOS.
        guard let physical = realpath(FileManager.default.temporaryDirectory.path, nil) else { fatalError("temporary path") }
        defer { free(physical) }
        let folder = URL(fileURLWithPath: String(cString: physical)).appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: folder) }
        let sample = folder.appendingPathComponent("Example.txt")
        try Data("test".utf8).write(to: sample)
        guard board.writeObjects([sample as NSURL]) else { fatalError("private pasteboard") }
        var problem: NSString?
        model.recipient = "previous-selection"
        finder.shareSelection(board, userData: nil, error: &problem)
        let first = model.finderSelection
        precondition(problem == nil && first?.urls.first?.path == sample.path && model.recipient.isEmpty)
        finder.application(app, open: [folder])
        precondition(model.finderSelection?.id == first?.id)
        model.finderSelection = nil
        finder.application(app, open: [sample, folder])
        precondition(model.finderSelection?.urls.count == 2 && model.finderSelection?.folders.count == 1)
        model.finderSelection = nil
        let fp = String(repeating: "3a", count: 32)
        model.node = "demo-studio"
        model.fp = fp
        model.peers = [
            Peer(id: "demo-phone", name: "Pixel 9 Pro", trusted: true, online: true, fp: fp),
            Peer(id: "demo-desktop", name: "Studio PC", trusted: false, online: true, fp: nil)
        ]
        model.recipient = "demo-phone"
        model.draft = "Привет! Альбом с поездки уже готов.\nСкину папку целиком."
        model.note = Notice("Ready to share", "Готов к обмену")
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
        let screens: [(Page, String)] = [
            (.send, "send"), (.send, "share"), (.inbox, "inbox"), (.pair, "pair"), (.network, "network"),
            (.send, "compact-dark"), (.inbox, "inbox-dark")
        ]
        for (page, file) in screens {
            let compact = file.hasSuffix("-dark")
            w.appearance = NSAppearance(named: compact ? .darkAqua : .aqua)
            w.setContentSize(compact ? NSSize(width: 760, height: 540) : NSSize(width: 940, height: 650))
            if file == "compact-dark" {
                model.draft = ""
                model.asLink = true
                model.peers.append(Peer(id: "offline", name: "MacBook Air", trusted: true, online: false, fp: fp))
            }
            model.sharedDraft = file == "share" ? SharedDraft(.link, bytes: Data("https://example.org/travel".utf8)) : nil
            model.page = page
            RunLoop.main.run(until: Date().addingTimeInterval(1))
            view.layoutSubtreeIfNeeded()
            guard let bitmap = view.bitmapImageRepForCachingDisplay(in: view.bounds) else { fatalError("no image") }
            view.cacheDisplay(in: view.bounds, to: bitmap)
            guard let png = bitmap.representation(using: .png, properties: [:]), png.count > 5000 else {
                fatalError("empty view")
            }
            let suffix = Language.current == .en ? "-en" : ""
            try png.write(to: URL(fileURLWithPath: "macos-\(file)\(suffix).png"))
            print("Rendered", file, bitmap.pixelsWide, bitmap.pixelsHigh, png.count)
        }
    }
}
