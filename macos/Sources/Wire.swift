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
    let fp: String?
    var display: String { name.isEmpty ? id : name }
    var usable: Bool { trusted && (fp?.count == 64) }
}

struct Message: Decodable {
    let type: String
    var ips: [String]?
    var peers: [Peer]?
    var id, peer, kind, value, name, fp, ip, qr, message: String?
    var total, done, count, speed, eta, quota, rate: Int64?
    var outgoing: Bool?
    var node: String?
    var request: UUID?

    enum CodingKeys: String, CodingKey {
        case type, ips, peers, id, peer, kind, value, name, fp, ip, qr, message, total, done, outgoing, count, speed, eta, quota, rate
        case request
        case node = "self"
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

    var description: String { kind == "link" ? "ссылка" : "текст" }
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
    var id, fp, ip, value: String?
    var request: UUID?
    var paths: [String]?
    var parts: [DraftPart]?
    var quota, rate: Int64?
    var outgoing: Bool?
    init(_ cmd: String, id: String? = nil, fp: String? = nil, ip: String? = nil, value: String? = nil,
         paths: [String]? = nil, parts: [DraftPart]? = nil, quota: Int64? = nil, rate: Int64? = nil, outgoing: Bool? = nil) {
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

func limits(quotaMiB: String, rateKiB: String) -> Command? {
    guard let quota = Int64(quotaMiB), (1...(8 << 20)).contains(quota),
          let rate = Int64(rateKiB), rate == 0 || (64...(1 << 30)).contains(rate) else { return nil }
    return Command("settings", quota: quota << 20, rate: rate << 10)
}

// This hint is for display only. Never infer launch permissions from a file name.
func fileCategory(_ name: String) -> String? {
    switch (name as NSString).pathExtension.lowercased() {
    case "vcf", "vcard": return "Контакты"
    case "ics", "ical", "ifb", "vcs": return "Календарь"
    case "mp3", "m4a", "m4b", "aac", "wav", "flac", "aiff", "opus", "ogg", "oga", "caf": return "Аудио"
    case "mp4", "mov", "m4v", "mkv", "webm", "avi", "3gp", "ogv": return "Видео"
    case "gpx", "kml", "kmz", "geojson", "geo": return "Геоданные"
    case "txt", "md", "markdown", "rtf", "org": return "Заметка"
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
    var done, speed, eta, count: Int64?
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
        let totalLabel = ByteCountFormatter.string(fromByteCount: total, countStyle: .file)
        if let done {
            parts.append(ByteCountFormatter.string(fromByteCount: done, countStyle: .file) + " из " + totalLabel)
        } else {
            parts.append(totalLabel)
        }
        if !verifying, let speed, speed > 0 {
            parts.append(ByteCountFormatter.string(fromByteCount: speed, countStyle: .file) + "/с")
        }
        if !verifying, let eta, eta > 0 {
            parts.append(String(format: "осталось %lld:%02lld", eta / 60, eta % 60))
        }
        return parts.joined(separator: " · ")
    }
    var label: String {
        if kind == "batch" || kind == "bundle" { return "Набор файлов" + (count.map { " · \($0) шт." } ?? "") }
        if isFile { return name.isEmpty ? "Файл" : name }
        return kind == "link" ? "Ссылка" : "Текст"
    }
}

// Retain the result separately from the transient status bar. No message bodies,
// source paths or commands are needed to distinguish concurrent sends.
struct SendResult: Identifiable {
    let id, label, peer: String
    let error: String?
    init(_ item: Transfer, message: String?) {
        id = item.id
        label = item.label
        peer = item.peer
        switch message {
        case nil, "": error = nil
        case "context canceled": error = "Отправка прервана"
        case "context deadline exceeded", "expired": error = "Время ожидания истекло"
        case "untrusted peer": error = "Проверьте доверие к устройству"
        case "rejected": error = "Получатель отклонил запрос"
        case "invalid or changed file": error = "Проверьте, доступен ли исходный файл"
        default: error = "Доставка не подтверждена"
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
            } else if event.type == "started" || event.type == "progress" {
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
            title = "Нет подключения"
        } else if inbox.awaitingConsent > 0 {
            symbol = "tray.and.arrow.down.fill"
            title = "Ждут ответа · \(inbox.awaitingConsent)"
        } else if inbox.verifying {
            symbol = "hourglass"
            title = "Проверка передачи"
        } else if inbox.activeCount > 0 {
            symbol = "arrow.up.arrow.down.circle.fill"
            title = "Активные передачи · \(inbox.activeCount)"
        } else {
            symbol = "arrow.left.arrow.right"
            title = "Готов к обмену"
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
            while true {
                let part = stream.availableData
                if part.isEmpty { return }
                buffer.append(part)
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
