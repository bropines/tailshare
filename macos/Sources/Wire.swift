import Foundation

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

    enum CodingKeys: String, CodingKey {
        case type, ips, peers, id, peer, kind, value, name, fp, ip, qr, message, total, done, outgoing, count, speed, eta, quota, rate
        case node = "self"
    }
}

enum BridgeError: Error { case frameTooLarge }

struct Command: Encodable {
    let cmd: String
    var id, fp, ip, value: String?
    var paths: [String]?
    var quota, rate: Int64?
    var outgoing: Bool?
    init(_ cmd: String, id: String? = nil, fp: String? = nil, ip: String? = nil, value: String? = nil,
         paths: [String]? = nil, quota: Int64? = nil, rate: Int64? = nil, outgoing: Bool? = nil) {
        self.cmd = cmd
        self.id = id
        self.fp = fp
        self.ip = ip
        self.value = value
        self.paths = paths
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
        self.total = event.total ?? 0
        self.count = event.count
        self.done = event.type == "progress" ? event.done : nil
        self.speed = event.speed
        self.eta = event.eta
        if event.type == "received" { value = event.value }
    }
    var isFile: Bool { kind == "file" || kind == "image" || kind == "batch" }
    var details: String {
        var parts = [String]()
        if !peer.isEmpty { parts.append(peer) }
        let totalLabel = ByteCountFormatter.string(fromByteCount: total, countStyle: .file)
        if let done {
            parts.append(ByteCountFormatter.string(fromByteCount: done, countStyle: .file) + " из " + totalLabel)
        } else {
            parts.append(totalLabel)
        }
        if let speed, speed > 0 {
            parts.append(ByteCountFormatter.string(fromByteCount: speed, countStyle: .file) + "/с")
        }
        if let eta, eta > 0 {
            parts.append(String(format: "осталось %lld:%02lld", eta / 60, eta % 60))
        }
        return parts.joined(separator: " · ")
    }
    var label: String {
        if kind == "batch" { return "Набор файлов" + (count.map { " · \($0) шт." } ?? "") }
        if isFile { return name.isEmpty ? "Файл" : name }
        return kind == "link" ? "Ссылка" : "Текст"
    }
}

struct Inbox {
    var pending = [Transfer]()
    var history = [Transfer]()
    var outgoing = [Transfer]()
    var progress: Double? {
        let bytes = outgoing.reduce(0.0) { $0 + Double($1.total) }
        guard bytes > 0 else { return nil }
        return outgoing.reduce(0.0) { $0 + Double($1.done ?? 0) } / bytes
    }

    mutating func update(_ event: Message) {
        if event.outgoing == true {
            guard let id = event.id else { return }
            if event.type == "finished" {
                outgoing.removeAll { $0.id == id }
            } else if event.type == "started" || event.type == "progress" {
                var transfer = event
                transfer.kind = event.kind ?? "file"
                transfer.peer = event.peer ?? ""
                if let item = Transfer(transfer) {
                    if let index = outgoing.firstIndex(where: { $0.id == id }) {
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
                pending[index].done = event.done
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
    func send(_ command: Command) -> Bool {
        guard !stopped, let data = try? command.line() else { return false }
        let dest = input.fileHandleForWriting
        writes.async { try? dest.write(contentsOf: data) }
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
