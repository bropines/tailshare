import SwiftUI
import AppKit
import UniformTypeIdentifiers
import ImageIO

enum Page: String, CaseIterable {
    case send = "Отправить"
    case inbox = "Входящие"
    case pair = "Сопряжение"
    case network = "Сеть"

    var icon: String {
        switch self {
        case .send: return "paperplane"
        case .inbox: return "tray"
        case .pair: return "qrcode"
        case .network: return "network"
        }
    }
}

@MainActor
final class Model: ObservableObject {
    @Published var page: Page? = .send
    @Published var ips = [String]()
    @Published var peers = [Peer]()
    @Published var route = ""
    @Published var node = ""
    @Published var fp = ""
    @Published var qr: NSImage?
    @Published var recipient = ""
    @Published var draft = ""
    @Published var asLink = false
    @Published var partner = ""
    @Published var fingerprint = ""
    @Published var pairCode = ""
    @Published var inbox = Inbox()
    @Published var finderSelection: FinderSelection?
    @Published var sharedDraft: SharedDraft?
    @Published var sharedIDs = [UUID]()
    private var submissions = ShareSubmissions()
    @Published var note = "Подключение…"
    @Published var failed = false
    @Published var quotaMiB = "8192"
    @Published var rateKiB = "0"
    private var staged = [String: URL]()
    private var session = UUID()
    private var generation = UUID()
    private var client: PipeClient?
    var draftPart: DraftPart? { DraftPart(draft, asLink: asLink) }
    var connected: Bool { !node.isEmpty }
    var selected: Peer? { peers.first { $0.id == recipient && $0.usable } }

    func close() {
        generation = UUID()
        client?.stop()
        client = nil
        for directory in staged.values { try? FileManager.default.removeItem(at: directory) }
        staged.removeAll()
        submissions.reset()
        sharedDraft = nil
    }

    @discardableResult
    func send(_ command: Command) -> Bool {
        guard client?.send(command) == true else {
            note = "Не удалось поставить команду в очередь. Проверьте размер данных и подключение."
            failed = true
            return false
        }
        return true
    }

    func refreshShared() {
        guard let store = ShareStore.current else { return }
        do {
            sharedIDs = try store.available().filter { !submissions.contains($0) }
            if let draft = sharedDraft, !sharedIDs.contains(draft.id) { sharedDraft = nil }
        } catch {
            failed = true
            note = "Черновики из меню «Поделиться» недоступны."
        }
    }

    func previewShared(_ id: UUID) {
        guard finderSelection == nil, sharedIDs.contains(id), let store = ShareStore.current else { return }
        guard let item = store.read(id) else {
            try? store.remove(id)
            refreshShared()
            note = "Черновик повреждён или срок его действия истёк."
            failed = true
            return
        }
        recipient = ""
        sharedDraft = item
    }

    func discardShared() {
        guard let item = sharedDraft, let store = ShareStore.current else { return }
        do { try store.remove(item.id) }
        catch { failed = true; note = "Не удалось удалить общий черновик." }
        sharedDraft = nil
        refreshShared()
    }

    func sendShared() {
        guard let item = sharedDraft, let peer = selected else { return }
        let current = session
        guard confirm("Отправить на «\(peer.display)»?", "Получатель — \(peer.id)\n" + String(item.preview.prefix(256)), "Отправить"),
              session == current, selected?.id == peer.id, selected?.fp == peer.fp, sharedDraft?.id == item.id else { return }
        guard let checked = ShareStore.current?.read(item.id), checked.kind == item.kind,
              checked.name == item.name, checked.bytes == item.bytes else {
            failed = true
            note = "Срок черновика истёк или его содержимое изменилось."
            sharedDraft = nil
            refreshShared()
            return
        }
        do {
            let command = try submissions.prepare(item, for: peer)
            guard let request = command.request else { return }
            let writeFailed = { [weak self] in
                guard let self, self.submissions.abort(request) else { return }
                self.refreshShared()
                self.failed = true
                self.note = "Сбой отправки команды. Черновик сохранён."
            }
            guard client?.send(command, onFailure: writeFailed) == true else { writeFailed(); return }
            sharedDraft = nil
            sharedIDs.removeAll { $0 == item.id }
        } catch {
            failed = true
            note = "Не удалось подготовить черновик. Проверьте содержимое и свободное место."
        }
    }

    func confirmFinderSelection() {
        guard let selection = finderSelection, let peer = selected else { return }
        let current = session
        let detail = "Объектов из Finder — \(selection.urls.count), папок — \(selection.folders.count). Все папки включаются целиком.\nПолучатель — \(peer.id)"
        guard confirm("Отправить на «\(peer.display)»?", detail, "Отправить"),
              current == session, finderSelection?.id == selection.id,
              selected?.id == peer.id, selected?.fp == peer.fp else { return }
        guard let command = selection.command(for: peer) else {
            failed = true
            note = "Выделение изменилось или стало недоступным. Выберите объекты заново."
            return
        }
        if send(command) { finderSelection = nil }
    }

    private func clearSession() {
        submissions.reset()
        refreshShared()
        session = UUID()
        inbox = Inbox()
        node = ""
        fp = ""
        qr = nil
        partner = ""
        fingerprint = ""
        pairCode = ""
        recipient = ""
        draft = ""
        asLink = false
        peers = []
    }

    func connect(_ ip: String) {
        clearSession()
        route = ip
        failed = false
        note = "Подключение…"
        if client != nil {
            send(Command("connect", ip: ip))
            return
        }
        let transport = PipeClient()
        let current = generation
        let helper = Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/tailshare")
        do {
            try transport.launch(executable: helper) { [weak self] event in
                DispatchQueue.main.async {
                    guard let model = self, model.generation == current else { return }
                    if let event { model.apply(event) }
                    else {
                        model.close()
                        model.clearSession()
                        model.failed = true
                        model.note = "Сетевой процесс остановлен. Повторите подключение."
                        model.page = .network
                    }
                }
            }
            client = transport
            send(Command("connect", ip: ip))
        } catch {
            failed = true
            note = "Не удалось запустить встроенный клиент. Проверьте сборку приложения."
            page = .network
        }
    }

    private func apply(_ event: Message) {
        if let request = event.request, event.type == "error" || event.type == "finished" {
            guard let completed = submissions.finish(request) else { return }
            if event.type == "finished" && event.outgoing == true && event.message == "" {
                try? ShareStore.current?.remove(completed)
            }
            refreshShared()
        }
        switch event.type {
        case "interfaces": ips = event.ips ?? []
        case "disconnected":
            clearSession()
            note = "Соединение закрыто"
        case "clipboard-imported":
            // Clean up only the exact staging folders created by this window.
            if let path = event.value, let directory = staged.removeValue(forKey: path) {
                try? FileManager.default.removeItem(at: directory)
            }
        case "finished" where event.outgoing == true:
            inbox.update(event)
            failed = !(event.message ?? "").isEmpty
            note = failed ? (event.message ?? "") : "Доставлено"
        case "ready":
            clearSession()
            node = event.node ?? ""
            fp = event.fp ?? ""
            route = event.ip ?? ""
            quotaMiB = String((event.quota ?? (8 << 30)) >> 20)
            rateKiB = String((event.rate ?? 0) >> 10)
            qr = event.qr.flatMap { Data(base64Encoded: $0) }.flatMap { NSImage(data: $0) }
            note = "Готов к обмену"
            failed = false
        case "peers":
            let previous = selected
            peers = event.peers ?? []
            if selected == nil || selected?.fp != previous?.fp {
                if !recipient.isEmpty { draft = "" }
                recipient = ""
            }
        case "pair":
            partner = event.id ?? ""
            fingerprint = event.fp ?? ""
            pairCode = ""
            note = "Сверьте отпечаток с экраном другого устройства."
            failed = false
        case "status", "error":
            note = event.message ?? ""
            failed = event.type == "error"
            if failed && !connected {
                if route.isEmpty && (note.contains("tailscaled.sock") ||
                    note.contains("local Tailscale daemon") || note == "Tailscale is not connected") {
                    note = "Запустите Tailscale и войдите в сеть или выберите локальный адрес для обмена по LAN."
                }
                page = .network
            }
        default:
            inbox.update(event)
            if event.type == "received" {
                failed = false
                note = "Получено во входящих"
            }
            if event.type == "failed" {
                failed = true
                note = "Не удалось завершить приём."
            }
            if event.type == "offer" {
                NSApp.requestUserAttention(.informationalRequest)
                note = "Ожидает подтверждения во входящих"
                failed = false
            }
        }
    }

    func confirm(_ title: String, _ detail: String, _ positive: String) -> Bool {
        let prompt = NSAlert()
        prompt.messageText = title
        prompt.informativeText = detail
        prompt.addButton(withTitle: "Отмена")
        prompt.addButton(withTitle: positive)
        return prompt.runModal() == .alertSecondButtonReturn
    }

    func changeNetwork(_ ip: String) {
        let description = ip.isEmpty ? "Использовать установленный Tailscale." :
            "Соседям в подсети \(ip) будут доступны имя и отпечаток LAN. Приём по TCP 28116, обнаружение по UDP 28117."
        if confirm("Подключиться к сети?", description + "\nТекущие передачи прервутся, черновик будет очищен.", "Подключиться") {
            connect(ip)
        }
    }

    func pin() {
        let id = partner.trimmingCharacters(in: .whitespacesAndNewlines)
        let digest = fingerprint.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard connected, id != node, !id.isEmpty, fp != digest, digest.count == 64,
              digest.allSatisfy({ $0.isHexDigit }) else {
            note = "Укажите ID другого устройства и его отпечаток из 64 символов."
            failed = true
            return
        }
        let current = fp
        if confirm("Доверять этому устройству?", "Сверьте ID и весь отпечаток на другом устройстве.\n\n\(id)\n\(digest.prefix(32))\n\(digest.suffix(32))", "Доверять"), fp == current {
            send(Command("pin", id: id, fp: digest))
        }
    }

    func choosePeer(_ item: Peer) {
        if item.usable {
            recipient = item.id
            page = .send
        } else {
            partner = item.id
            fingerprint = item.fp ?? ""
            page = .pair
        }
    }

    func chooseQR() {
        let panel = NSOpenPanel()
        panel.allowedContentTypes = [.png, .jpeg]
        panel.prompt = "Прочитать QR-код"
        let current = session
        if panel.runModal() == .OK, session == current, let url = panel.url {
            send(Command("decode-image", value: url.path))
        }
    }

    func chooseFiles(folder: Bool, includeDraft: Bool = false) {
        guard let item = selected else { return }
        let part = includeDraft ? draftPart : nil
        guard !includeDraft || part != nil else { return }
        let current = session
        let panel = NSOpenPanel()
        panel.canChooseDirectories = folder
        panel.canChooseFiles = !folder
        panel.allowsMultipleSelection = !folder
        panel.resolvesAliases = false
        panel.prompt = "Выбрать"
        if let part {
            panel.message = "В этот же набор войдёт " + part.description + " из редактора."
        }
        guard panel.runModal() == .OK, session == current,
              selected?.id == item.id, selected?.fp == item.fp else { return }
        let paths = panel.urls
        guard paths.count <= 4096, let frame = try? JSONEncoder().encode(paths.map(\.path)), frame.count <= 500 << 10 else {
            failed = true
            note = "Выберите до 4096 файлов с путями до 500 КиБ в сумме."
            return
        }
        let what = folder ? "Содержимое папки «\(paths.first?.lastPathComponent ?? "")» будет передано без архива." : "Выбрано файлов — \(paths.count)."
        let command: Command
        var detail = what
        if let part {
            if paths.contains(where: { $0.lastPathComponent.lowercased() == part.filename }) {
                failed = true
                note = "Для черновика используется имя «\(part.filename)». Переименуйте одноимённый файл или отправьте его отдельно."
                return
            }
            guard let bundle = part.bundle(to: item, paths: paths.map(\.path)) else {
                failed = true
                note = "Для набора выберите до 4095 файлов. Пути и черновик должны поместиться в 512 КиБ JSON."
                return
            }
            command = bundle
            detail += "\nВ набор также войдёт \(part.description) из редактора в файле «\(part.filename)». Получатель подтвердит всё один раз."
        } else if paths.count > 1 {
            command = Command("files", id: item.id, fp: item.fp, paths: paths.map(\.path))
        } else if let path = paths.first {
            command = Command(folder ? "folder" : "file", id: item.id, fp: item.fp, value: path.path)
        } else { return }
        guard confirm("Отправить на «\(item.display)»?", "\(detail)\nПолучатель — \(item.id)", "Отправить"),
              session == current, selected?.id == item.id, selected?.fp == item.fp,
              !includeDraft || part == draftPart else { return }
        send(command)
    }

    func save(_ item: Transfer) {
        let panel = NSSavePanel()
        panel.nameFieldStringValue = "TailShare-" + String(item.id.prefix(8))
        panel.message = item.kind == "batch" ? "Укажите имя новой папки для полученного набора." :
            "Выберите новое имя. Уже существующий файл не будет заменён."
        let current = session
        if panel.runModal() == .OK, session == current, let path = panel.url?.path {
            send(Command("save", id: item.id, value: path))
        }
    }

    func applyLimits() {
        guard let command = limits(quotaMiB: quotaMiB, rateKiB: rateKiB) else {
            note = "Квота от 1 до 8 388 608 МиБ. Скорость от 64 до 1 073 741 824 КиБ/с или 0."
            failed = true
            return
        }
        let current = session
        if confirm("Применить лимиты?", "Клиент переподключится. Передачи прервутся, черновик и история сеанса будут очищены.", "Применить"),
           current == session { send(command) }
    }

    func sendClipboardImage() {
        guard let peer = selected else { return }
        let current = session
        let board = NSPasteboard.general
        guard staged.count < 4,
              let data = board.data(forType: .png) ?? board.data(forType: .tiff), data.count <= 64 << 20,
              let source = CGImageSourceCreateWithData(data as CFData, nil),
              let info = CGImageSourceCopyPropertiesAtIndex(source, 0, nil) as? [CFString: Any],
              let w = info[kCGImagePropertyPixelWidth] as? Int, w > 0, w <= 32768,
              let h = info[kCGImagePropertyPixelHeight] as? Int, h > 0, h <= 32768, w <= (32 << 20) / h,
              let image = CGImageSourceCreateImageAtIndex(source, 0, nil),
              let png = NSBitmapImageRep(cgImage: image).representation(using: .png, properties: [:]),
              png.count <= 64 << 20 else {
            failed = true
            note = "Нужно изображение до 32 мегапикселей и 64 МиБ в буфере."
            return
        }
        let prompt = NSAlert()
        prompt.messageText = "Отправить изображение?"
        prompt.informativeText = "\(peer.id) · \(w) × \(h) · PNG"
        let preview = NSImageView(frame: NSRect(x: 0, y: 0, width: 300, height: 150))
        preview.image = NSImage(cgImage: image, size: NSSize(width: w, height: h))
        preview.imageScaling = .scaleProportionallyDown
        prompt.accessoryView = preview
        prompt.addButton(withTitle: "Отмена")
        prompt.addButton(withTitle: "Отправить")
        guard prompt.runModal() == .alertSecondButtonReturn, current == session,
              selected?.id == peer.id, selected?.fp == peer.fp else { return }
        let files = FileManager.default
        let folder = files.temporaryDirectory.appendingPathComponent("TailShare-" + UUID().uuidString)
        let path = folder.appendingPathComponent("Clipboard.png")
        do {
            try files.createDirectory(at: folder, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
            staged[path.path] = folder
            try png.write(to: path, options: .withoutOverwriting)
            send(Command("clipboard-image", id: peer.id, fp: peer.fp, value: path.path))
        } catch {
            if let own = staged.removeValue(forKey: path.path) { try? files.removeItem(at: own) }
            failed = true
            note = "Не удалось подготовить изображение."
        }
    }

    func openLink(_ value: String) {
        guard let url = linkURL(value), let scheme = url.scheme?.lowercased() else { return }
        let current = session
        let workspace = NSWorkspace.shared
        let defaults = UserDefaults.standard
        let key = "TailShare.Open." + scheme
        let apps = workspace.urlsForApplications(toOpen: url)
        let picker = NSPopUpButton(frame: NSRect(x: 0, y: 0, width: 360, height: 28))
        picker.addItem(withTitle: "Как в системе")
        for app in apps {
            let item = NSMenuItem(title: app.lastPathComponent, action: nil, keyEquivalent: "")
            item.toolTip = app.path
            picker.menu?.addItem(item)
        }
        if let saved = defaults.string(forKey: key), let index = apps.firstIndex(where: { $0.path == saved }) {
            picker.selectItem(at: index + 1)
        }
        let prompt = NSAlert()
        prompt.messageText = "Открыть ссылку?"
        let preview = NSTextView.scrollableTextView()
        preview.frame = NSRect(x: 0, y: 36, width: 360, height: 95)
        if let text = preview.documentView as? NSTextView {
            text.isEditable = false
            text.isRichText = false
            text.string = value
        }
        let panel = NSView(frame: NSRect(x: 0, y: 0, width: 360, height: 132))
        panel.addSubview(preview)
        panel.addSubview(picker)
        prompt.accessoryView = panel
        prompt.showsSuppressionButton = true
        prompt.suppressionButton?.title = "Запомнить выбор для \(scheme) в TailShare"
        prompt.addButton(withTitle: "Отмена")
        prompt.addButton(withTitle: "Открыть")
        guard prompt.runModal() == .alertSecondButtonReturn, session == current else { return }
        let index = picker.indexOfSelectedItem
        guard (0...apps.count).contains(index) else { return }
        if prompt.suppressionButton?.state == .on {
            if index == 0 { defaults.removeObject(forKey: key) }
            else { defaults.set(apps[index-1].path, forKey: key) }
        }
        if index == 0 {
            if !workspace.open(url) {
                failed = true
                note = "Нет подходящего приложения для этой ссылки."
            }
        } else {
            workspace.open([url], withApplicationAt: apps[index-1], configuration: NSWorkspace.OpenConfiguration()) { [weak self] _, error in
                guard error != nil else { return }
                DispatchQueue.main.async {
                    self?.failed = true
                    self?.note = "Открыть ссылку не удалось."
                }
            }
        }
    }

    func copy(_ value: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(value, forType: .string)
        note = "Скопировано в буфер обмена"
        failed = false
    }
}

// Both Apple events and Services stage a preview. Neither entry point sends.
@MainActor
final class FinderDelegate: NSObject, NSApplicationDelegate {
    static let model = Model()

    func applicationDidFinishLaunching(_ notification: Notification) {
        NSApp.servicesProvider = self
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { true }

    func application(_ application: NSApplication, open urls: [URL]) {
        _ = present(urls)
    }

    @objc(shareSelection:userData:error:)
    func shareSelection(_ board: NSPasteboard, userData: String?,
                        error: AutoreleasingUnsafeMutablePointer<NSString?>) {
        let items = board.pasteboardItems ?? []
        guard (1...4096).contains(items.count) else {
            error.pointee = "Выберите от 1 до 4096 объектов."
            return
        }
        let urls = items.compactMap { item -> URL? in
            guard let raw = item.string(forType: .fileURL) else { return nil }
            return URL(string: raw)
        }
        if urls.count != items.count || !present(urls) {
            error.pointee = "Проверьте выделение и незавершённый выбор в TailShare."
        }
    }

    static func showWindow() {
        NSApp.activate(ignoringOtherApps: true)
        if let modal = NSApp.modalWindow {
            modal.makeKeyAndOrderFront(nil)
            return
        }
        if let window = NSApp.windows.first(where: { $0.canBecomeMain }) {
            if window.isMiniaturized { window.deminiaturize(nil) }
            window.makeKeyAndOrderFront(nil)
        }
    }

    private func present(_ urls: [URL]) -> Bool {
        let model = Self.model
        Self.showWindow()
        model.page = .send
        guard model.finderSelection == nil, model.sharedDraft == nil, NSApp.modalWindow == nil else {
            model.note = "Сначала отправьте или отмените текущее выделение."
            model.failed = true
            return false
        }
        guard let selection = FinderSelection(urls) else {
            model.note = "Выберите доступные локальные файлы и папки без ссылок и псевдонимов."
            model.failed = true
            return false
        }
        model.recipient = ""
        model.finderSelection = selection
        model.note = "Выберите получателя для отправки из Finder."
        model.failed = false
        return true
    }
}
