import SwiftUI
import AppKit
import Darwin

@main
@MainActor
struct TailShareApp: App {
    @NSApplicationDelegateAdaptor(FinderDelegate.self) private var finder
    @StateObject private var model = FinderDelegate.model
    @AppStorage("showMenuBarExtra") private var showMenuBarExtra = true

    init() { signal(SIGPIPE, SIG_IGN) }

    var body: some Scene {
        Window("TailShare", id: "main") {
            MainPane(model: model)
                .frame(minWidth: 760, minHeight: 540)
                .onAppear { model.connect(""); model.refreshShared() }
                .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
                    model.refreshShared()
                }
                .onDisappear { model.close() }
                .onReceive(NotificationCenter.default.publisher(for: NSApplication.willTerminateNotification)) { _ in
                    model.close()
                }
        }
        .defaultSize(width: 940, height: 650)
        .commands {
            SidebarCommands()
            CommandMenu(LocalizedStringKey(L("Transfer", "Обмен"))) {
                Button(L("Send Files…", "Отправить файлы…")) { model.chooseFiles(folder: false) }
                    .keyboardShortcut("o")
                    .disabled(model.tools.exclusive || model.selected == nil || model.finderSelection != nil)
                Button(L("Send Folder…", "Отправить папку…")) { model.chooseFiles(folder: true) }
                    .keyboardShortcut("o", modifiers: [.command, .shift])
                    .disabled(model.tools.exclusive || model.selected == nil || model.finderSelection != nil)
                Divider()
                Button(L("Inbox", "Входящие")) { model.page = .inbox }.keyboardShortcut("i")
                Button(L("Pairing", "Сопряжение")) { model.page = .pair }.keyboardShortcut("k")
                Divider()
                Picker(L("Language", "Язык"), selection: $model.language) {
                    ForEach(Language.allCases, id: \.self) { option in
                        Text(option.title).tag(option)
                    }
                }
                Toggle(L("Show in Menu Bar", "Показывать в строке меню"), isOn: $showMenuBarExtra)
            }
        }

        MenuBarExtra(isInserted: $showMenuBarExtra) {
            Text("TailShare · " + menuStatus.title)
            Divider()
            ForEach(model.pages, id: \.self) { page in
                Button {
                    FinderDelegate.showWindow()
                    if NSApp.modalWindow == nil { model.page = page }
                } label: {
                    Label(page.title, systemImage: page.icon)
                }
            }
            Divider()
            Button(L("Quit TailShare", "Завершить TailShare")) { NSApp.terminate(nil) }
        } label: {
            Image(systemName: menuStatus.symbol)
                .accessibilityLabel("TailShare · " + menuStatus.title)
                .help("TailShare · " + menuStatus.title)
        }
        .menuBarExtraStyle(.menu)
    }

    private var menuStatus: MenuStatus { MenuStatus(model.inbox, connected: model.connected) }
}

private enum AccentChoice: String, CaseIterable {
    case system, blue, teal, purple, pink, orange

    var title: String {
        switch self {
        case .system: return L("System", "Системный")
        case .blue: return L("Blue", "Синий")
        case .teal: return L("Teal", "Бирюзовый")
        case .purple: return L("Purple", "Фиолетовый")
        case .pink: return L("Pink", "Розовый")
        case .orange: return L("Orange", "Оранжевый")
        }
    }

    var color: Color {
        switch self {
        case .system: return Color(nsColor: .controlAccentColor)
        case .blue: return .blue
        case .teal: return .teal
        case .purple: return .purple
        case .pink: return .pink
        case .orange: return .orange
        }
    }
}

struct MainPane: View {
    @ObservedObject var model: Model
    @AppStorage("accent") private var accent: AccentChoice = .system

    var body: some View {
        NavigationSplitView {
            List(selection: $model.page) {
                ForEach(model.pages, id: \.self) { page in
                    Label(page.title, systemImage: page.icon)
                        .badge(page == .inbox ? model.inbox.awaitingConsent : 0)
                        .tag(page)
                }
            }
            .listStyle(.sidebar)
            .navigationTitle("TailShare")
            .navigationSplitViewColumnWidth(min: 168, ideal: 200)
            .safeAreaInset(edge: .bottom) {
                Button { model.page = .network } label: {
                    HStack(spacing: 8) {
                        Image(systemName: model.connected ? "checkmark.circle.fill" : "bolt.slash")
                            .foregroundStyle(model.connected ? Color.green : Color.secondary)
                        VStack(alignment: .leading, spacing: 2) {
                            Text(model.route.hasPrefix("auto:") ? "Tailscale + LAN" : model.route.isEmpty ? "Tailscale" : "LAN · " + model.route)
                                .lineLimit(1).font(.callout.weight(.medium))
                            Text(model.connected ? L("Connected", "Подключено") : L("Disconnected", "Нет подключения"))
                                .font(.caption).foregroundStyle(.secondary)
                        }
                        Spacer()
                        Image(systemName: "chevron.right").font(.caption).foregroundStyle(.secondary)
                    }.contentShape(Rectangle())
                }
                .buttonStyle(.plain).padding(14).help(L("Open network settings", "Открыть настройки сети"))
            }
        } detail: {
            VStack(spacing: 0) {
                switch model.page ?? .send {
                case .send: SendPane(model: model).disabled(model.tools.exclusive)
                case .inbox: InboxPane(model: model).disabled(model.tools.exclusive)
                case .pair: PairPane(model: model).disabled(model.tools.running != nil)
                case .drive: DrivePane(model: model).disabled(model.tools.exclusive)
                case .tools: ToolsPane(model: model)
                case .network: NetworkPane(model: model).disabled(model.tools.running != nil)
                }
                Divider()
                if model.tools.running != nil && model.page != .tools {
                    Button(L("Return to running tool", "К выполняемой операции")) { model.page = .tools }.padding(6)
                }
                HStack(spacing: 10) {
                    Image(systemName: model.failed ? "exclamationmark.triangle.fill" : "info.circle")
                        .foregroundStyle(model.failed ? Color.orange : Color.secondary)
                    Text(model.note.text).lineLimit(2).font(.callout).textSelection(.enabled).help(model.note.text)
                    Spacer()
                    if model.inbox.verifying {
                        Label(L("Verifying", "Проверка"), systemImage: "doc.badge.clock")
                            .font(.callout).help(L("Waiting for verification and delivery confirmation", "Ожидаем проверки и подтверждения доставки"))
                    }
                    if let progress = model.inbox.progress, progress < 1 {
                        ProgressView(value: progress).frame(width: 100)
                            .accessibilityLabel(L("Overall upload progress", "Общий прогресс отправки"))
                    }
                }
                .padding(.horizontal, 16).padding(.vertical, 10)
            }
            .navigationTitle((model.page ?? .send).title)
            .toolbar {
                Button {
                    model.refreshShared()
                    model.send(Command("interfaces"))
                    if model.connected { model.send(Command("peers")) }
                } label: { Label(L("Refresh", "Обновить"), systemImage: "arrow.clockwise") }
                .keyboardShortcut("r")
                .help(L("Refresh devices and networks", "Обновить список устройств и сетей"))
                Menu {
                    Picker(L("Accent color", "Цвет акцента"), selection: $accent) {
                        ForEach(AccentChoice.allCases, id: \.self) { choice in
                            Text(choice.title).tag(choice)
                        }
                    }.pickerStyle(.inline)
                } label: {
                    Label(L("Accent color", "Цвет акцента"), systemImage: "paintpalette")
                }.help(L("Accent color · ", "Цвет акцента · ") + accent.title)
                Button {
                    if model.confirm(L("Cancel all transfers?", "Отменить все отправки?"),
                                     L("Connected Partial v2 peers will be asked to delete partial data.", "У подключённых получателей с Partial v2 будет запрошено удаление загруженных частей."),
                                     L("Cancel transfers", "Отменить отправки")) {
                        model.send(Command("discard-all", accepted: true))
                    }
                } label: {
                    Label(L("Cancel transfer", "Прервать отправку"), systemImage: "stop.circle")
                }.disabled(model.inbox.outgoing.isEmpty).help(L("Cancel all outgoing transfers", "Прервать все отправки"))
            }
        }
        .tint(accent.color)
        .environment(\.locale, Language.locale)
        .id(model.language)
    }
}

private struct TransferProgress: View {
    let item: Transfer
    let outgoing: Bool

    var body: some View {
        if item.verifying {
            HStack(spacing: 8) {
                ProgressView().controlSize(.small).accessibilityHidden(true)
                Text(outgoing ? L("All data sent. Waiting for the recipient to confirm…", "Все данные отправлены. Ждём подтверждения получателя…")
                              : L("All data received. Verifying and saving…", "Все данные получены. Проверяем и сохраняем…"))
                    .font(.callout)
            }
        } else if let fraction = item.fraction {
            HStack(spacing: 10) {
                ProgressView(value: fraction)
                    .accessibilityLabel(outgoing ? L("Sending", "Отправка") : L("Receiving", "Приём"))
                Text("\(min(99, Int(fraction * 100)))%")
                    .monospacedDigit().font(.caption).foregroundStyle(.secondary)
                    .accessibilityHidden(true)
            }
        } else {
            ProgressView().progressViewStyle(.linear)
                .accessibilityLabel(outgoing ? L("Preparing to send", "Подготовка отправки") : L("Receiving", "Приём"))
        }
    }
}

private struct DeviceRow: View {
    let peer: Peer
    let selected: Bool
    let choose: () -> Void

    var body: some View {
        HStack(spacing: 12) {
            Image(systemName: peer.usable ? "desktopcomputer" : "lock")
                .font(.title3).foregroundStyle(.tint)
                .frame(width: 34, height: 34)
                .background { RoundedRectangle(cornerRadius: 9).fill(.tint).opacity(0.12) }
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 3) {
                Text(peer.display).lineLimit(1).font(.body.weight(.medium)).help(peer.display)
                Text(peer.id).font(.caption.monospaced()).foregroundStyle(.secondary)
                    .textSelection(.enabled).lineLimit(1).truncationMode(.middle).help(peer.id)
            }
            Spacer(minLength: 4)
            Label {
                Text(peer.online ? (peer.route ?? L("Online", "В сети")) : L("Offline", "Не в сети"))
            } icon: {
                Image(systemName: peer.online ? "circle.fill" : "circle")
                    .font(.system(size: 7))
                    .foregroundStyle(peer.online ? Color.green : Color.secondary)
            }
            .font(.caption).foregroundStyle(.secondary).fixedSize()
            if selected {
                Label(L("Selected", "Выбрано"), systemImage: "checkmark.circle.fill")
                    .foregroundStyle(.tint).font(.callout.weight(.medium)).fixedSize()
            } else {
                Button(peer.usable ? L("Select", "Выбрать") : L("Pair…", "Сопрячь…"), action: choose)
                    .buttonStyle(.bordered).fixedSize()
                    .help(peer.usable ? L("Choose recipient", "Выбрать получателя") : L("Verify the device fingerprint", "Сверить отпечаток устройства"))
            }
        }.padding(.vertical, 2)
    }
}

struct SendPane: View {
    @ObservedObject var model: Model
    @FocusState private var editing: Bool
    var body: some View {
        Form {
            Section(L("Device", "Устройство")) {
                if model.peers.isEmpty {
                    Label(model.connected ? L("Add a device using its QR code or fingerprint.", "Добавьте устройство по QR-коду или отпечатку.") :
                        L("Connect to Tailscale or choose a local network to send.", "Для отправки подключитесь к Tailscale или выберите локальную сеть."),
                        systemImage: model.connected ? "qrcode" : "network")
                        .foregroundStyle(.secondary)
                    Button(model.connected ? L("Add Device…", "Добавить устройство…") : L("Choose Network…", "Выбрать сеть…")) {
                        model.page = model.connected ? .pair : .network
                    }.buttonStyle(.borderedProminent)
                } else {
                    ForEach(model.peers) { peer in
                        DeviceRow(peer: peer, selected: peer.id == model.recipient) { model.choosePeer(peer) }
                    }
                }
            }
            if let selection = model.finderSelection {
                Section(L("From Finder · \(selection.urls.count)", "Из Finder · \(selection.urls.count)")) {
                    ScrollView {
                        LazyVStack(alignment: .leading, spacing: 6) {
                            ForEach(selection.urls, id: \.path) { url in
                                Label {
                                    Text(verbatim: url.path).textSelection(.enabled)
                                } icon: {
                                    Image(systemName: selection.folders.contains(url.path) ? "folder" : "doc")
                                }
                            }
                        }.frame(maxWidth: .infinity, alignment: .leading)
                    }.frame(height: min(CGFloat(selection.urls.count) * 44, 170))
                    Text(model.selected.map { L("To — ", "Получатель — ") + $0.display } ?? L("Choose a recipient above.", "Выберите получателя выше."))
                    HStack {
                        Button(L("Clear Selection", "Отменить выбор")) { model.finderSelection = nil }
                        Spacer()
                        Button(L("Send Selection…", "Отправить выделенное…")) { model.confirmFinderSelection() }
                            .disabled(model.selected == nil).buttonStyle(.borderedProminent)
                    }
                }
            } else if let item = model.sharedDraft {
                Section(L("From the Share menu", "Из меню «Поделиться»")) {
                    HStack(alignment: .top, spacing: 12) {
                        Image(systemName: item.kind == .link ? "link" : item.kind == .file ? "doc" : "text.alignleft")
                            .font(.title2).foregroundStyle(.tint)
                        VStack(alignment: .leading, spacing: 4) {
                            Text(item.kind == .link ? L("Web link", "Веб-ссылка") : item.kind == .file ? L("File", "Файл") : L("Text", "Текст"))
                                .font(.headline)
                            ScrollView {
                                Text(verbatim: item.preview).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading)
                            }.frame(height: item.preview.count > 120 || item.preview.contains("\n") ? 100 : 42)
                        }
                    }
                    Text(model.selected.map { L("To — ", "Получатель — ") + $0.display } ?? L("Choose a recipient above.", "Выберите получателя выше."))
                    HStack {
                        Button(L("Delete", "Удалить"), role: .destructive) { model.discardShared() }
                        Button(L("Later", "Позже")) { model.sharedDraft = nil }
                        Spacer()
                        Button(L("Send Draft…", "Отправить черновик…")) { model.sendShared() }
                            .disabled(model.selected == nil).buttonStyle(.borderedProminent)
                    }
                }
            } else {
                if !model.sharedIDs.isEmpty {
                    Section(L("Shared drafts · \(model.sharedIDs.count)", "Поделиться · \(model.sharedIDs.count)")) {
                        ForEach(model.sharedIDs, id: \.self) { id in
                            Button(L("Preview draft #\((model.sharedIDs.firstIndex(of: id) ?? 0) + 1)…", "Просмотреть черновик №\((model.sharedIDs.firstIndex(of: id) ?? 0) + 1)…")) {
                                model.previewShared(id)
                            }
                        }
                    }
                }
                composer
            }
            if !model.resumable.isEmpty {
                Section(L("Resume sending", "Продолжить отправку")) {
                    ForEach(model.resumable) { job in
                        HStack {
                            Text(job.name).lineLimit(1)
                            Spacer()
                            Button(L("Dismiss", "Убрать")) { model.send(Command("dismiss", id: job.id)) }
                            Button(L("Resume…", "Продолжить…")) {
                                if model.confirm(L("Send again?", "Повторить отправку?"),
                                    job.name + "\n" + (job.peer ?? ""), L("Send", "Отправить")) {
                                    model.send(Command("resume", id: job.id))
                                }
                            }
                        }
                    }
                }
            }
            if !model.inbox.outgoing.isEmpty {
                Section(L("Sending", "Отправляются")) {
                    ForEach(model.inbox.outgoing) { item in
                        VStack(alignment: .leading, spacing: 6) {
                            HStack {
                                Text(item.label).lineLimit(1)
                                Spacer()
                                TransferControls(model: model, item: item, outgoing: true)
                            }
                            TransferProgress(item: item, outgoing: true)
                            if item.done != nil {
                                Text(item.details).font(.caption).monospacedDigit().foregroundStyle(.secondary)
                            } else {
                                Text(item.peer + L(" · Preparing or waiting for approval", " · Подготовка или ожидание подтверждения"))
                                    .font(.caption).foregroundStyle(.secondary)
                            }
                        }
                    }
                }
            }
            if !model.inbox.results.isEmpty {
                Section(L("Transfer results", "Результаты отправки")) {
                    ForEach(model.inbox.results) { result in
                        HStack(alignment: .firstTextBaseline, spacing: 10) {
                            Image(systemName: result.error == nil ? "checkmark.circle.fill" : "exclamationmark.triangle.fill")
                                .foregroundStyle(result.error == nil ? Color.green : Color.orange)
                                .accessibilityHidden(true)
                            VStack(alignment: .leading, spacing: 3) {
                                Text(result.label).lineLimit(1).truncationMode(.middle)
                                Text(result.peer).font(.caption).foregroundStyle(.secondary)
                            }
                            Spacer()
                            Text(result.error ?? L("Delivered", "Доставлено"))
                                .font(.callout).multilineTextAlignment(.trailing)
                        }.textSelection(.enabled)
                    }
                    Button(L("Clear List", "Очистить список")) { model.inbox.results.removeAll() }
                }
            }
        }.formStyle(.grouped)
    }

    private var composer: some View {
        Section(model.selected.map { L("To — ", "Получатель — ") + $0.display } ?? L("Choose a recipient", "Выберите получателя")) {
            HStack(spacing: 10) {
                Button { model.chooseFiles(folder: false) } label: { Label(L("Files and Photos…", "Файлы и фото…"), systemImage: "doc.badge.plus") }
                Button { model.chooseFiles(folder: true) } label: { Label(L("Folder…", "Папка…"), systemImage: "folder.badge.plus") }
                Button { model.sendClipboardImage() } label: { Label(L("Clipboard Image…", "Фото из буфера…"), systemImage: "photo") }
            }.buttonStyle(.bordered).disabled(model.selected == nil)
            VStack(spacing: 10) {
                HStack {
                    Picker(L("Content", "Содержимое"), selection: $model.asLink) {
                        Text(L("Text", "Текст")).tag(false)
                        Text(L("Link", "Ссылка")).tag(true)
                    }.pickerStyle(.segmented).labelsHidden().frame(maxWidth: 200)
                    Spacer()
                    Button {
                        if let value = NSPasteboard.general.string(forType: .string) {
                            model.draft = value
                            editing = true
                        }
                    } label: {
                        Label(L("Paste from Clipboard", "Вставить из буфера"), systemImage: "doc.on.clipboard")
                    }.buttonStyle(.borderless)
                }
                draftEditor
            }.padding(.vertical, 4)
            HStack(spacing: 10) {
                Text(L("\(model.draft.utf8.count) / \(model.asLink ? 16384 : 65536) B", "\(model.draft.utf8.count) / \(model.asLink ? 16384 : 65536) Б"))
                    .font(.caption).monospacedDigit().foregroundStyle(.secondary)
                    .accessibilityLabel(L("Draft size", "Размер черновика"))
                    .accessibilityValue(L("\(model.draft.utf8.count) of \(model.asLink ? 16384 : 65536) bytes", "\(model.draft.utf8.count) из \(model.asLink ? 16384 : 65536) байт"))
                Spacer()
                Menu(L("Send Together…", "Отправить вместе…")) {
                    Button(L("With Files or Photos…", "С файлами или фото…")) { model.chooseFiles(folder: false, includeDraft: true) }
                    Button(L("With a Folder…", "С папкой…")) { model.chooseFiles(folder: true, includeDraft: true) }
                }
                .fixedSize()
                .disabled(model.selected == nil || model.draftPart == nil)
                .help(L("Send the draft and selected files in one request", "Включить черновик и выбранные файлы в один запрос"))
                Button {
                    guard let peer = model.selected, let part = model.draftPart else { return }
                    model.send(Command(model.asLink ? "send" : "text", id: peer.id, fp: peer.fp, value: part.value))
                } label: {
                    Label(L("Send", "Отправить"), systemImage: "paperplane.fill")
                }.keyboardShortcut(.return, modifiers: .command)
                    .buttonStyle(.borderedProminent)
                    .controlSize(.large).help(L("Send draft (⌘↩)", "Отправить черновик (⌘↩)"))
                    .disabled(model.selected == nil || model.draftPart == nil)
            }
            if !model.draft.isEmpty && model.draftPart == nil {
                Text(model.asLink ? L("Check the address. Links can be up to 16 KiB.", "Проверьте адрес. Максимальная длина ссылки — 16 КиБ.")
                                  : L("Text must be at most 64 KiB in UTF-8 and contain no null characters.", "Текст должен занимать до 64 КиБ в UTF-8 и не содержать нулевых символов."))
                    .font(.caption).foregroundStyle(.orange)
            }
            if model.asLink {
                Text(L("Use HTTP(S), tg, discord, spotify, zoommtg or steam with an address after //.", "Поддерживаются HTTP(S), tg, discord, spotify, zoommtg и steam с адресом после //."))
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
    }

    private var draftEditor: some View {
        TextEditor(text: $model.draft)
            .font(.body).focused($editing)
            .scrollContentBackground(.hidden)
            .frame(minHeight: 90)
            .padding(8)
            .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
            .overlay {
                if editing {
                    RoundedRectangle(cornerRadius: 8).strokeBorder(.tint, lineWidth: 2)
                        .allowsHitTesting(false)
                }
            }
            .overlay(alignment: .topLeading) {
                if model.draft.isEmpty {
                    Text(model.asLink ? "https://example.org" : L("Write a message…", "Напишите сообщение…"))
                        .foregroundStyle(.secondary).padding(.leading, 14).padding(.top, 8)
                        .allowsHitTesting(false).accessibilityHidden(true)
                }
            }
            .accessibilityLabel(model.asLink ? L("Link", "Ссылка") : L("Text", "Текст"))
    }
}

struct QRView: View {
    let image: NSImage
    let label: String
    var body: some View {
        Image(nsImage: image).interpolation(.none).resizable()
            .frame(width: 180, height: 180).accessibilityLabel(label)
    }
}

struct PairPane: View {
    @ObservedObject var model: Model
    var body: some View {
        Form {
            Section(L("This Mac", "Этот Mac")) {
                HStack(spacing: 18) {
                    if let image = model.qr {
                        QRView(image: image, label: L("QR code for this Mac", "QR-код этого Mac"))
                    }
                    VStack(alignment: .leading, spacing: 10) {
                        Text(model.node).font(.headline).textSelection(.enabled)
                        Text(model.fp).font(.callout.monospaced()).textSelection(.enabled)
                        Button { model.copy(model.fp) } label: {
                            Label(L("Copy Fingerprint", "Скопировать отпечаток"), systemImage: "doc.on.doc")
                        }.disabled(model.fp.isEmpty)
                    }
                }
            }
            Section(L("Other device", "Другое устройство")) {
                Button { model.chooseQR() } label: {
                    Label(L("Choose QR Code Image…", "Выбрать изображение QR-кода…"), systemImage: "qrcode.viewfinder")
                }
                HStack {
                    TextField(L("Code", "Код"), text: $model.pairCode, prompt: Text("tailshare://pair?…"))
                    Button(L("Read", "Прочитать")) { model.send(Command("decode", value: model.pairCode)) }
                        .disabled(!model.pairCode.hasPrefix("tailshare://pair?"))
                }
                TextField("ID", text: $model.partner)
                TextField("SHA-256", text: $model.fingerprint)
                Button { model.pin() } label: {
                    Label(L("Verify and Add…", "Проверить и добавить…"), systemImage: "checkmark.shield")
                }.buttonStyle(.borderedProminent)
                    .disabled(model.partner.isEmpty || model.fingerprint.isEmpty)
            }
            Section(L("Trusted devices", "Доверенные устройства")) {
                ForEach(model.peers.filter { $0.trusted }) { peer in
                    HStack {
                        Text(peer.id).textSelection(.enabled)
                        Spacer()
                        Button(L("Revoke Trust…", "Отозвать доверие…"), role: .destructive) {
                            if model.confirm(L("Revoke trust?", "Отозвать доверие?"), peer.id, L("Revoke", "Отозвать")) {
                                model.send(Command("unpin", id: peer.id))
                            }
                        }
                    }
                }
            }
        }.formStyle(.grouped).disabled(!model.connected)
    }
}

struct NetworkPane: View {
    @ObservedObject var model: Model
    var body: some View {
        Form {
            Section(L("Private network", "Частная сеть")) {
                LabeledContent {
                    Button(model.route.isEmpty && model.connected ? L("Reconnect…", "Переподключить…") : L("Connect…", "Подключить…")) {
                        model.changeNetwork("")
                    }
                } label: {
                    if model.route.isEmpty && model.connected {
                        Label(L("Tailscale connected", "Tailscale подключён"), systemImage: "checkmark.circle.fill")
                    } else {
                        Label(L("Installed Tailscale client", "Установленный Tailscale"), systemImage: "network")
                    }
                }
            }
            Section(L("Local network", "Локальная сеть")) {
                Text(L("Choose this Mac’s address. LAN uses a separate fingerprint. Only enable discovery on a network you trust.", "Выберите адрес этого Mac. Для LAN используется отдельный отпечаток. Включайте обнаружение только в знакомой сети."))
                    .foregroundStyle(.secondary)
                ForEach(model.ips, id: \.self) { ip in
                    LabeledContent(ip) {
                        if model.autoIPs.contains(ip) {
                            Button(L("Auto…", "Авто…")) { model.changeNetwork("auto:" + ip) }
                        }
                        Button(ip == model.route && model.connected ? L("Reconnect…", "Переподключить…") : L("Enable LAN…", "Включить LAN…")) {
                            model.changeNetwork(ip)
                        }
                    }
                }
                if model.ips.isEmpty { Text(L("No private IPv4 addresses available.", "Нет доступных частных адресов IPv4.")).foregroundStyle(.secondary) }
                Button(L("Refresh Addresses", "Обновить адреса")) { model.send(Command("interfaces")) }
            }
            Section(L("Tools", "Инструменты")) {
                Toggle(L("Show Tools", "Показывать инструменты"), isOn: $model.toolsEnabled)
                Text(L("Run operations supplied by the bundled helper. Review their settings before starting.",
                       "Запускайте операции встроенного клиента. Перед запуском проверьте параметры."))
                    .font(.caption).foregroundStyle(.secondary)
            }
            Section(L("MCP diagnostics", "Диагностика MCP")) {
                LabeledContent(model.mcp.enabled ? L("This session", "До конца сеанса") : L("Off", "Выключена")) {
                    if !model.mcp.config.isEmpty {
                        Button(L("Copy JSON", "Копировать JSON")) { model.copy(model.mcp.config) }
                    }
                    Button(model.mcp.enabled ? L("Disable", "Отключить") : L("Enable…", "Включить…")) {
                        model.toggleMCP()
                    }
                }
                .disabled(!model.connected || (!model.mcp.enabled && model.mcp.session == nil))
                Text(model.mcp.enabled
                     ? L("Install tailshare-mcp separately and set its full path in the JSON. Keep the configuration private.",
                         "Установите tailshare-mcp отдельно и укажите полный путь к программе в JSON. Не публикуйте конфигурацию.")
                     : L("Share transfer and queue counts with a local AI client. Requires the separate tailshare-mcp program.",
                         "Только счётчики передач и очереди для локального клиента ИИ. Требуется отдельный tailshare-mcp."))
                    .font(.caption).foregroundStyle(.secondary)
                if let failure = model.mcp.failure {
                    Text(failure.text).font(.caption).foregroundStyle(.red)
                }
            }
            Section("Drive") {
                Toggle(L("Show Drive", "Показывать Drive"), isOn: $model.driveEnabled).disabled(!model.drive.idle)
                Text(model.drive.idle
                     ? L("Browse files on paired devices. Sharing a folder requires confirmation.", "Просматривайте файлы сопряжённых устройств. Для доступа к папке нужно подтверждение.")
                     : L("Finish operations and stop sharing before hiding Drive.", "Завершите операции и закройте доступ, чтобы скрыть Drive."))
                    .font(.caption).foregroundStyle(.secondary)
            }
            Section(L("Profile limits", "Лимиты профиля")) {
                TextField(L("Inbox, MiB", "Входящие, МиБ"), text: $model.quotaMiB)
                TextField(L("Upload, KiB/s", "Отправка, КиБ/с"), text: $model.rateKiB)
                Text(L("All outgoing files share this limit. Enter 0 for unlimited uploads.", "Скорость общая для исходящих файлов. Укажите 0, чтобы снять ограничение."))
                    .font(.caption).foregroundStyle(.secondary)
                Stepper(value: $model.streams, in: 0...32) {
                    Text(L("Streams", "Потоки") + " · " + (model.streams == 0 ? L("Automatic", "Авто") : String(model.streams)))
                }
                Toggle(L("Block compression (enable on both devices)", "Сжатие блоков (включите на обоих устройствах)"), isOn: $model.compression).disabled(model.eco)
                Toggle(L("Try QUIC over Tailscale", "Использовать QUIC в Tailscale"), isOn: $model.quic)
                    .disabled(!model.allowsQUIC)
                Toggle(L("Calculate SHA-256 before sending", "Вычислять SHA-256 перед отправкой"), isOn: $model.prehash)
                Toggle(L("Low power mode", "Режим энергосбережения"), isOn: $model.eco)
                Text(L("Use up to two streams and disable compression.", "До двух потоков без сжатия."))
                    .font(.caption).foregroundStyle(.secondary)
                if model.driveEnabled {
                    TextField(L("Drive RAM, MiB (0–512)", "Drive · ОЗУ, МиБ (0–512)"), text: $model.ram)
                    TextField(L("Drive disk, MiB (0–65536)", "Drive · Диск, МиБ (0–65536)"), text: $model.disk)
                    Toggle(L("Prefetch blocks", "Читать блоки заранее"), isOn: $model.prefetch).disabled(model.eco)
                    Text(L("0 disables caching. Pinning requires a disk cache.", "0 отключает кеш. Для закрепления нужен кеш на диске."))
                        .font(.caption).foregroundStyle(.secondary)
                }
                Button(L("Apply Limits…", "Применить лимиты…")) { model.applyLimits() }.buttonStyle(.borderedProminent)
            }.disabled(!model.connected)
        }.formStyle(.grouped)
    }
}

struct TransferControls: View {
    @ObservedObject var model: Model
    let item: Transfer
    let outgoing: Bool
    var body: some View {
        HStack {
            if ["batch", "file", "image"].contains(item.kind) {
                Button(L("Pause", "Пауза")) { model.send(Command("pause", id: item.id, outgoing: outgoing)) }
                Button(L("Cancel…", "Отменить…")) {
                    if model.confirm(L("Cancel and discard?", "Отменить и удалить загруженную часть?"),
                                     L("Remote removal requires a connection and Partial v2.", "Удаление на другом устройстве требует подключения и Partial v2."),
                                     L("Discard", "Удалить")) {
                        model.send(Command("discard", id: item.id, outgoing: outgoing, accepted: true))
                    }
                }
            } else {
                Button(L("Cancel", "Прервать")) { model.send(Command("cancel", id: item.id, outgoing: outgoing)) }
            }
        }
    }
}

struct InboxPane: View {
    @ObservedObject var model: Model
    var body: some View {
        Form {
            if !model.partials.isEmpty {
                Section(L("Partial downloads", "Незавершённые загрузки")) {
                    Text(L("Send the same selection again to resume.", "Для докачки повторите отправку тех же файлов."))
                    ForEach(model.partials) { part in
                        HStack {
                            Text(part.name).lineLimit(1)
                            Text(byteLabel(part.done ?? 0) + " / " + byteLabel(part.total ?? 0)).foregroundStyle(.secondary)
                            Spacer()
                            Button(L("Delete…", "Удалить…")) {
                                if model.confirm(L("Delete partial download?", "Удалить загруженную часть?"), part.name, L("Delete", "Удалить")) {
                                    model.send(Command("discard-partial", id: part.id, accepted: true))
                                }
                            }
                        }
                    }
                }
            }
            if model.partials.isEmpty && model.inbox.pending.isEmpty && model.inbox.history.isEmpty {
                VStack(spacing: 12) {
                    Image(systemName: "tray").font(.system(size: 36)).foregroundStyle(.secondary)
                    Text(L("Your inbox is empty", "Входящих пока нет")).font(.title3.bold())
                    Text(L("You can accept or decline each incoming request.", "Перед каждой передачей вы сможете подтвердить приём или отказаться."))
                        .foregroundStyle(.secondary).multilineTextAlignment(.center)
                }.frame(maxWidth: .infinity).padding(32)
            }
            if !model.inbox.pending.isEmpty {
                Section(L("Requests and transfers", "Запросы и передача")) {
                    ForEach(model.inbox.pending) { item in
                        VStack(alignment: .leading, spacing: 10) {
                            metadata(item)
                            if item.accepted {
                                TransferProgress(item: item, outgoing: false)
                                TransferControls(model: model, item: item, outgoing: false)
                            } else {
                                HStack {
                                    Button(L("Decline", "Отклонить"), role: .destructive) {
                                        model.send(Command("reject", id: item.id))
                                    }
                                    Spacer()
                                    Button {
                                        model.send(Command("accept", id: item.id))
                                    } label: {
                                        Label(L("Accept", "Принять"), systemImage: "tray.and.arrow.down")
                                    }.buttonStyle(.borderedProminent).controlSize(.large)
                                }
                            }
                        }
                    }
                }
            }
            if !model.inbox.history.isEmpty {
                Section(L("Received this session", "Получено в этом сеансе")) {
                    ForEach(model.inbox.history) { item in
                        VStack(alignment: .leading, spacing: 10) {
                            metadata(item)
                            if item.isFile {
                                Button(item.kind == "batch" ? L("Save to New Folder…", "В новую папку…") : L("Save a Copy…", "Сохранить копию…")) { model.save(item) }
                            } else if let value = item.value {
                                Text(verbatim: value).textSelection(.enabled)
                                HStack {
                                    Button(L("Copy", "Скопировать")) { model.copy(value) }
                                    if item.kind == "link", linkURL(value) != nil {
                                        Button(L("Open…", "Открыть…")) { model.openLink(value) }
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }.formStyle(.grouped)
    }

    private func metadata(_ item: Transfer) -> some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(item.label).font(.headline)
            Text(item.details)
                .font(.caption).foregroundStyle(.secondary)
        }.textSelection(.enabled)
    }
}
