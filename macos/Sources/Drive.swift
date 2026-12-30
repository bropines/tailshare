import Foundation

struct Drive {
    private(set) var pending: Command?
    private(set) var share: Command?
    private(set) var needsStop = false
    private(set) var mount: Command?
    private var finderURL: String?
    private(set) var revealedURL: String?
    var needsUnmount: Bool { mount != nil && finderURL == nil && !stopping }
    private(set) var stopping = false
    private(set) var source: Command?
    private(set) var files = [FileItem]()
    private(set) var preview: String?
    private(set) var thumbnail: Data?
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
        thumbnail = nil
        previewName = nil
    }

    mutating func validate(_ peers: [Peer]) {
        func missing(_ command: Command) -> Bool {
            command.id != nil && !peers.contains { Drive.matches(command, $0) }
        }
        if let mount, missing(mount) { forgetURL() }
        if let share, missing(share) { needsStop = true }
        if let source, missing(source) { clearFiles() }
        if let pending, missing(pending) { stale = true }
    }

    func request(_ action: String, file: FileItem, path: String? = nil) -> Command? {
        guard let source, pending == nil, !file.id.isEmpty, file.dir != true,
              files.contains(where: { $0.id == file.id && $0.name == file.name && $0.dir != true }) else { return nil }
        switch action {
        case "drive-get": guard let path, path.hasPrefix("/") else { return nil }
        case "drive-remove": guard local, path == nil else { return nil }
        case "drive-thumbnail": guard path == nil, (file.size ?? 0) <= 16 << 20 else { return nil }
        case "drive-preview": guard path == nil else { return nil }
        case "drive-pin": guard !local, path == nil else { return nil }
        default: return nil
        }
        return Command(action, id: source.id, fp: source.fp, value: file.id, paths: action == "drive-pin" ? [file.name] : path.map { [$0] })
    }

    mutating func sent(_ command: Command) {
        switch command.cmd {
        case "drive-unmount":
            forgetURL()
            stopping = true
            return
        case "drive-stop": needsStop = false; return
        case "drive-cancel": return
        case "drive-list", "drive-pins": clearFiles()
        case "drive-preview", "drive-thumbnail":
            preview = nil
            thumbnail = nil
            previewName = files.first { $0.id == command.value }?.name
        default: break
        }
        status = nil
        stale = false
        pending = command
    }

    // Check the helper's PNG envelope and dimensions before passing it to AppKit.
    private static func imageData(_ value: String) -> Data? {
        guard value.utf8.count <= 700_000, let data = Data(base64Encoded: value),
              data.count >= 45, data.starts(with: [137,80,78,71,13,10,26,10,0,0,0,13,73,72,68,82]) else { return nil }
        for start in [16, 20] {
            let dimension = data[start..<start + 4].reduce(0) { $0 * 256 + Int($1) }
            guard (1...320).contains(dimension) else { return nil }
        }
        return data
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
            if pending?.cmd == "drive-share" { pending = nil }
            needsStop = false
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
        case "share":
            share = command
            needsStop = stale || event.peer != command.id
        case "list", "pins":
            source = command
            files = event.items ?? []
        case "preview": preview = value
        case "thumbnail":
            thumbnail = Self.imageData(value)
            if thumbnail == nil { status = Notice("Invalid thumbnail", "Некорректная миниатюра") }
        case "remove":
            if local {
                files.removeAll { $0.id == command.value }
                preview = nil
                thumbnail = nil
                previewName = nil
                status = Notice("Offline copy removed", "Локальная копия удалена")
            }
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
