import AppKit
import UniformTypeIdentifiers

@objc(ShareViewController)
final class ShareViewController: NSViewController {
    private lazy var preview = NSTextField(wrappingLabelWithString: L("Loading…", "Загрузка…"))
    private lazy var save = NSButton(title: L("Save to TailShare", "Сохранить в TailShare"), target: nil, action: nil)
    private var draft: SharedDraft?
    private var started = false
    private var closed = false

    override func loadView() {
        Language.current = Language.read()
        let title = NSTextField(labelWithString: L("New TailShare Draft", "Новый черновик TailShare"))
        title.font = .boldSystemFont(ofSize: 16)
        preview.maximumNumberOfLines = 5
        preview.lineBreakMode = .byTruncatingMiddle
        let hint = NSTextField(wrappingLabelWithString: L("Open TailShare, choose a device and confirm sending. The draft is available for one hour.", "Затем откройте TailShare, выберите устройство и подтвердите отправку. Черновик доступен один час."))
        hint.textColor = .secondaryLabelColor
        save.target = self
        save.action = #selector(commit)
        save.isEnabled = false
        let cancel = NSButton(title: L("Cancel", "Отмена"), target: self, action: #selector(dismissShare))
        cancel.keyEquivalent = "\u{1b}"
        let buttons = NSStackView(views: [cancel, save])
        let content = NSStackView(views: [title, preview, hint, buttons])
        content.orientation = .vertical
        content.alignment = .leading
        content.spacing = 14
        content.edgeInsets = NSEdgeInsets(top: 18, left: 20, bottom: 18, right: 20)
        for text in [preview, hint] { text.widthAnchor.constraint(equalToConstant: 360).isActive = true }
        view = content
        preferredContentSize = NSSize(width: 400, height: 264)
    }

    override func viewDidAppear() {
        super.viewDidAppear()
        guard !started else { return }
        started = true
        let inputs = extensionContext?.inputItems.compactMap { $0 as? NSExtensionItem } ?? []
        let items = inputs.flatMap { $0.attachments ?? [] }
        guard items.count == 1, let provider = items.first else { display(nil); return }
        Self.load(provider) { [weak self] value in
            DispatchQueue.main.async { self?.display(value) }
        }
    }

    private func display(_ value: SharedDraft?) {
        guard !closed else { return }
        draft = value
        preview.stringValue = value?.preview ?? L("Choose one text item up to 64 KiB, a web link, a photo or a file up to 16 MiB. Use Finder for folders or larger files.", "Выберите один текст до 64 КиБ, веб-ссылку, фото или файл до 16 МиБ. Для папок и больших файлов используйте Finder.")
        save.isEnabled = value != nil
    }

    // Consume a temporary representation while the provider's grant is live.
    // Never pass a source URL or security bookmark to the main app.
    private nonisolated static func file(_ url: URL, name: String) -> SharedDraft? {
        guard url.isFileURL, (url.host ?? "").isEmpty || url.host == "localhost" else { return nil }
        let fd = open(url.path, O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK)
        guard fd >= 0 else { return nil }
        let handle = FileHandle(fileDescriptor: fd, closeOnDealloc: true)
        defer { try? handle.close() }
        var st = stat()
        guard fstat(fd, &st) == 0, st.st_mode & mode_t(S_IFMT) == mode_t(S_IFREG),
              st.st_size <= SharedDraft.maxBytes,
              let data = try? handle.read(upToCount: SharedDraft.maxBytes + 1), data.count == st.st_size
        else { return nil }
        return SharedDraft(.file, bytes: data, name: name)
    }

    private nonisolated static func load(_ provider: NSItemProvider, finish: @escaping (SharedDraft?) -> Void) {
        let isFile = provider.hasItemConformingToTypeIdentifier(UTType.fileURL.identifier)
        let representations = provider.registeredTypeIdentifiers.compactMap { UTType($0) }
        let content = representations.first { type in
            if type.conforms(to: .url) || type.conforms(to: .directory) { return false }
            if isFile { return type.conforms(to: .data) }
            return type.conforms(to: .image) || type.conforms(to: .movie) ||
                   type.conforms(to: .audio) || type.conforms(to: .pdf)
        }
        if let content, isFile || !provider.hasItemConformingToTypeIdentifier(UTType.url.identifier) {
            // The provider materializes a temporary file. No grant is required
            // for a copy already inside the extension's own sandbox.
            let name = provider.suggestedName ?? ("Shared." + (content.preferredFilenameExtension ?? "bin"))
            provider.loadFileRepresentation(forTypeIdentifier: content.identifier) { url, _ in
                finish(url.flatMap { file($0, name: name) })
            }
        } else if isFile {
            // A raw file URL may point anywhere. Only follow an explicit
            // security-scoped grant, never a path from text or arbitrary bytes.
            provider.loadItem(forTypeIdentifier: UTType.fileURL.identifier, options: nil) { item, _ in
                guard let url = item as? URL, url.isFileURL,
                      url.startAccessingSecurityScopedResource() else { finish(nil); return }
                defer { url.stopAccessingSecurityScopedResource() }
                finish(file(url, name: url.lastPathComponent))
            }
        } else if provider.hasItemConformingToTypeIdentifier(UTType.url.identifier) {
            provider.loadItem(forTypeIdentifier: UTType.url.identifier, options: nil) { item, _ in
                let url = (item as? URL) ?? (item as? Data).flatMap { URL(dataRepresentation: $0, relativeTo: nil) }
                finish(url.flatMap { SharedDraft(.link, bytes: Data($0.absoluteString.utf8)) })
            }
        } else if provider.hasItemConformingToTypeIdentifier(UTType.plainText.identifier) {
            provider.loadItem(forTypeIdentifier: UTType.plainText.identifier, options: nil) { item, _ in
                let bytes = (item as? Data) ?? (item as? String).map { Data($0.utf8) }
                finish(bytes.flatMap { SharedDraft(.text, bytes: $0) })
            }
        } else { finish(nil) }
    }

    @objc private func commit() {
        guard !closed, let draft else { return }
        do {
            guard let store = ShareStore.current else { throw CocoaError(.fileWriteNoPermission) }
            try store.save(draft)
            closed = true
            extensionContext?.completeRequest(returningItems: nil, completionHandler: nil)
        } catch {
            preview.stringValue = L("Couldn’t save the draft. Open TailShare, check access to the shared folder and free up space for new drafts.", "Не удалось сохранить черновик. Откройте TailShare, проверьте доступ к общей папке и освободите место для новых черновиков.")
            save.isEnabled = false
        }
    }

    @objc private func dismissShare() {
        guard !closed else { return }
        closed = true
        extensionContext?.cancelRequest(withError: CocoaError(.userCancelled))
    }
}
