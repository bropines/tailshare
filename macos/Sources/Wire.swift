import Foundation
#if os(macOS)
import Darwin
#else
import Glibc
#endif

struct Peer: Decodable, Identifiable {
    let id: String
    let name: String
    let trusted: Bool
    let online: Bool
    var route: String? = nil
    let fp: String?
    var display: String { name.isEmpty ? id : name }
    var usable: Bool { trusted && (fp?.count == 64) }
}

struct FileItem: Decodable, Identifiable {
    let id, name: String
    let size: Int64?
    let dir: Bool?
    let done, total: Int64?
    let peer: String?
}

enum MCPGrant: String, CaseIterable {
    case send, receive, manage

    var description: String {
        switch self {
        case .send:
            return L("List paired names and IDs. Request sending text, links or a file you select.",
                     "Имена и ID сопряжённых устройств. Запрос отправки текста, ссылки или выбранного вами файла.")
        case .receive:
            return L("List incoming offer details. Request accepting or rejecting an offer.",
                     "Данные входящих предложений. Запрос на приём или отклонение.")
        case .manage:
            return L("List transfer details. Request pausing, resuming or canceling a transfer.",
                     "Сведения о передачах. Запрос на паузу, возобновление или отмену.")
        }
    }
}

enum MCPAction: String, CaseIterable {
    case text, link, file, accept, reject, pause, resume, cancel

    var grant: MCPGrant {
        switch self {
        case .text, .link, .file: return .send
        case .accept, .reject: return .receive
        case .pause, .resume, .cancel: return .manage
        }
    }

    var title: String {
        switch self {
        case .text: return L("Send text", "Отправить текст")
        case .link: return L("Send link", "Отправить ссылку")
        case .file: return L("Send file", "Отправить файл")
        case .accept: return L("Accept offer", "Принять предложение")
        case .reject: return L("Reject offer", "Отклонить предложение")
        case .pause: return L("Pause transfer", "Приостановить передачу")
        case .resume: return L("Resume transfer", "Возобновить передачу")
        case .cancel: return L("Cancel transfer", "Отменить передачу")
        }
    }
}

struct MCPReview: Equatable, Identifiable {
    let id, peer, fingerprint, content: String
    let action: MCPAction
    let revision = UUID()
}

private func validHex(_ value: String, _ length: Int) -> Bool {
    value.utf8.count == length && value.allSatisfy({ $0.isASCII && $0.isHexDigit })
}

struct MCPDiagnostics {
    private(set) var enabled = false
    private(set) var config = ""
    private(set) var failure: Notice?
    private(set) var session: String?
    private(set) var grants = Set<MCPGrant>()
    private(set) var pending: MCPReview?

    mutating func select(_ grant: MCPGrant, _ selected: Bool) {
        guard !enabled else { return }
        if selected { grants.insert(grant) } else { grants.remove(grant) }
    }

    func enable() -> Command? {
        guard !enabled, let session else { return nil }
        var cmd = Command("mcp-enable", value: session, accepted: true)
        cmd.options = Dictionary(uniqueKeysWithValues: grants.map { ($0.rawValue, "1") })
        return cmd
    }

    // Only one prompt at a time. Never let a following request replace the
    // action the user is reviewing. Decisions bind to the exact local review.
    mutating func review(_ event: Message) -> Command? {
        guard event.type == "mcp-confirm", let id = event.id, validHex(id, 32) else { return nil }
        guard enabled, session != nil, pending == nil, failure == nil,
              let action = MCPAction(rawValue: event.action ?? ""), grants.contains(action.grant),
              let peer = event.peer, !peer.isEmpty, let fp = event.fp, validHex(fp, 64),
              action == .file || !(event.value ?? "").isEmpty else {
            return Command("mcp-decision", id: id, accepted: false)
        }
        pending = MCPReview(id: id, peer: peer, fingerprint: fp, content: event.value ?? "", action: action)
        return nil
    }

    mutating func decide(_ review: MCPReview, allow: Bool, file: String? = nil) -> Command? {
        guard enabled, pending == review else { return nil }
        pending = nil
        let validFile = file?.hasPrefix("/") == true && file?.utf8.contains(0) == false
        let approved = allow && grants.contains(review.action.grant) && (review.action != .file || validFile)
        return Command("mcp-decision", id: review.id, value: approved && review.action == .file ? file : nil, accepted: approved)
    }

    mutating func receive(_ event: Message) {
        if event.type == "mcp-expired" {
            if pending?.id == event.id { pending = nil }
            return
        }
        guard event.type == "mcp" || event.type == "ready" else { return }
        if event.type == "ready" || event.mcpSession != nil {
            pending = nil
            session = event.mcpSession.flatMap { validHex($0, 32) ? $0 : nil }
            if !enabled { grants.removeAll() }
        }
        guard event.type == "mcp", let active = event.enabled else { return }
        enabled = active
        switch event.error ?? "" {
        case "": failure = nil
        case "cleanup":
            failure = Notice("MCP stopped, but the temporary key may remain on disk.",
                             "MCP остановлен, но временный ключ мог остаться на диске.")
        default:
            failure = Notice("MCP failed. Try again.", "Ошибка MCP. Повторите попытку.")
        }
        let options = event.options ?? [:]
        grants = enabled && failure == nil ? Set(MCPGrant.allCases.filter { options[$0.rawValue] == "1" }) : []
        if let pending, !grants.contains(pending.action.grant) { self.pending = nil }
        config = enabled && failure == nil ? (event.config ?? "") : ""
    }
}

struct Message: Decodable {
    var options: [String: String]?
    var enabled: Bool?
    var config, error, mcpSession: String?
    var tools: [ToolSpec]?
    var items: [FileItem]? = nil
    let type: String
    var action: String?
    var ips, auto: [String]?
    var route: String?
    var peers: [Peer]?
    var id, peer, kind, value, name, fp, ip, qr, message, messageEn: String?
    var total, done, count, speed, eta, quota, rate: Int64?
    var ram, disk: Int?
    var prefetch: Bool?
    var streams: Int?
    var eco: Bool?
    var compression: Bool?
    var quic, prehash, quicAvailable: Bool?
    var allowsQUIC: Bool {
        let route = ip ?? ""
        return quicAvailable != false && (route.isEmpty || route.hasPrefix("auto:"))
    }
    var outgoing: Bool?
    var node: String?
    var request: UUID?

    enum CodingKeys: String, CodingKey {
        case items, type, ips, auto, route, peers, id, peer, kind, value, name, fp, ip, qr, message, messageEn, total, done, outgoing, count, speed, eta, quota, rate
        case tools, quic, quicAvailable, prehash, request, streams, eco, compression, action, ram, disk, prefetch
        case enabled, config, error, mcpSession, options
        case node = "self"
    }

    // Keep message untouched for delivery semantics and older helpers.
    var notice: Notice {
        let raw = message ?? ""
        if let translated = Notice.transferError(raw) { return translated }
        switch raw {
        case "Соединение закрыто": return Notice("Connection closed", raw)
        case "Отправка…": return Notice("Sending…", raw)
        case "Доставлено": return Notice("Delivered", raw)
        case "Файл сохранён": return Notice("File saved", raw)
        case "Очередь заполнена": return Notice("Queue full", raw)
        case "Отменено до начала отправки": return Notice("Canceled before sending", raw)
        case "Подключитесь к сети": return Notice("Connect to a network", raw)
        default:
            let fallback = Notice("The operation failed. Check your connection and try again.",
                                  "Операция не удалась. Проверьте подключение и повторите попытку.")
            let russian = raw.unicodeScalars.contains { (0x0400...0x04FF).contains($0.value) }
            if let messageEn, !messageEn.isEmpty, !russian || raw != messageEn {
                return Notice(messageEn, russian ? raw : fallback.ru)
            }
            return russian ? Notice(fallback.en, raw) : fallback
        }
    }
}

extension Notice {
    static func transferError(_ raw: String) -> Notice? {
        switch raw {
        case "context canceled": return Notice("Transfer canceled", "Отправка прервана")
        case "context deadline exceeded", "expired": return Notice("Request timed out", "Время ожидания истекло")
        case "untrusted peer": return Notice("Check trust for this device", "Проверьте доверие к устройству")
        case "rejected": return Notice("The recipient declined the request", "Получатель отклонил запрос")
        case "invalid or changed file": return Notice("Check that the source file is available", "Проверьте, доступен ли исходный файл")
        case "busy": return Notice("Device busy. Try again later.", "Устройство занято. Повторите попытку позже.")
        case "invalid link": return Notice("Invalid link", "Недопустимая ссылка")
        case "unknown or inactive offer": return Notice("This request is no longer active", "Этот запрос уже недействителен")
        case "tailshare closed": return Notice("TailShare disconnected", "TailShare отключён")
        case "unexpected protocol response": return Notice("Unexpected response from the device", "Неожиданный ответ устройства")
        case "invalid TailShare pairing code": return Notice("Invalid TailShare pairing code", "Неверный код сопряжения TailShare")
        case "that is your own fingerprint": return Notice("This is your own fingerprint", "Это отпечаток вашего устройства")
        case "expected peer ID and full SHA-256 fingerprint": return Notice("Enter the peer ID and full SHA-256 fingerprint", "Введите ID устройства и полный отпечаток SHA-256")
        case "peer has no pin": return Notice("Pair this device first", "Сначала выполните сопряжение")
        case "pin conflict, unpin first": return Notice("Fingerprint changed. Revoke the old trust first.", "Отпечаток изменился. Сначала отзовите прежнее доверие.")
        case "fingerprint already belongs to another peer": return Notice("This fingerprint belongs to another device", "Этот отпечаток принадлежит другому устройству")
        case "invalid trust entry", "invalid trust store": return Notice("Invalid trust settings", "Повреждены настройки доверия")
        case "unknown or expired Tailscale peer": return Notice("Unknown or expired Tailscale device", "Устройство Tailscale неизвестно или срок его действия истёк")
        case "Tailscale peer address changed": return Notice("The Tailscale device address changed", "Адрес устройства Tailscale изменился")
        case "Tailscale profile or address changed, restart TailShare":
            return Notice("Tailscale profile or address changed. Restart TailShare.", "Профиль или адрес Tailscale изменился. Перезапустите TailShare.")
        case "no usable Tailscale address": return Notice("No usable Tailscale address", "Нет доступного адреса Tailscale")
        case "invalid LAN peer or local fingerprint": return Notice("Invalid LAN device or local fingerprint", "Неверное устройство LAN или локальный отпечаток")
        case "listener stopped": return Notice("The receiver stopped", "Приём остановлен")
        case "no active operation": return Notice("No transfer in progress", "Нет активных передач")
        case "queue full", "queue capacity is 32": return Notice("The transfer queue is full", "Очередь передач заполнена")
        case "unsupported transfer": return Notice("Unsupported transfer", "Этот тип передачи не поддерживается")
        case "invalid inbox directory", "inbox directory must be private": return Notice("Check the inbox folder and permissions", "Проверьте папку входящих и права доступа к ней")
        case "invalid folder", "choose a regular folder with a portable name": return Notice("Choose a folder with a portable name", "Выберите папку с допустимым именем")
        case "source changed, select it again", "folder changed", "folder contents changed", "batch changed", "missing batch", "invalid or missing entry":
            return Notice("Selection changed. Choose the items again.", "Выделение изменилось. Выберите объекты заново.")
        case "destination inside source": return Notice("Choose a location outside the source folder", "Выберите место вне исходной папки")
        case "special file or link in selected folder", "expected a regular file, not a symlink or directory":
            return Notice("Choose regular files without symbolic links", "Выберите обычные файлы без символических ссылок")
        case "unsafe, duplicate or excessive batch entries", "unsafe, duplicate or excessive folder entries":
            return Notice("Check for unsafe or duplicate names and the item count", "Проверьте имена, повторы и количество объектов")
        case "expected PNG up to 32 megapixels", "clipboard PNG exceeds 64 MiB":
            return Notice("Choose an image up to 32 megapixels and 64 MiB", "Выберите изображение до 32 мегапикселей и 64 МиБ")
        default: return nil
        }
    }
}

enum BridgeError: Error { case frameTooLarge }

struct DraftPart: Encodable, Equatable {
    let kind: String
    let value: String
    init?(_ value: String, asLink: Bool) {
        guard !value.isEmpty, value.utf8.count <= 64 << 10, !value.utf8.contains(0),
              !asLink || linkURL(value) != nil else { return nil }
        kind = asLink ? "link" : "text"
        self.value = value
    }

    var description: String { kind == "link" ? L("link", "ссылка") : L("text", "текст") }
    var filename: String { "001-\(kind).txt" }

    func bundle(to peer: Peer, paths: [String]) -> Command? {
        // One manifest entry is reserved for the draft. The helper also checks
        // nested directories and conflicts before announcing the batch.
        guard peer.usable, !peer.id.isEmpty, !paths.isEmpty, paths.count < 4096,
              paths.allSatisfy({ $0.hasPrefix("/") && !$0.utf8.contains(0) }) else { return nil }
        let command = Command("bundle", id: peer.id, fp: peer.fp, paths: paths, parts: [self])
        guard (try? command.line()) != nil else { return nil }
        return command
    }
}

struct Command: Encodable {
    let cmd: String
    var lang: String?
    var options: [String: String]?
    var accepted: Bool?
    var id, fp, ip, value: String?
    var request: UUID?
    var paths: [String]?
    var parts: [DraftPart]?
    var quota, rate: Int64?
    var ram, disk: Int?
    var prefetch: Bool?
    var streams: Int?
    var eco: Bool?
    var compression: Bool?
    var quic, prehash: Bool?
    var outgoing: Bool?
    init(_ cmd: String, id: String? = nil, fp: String? = nil, ip: String? = nil, value: String? = nil,
         paths: [String]? = nil, parts: [DraftPart]? = nil, quota: Int64? = nil, rate: Int64? = nil, outgoing: Bool? = nil, accepted: Bool? = nil) {
        self.accepted = accepted
        self.cmd = cmd
        self.id = id
        self.fp = fp
        self.ip = ip
        self.value = value
        self.paths = paths
        self.parts = parts
        self.quota = quota
        self.rate = rate
        self.outgoing = outgoing
    }

    func line() throws -> Data {
        var data = try JSONEncoder().encode(self)
        data.append(10)
        guard data.count <= 512 << 10 else { throw BridgeError.frameTooLarge }
        return data
    }
}

// A local click and confirmation are still required. Never interpret a link as a process argument.
func linkURL(_ value: String) -> URL? {
    guard value.utf8.count <= 16_384, !value.contains(where: { "\\\"<>".contains($0) }),
          !value.unicodeScalars.contains(where: {
              $0.properties.isWhitespace || $0.properties.generalCategory == .control ||
              $0.properties.generalCategory == .format
          }),
          let parts = URLComponents(string: value),
          let scheme = parts.scheme?.lowercased(),
          ["http", "https", "tg", "steam", "zoommtg", "spotify", "discord"].contains(scheme),
          parts.user == nil, parts.password == nil, parts.host?.isEmpty == false,
          (1...65535).contains(parts.port ?? 1)
    else { return nil }
    return parts.url
}

func limits(quotaMiB: String, rateKiB: String, streams: Int, eco: Bool, compression: Bool = false,
            quic: Bool = false, prehash: Bool = false, ram: String = "0", disk: String = "0", prefetch: Bool = false) -> Command? {
    guard let ram = Int(ram), (0...512).contains(ram), let disk = Int(disk), (0...65536).contains(disk),
          (0...32).contains(streams), let quota = Int64(quotaMiB), (1...(8 << 20)).contains(quota),
          let rate = Int64(rateKiB), rate == 0 || (64...(1 << 30)).contains(rate) else { return nil }
    var command = Command("settings", quota: quota << 20, rate: rate << 10)
    command.ram = ram
    command.disk = disk
    command.prefetch = prefetch
    command.streams = streams
    command.eco = eco
    command.compression = compression
    command.quic = quic
    command.prehash = prehash
    return command
}

// This hint is for display only. Never infer launch permissions from a file name.
func fileCategory(_ name: String) -> String? {
    switch (name as NSString).pathExtension.lowercased() {
    case "vcf", "vcard": return L("Contacts", "Контакты")
    case "ics", "ical", "ifb", "vcs": return L("Calendar", "Календарь")
    case "mp3", "m4a", "m4b", "aac", "wav", "flac", "aiff", "opus", "ogg", "oga", "caf": return L("Audio", "Аудио")
    case "mp4", "mov", "m4v", "mkv", "webm", "avi", "3gp", "ogv": return L("Video", "Видео")
    case "gpx", "kml", "kmz", "geojson", "geo": return L("Location", "Геоданные")
    case "txt", "md", "markdown", "rtf", "org": return L("Note", "Заметка")
    default: return nil
    }
}

struct Transfer: Identifiable {
    let id: String
    let peer: String
    let kind: String
    let name: String
    let total: Int64
    var value: String?
    var route: String?
    var done, speed, eta, count: Int64?
    var hashing = false
    var accepted = false

    init?(_ event: Message) {
        guard let id = event.id, !id.isEmpty, let peer = event.peer, let kind = event.kind else { return nil }
        self.id = id
        self.peer = peer
        self.kind = kind
        self.name = event.name ?? ""
        self.total = max(0, event.total ?? 0)
        self.count = event.count
        self.done = event.type == "progress" ? event.done.map { min(max(0, $0), max(0, event.total ?? 0)) } : nil
        self.hashing = event.type == "hashing"
        self.route = event.route
        self.speed = event.speed
        self.eta = event.eta
        if event.type == "received" { value = event.value }
    }
    var isFile: Bool { kind == "file" || kind == "image" || kind == "batch" }
    // "progress" counts acknowledged bytes. Only finished/received proves delivery.
    var verifying: Bool { isFile && total > 0 && done == total }
    var fraction: Double? {
        guard let done, total > 0 else { return nil }
        return Double(done) / Double(total)
    }
    var details: String {
        var parts = [String]()
        if isFile && kind != "batch", let category = fileCategory(name) { parts.append(category) }
        if !peer.isEmpty { parts.append(peer) }
        let totalLabel = byteLabel(total)
        if let done {
            parts.append(byteLabel(done) + L(" of ", " из ") + totalLabel)
        } else {
            parts.append(totalLabel)
        }
        if hashing { parts.append(L("Preparing SHA-256 and waiting for approval", "Подготовка SHA-256 и ожидание подтверждения")) }
        if let route { parts.append(route) }
        if !verifying, let speed, speed > 0 {
            parts.append(byteLabel(speed) + L("/s", "/с"))
        }
        if !verifying, let eta, eta > 0 {
            parts.append(String(format: L("%lld:%02lld left", "осталось %lld:%02lld"), eta / 60, eta % 60))
        }
        return parts.joined(separator: " · ")
    }
    var label: String { Self.label(kind: kind, name: name, count: count) }
    static func label(kind: String, name: String, count: Int64?) -> String {
        if kind == "batch" || kind == "bundle" { return L("File batch", "Набор файлов") + (count.map { L(" · \($0) items", " · \($0) шт.") } ?? "") }
        if kind == "file" || kind == "image" { return name.isEmpty ? L("File", "Файл") : name }
        return kind == "link" ? L("Link", "Ссылка") : L("Text", "Текст")
    }
}

// Retain the result separately from the transient status bar. No message bodies,
// source paths or commands are needed to distinguish concurrent sends.
struct SendResult: Identifiable {
    let id, peer: String
    private let kind, name: String
    private let count: Int64?
    private let failure: Notice?
    var label: String { Transfer.label(kind: kind, name: name, count: count) }
    var error: String? { failure?.text }
    init(_ item: Transfer, message: String?) {
        id = item.id
        kind = item.kind
        name = item.isFile ? item.name : ""
        count = item.count
        peer = item.peer
        if let message, !message.isEmpty {
            failure = Notice.transferError(message) ?? Notice("Delivery unconfirmed", "Доставка не подтверждена")
        } else {
            failure = nil
        }
    }
}

struct Inbox {
    var pending = [Transfer]()
    var history = [Transfer]()
    var outgoing = [Transfer]()
    var results = [SendResult]()
    var awaitingConsent: Int { pending.filter { !$0.accepted }.count }
    var activeCount: Int { pending.count - awaitingConsent + outgoing.count }
    var verifying: Bool { outgoing.contains { $0.verifying } || pending.contains { $0.verifying } }
    var progress: Double? {
        let bytes = outgoing.reduce(0.0) { $0 + Double($1.total) }
        guard bytes > 0 else { return nil }
        return outgoing.reduce(0.0) { $0 + Double($1.done ?? 0) } / bytes
    }

    mutating func update(_ event: Message) {
        if event.outgoing == true {
            guard let id = event.id else { return }
            if event.type == "finished" {
                guard let index = outgoing.firstIndex(where: { $0.id == id }) else { return }
                let item = outgoing.remove(at: index)
                results.insert(SendResult(item, message: event.message), at: 0)
                if results.count > 16 { results.removeLast() }
            } else if event.type == "started" || event.type == "hashing" || event.type == "progress" {
                var transfer = event
                let index = outgoing.firstIndex { $0.id == id }
                let previous = index.map { outgoing[$0] }
                transfer.kind = event.kind ?? previous?.kind ?? "file"
                transfer.peer = event.peer ?? previous?.peer ?? ""
                transfer.name = event.name ?? previous?.name
                transfer.total = event.total ?? previous?.total
                transfer.count = event.count ?? previous?.count
                if let item = Transfer(transfer) {
                    if let index {
                        outgoing[index] = item
                    } else { outgoing.append(item) }
                }
            }
            return
        }
        guard let id = event.id else { return }
        switch event.type {
        case "offer":
            if !pending.contains(where: { $0.id == id }), let item = Transfer(event) { pending.append(item) }
        case "accepted", "progress":
            if let index = pending.firstIndex(where: { $0.id == id }) {
                pending[index].accepted = true
                let total = pending[index].total
                pending[index].done = event.done.map { min(max(0, $0), total) }
                pending[index].route = event.route
                pending[index].speed = event.speed
                pending[index].eta = event.eta
            }
        case "expired", "cancelled", "failed", "received", "rejected":
            pending.removeAll { $0.id == id }
            if event.type == "received", let item = Transfer(event) {
                history.insert(item, at: 0)
                if history.count > 16 { history.removeLast() }
            }
        default: break
        }
    }
}

// Menu bar status deliberately omits names, paths, addresses and message bodies.
// The same symbol works in light and dark mode and does not rely on color.
struct MenuStatus {
    let symbol, title: String
    init(_ inbox: Inbox, connected: Bool) {
        if !connected {
            symbol = "bolt.slash"
            title = L("Disconnected", "Нет подключения")
        } else if inbox.awaitingConsent > 0 {
            symbol = "tray.and.arrow.down.fill"
            title = L("Awaiting approval · \(inbox.awaitingConsent)", "Ждут ответа · \(inbox.awaitingConsent)")
        } else if inbox.verifying {
            symbol = "hourglass"
            title = L("Verifying transfer", "Проверка передачи")
        } else if inbox.activeCount > 0 {
            symbol = "arrow.up.arrow.down.circle.fill"
            title = L("Active transfers · \(inbox.activeCount)", "Активные передачи · \(inbox.activeCount)")
        } else {
            symbol = "arrow.left.arrow.right"
            title = L("Ready to share", "Готов к обмену")
        }
    }
}

// One process per application window. Keep both streams separate from stdout logs.
final class PipeClient {
    private let process = Process()
    private let input = Pipe()
    private let output = Pipe()
    private let writes = DispatchQueue(label: "TailShare.stdin")
    private let reads = DispatchQueue(label: "TailShare.stdout")
    private var stopped = false

    func launch(executable: URL, handle: @escaping (Message?) -> Void) throws {
        process.executableURL = executable
        process.arguments = ["ui"]
        process.standardInput = input
        process.standardOutput = output
        process.standardError = FileHandle.nullDevice
        try process.run()
        let stream = output.fileHandleForReading
        reads.async {
            defer { handle(nil) }
            var buffer = Data()
            // Read one pipe fragment. Foundation's read(upToCount:) may
            // wait for the full count on Linux. availableData can raise
            // an Objective-C exception on a failed read.
            var chunk = [UInt8](repeating: 0, count: 65536)
            while true {
                let count = chunk.withUnsafeMutableBytes { bytes in
                    read(stream.fileDescriptor, bytes.baseAddress!, bytes.count)
                }
                if count < 0 && errno == EINTR { continue }
                guard count > 0 else { return }
                buffer.append(contentsOf: chunk.prefix(count))
                while let end = buffer.firstIndex(of: 10) {
                    let line = buffer[..<end]
                    guard line.count <= 4_194_304, let message = try? JSONDecoder().decode(Message.self, from: line) else { return }
                    buffer.removeSubrange(...end)
                    handle(message)
                }
                if buffer.count > 4_194_304 { return }
            }
        }
    }

    @discardableResult
    func send(_ command: Command, onFailure: (() -> Void)? = nil) -> Bool {
        guard !stopped, let data = try? command.line() else { return false }
        let dest = input.fileHandleForWriting
        writes.async {
            do { try dest.write(contentsOf: data) }
            catch {
                if let onFailure { DispatchQueue.main.async { onFailure() } }
            }
        }
        return true
    }

    func stop() {
        guard !stopped else { return }
        send(Command("quit"))
        stopped = true
        let child = process
        let dest = input.fileHandleForWriting
        writes.async { try? dest.close() }
        DispatchQueue.global().asyncAfter(deadline: .now() + 2) {
            if child.isRunning { child.terminate() }
        }
    }
}

// Finder supplies untrusted URLs. Reject the entire selection if any root is
// unsafe or disappears. The Go helper checks descendants at manifest time.
struct FinderSelection: Identifiable {
    let id = UUID()
    let urls: [URL]
    let folders: Set<String>
    private struct Root: Equatable {
        let device: dev_t
        let inode: ino_t
        let size: off_t
        let seconds, nanoseconds: Int
        let directory: Bool

        init?(_ path: String) {
            // Check each prefix before inspecting its child. Resolving symlinks
            // here would silently change what the user selected in Finder.
            let parts = path.split(separator: "/")
            guard let leaf = parts.last else { return nil }
            var parent = ""
            var info = stat()
            for component in parts.dropLast() {
                parent += "/" + component
                guard lstat(parent, &info) == 0,
                      info.st_mode & mode_t(S_IFMT) == mode_t(S_IFDIR) else { return nil }
            }
            guard lstat(parent + "/" + leaf, &info) == 0 else { return nil }
            let type = info.st_mode & mode_t(S_IFMT)
            guard type == mode_t(S_IFREG) || type == mode_t(S_IFDIR) else { return nil }
            directory = type == mode_t(S_IFDIR)
            device = info.st_dev
            inode = info.st_ino
            size = info.st_size
            #if os(macOS)
            let modified = info.st_mtimespec
            #else
            let modified = info.st_mtim
            #endif
            seconds = Int(modified.tv_sec)
            nanoseconds = Int(modified.tv_nsec)
        }
    }
    private var roots = [Root]()

    init?(_ urls: [URL]) {
        guard (1...4096).contains(urls.count) else { return nil }
        var paths = Set<String>()
        var directories = Set<String>()
        for url in urls {
            guard url.isFileURL, (url.host ?? "").isEmpty || url.host?.lowercased() == "localhost",
                  url.user == nil, url.password == nil, url.port == nil,
                  url.query == nil, url.fragment == nil, url.baseURL == nil,
                  url.path.hasPrefix("/"), !url.path.hasPrefix("//"), url.path != "/",
                  !url.pathComponents.contains(".."), !url.pathComponents.contains("."),
                  !url.path.unicodeScalars.contains(where: {
                      $0.properties.generalCategory == .control || $0.properties.generalCategory == .format
                  }), paths.insert(url.path).inserted else { return nil }
            guard let root = Root(url.path) else { return nil }
            #if os(macOS)
            guard let info = try? url.resourceValues(forKeys: [.volumeIsLocalKey, .isAliasFileKey]),
                  info.volumeIsLocal == true, info.isAliasFile != true else { return nil }
            #endif
            roots.append(root)
            if root.directory { directories.insert(url.path) }
        }
        guard let data = try? JSONEncoder().encode(urls.map(\.path)), data.count <= 500 << 10 else { return nil }
        self.urls = urls
        folders = directories
    }

    func command(for peer: Peer) -> Command? {
        guard peer.usable, !peer.id.isEmpty, let checked = FinderSelection(urls),
              checked.folders == folders, checked.roots == roots else { return nil }
        return Command("selection", id: peer.id, fp: peer.fp, paths: urls.map(\.path))
    }
}

// Correlate each submission, including a retry of the same draft, independently.
// Queuing a pipe write proves neither helper acceptance nor remote delivery.
struct ShareSubmissions {
    private struct Entry {
        let draft: UUID
        let directory: URL?
    }
    private var active = [UUID: Entry]()

    func contains(_ draft: UUID) -> Bool { active.values.contains { $0.draft == draft } }

    mutating func prepare(_ item: SharedDraft, for peer: Peer) throws -> Command {
        guard peer.usable, item.valid, !contains(item.id), active.count < 4 else {
            throw CocoaError(.fileWriteUnknown)
        }
        var command: Command
        var directory: URL?
        if item.kind == .file {
            let fm = FileManager.default
            let folder = fm.temporaryDirectory.appendingPathComponent(UUID().uuidString)
            try fm.createDirectory(at: folder, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
            let file = folder.appendingPathComponent(item.name)
            do { try item.bytes.write(to: file, options: .withoutOverwriting) }
            catch { try? fm.removeItem(at: folder); throw error }
            directory = folder
            command = Command("file", id: peer.id, fp: peer.fp, value: file.path)
        } else {
            guard let text = item.text, item.kind != .link || linkURL(text) != nil else {
                throw CocoaError(.fileReadCorruptFile)
            }
            command = Command(item.kind == .link ? "send" : "text", id: peer.id, fp: peer.fp, value: text)
        }
        let request = UUID()
        command.request = request
        active[request] = Entry(draft: item.id, directory: directory)
        return command
    }

    mutating func finish(_ request: UUID) -> UUID? {
        guard let entry = active.removeValue(forKey: request) else { return nil }
        if let folder = entry.directory { try? FileManager.default.removeItem(at: folder) }
        return entry.draft
    }

    mutating func abort(_ request: UUID) -> Bool { finish(request) != nil }

    mutating func reset() {
        for request in Array(active.keys) { _ = finish(request) }
    }
}
