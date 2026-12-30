// SPDX-License-Identifier: BSD-3-Clause
import Foundation
import FileProvider
import UniformTypeIdentifiers

private typealias ID = NSFileProviderItemIdentifier
private let denied = CocoaError(.fileWriteNoPermission)
private let missing = NSFileProviderError(.noSuchItem)

private final class Item: NSObject, NSFileProviderItem {
    let node: Tree.Node
    init(_ node: Tree.Node) { self.node = node }
    var itemIdentifier: ID { node.key == "root" ? .rootContainer : ID(node.key) }
    var parentItemIdentifier: ID { node.parent == "root" ? .rootContainer : ID(node.parent) }
    var filename: String { node.filename }
    var capabilities: NSFileProviderItemCapabilities { node.entry == nil ? [.allowsContentEnumerating] : [.allowsReading] }
    var contentType: UTType {
        guard node.entry != nil else { return .folder }
        guard let type = UTType(filenameExtension: (filename as NSString).pathExtension),
              type.conforms(to: .data) else { return .data }
        return type
    }
    var documentSize: NSNumber? { node.entry.map { NSNumber(value: $0.size) } }
    var itemVersion: NSFileProviderItemVersion {
        NSFileProviderItemVersion(contentVersion: Data((node.entry?.id ?? "dir").utf8),
                                  metadataVersion: Data(node.key.utf8))
    }
}

private final class Enumerator: NSObject, NSFileProviderEnumerator {
    let items: [Item]
    let anchor: NSFileProviderSyncAnchor
    let valid: () -> Bool
    init(_ items: [Item], domain: NSFileProviderDomain, valid: @escaping () -> Bool) {
        self.items = items
        self.valid = valid
        anchor = NSFileProviderSyncAnchor(Data(domain.identifier.rawValue.utf8))
    }
    func enumerateItems(for observer: NSFileProviderEnumerationObserver, startingAt page: NSFileProviderPage) {
        guard valid() else { return observer.finishEnumeratingWithError(missing) }
        observer.didEnumerate(items)
        observer.finishEnumerating(upTo: nil)
    }
    func enumerateChanges(for observer: NSFileProviderChangeObserver, from old: NSFileProviderSyncAnchor) {
        guard valid(), old == anchor else {
            return observer.finishEnumeratingWithError(NSFileProviderError(.syncAnchorExpired))
        }
        observer.finishEnumeratingChanges(upTo: anchor, moreComing: false)
    }
    func currentSyncAnchor(completionHandler: @escaping (NSFileProviderSyncAnchor?) -> Void) {
        completionHandler(valid() ? anchor : nil)
    }
    func invalidate() {}
}

final class TailShareProvider: NSObject, NSFileProviderReplicatedExtension {
    private let domain: NSFileProviderDomain
    private let work = OperationQueue()
    private let active = Progress(totalUnitCount: 1)
    required init(domain: NSFileProviderDomain) {
        self.domain = domain
        super.init()
        work.maxConcurrentOperationCount = 1
    }
    func invalidate() { active.cancel() }

    private func grant() throws -> Grant {
        guard !active.isCancelled,
              let group = Bundle.main.object(forInfoDictionaryKey: "TailShareAppGroup") as? String,
              let base = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: group),
              let uuid = UUID(uuidString: domain.identifier.rawValue) else { throw missing }
        let url = base.appendingPathComponent(uuid.uuidString + ".json")
        let data = try Data(contentsOf: url)
        guard data.count <= 8 << 20 else { throw missing }
        let value = try JSONDecoder().decode(Grant.self, from: data)
        guard value.connection.approved, Double(value.connection.expires) > Date().timeIntervalSince1970 else {
            throw NSFileProviderError(.notAuthenticated)
        }
        return value
    }

    private func lookup(_ identifier: NSFileProviderItemIdentifier, _ value: Grant) throws -> Item {
        if identifier == .rootContainer {
            return Item(Tree.Node(key: "root", parent: "root", filename: domain.displayName, entry: nil))
        }
        guard let node = try Tree(value.entries).nodes[identifier.rawValue] else { throw missing }
        return Item(node)
    }

    func item(for identifier: NSFileProviderItemIdentifier, request: NSFileProviderRequest,
              completionHandler: @escaping (NSFileProviderItem?, Error?) -> Void) -> Progress {
        do { completionHandler(try lookup(identifier, grant()), nil) }
        catch { completionHandler(nil, error) }
        return Progress(totalUnitCount: 0)
    }

    func enumerator(for containerItemIdentifier: NSFileProviderItemIdentifier,
                    request: NSFileProviderRequest) throws -> NSFileProviderEnumerator {
        let value = try grant()
        let tree = try Tree(value.entries)
        let all = containerItemIdentifier == .workingSet
        let key = containerItemIdentifier == .rootContainer ? "root" : containerItemIdentifier.rawValue
        if !all && key != "root" {
            guard let node = tree.nodes[key], node.entry == nil else { throw missing }
        }
        let items = tree.nodes.values.filter { all || $0.parent == key }.map(Item.init)
        return Enumerator(items, domain: domain) { [weak self] in
            guard let self else { return false }
            return (try? self.grant()) == value
        }
    }

    func fetchContents(for identifier: NSFileProviderItemIdentifier, version: NSFileProviderItemVersion?,
                       request: NSFileProviderRequest,
                       completionHandler: @escaping (URL?, NSFileProviderItem?, Error?) -> Void) -> Progress {
        let progress = Progress(totalUnitCount: 1)
        active.addChild(progress, withPendingUnitCount: 0)
        work.addOperation { [self] in
            defer { progress.completedUnitCount = 1 }
            do {
                let value = try grant()
                let item = try lookup(identifier, value)
                guard let entry = item.node.entry, version == nil || version == item.itemVersion,
                      let manager = NSFileProviderManager(for: domain) else { throw missing }
                let url = try manager.temporaryDirectoryURL().appendingPathComponent(UUID().uuidString)
                try Bridge.fetch(value, entry: entry, to: url, progress: progress)
                guard !progress.isCancelled, (try? grant()) == value else {
                    try? FileManager.default.removeItem(at: url)
                    throw CocoaError(.userCancelled)
                }
                completionHandler(url, item, nil)
            } catch is URLError {
                completionHandler(nil, nil, NSFileProviderError(.serverUnreachable))
            } catch { completionHandler(nil, nil, error) }
        }
        return progress
    }

    func createItem(basedOn itemTemplate: NSFileProviderItem, fields: NSFileProviderItemFields,
                    contents url: URL?, options: NSFileProviderCreateItemOptions, request: NSFileProviderRequest,
                    completionHandler: @escaping (NSFileProviderItem?, NSFileProviderItemFields, Bool, Error?) -> Void) -> Progress {
        completionHandler(nil, [], false, denied)
        return Progress(totalUnitCount: 0)
    }
    func modifyItem(_ item: NSFileProviderItem, baseVersion: NSFileProviderItemVersion,
                    changedFields: NSFileProviderItemFields, contents newContents: URL?,
                    options: NSFileProviderModifyItemOptions, request: NSFileProviderRequest,
                    completionHandler: @escaping (NSFileProviderItem?, NSFileProviderItemFields, Bool, Error?) -> Void) -> Progress {
        completionHandler(nil, [], false, denied)
        return Progress(totalUnitCount: 0)
    }
    func deleteItem(identifier: NSFileProviderItemIdentifier, baseVersion: NSFileProviderItemVersion,
                    options: NSFileProviderDeleteItemOptions, request: NSFileProviderRequest,
                    completionHandler: @escaping (Error?) -> Void) -> Progress {
        completionHandler(denied)
        return Progress(totalUnitCount: 0)
    }
}
