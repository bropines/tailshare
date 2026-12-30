import Foundation

struct Drive {
    private(set) var pending: Command?
    private(set) var share: Command?
    private(set) var mount: Command?
    private var finderURL: String?
    private(set) var revealedURL: String?
    var needsUnmount: Bool { mount != nil && finderURL == nil && !stopping }
    private(set) var stopping = false
    private(set) var source: Command?
    private(set) var files = [FileItem]()
    private(set) var preview: String?
    private(set) var previewName: String?
    private(set) var status: Notice?
    private var stale = false
    var idle: Bool { pending == nil && share == nil && mount == nil }
    var local: Bool { source?.cmd == "drive-pins" }

    static func matches(_ command: Command, _ peer: Peer) -> Bool {
        peer.usable && !peer.id.isEmpty && command.id == peer.id && command.fp == peer.fp
    }

    mutating func revealFinder(_ show: Bool) {
        revealedURL = show ? finderURL : nil
    }

    private mutating func forgetURL() {
        finderURL = nil
        revealedURL = nil
    }

    // Only accept the helper's exact loopback origin and 32-byte base64url token.
    private static func validURL(_ value: String) -> Bool {
        guard value.utf8.count < 96, let parts = URLComponents(string: value),
              let port = parts.port, (1...65535).contains(port) else { return false }
        let token = parts.path.dropFirst().dropLast()
        return token.utf8.count == 43 &&
            token.utf8.allSatisfy { (65...90).contains($0) || (97...122).contains($0) ||
                                   (48...57).contains($0) || $0 == 45 || $0 == 95 } &&
            value == "http://127.0.0.1:\(port)/\(token)/"
    }

    private mutating func clearFiles() {
        source = nil
        files = []
        preview = nil
        previewName = nil
    }

    mutating func validate(_ peers: [Peer]) {
        func missing(_ command: Command) -> Bool {
            command.id != nil && !peers.contains { Drive.matches(command, $0) }
        }
        if let mount, missing(mount) { forgetURL() }
        if let source, missing(source) { clearFiles() }
        if let pending, missing(pending) { stale = true }
    }

    func request(_ action: String, file: FileItem, path: String? = nil) -> Command? {
        guard let source, pending == nil, !file.id.isEmpty, file.dir != true,
              files.contains(where: { $0.id == file.id && $0.name == file.name && $0.dir != true }) else { return nil }
        switch action {
        case "drive-get": guard let path, path.hasPrefix("/") else { return nil }
        case "drive-preview": guard path == nil else { return nil }
        case "drive-pin": guard !local, path == nil else { return nil }
        default: return nil
        }
        return Command(action, id: source.id, fp: source.fp, value: file.id, paths: path.map { [$0] })
    }

    mutating func sent(_ command: Command) {
        switch command.cmd {
        case "drive-unmount":
            forgetURL()
            stopping = true
            return
        case "drive-stop", "drive-cancel": return
        case "drive-list", "drive-pins": clearFiles()
        case "drive-preview":
            preview = nil
            previewName = files.first { $0.id == command.value }?.name
        default: break
        }
        status = nil
        stale = false
        pending = command
    }

    mutating func receive(_ event: Message) {
        guard event.type == "drive", let action = event.action else { return }
        if action == "unmount" {
            if pending?.cmd == "drive-mount" { pending = nil }
            mount = nil
            forgetURL()
            stopping = false
            status = Notice("Finder access stopped", "Доступ для Finder закрыт")
            return
        }
        if action == "stop" {
            share = nil
            status = Notice("Sharing stopped", "Доступ закрыт")
            return
        }
        guard let command = pending,
              command.cmd == "drive-" + action || action == "cancel" || action == "error" else { return }
        pending = nil
        let value = event.value ?? ""
        if action == "mount" {
            mount = command
            forgetURL()
            if !stale, let id = command.id, event.peer == id, Self.validURL(value) {
                finderURL = value
            }
            return
        }
        if action == "error", command.cmd == "drive-mount" {
            status = Notice("Couldn’t start Finder access", "Не удалось открыть доступ для Finder")
            return
        }
        if action == "error" {
            status = Notice("Operation failed · " + value, "Операция не удалась · " + value)
            return
        }
        if action != "share", stale || (command.id != nil && event.peer != nil && event.peer != command.id) {
            status = Notice("Device changed. Refresh the list.", "Устройство изменилось. Обновите список.")
            return
        }
        switch action {
        case "share": share = command
        case "list", "pins":
            source = command
            files = event.items ?? []
        case "preview": preview = value
        case "get":
            let path = command.paths?.first ?? value
            status = Notice("Saved · " + path, "Сохранено · " + path)
        case "pin": status = Notice("Available offline", "Доступно без сети")
        case "clear":
            if local { clearFiles() }
            status = Notice("Cache cleared", "Кеш очищен")
        case "cancel": status = Notice("Operation cancelled", "Операция отменена")
        default: break
        }
    }
}
