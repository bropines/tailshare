import Foundation
#if os(macOS)
import Darwin
#else
import Glibc
#endif

// Only values cross the App Group boundary. Never accept a command, recipient,
// path, bookmark or file reference from an extension host.
struct SharedDraft: Codable, Identifiable {
    enum Kind: String, Codable { case text, link, file }
    static let maxBytes = 16 << 20
    let id: UUID
    let created: Date
    let kind: Kind
    let name: String
    let bytes: Data

    init?(_ kind: Kind, bytes: Data, name: String = "", created: Date = Date()) {
        self.id = UUID()
        self.created = created
        self.kind = kind
        self.name = name
        self.bytes = bytes
        guard valid else { return nil }
    }

    var text: String? { kind == .file ? nil : String(data: bytes, encoding: .utf8) }
    var valid: Bool {
        guard bytes.count <= Self.maxBytes else { return false }
        if kind == .file {
            return !name.isEmpty && name.utf8.count <= 200 && !name.hasPrefix(".")
                && !name.contains(where: { "/\\:".contains($0) })
                && !name.unicodeScalars.contains { [.control, .format].contains($0.properties.generalCategory) }
        }
        guard name.isEmpty, !bytes.isEmpty, bytes.count <= 64 << 10, !bytes.contains(0),
              let text else { return false }
        if kind == .text { return true }
        guard bytes.count <= 16 << 10,
              !text.unicodeScalars.contains(where: { $0.properties.isWhitespace || [.control,.format].contains($0.properties.generalCategory) }),
              !text.contains(where: { "\\\"<>".contains($0) }),
              let parts = URLComponents(string: text), let scheme = parts.scheme?.lowercased(),
              ["https", "http"].contains(scheme), parts.host?.isEmpty == false,
              parts.user == nil, parts.password == nil, (1...65535).contains(parts.port ?? 1)
        else { return false }
        return parts.url != nil
    }
    var preview: String {
        if let text { return text }
        return name + " · " + ByteCountFormatter.string(fromByteCount: Int64(bytes.count), countStyle: .file)
    }
}

// One immutable draft per UUID. No remote IPC listener and no polling timer.
struct ShareStore {
    let root: URL
    #if os(macOS)
    static var current: ShareStore? {
        guard let group = Bundle.main.object(forInfoDictionaryKey: "TailShareGroup") as? String,
              let container = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: group)
        else { return nil }
        return ShareStore(root: container)
    }
    #endif

    private func path(_ id: UUID) -> URL { root.appendingPathComponent(id.uuidString + ".tsdraft") }
    func remove(_ id: UUID) throws {
        // Never recurse into an unexpected directory at the draft location.
        guard unlink(path(id).path) == 0 else { throw CocoaError(.fileWriteUnknown) }
    }

    func available(now: Date = Date()) throws -> [UUID] {
        let entries = try FileManager.default.contentsOfDirectory(at: root, includingPropertiesForKeys: nil)
        for url in entries where url.pathExtension == "writing" {
            guard UUID(uuidString: url.deletingPathExtension().lastPathComponent) != nil else { continue }
            var st = stat()
            guard lstat(url.path, &st) == 0 else { continue }
            #if os(macOS)
            let modified = st.st_mtimespec.tv_sec
            #else
            let modified = st.st_mtim.tv_sec
            #endif
            if now.timeIntervalSince1970 - Double(modified) > 3601 { _ = unlink(url.path) }
        }
        // Avoid decoding up to 64 MiB whenever the app gains focus.
        return try pending().filter { id in
            var st = stat()
            guard lstat(path(id).path, &st) == 0 else { return false }
            #if os(macOS)
            let modified = st.st_mtimespec.tv_sec
            #else
            let modified = st.st_mtim.tv_sec
            #endif
            guard st.st_mode & mode_t(S_IFMT) == mode_t(S_IFREG), st.st_nlink == 1,
                  st.st_size > 0, st.st_size <= SharedDraft.maxBytes + 4096,
                  now.timeIntervalSince1970 - Double(modified) <= 3601 else {
                try? remove(id)
                return false
            }
            return true
        }
    }

    func save(_ draft: SharedDraft) throws {
        // Two sharing hosts can be open at once. Serialize quota checks
        // without blocking the extension's UI while another writer commits.
        let fd = open(root.appendingPathComponent(".draft-lock").path,
                      O_CREAT | O_WRONLY | O_NONBLOCK | O_CLOEXEC | O_NOFOLLOW, 0o600)
        guard fd >= 0 else { throw CocoaError(.fileWriteNoPermission) }
        defer { close(fd) }
        guard flock(fd, LOCK_EX | LOCK_NB) == 0, draft.valid, try available().count < 4 else { throw CocoaError(.fileWriteOutOfSpace) }
        let encoder = PropertyListEncoder()
        encoder.outputFormat = .binary
        let data = try encoder.encode(draft)
        let temporary = root.appendingPathComponent(UUID().uuidString + ".writing")
        try data.write(to: temporary, options: .withoutOverwriting)
        defer { _ = unlink(temporary.path) }
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: temporary.path)
        try FileManager.default.moveItem(at: temporary, to: path(draft.id))
    }

    func pending() throws -> [UUID] {
        let entries = try FileManager.default.contentsOfDirectory(at: root, includingPropertiesForKeys: nil)
        return entries.compactMap { url -> UUID? in
            guard url.pathExtension == "tsdraft",
                  let id = UUID(uuidString: url.deletingPathExtension().lastPathComponent),
                  path(id).lastPathComponent == url.lastPathComponent else { return nil }
            return id
        }.sorted { $0.uuidString < $1.uuidString }
    }

    func read(_ id: UUID, now: Date = Date()) -> SharedDraft? {
        let fd = open(path(id).path, O_RDONLY | O_NONBLOCK | O_CLOEXEC | O_NOFOLLOW)
        guard fd >= 0 else { return nil }
        let handle = FileHandle(fileDescriptor: fd, closeOnDealloc: true)
        defer { try? handle.close() }
        var st = stat()
        let limit = SharedDraft.maxBytes + 4096
        guard fstat(fd, &st) == 0, st.st_mode & mode_t(S_IFMT) == mode_t(S_IFREG),
              st.st_nlink == 1, st.st_size > 0, st.st_size <= limit,
              let data = try? handle.read(upToCount: limit), data.count == st.st_size,
              let item = try? PropertyListDecoder().decode(SharedDraft.self, from: data),
              item.id == id, item.valid, (0...3600).contains(now.timeIntervalSince(item.created))
        else { return nil }
        return item
    }
}
