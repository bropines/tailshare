// SPDX-License-Identifier: BSD-3-Clause
import Foundation
import FileProvider

// Call only after showing the exact preview and obtaining user confirmation.
enum DriveHost {
    private static func location(_ group: String, _ id: String) throws -> URL {
        guard let base = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: group),
              let uuid = UUID(uuidString: id) else { throw CocoaError(.fileWriteNoPermission) }
        return base.appendingPathComponent(uuid.uuidString + ".json")
    }

    static func mount(_ grant: Grant, group: String, displayName: String) async throws -> NSFileProviderDomain {
        guard grant.connection.approved, Double(grant.connection.expires) > Date().timeIntervalSince1970 else {
            throw CocoaError(.fileReadNoPermission)
        }
        _ = try Tree(grant.entries)
        let id = UUID().uuidString
        var url = try location(group, id)
        let domain = NSFileProviderDomain(identifier: NSFileProviderDomainIdentifier(id), displayName: displayName)
        let bytes = try JSONEncoder().encode(grant)
        guard bytes.count <= 8 << 20 else { throw CocoaError(.fileWriteOutOfSpace) }
        #if os(iOS)
        try bytes.write(to: url, options: [.atomic, .completeFileProtection])
        #else
        try bytes.write(to: url, options: .atomic)
        #endif
        do {
            try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
            var values = URLResourceValues()
            values.isExcludedFromBackup = true
            try url.setResourceValues(values)
            try await NSFileProviderManager.add(domain)
            return domain
        } catch {
            try? FileManager.default.removeItem(at: url)
            throw error
        }
    }

    static func unmount(_ domain: NSFileProviderDomain, group: String) async throws {
        let url = try location(group, domain.identifier.rawValue)
        do { try FileManager.default.removeItem(at: url) }
        catch CocoaError.fileNoSuchFile {}
        try await NSFileProviderManager.remove(domain)
    }
}
