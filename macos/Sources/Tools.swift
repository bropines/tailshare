import Foundation

struct ToolField: Decodable, Identifiable {
    let key, type, label, ru: String
    let optional: Bool?
    let `default`: String?
    var id: String { key }
    var title: String { L(label, ru) }
    var initial: String { type == "bool" ? (`default` == "true" ? "true" : "false") : (`default` ?? "") }

    func valid(_ value: String) -> Bool {
        guard !value.unicodeScalars.contains(where: CharacterSet.controlCharacters.contains) else { return false }
        if value.isEmpty { return optional == true && type != "bool" }
        guard value.utf8.count <= 4096, !value.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return false }
        switch type {
        case "bool": return value == "true" || value == "false"
        case "peer": return !value.hasPrefix("@")
        case "text": return true
        case "number":
            guard let n = UInt64(value), n > 0, n < 1 << 40,
                  value.utf8.allSatisfy({ (48...57).contains($0) }) else { return false }
            return key != "limit" || n <= 1 << 20
        case "file", "folder": return value.hasPrefix("/")
        case "ip":
            let octets = value.components(separatedBy: ".").compactMap(UInt8.init)
            guard octets.count == 4, octets.map(String.init).joined(separator: ".") == value else { return false }
            return octets[0] == 10 || octets[0] == 172 && (16...31).contains(octets[1]) ||
                   octets[0] == 192 && octets[1] == 168
        default: return false
        }
    }
}

struct ToolSpec: Decodable, Identifiable {
    let id, group, groupRu, title, ru, help, helpRu: String
    let fields: [ToolField]?
    let confirm, exclusive: Bool?
    var inputs: [ToolField] { fields ?? [] }
    var name: String { L(title, ru) }
    var explanation: String { L(help, helpRu) }
    func accepts(_ field: ToolField, _ value: String) -> Bool {
        guard field.valid(value) else { return false }
        if id.hasPrefix("relay-"), field.key == "url" {
            guard let origin = URLComponents(string: value), origin.scheme?.lowercased() == "https",
                  origin.host?.isEmpty == false, origin.user == nil, origin.password == nil,
                  origin.query == nil, origin.fragment == nil else { return false }
            return origin.path.isEmpty || origin.path == "/"
        }
        if id == "relay-receive", field.key == "sha256" {
            return value.utf8.count == 64 && value.allSatisfy { $0.isASCII && $0.isHexDigit }
        }
        if id == "relay-receive", field.key == "name" {
            return value != "." && !value.hasSuffix(".") && value == value.trimmingCharacters(in: .whitespaces) &&
                !value.contains(where: { "/\\:".contains($0) })
        }
        return true
    }

    var warning: String {
        L("This pauses normal receiving. Finish transfers, answer offers and stop Drive activity first.",
          "Обычный приём временно остановится. Завершите передачи, ответьте на запросы и остановите операции Drive.")
    }
}

struct Tools {
    var catalog: [ToolSpec] = []
    private(set) var chosen = ""
    var values = [String: String]()
    private(set) var running: String?
    private(set) var output = ""
    private(set) var stopping = false
    private(set) var guestQR: Data?
    private(set) var status: Notice?
    var selected: ToolSpec? { catalog.first { $0.id == chosen } }
    var exclusive: Bool { running != nil && selected?.exclusive == true }

    mutating func select(_ id: String) {
        guard running == nil else { return }
        chosen = id
        values = [:]
        for field in selected?.inputs ?? [] { values[field.key] = field.initial }
        clearOutput()
    }

    mutating func clearOutput() {
        guestQR = nil
        output = ""
        if running == nil { status = nil }
    }

    func request(peers: [Peer], idle: Bool) -> Command? {
        guard running == nil, let spec = selected, !chosen.isEmpty,
              spec.exclusive != true || idle else { return nil }
        var cmd = Command("tool", value: chosen, accepted: true)
        var options = [String: String]()
        for field in spec.inputs {
            guard let value = values[field.key], spec.accepts(field, value), options[field.key] == nil else { return nil }
            if field.type == "peer", !value.isEmpty {
                guard cmd.fp == nil, let peer = peers.first(where: { $0.id == value && $0.usable }) else { return nil }
                guard let pin = peer.fp, pin.utf8.allSatisfy({ (48...57).contains($0) || (97...102).contains($0) }) else { return nil }
                cmd.fp = pin
            }
            options[field.key] = value
        }
        cmd.lang = Language.effective.rawValue
        cmd.options = options
        return cmd
    }

    mutating func submitted() {
        running = chosen
        clearOutput()
        status = Notice("Starting…", "Запуск…")
    }

    mutating func cancelRequested() {
        guard running != nil else { return }
        if running == "guest" { clearOutput() }
        stopping = true
        status = Notice("Stopping…", "Остановка…")
    }

    mutating func receive(_ event: Message) {
        guard event.type == "tool", let running, event.id == running else { return }
        switch event.action {
        case "started":
            if !stopping { status = Notice("Running", "Выполняется") }
        case "output":
            if running == "guest" {
                guard !stopping else { return }
                if let qr = event.qr, qr.utf8.count <= 512 << 10,
                   let png = Data(base64Encoded: qr), png.starts(with: [137,80,78,71,13,10,26,10]) {
                    guestQR = png
                }
            }
        case "done", "error":
            if running == "guest" { clearOutput() }
            self.running = nil
            stopping = false
            if event.action == "done" {
                status = Notice("Finished", "Завершено")
            } else if event.value == "context canceled" {
                status = Notice("Stopped", "Остановлено")
                return
            } else {
                status = Notice("Failed", "Ошибка")
            }
        default: return
        }
        // Never retain the URL or echo an error containing the guest token.
        if running == "guest", event.action != "output" {
            if event.value == "guest QR expired" { status = Notice("Link expired", "Ссылка истекла") }
            return
        }
        if let text = event.value, !text.isEmpty {
            // The helper may split a JSON line at a UTF-8 boundary every 32 KiB.
            if event.action != "output", !output.isEmpty, !output.hasSuffix("\n") { output += "\n" }
            output += text
            if event.action != "output", !text.hasSuffix("\n") { output += "\n" }
            let limit = 128 << 10
            if output.utf8.count > limit {
                output = "…\n" + String(decoding: output.utf8.suffix(limit - 8), as: UTF8.self)
            }
        }
    }
}
