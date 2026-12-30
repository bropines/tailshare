// SPDX-License-Identifier: BSD-3-Clause
import Foundation

struct Connection: Codable, Equatable {
    let peer, address, pin, identity: String
    let approved: Bool
    let limit, expires: Int64
}

struct Entry: Codable, Equatable {
    let id, name: String
    let size: Int64
    let dir: Bool
}

struct Grant: Codable, Equatable {
    let connection: Connection
    let entries: [Entry]
}

enum Bridge {
    private static func run(_ connection: Connection, entry: Entry? = nil,
                            destination: URL? = nil, progress: Progress) throws -> Data {
        guard connection.approved, Double(connection.expires) > Date().timeIntervalSince1970 else {
            throw CocoaError(.fileReadNoPermission)
        }
        let encoder = JSONEncoder()
        var payload = try JSONSerialization.jsonObject(with: encoder.encode(connection)) as! [String: Any]
        if let entry, let destination {
            payload["entry"] = try JSONSerialization.jsonObject(with: encoder.encode(entry))
            payload["destination"] = destination.path
        }
        let key = UUID().uuidString
        progress.cancellationHandler = { TSDriveCancel(key) }
        defer { progress.cancellationHandler = nil }
        if progress.isCancelled { throw CocoaError(.userCancelled) }
        let input = String(decoding: try JSONSerialization.data(withJSONObject: payload), as: UTF8.self)
        guard let output = TSDriveRun(key, input) else {
            throw progress.isCancelled ? CocoaError(.userCancelled) : URLError(.cannotLoadFromNetwork)
        }
        defer { free(output) }
        return Data(String(cString: output).utf8)
    }

    static func preview(_ connection: Connection, progress: Progress) throws -> Grant {
        let data = try run(connection, progress: progress)
        let grant = Grant(connection: connection, entries: try JSONDecoder().decode([Entry].self, from: data))
        _ = try Tree(grant.entries)
        return grant
    }

    static func fetch(_ grant: Grant, entry: Entry, to url: URL, progress: Progress) throws {
        guard !entry.dir, grant.entries.contains(entry) else { throw CocoaError(.fileReadNoPermission) }
        _ = try run(grant.connection, entry: entry, destination: url, progress: progress)
    }
}

// Stable for the lifetime of an immutable grant. Identical bytes at two paths
// have distinct identifiers. Parent directories may be implicit in Drive.
struct Tree {
    struct Node {
        let key, parent, filename: String
        let entry: Entry?
    }
    private(set) var nodes = [String: Node]()

    init(_ entries: [Entry]) throws {
        guard (1...4096).contains(entries.count) else { throw CocoaError(.fileReadCorruptFile) }
        var paths = [String: String]()
        var explicit = Set<String>()
        for row in entries {
            let parts = row.name.components(separatedBy: "/")
            guard parts.count <= 32, row.name.utf8.count <= 1024, explicit.insert(row.name).inserted else {
                throw CocoaError(.fileReadCorruptFile)
            }
            var parent = "root"
            for (i, part) in parts.enumerated() {
                guard !part.isEmpty, part != ".", part != "..", part.utf8.count <= 255,
                      !part.contains(":"), !part.contains("\\"), !part.contains("\0") else {
                    throw CocoaError(.fileReadCorruptFile)
                }
                let lookup = parent + "/" + part.uppercased()
                let file = (i == parts.count - 1 && !row.dir) ? row : nil
                if let key = paths[lookup], let existing = nodes[key] {
                    guard existing.filename.utf8.elementsEqual(part.utf8), existing.entry == nil, file == nil else {
                        throw CocoaError(.fileReadCorruptFile)
                    }
                    parent = key
                } else {
                    guard nodes.count < 4096 else { throw CocoaError(.fileReadCorruptFile) }
                    let key = "ts-\(nodes.count)"
                    nodes[key] = Node(key: key, parent: parent, filename: part, entry: file)
                    paths[lookup] = key
                    parent = key
                }
            }
        }
    }
}
