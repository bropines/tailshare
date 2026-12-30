import SwiftUI
import AppKit
import UniformTypeIdentifiers
import ImageIO

enum Page: Hashable, CaseIterable {
    case send, inbox, drive, tools, pair, network

    var title: String {
        switch self {
        case .tools: return L("Tools", "Инструменты")
        case .drive: return "Drive"
        case .send: return L("Send", "Отправить")
        case .inbox: return L("Inbox", "Входящие")
        case .pair: return L("Pairing", "Сопряжение")
        case .network: return L("Network", "Сеть")
        }
    }

    var icon: String {
        switch self {
        case .tools: return "wrench.and.screwdriver"
        case .drive: return "externaldrive"
        case .send: return "paperplane"
        case .inbox: return "tray"
        case .pair: return "qrcode"
        case .network: return "network"
        }
    }
}

@MainActor
final class Model: ObservableObject {
    @Published var language = Language.current {
        didSet {
            Language.current = language
            language.save()
        }
    }
    @Published var page: Page? = .send
    @Published var autoIPs = [String]()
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
    @Published var partials: [FileItem] = []
    @Published var resumable: [FileItem] = []
    @Published var finderSelection: FinderSelection?
    @Published var sharedDraft: SharedDraft?
    @Published var sharedIDs = [UUID]()
    private var submissions = ShareSubmissions()
    @Published var note = Notice("Connecting…", "Подключение…")
    @Published var failed = false
    @Published var quotaMiB = "8192"
    @Published var rateKiB = "0"
    @Published var streams = 0
    @Published var eco = false
    @Published var compression = false
    @Published var quic = false
    @Published var prehash = false
    @Published var tools = Tools()
    @Published var toolsEnabled = UserDefaults.standard.bool(forKey: "TailShare.ShowTools") {
        didSet {
            UserDefaults.standard.set(toolsEnabled, forKey: "TailShare.ShowTools")
            if !toolsEnabled { tools.select("") }
        }
    }
    var pages: [Page] { Page.allCases.filter { ($0 != .drive || driveEnabled) && ($0 != .tools || toolsEnabled) } }
    @Published private(set) var allowsQUIC = false
    var toolsIdle: Bool { inbox.pending.isEmpty && inbox.outgoing.isEmpty && drive.idle }
    var toolRequest: Command? {
        guard connected, toolsEnabled else { return nil }
        return tools.request(peers: peers, idle: toolsIdle)
    }

    func cancelTool() {
        guard tools.running != nil, !tools.stopping, send(Command("tool-cancel")) else { return }
        tools.cancelRequested()
    }

    func runTool() {
        guard let command = toolRequest, let spec = tools.selected else { return }
        let current = session
        if spec.confirm == true || spec.exclusive == true || command.fp != nil {
            var review = [spec.explanation]
            if spec.exclusive == true { review.append(spec.warning) }
            for field in spec.inputs {
                review.append(field.title + " · " + (command.options?[field.key] ?? ""))
            }
            if let fp = command.fp { review.append("SHA-256 · " + fp) }
            guard confirm(spec.name, review.joined(separator: "\n\n"), L("Run", "Запустить")) else { return }
        }
        guard current == session, let checked = toolRequest, command.fp == checked.fp,
              command.value == checked.value, command.options == checked.options, send(command) else { return }
        tools.submitted()
    }

    func pickToolPath(_ field: ToolField) {
        let current = session
        let tool = tools.chosen
        let panel = NSOpenPanel()
        panel.title = field.title
        panel.canChooseDirectories = field.type == "folder"
        panel.canChooseFiles = field.type == "file"
        panel.resolvesAliases = false
        guard panel.runModal() == .OK, let url = panel.url, current == session,
              tools.chosen == tool, tools.running == nil else { return }
        tools.values[field.key] = url.path
    }
    @Published var driveEnabled = UserDefaults.standard.bool(forKey: "TailShare.ShowDrive") {
        didSet {
            UserDefaults.standard.set(driveEnabled, forKey: "TailShare.ShowDrive")
            if !driveEnabled { drive = Drive() }
        }
    }
    @Published var mcp = MCPDiagnostics()
    @Published var drive = Drive()
    @Published var ram = "0"
    @Published var disk = "0"
    @Published var prefetch = false
    @Published private(set) var pinEnabled = false
    private var staged = [String: URL]()
    private var preparingImage = false
    private let imageQueue = DispatchQueue(label: "TailShare.clipboard")
    private var session = UUID()
    private var generation = UUID()
    private var client: PipeClient?
    var draftPart: DraftPart? { DraftPart(draft, asLink: asLink) }
    var connected: Bool { !node.isEmpty }
    var selected: Peer? { peers.first { $0.id == recipient && $0.usable } }

    func close() {
        mcp = MCPDiagnostics()
        tools = Tools()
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
        if tools.exclusive && command.cmd != "tool-cancel" && command.cmd != "mcp-disable" { return false }
        guard client?.send(command) == true else {
            note = Notice("Couldn’t queue the command. Check the data size and connection.", "Не удалось поставить команду в очередь. Проверьте размер данных и подключение.")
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
            note = Notice("Drafts from the Share menu are unavailable.", "Черновики из меню «Поделиться» недоступны.")
        }
    }

    func previewShared(_ id: UUID) {
        guard finderSelection == nil, sharedIDs.contains(id), let store = ShareStore.current else { return }
        guard let item = store.read(id) else {
            try? store.remove(id)
            refreshShared()
            note = Notice("The draft is damaged or has expired.", "Черновик повреждён или срок его действия истёк.")
            failed = true
            return
        }
        recipient = ""
        sharedDraft = item
    }

    func discardShared() {
        guard let item = sharedDraft, let store = ShareStore.current else { return }
        do { try store.remove(item.id) }
        catch { failed = true; note = Notice("Couldn’t delete the shared draft.", "Не удалось удалить общий черновик.") }
        sharedDraft = nil
        refreshShared()
    }

    func sendShared() {
        guard let item = sharedDraft, let peer = selected else { return }
        let current = session
        guard confirm(L("Send to “\(peer.display)”?", "Отправить на «\(peer.display)»?"), L("Recipient — \(peer.id)\n", "Получатель — \(peer.id)\n") + String(item.preview.prefix(256)), L("Send", "Отправить")),
              session == current, selected?.id == peer.id, selected?.fp == peer.fp, sharedDraft?.id == item.id else { return }
        guard let checked = ShareStore.current?.read(item.id), checked.kind == item.kind,
              checked.name == item.name, checked.bytes == item.bytes else {
            failed = true
            note = Notice("The draft has expired or changed.", "Срок черновика истёк или его содержимое изменилось.")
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
                self.note = Notice("Couldn’t send the command. Your draft was saved.", "Сбой отправки команды. Черновик сохранён.")
            }
            guard client?.send(command, onFailure: writeFailed) == true else { writeFailed(); return }
            sharedDraft = nil
            sharedIDs.removeAll { $0 == item.id }
        } catch {
            failed = true
            note = Notice("Couldn’t prepare the draft. Check its contents and available disk space.", "Не удалось подготовить черновик. Проверьте содержимое и свободное место.")
        }
    }

    func confirmFinderSelection() {
        guard let selection = finderSelection, let peer = selected else { return }
        let current = session
        let detail = L("Finder items — \(selection.urls.count), including \(selection.folders.count) folders. Each folder includes all of its contents.\nRecipient — \(peer.id)", "Объектов из Finder — \(selection.urls.count), папок — \(selection.folders.count). Все папки включаются целиком.\nПолучатель — \(peer.id)")
        guard confirm(L("Send to “\(peer.display)”?", "Отправить на «\(peer.display)»?"), detail, L("Send", "Отправить")),
              current == session, finderSelection?.id == selection.id,
              selected?.id == peer.id, selected?.fp == peer.fp else { return }
        guard let command = selection.command(for: peer) else {
            failed = true
            note = Notice("The selection has changed or is no longer available. Select the items again.", "Выделение изменилось или стало недоступным. Выберите объекты заново.")
            return
        }
        if send(command) { finderSelection = nil }
    }

    private func clearSession(preserveMCP: Bool = false) {
        if !preserveMCP { mcp = MCPDiagnostics() }
        tools = Tools()
        allowsQUIC = false
        quic = false
        prehash = false
        submissions.reset()
        refreshShared()
        session = UUID()
        inbox = Inbox()
        drive = Drive()
        pinEnabled = false
        partials = []
        resumable = []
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
        note = Notice("Connecting…", "Подключение…")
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
                        model.note = Notice("The network helper stopped. Reconnect to continue.", "Сетевой процесс остановлен. Повторите подключение.")
                        model.page = .network
                    }
                }
            }
            client = transport
            send(Command("connect", ip: ip))
        } catch {
            failed = true
            note = Notice("Couldn’t start the bundled helper. Check the app installation.", "Не удалось запустить встроенный клиент. Проверьте сборку приложения.")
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
        case "interfaces":
            ips = event.ips ?? []
            autoIPs = event.auto ?? []
        case "auto-state": if event.ip?.isEmpty == true { route = "" }
        case "disconnected":
            clearSession()
            note = Notice("Connection closed", "Соединение закрыто")
        case "clipboard-imported":
            // Clean up only the exact staging folders created by this window.
            if let path = event.value, let directory = staged.removeValue(forKey: path) {
                try? FileManager.default.removeItem(at: directory)
            }
        case "finished" where event.outgoing == true:
            inbox.update(event)
            failed = !(event.message ?? "").isEmpty
            note = failed ? event.notice : Notice("Delivered", "Доставлено")
        case "tool": tools.receive(event)
        case "drive":
            drive.receive(event)
            if drive.needsUnmount { driveSend(Command("drive-unmount")) }
            if drive.needsStop { driveSend(Command("drive-stop")) }
        case "partials": partials = event.items ?? []
        case "resumable": resumable = event.items ?? []
        case "mcp-confirm":
            if let refusal = mcp.review(event) { send(refusal) }
        case "mcp", "mcp-expired":
            if connected { mcp.receive(event) }
        case "ready":
            clearSession(preserveMCP: true)
            mcp.receive(event)
            if mcp.enabled { send(Command("mcp-status")) }
            node = event.node ?? ""
            fp = event.fp ?? ""
            route = event.ip ?? ""
            quotaMiB = String((event.quota ?? (8 << 30)) >> 20)
            rateKiB = String((event.rate ?? 0) >> 10)
            streams = event.streams ?? 0
            eco = event.eco ?? false
            compression = event.compression ?? false
            tools.catalog = event.tools ?? []
            allowsQUIC = event.allowsQUIC
            quic = allowsQUIC && event.quic == true
            prehash = event.prehash ?? false
            ram = String(event.ram ?? 0)
            disk = String(event.disk ?? 0)
            pinEnabled = (event.disk ?? 0) > 0
            prefetch = event.prefetch ?? false
            qr = event.qr.flatMap { Data(base64Encoded: $0) }.flatMap { NSImage(data: $0) }
            note = Notice("Ready to share", "Готов к обмену")
            failed = false
        case "peers":
            let previous = selected
            peers = event.peers ?? []
            drive.validate(peers)
            if drive.needsUnmount { driveSend(Command("drive-unmount")) }
            if drive.needsStop { driveSend(Command("drive-stop")) }
            if selected == nil || selected?.fp != previous?.fp {
                if !recipient.isEmpty { draft = "" }
                recipient = ""
            }
        case "pair":
            partner = event.id ?? ""
            fingerprint = event.fp ?? ""
            pairCode = ""
            note = Notice("Compare the fingerprint with the one on the other device.", "Сверьте отпечаток с экраном другого устройства.")
            failed = false
        case "status", "error":
            note = event.notice
            let raw = event.message ?? ""
            failed = event.type == "error"
            if failed && !connected {
                if route.isEmpty && (raw.contains("tailscaled.sock") ||
                    raw.contains("local Tailscale daemon") || raw == "Tailscale is not connected") {
                    note = Notice("Open Tailscale and sign in, or choose a local address to share over LAN.", "Запустите Tailscale и войдите в сеть или выберите локальный адрес для обмена по LAN.")
                }
                page = .network
            }
        default:
            inbox.update(event)
            if event.type == "received" {
                failed = false
                note = Notice("Received in Inbox", "Получено во входящих")
            }
            if event.type == "failed" {
                failed = true
                note = Notice("Couldn’t finish receiving the transfer.", "Не удалось завершить приём.")
            }
            if event.type == "offer" {
                NSApp.requestUserAttention(.informationalRequest)
                note = Notice("A request in Inbox needs your approval.", "Ожидает подтверждения во входящих")
                failed = false
            }
        }
    }

    func confirm(_ title: String, _ detail: String, _ positive: String) -> Bool {
        let prompt = NSAlert()
        prompt.messageText = title
        prompt.informativeText = detail
        prompt.addButton(withTitle: L("Cancel", "Отмена"))
        prompt.addButton(withTitle: positive)
        return prompt.runModal() == .alertSecondButtonReturn
    }

    func toggleMCP() {
        guard connected else { return }
        if mcp.enabled {
            send(Command("mcp-disable"))
            return
        }
        guard let request = mcp.enable() else { return }
        let current = session
        let question = L("Allow local MCP access?", "Разрешить локальный доступ MCP?")
        var details = [L("A local client can read transfer and queue counts for this session.",
                         "До конца сеанса локальный клиент сможет читать счётчики передач и очереди.")]
        for grant in MCPGrant.allCases where mcp.grants.contains(grant) {
            details.append("• " + grant.description)
        }
        if !mcp.grants.isEmpty {
            details.append(L("Lists are visible immediately. Every action needs your approval.",
                             "Списки доступны сразу. Каждое действие требует вашего подтверждения."))
        }
        details.append(L("Any app with the temporary key gets this access. Disabling MCP deletes the key.",
                         "Любая программа с временным ключом получит эти права. При отключении MCP ключ будет удалён."))
        guard confirm(question, details.joined(separator: "\n\n"), L("Enable", "Включить")), current == session,
              connected, !mcp.enabled, request.value == mcp.session, request.options == mcp.enable()?.options else { return }
        send(request)
    }

    func decideMCP(_ review: MCPReview, allow: Bool, file: String? = nil) {
        guard connected, let command = mcp.decide(review, allow: allow, file: file) else { return }
        send(command)
    }

    func changeNetwork(_ ip: String) {
        let description = ip.hasPrefix("auto:") ? L("Auto prefers LAN and keeps Tailscale. This subnet will see the device name and profile fingerprint.", "Авто предпочитает LAN и сохраняет Tailscale. В подсети будут видны имя и отпечаток профиля.") : ip.isEmpty ? L("Use the installed Tailscale client.", "Использовать установленный Tailscale.") :
            L("Devices on the \(ip) subnet will see your name and LAN fingerprint. Transfers use TCP 28116 and discovery uses UDP 28117.", "Соседям в подсети \(ip) будут доступны имя и отпечаток LAN. Приём по TCP 28116, обнаружение по UDP 28117.")
        if confirm(L("Connect to this network?", "Подключиться к сети?"), description + L("\nCurrent transfers will stop and your draft will be cleared.", "\nТекущие передачи прервутся, черновик будет очищен."), L("Connect", "Подключиться")) {
            connect(ip)
        }
    }

    func pin() {
        let id = partner.trimmingCharacters(in: .whitespacesAndNewlines)
        let digest = fingerprint.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard connected, id != node, !id.isEmpty, fp != digest, digest.count == 64,
              digest.allSatisfy({ $0.isHexDigit }) else {
            note = Notice("Enter the other device’s ID and its 64-character fingerprint.", "Укажите ID другого устройства и его отпечаток из 64 символов.")
            failed = true
            return
        }
        let current = fp
        if confirm(L("Trust this device?", "Доверять этому устройству?"), L("Verify the ID and the entire fingerprint on the other device.\n\n\(id)\n\(digest.prefix(32))\n\(digest.suffix(32))", "Сверьте ID и весь отпечаток на другом устройстве.\n\n\(id)\n\(digest.prefix(32))\n\(digest.suffix(32))"), L("Trust", "Доверять")), fp == current {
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
        panel.prompt = L("Read QR Code", "Прочитать QR-код")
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
        panel.prompt = L("Select", "Выбрать")
        if let part {
            panel.message = L("This batch will include the \(part.description) from the editor.", "В этот же набор войдёт \(part.description) из редактора.")
        }
        guard panel.runModal() == .OK, session == current,
              selected?.id == item.id, selected?.fp == item.fp else { return }
        let paths = panel.urls
        guard paths.count <= 4096, let frame = try? JSONEncoder().encode(paths.map(\.path)), frame.count <= 500 << 10 else {
            failed = true
            note = Notice("Select up to 4,096 files with at most 500 KiB of paths in total.", "Выберите до 4096 файлов с путями до 500 КиБ в сумме.")
            return
        }
        let what = folder ? L("All contents of “\(paths.first?.lastPathComponent ?? "")” will be sent without creating an archive.", "Содержимое папки «\(paths.first?.lastPathComponent ?? "")» будет передано без архива.") : L("Files selected — \(paths.count).", "Выбрано файлов — \(paths.count).")
        let command: Command
        var detail = what
        if let part {
            if paths.contains(where: { $0.lastPathComponent.lowercased() == part.filename }) {
                failed = true
                note = Notice("The draft uses the name “\(part.filename)”. Rename the conflicting file or send it separately.", "Для черновика используется имя «\(part.filename)». Переименуйте одноимённый файл или отправьте его отдельно.")
                return
            }
            guard let bundle = part.bundle(to: item, paths: paths.map(\.path)) else {
                failed = true
                note = Notice("Choose up to 4,095 files. Paths and the draft must fit in 512 KiB of JSON.", "Для набора выберите до 4095 файлов. Пути и черновик должны поместиться в 512 КиБ JSON.")
                return
            }
            command = bundle
            detail += L("\nThe batch also includes the \(part.description) from the editor as “\(part.filename)”. The recipient approves everything once.", "\nВ набор также войдёт \(part.description) из редактора в файле «\(part.filename)». Получатель подтвердит всё один раз.")
        } else if paths.count > 1 {
            command = Command("files", id: item.id, fp: item.fp, paths: paths.map(\.path))
        } else if let path = paths.first {
            command = Command(folder ? "folder" : "file", id: item.id, fp: item.fp, value: path.path)
        } else { return }
        guard confirm(L("Send to “\(item.display)”?", "Отправить на «\(item.display)»?"), L("\(detail)\nRecipient — \(item.id)", "\(detail)\nПолучатель — \(item.id)"), L("Send", "Отправить")),
              session == current, selected?.id == item.id, selected?.fp == item.fp,
              !includeDraft || part == draftPart else { return }
        send(command)
    }

    func save(_ item: Transfer) {
        let panel = NSSavePanel()
        panel.nameFieldStringValue = "TailShare-" + String(item.id.prefix(8))
        panel.message = item.kind == "batch" ? L("Choose a new folder name for the received batch.", "Укажите имя новой папки для полученного набора.") :
            L("Choose a new name. Existing files won’t be overwritten.", "Выберите новое имя. Уже существующий файл не будет заменён.")
        let current = session
        if panel.runModal() == .OK, session == current, let path = panel.url?.path {
            send(Command("save", id: item.id, value: path))
        }
    }

    func applyLimits() {
        guard let command = limits(quotaMiB: quotaMiB, rateKiB: rateKiB, streams: streams, eco: eco, compression: compression,
                                   quic: allowsQUIC && quic, prehash: prehash, ram: ram, disk: disk, prefetch: prefetch) else {
            note = Notice("Inbox 1–8,388,608 MiB. Upload 64–1,073,741,824 KiB/s or 0. RAM 0–512 MiB. Disk 0–65,536 MiB.", "Квота 1–8 388 608 МиБ. Скорость 64–1 073 741 824 КиБ/с или 0. ОЗУ 0–512 МиБ. Диск 0–65 536 МиБ.")
            failed = true
            return
        }
        let current = session
        if confirm(L("Apply limits?", "Применить лимиты?"), L("The client will reconnect. Transfers will stop and your draft and session history will be cleared.", "Клиент переподключится. Передачи прервутся, черновик и история сеанса будут очищены."), L("Apply", "Применить")),
           current == session { send(command) }
    }

    func sendClipboardImage() {
        guard let peer = selected else { return }
        let current = session
        let board = NSPasteboard.general
        guard staged.count < 4, !preparingImage,
              let data = board.data(forType: .png) ?? board.data(forType: .tiff), data.count <= 64 << 20,
              let source = CGImageSourceCreateWithData(data as CFData, nil),
              let info = CGImageSourceCopyPropertiesAtIndex(source, 0, nil) as? [CFString: Any],
              let w = info[kCGImagePropertyPixelWidth] as? Int, w > 0, w <= 32768,
              let h = info[kCGImagePropertyPixelHeight] as? Int, h > 0, h <= 32768, w <= (32 << 20) / h,
              let image = CGImageSourceCreateImageAtIndex(source, 0, nil) else {
            failed = true
            note = Notice("Copy an image up to 32 megapixels and 64 MiB to the clipboard.", "Нужно изображение до 32 мегапикселей и 64 МиБ в буфере.")
            return
        }
        let prompt = NSAlert()
        prompt.messageText = L("Send image?", "Отправить изображение?")
        prompt.informativeText = "\(peer.id) · \(w) × \(h) · PNG"
        let preview = NSImageView(frame: NSRect(x: 0, y: 0, width: 300, height: 150))
        preview.image = NSImage(cgImage: image, size: NSSize(width: w, height: h))
        preview.imageScaling = .scaleProportionallyDown
        prompt.accessoryView = preview
        prompt.addButton(withTitle: L("Cancel", "Отмена"))
        prompt.addButton(withTitle: L("Send", "Отправить"))
        guard prompt.runModal() == .alertSecondButtonReturn, current == session,
              selected?.id == peer.id, selected?.fp == peer.fp else { return }
        preparingImage = true
        imageQueue.async { [weak self] in
            let files = FileManager.default
            let folder = files.temporaryDirectory.appendingPathComponent("TailShare-" + UUID().uuidString)
            let path = folder.appendingPathComponent("Clipboard.png")
            do {
                let png = NSMutableData()
                guard let target = CGImageDestinationCreateWithData(png, UTType.png.identifier as CFString, 1, nil) else {
                    throw CocoaError(.fileWriteUnknown)
                }
                CGImageDestinationAddImage(target, image, nil)
                guard CGImageDestinationFinalize(target), png.length <= 64 << 20 else {
                    throw CocoaError(.fileWriteUnknown)
                }
                try files.createDirectory(at: folder, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
                do { try (png as Data).write(to: path, options: .withoutOverwriting) }
                catch { try? files.removeItem(at: folder); throw error }
            } catch {
                DispatchQueue.main.async { [weak self] in
                    self?.preparingImage = false
                    guard let self, self.session == current else { return }
                    self.failed = true
                    self.note = Notice("Couldn’t prepare the image.", "Не удалось подготовить изображение.")
                }
                return
            }
            DispatchQueue.main.async { [weak self] in
                self?.preparingImage = false
                guard let self, self.session == current, self.selected?.id == peer.id,
                      self.selected?.fp == peer.fp, !self.tools.exclusive else {
                    try? files.removeItem(at: folder)
                    return
                }
                self.staged[path.path] = folder
                let writeFailed = { [weak self] in
                    guard let self, let own = self.staged.removeValue(forKey: path.path) else { return }
                    try? files.removeItem(at: own)
                    self.failed = true
                    self.note = Notice("Couldn’t queue the image.", "Не удалось поставить изображение в очередь.")
                }
                let command = Command("clipboard-image", id: peer.id, fp: peer.fp, value: path.path)
                if self.client?.send(command, onFailure: writeFailed) != true { writeFailed() }
            }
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
        picker.addItem(withTitle: L("System Default", "Как в системе"))
        for app in apps {
            let item = NSMenuItem(title: app.lastPathComponent, action: nil, keyEquivalent: "")
            item.toolTip = app.path
            picker.menu?.addItem(item)
        }
        if let saved = defaults.string(forKey: key), let index = apps.firstIndex(where: { $0.path == saved }) {
            picker.selectItem(at: index + 1)
        }
        let prompt = NSAlert()
        prompt.messageText = L("Open link?", "Открыть ссылку?")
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
        prompt.suppressionButton?.title = L("Remember my choice for \(scheme) in TailShare", "Запомнить выбор для \(scheme) в TailShare")
        prompt.addButton(withTitle: L("Cancel", "Отмена"))
        prompt.addButton(withTitle: L("Open", "Открыть"))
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
                note = Notice("No app can open this link.", "Нет подходящего приложения для этой ссылки.")
            }
        } else {
            workspace.open([url], withApplicationAt: apps[index-1], configuration: NSWorkspace.OpenConfiguration()) { [weak self] _, error in
                guard error != nil else { return }
                DispatchQueue.main.async {
                    self?.failed = true
                    self?.note = Notice("Couldn’t open the link.", "Открыть ссылку не удалось.")
                }
            }
        }
    }

    func copy(_ value: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(value, forType: .string)
        note = Notice("Copied to the clipboard", "Скопировано в буфер обмена")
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
            error.pointee = L("Select 1 to 4,096 items.", "Выберите от 1 до 4096 объектов.") as NSString
            return
        }
        let urls = items.compactMap { item -> URL? in
            guard let raw = item.string(forType: .fileURL) else { return nil }
            return URL(string: raw)
        }
        if urls.count != items.count || !present(urls) {
            error.pointee = L("Check your selection and any pending selection in TailShare.", "Проверьте выделение и незавершённый выбор в TailShare.") as NSString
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
            model.note = Notice("Send or clear your current selection first.", "Сначала отправьте или отмените текущее выделение.")
            model.failed = true
            return false
        }
        guard let selection = FinderSelection(urls) else {
            model.note = Notice("Choose available local files and folders without symbolic links or aliases.", "Выберите доступные локальные файлы и папки без ссылок и псевдонимов.")
            model.failed = true
            return false
        }
        model.recipient = ""
        model.finderSelection = selection
        model.note = Notice("Choose a recipient for the items from Finder.", "Выберите получателя для отправки из Finder.")
        model.failed = false
        return true
    }
}

extension Model {
    func driveSend(_ command: Command) {
        guard driveEnabled, connected,
              command.id == nil || peers.contains(where: { Drive.matches(command, $0) }),
              drive.pending == nil || ["drive-cancel", "drive-stop", "drive-unmount"].contains(command.cmd),
              send(command) else { return }
        drive.sent(command)
    }

    func mountFinder(_ peer: Peer) {
        let current = session
        let details = peer.display + " · " + peer.id + "\n" + (peer.fp ?? "") + "\n\n" +
            L("TailShare will start a read-only WebDAV server on this Mac. Any local app with its secret address can read and copy this device’s shared files. Finder may remember the address and cache files.",
              "TailShare запустит на этом Mac локальный сервер WebDAV только для чтения. Любая местная программа с секретным адресом сможет читать и копировать открытые устройством файлы. Finder может сохранить адрес и копии файлов.")
        guard confirm(L("Allow Finder access for one hour?", "Открыть доступ для Finder на час?"),
                      details, L("Allow", "Разрешить")), current == session,
              drive.mount == nil, drive.pending == nil else { return }
        driveSend(Command("drive-mount", id: peer.id, fp: peer.fp))
    }

    func shareFolder(with peer: Peer) {
        let current = session
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.resolvesAliases = false
        guard panel.runModal() == .OK, let url = panel.url else { return }
        guard let selection = FinderSelection([url]), selection.folders.contains(url.path) else {
            note = Notice("Choose a local folder without links.", "Выберите локальную папку без ссылок.")
            failed = true
            return
        }
        let details = peer.display + " · " + peer.id + "\n" + (peer.fp ?? "") + "\n\n" + url.path + "\n\n" +
            L("The device can read and copy all files, including hidden files, in this folder and every subfolder. Stop sharing earlier in Drive.",
              "Устройство сможет читать и копировать все файлы, включая скрытые, в этой папке и во всех вложенных папках. Доступ можно закрыть раньше в Drive.")
        guard confirm(L("Allow read-only access for one hour?", "Разрешить чтение на один час?"), details,
                      L("Share folder", "Открыть доступ")), current == session, drive.pending == nil, drive.share == nil,
              selection.command(for: peer) != nil else { return }
        driveSend(Command("drive-share", id: peer.id, fp: peer.fp, value: url.path))
    }

    func removePin(_ file: FileItem) {
        let current = session
        guard drive.local, confirm(L("Remove this offline copy?", "Удалить локальную копию?"),
                file.name + "\n\n" + L("This removes the pinned copy on this Mac only. The original stays on the other device.",
                                     "Удалится только закреплённая копия на этом Mac. Оригинал останется на другом устройстве."),
                L("Remove", "Удалить")), current == session,
              let command = drive.request("drive-remove", file: file) else { return }
        driveSend(command)
    }

    func clearDrive() {
        let current = session
        if confirm(L("Clear Drive cache?", "Очистить кеш Drive?"),
                   L("This also deletes pinned copies on this Mac.", "Закреплённые копии на этом Mac тоже будут удалены."),
                   L("Clear", "Очистить")), current == session {
            driveSend(Command("drive-clear"))
        }
    }

    func saveDrive(_ file: FileItem) {
        let current = session
        let panel = NSSavePanel()
        panel.title = L("Save to a new file", "Сохранить в новый файл")
        let leaf = (file.name as NSString).lastPathComponent
        if !["", ".", "..", "/"].contains(leaf), !leaf.contains(":"), !leaf.contains("\\") {
            panel.nameFieldStringValue = leaf
        }
        guard panel.runModal() == .OK, let url = panel.url, current == session,
              let command = drive.request("drive-get", file: file, path: url.path) else { return }
        driveSend(command)
    }
}
