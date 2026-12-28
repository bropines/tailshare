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
            CommandMenu("Обмен") {
                Button("Отправить файлы…") { model.chooseFiles(folder: false) }
                    .keyboardShortcut("o")
                    .disabled(model.selected == nil || model.finderSelection != nil)
                Button("Отправить папку…") { model.chooseFiles(folder: true) }
                    .keyboardShortcut("o", modifiers: [.command, .shift])
                    .disabled(model.selected == nil || model.finderSelection != nil)
                Divider()
                Button("Входящие") { model.page = .inbox }.keyboardShortcut("i")
                Button("Сопряжение") { model.page = .pair }.keyboardShortcut("k")
                Divider()
                Toggle("Показывать в строке меню", isOn: $showMenuBarExtra)
            }
        }

        MenuBarExtra(isInserted: $showMenuBarExtra) {
            Text("TailShare · " + menuStatus.title)
            Divider()
            ForEach(Page.allCases, id: \.self) { page in
                Button {
                    FinderDelegate.showWindow()
                    if NSApp.modalWindow == nil { model.page = page }
                } label: {
                    Label(page.rawValue, systemImage: page.icon)
                }
            }
            Divider()
            Button("Завершить TailShare") { NSApp.terminate(nil) }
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
        case .system: return "Системный"
        case .blue: return "Синий"
        case .teal: return "Бирюзовый"
        case .purple: return "Фиолетовый"
        case .pink: return "Розовый"
        case .orange: return "Оранжевый"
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
                ForEach(Page.allCases, id: \.self) { page in
                    Label(page.rawValue, systemImage: page.icon)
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
                            Text(model.route.isEmpty ? "Tailscale" : "LAN · " + model.route)
                                .lineLimit(1).font(.callout.weight(.medium))
                            Text(model.connected ? "Подключено" : "Нет подключения")
                                .font(.caption).foregroundStyle(.secondary)
                        }
                        Spacer()
                        Image(systemName: "chevron.right").font(.caption).foregroundStyle(.secondary)
                    }.contentShape(Rectangle())
                }
                .buttonStyle(.plain).padding(14).help("Открыть настройки сети")
            }
        } detail: {
            VStack(spacing: 0) {
                switch model.page ?? .send {
                case .send: SendPane(model: model)
                case .inbox: InboxPane(model: model)
                case .pair: PairPane(model: model)
                case .network: NetworkPane(model: model)
                }
                Divider()
                HStack(spacing: 10) {
                    Image(systemName: model.failed ? "exclamationmark.triangle.fill" : "info.circle")
                        .foregroundStyle(model.failed ? Color.orange : Color.secondary)
                    Text(model.note).lineLimit(2).font(.callout).textSelection(.enabled).help(model.note)
                    Spacer()
                    if model.inbox.verifying {
                        Label("Проверка", systemImage: "doc.badge.clock")
                            .font(.callout).help("Ожидаем проверки и подтверждения доставки")
                    }
                    if let progress = model.inbox.progress, progress < 1 {
                        ProgressView(value: progress).frame(width: 100)
                            .accessibilityLabel("Общий прогресс отправки")
                    }
                }
                .padding(.horizontal, 16).padding(.vertical, 10)
            }
            .navigationTitle((model.page ?? .send).rawValue)
            .toolbar {
                Button {
                    model.refreshShared()
                    model.send(Command("interfaces"))
                    if model.connected { model.send(Command("peers")) }
                } label: { Label("Обновить", systemImage: "arrow.clockwise") }
                .keyboardShortcut("r")
                .help("Обновить список устройств и сетей")
                Menu {
                    Picker("Цвет акцента", selection: $accent) {
                        ForEach(AccentChoice.allCases, id: \.self) { choice in
                            Text(choice.title).tag(choice)
                        }
                    }.pickerStyle(.inline)
                } label: {
                    Label("Цвет акцента", systemImage: "paintpalette")
                }.help("Цвет акцента · " + accent.title)
                Button { model.send(Command("cancel")) } label: {
                    Label("Прервать отправку", systemImage: "stop.circle")
                }.disabled(model.inbox.outgoing.isEmpty).help("Прервать все отправки")
            }
        }
        .tint(accent.color)
    }
}

private struct TransferProgress: View {
    let item: Transfer
    let outgoing: Bool

    var body: some View {
        if item.verifying {
            HStack(spacing: 8) {
                ProgressView().controlSize(.small).accessibilityHidden(true)
                Text(outgoing ? "Все данные отправлены. Ждём подтверждения получателя…"
                              : "Все данные получены. Проверяем и сохраняем…")
                    .font(.callout)
            }
        } else if let fraction = item.fraction {
            HStack(spacing: 10) {
                ProgressView(value: fraction)
                    .accessibilityLabel(outgoing ? "Отправка" : "Приём")
                Text("\(min(99, Int(fraction * 100)))%")
                    .monospacedDigit().font(.caption).foregroundStyle(.secondary)
                    .accessibilityHidden(true)
            }
        } else {
            ProgressView().progressViewStyle(.linear)
                .accessibilityLabel(outgoing ? "Подготовка отправки" : "Приём")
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
                Text(peer.online ? "В сети" : "Не в сети")
            } icon: {
                Image(systemName: peer.online ? "circle.fill" : "circle")
                    .font(.system(size: 7))
                    .foregroundStyle(peer.online ? Color.green : Color.secondary)
            }
            .font(.caption).foregroundStyle(.secondary).fixedSize()
            if selected {
                Label("Выбрано", systemImage: "checkmark.circle.fill")
                    .foregroundStyle(.tint).font(.callout.weight(.medium)).fixedSize()
            } else {
                Button(peer.usable ? "Выбрать" : "Сопрячь…", action: choose)
                    .buttonStyle(.bordered).fixedSize()
                    .help(peer.usable ? "Выбрать получателя" : "Сверить отпечаток устройства")
            }
        }.padding(.vertical, 2)
    }
}

struct SendPane: View {
    @ObservedObject var model: Model
    @FocusState private var editing: Bool
    var body: some View {
        Form {
            Section("Устройство") {
                if model.peers.isEmpty {
                    Label(model.connected ? "Добавьте устройство по QR-коду или отпечатку." :
                        "Для отправки подключитесь к Tailscale или выберите локальную сеть.",
                        systemImage: model.connected ? "qrcode" : "network")
                        .foregroundStyle(.secondary)
                    Button(model.connected ? "Добавить устройство…" : "Выбрать сеть…") {
                        model.page = model.connected ? .pair : .network
                    }.buttonStyle(.borderedProminent)
                } else {
                    ForEach(model.peers) { peer in
                        DeviceRow(peer: peer, selected: peer.id == model.recipient) { model.choosePeer(peer) }
                    }
                }
            }
            if let selection = model.finderSelection {
                Section("Из Finder · \(selection.urls.count)") {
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
                    Text(model.selected.map { "Получатель — " + $0.display } ?? "Выберите получателя выше.")
                    HStack {
                        Button("Отменить выбор") { model.finderSelection = nil }
                        Spacer()
                        Button("Отправить выделенное…") { model.confirmFinderSelection() }
                            .disabled(model.selected == nil).buttonStyle(.borderedProminent)
                    }
                }
            } else if let item = model.sharedDraft {
                Section("Из меню «Поделиться»") {
                    HStack(alignment: .top, spacing: 12) {
                        Image(systemName: item.kind == .link ? "link" : item.kind == .file ? "doc" : "text.alignleft")
                            .font(.title2).foregroundStyle(.tint)
                        VStack(alignment: .leading, spacing: 4) {
                            Text(item.kind == .link ? "Веб-ссылка" : item.kind == .file ? "Файл" : "Текст")
                                .font(.headline)
                            ScrollView {
                                Text(verbatim: item.preview).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading)
                            }.frame(height: item.preview.count > 120 || item.preview.contains("\n") ? 100 : 42)
                        }
                    }
                    Text(model.selected.map { "Получатель — " + $0.display } ?? "Выберите получателя выше.")
                    HStack {
                        Button("Удалить", role: .destructive) { model.discardShared() }
                        Button("Позже") { model.sharedDraft = nil }
                        Spacer()
                        Button("Отправить черновик…") { model.sendShared() }
                            .disabled(model.selected == nil).buttonStyle(.borderedProminent)
                    }
                }
            } else {
                if !model.sharedIDs.isEmpty {
                    Section("Поделиться · \(model.sharedIDs.count)") {
                        ForEach(model.sharedIDs, id: \.self) { id in
                            Button("Просмотреть черновик №\((model.sharedIDs.firstIndex(of: id) ?? 0) + 1)…") {
                                model.previewShared(id)
                            }
                        }
                    }
                }
                composer
            }
            if !model.inbox.outgoing.isEmpty {
                Section("Отправляются") {
                    ForEach(model.inbox.outgoing) { item in
                        VStack(alignment: .leading, spacing: 6) {
                            HStack {
                                Text(item.label).lineLimit(1)
                                Spacer()
                                Button("Прервать") { model.send(Command("cancel", id: item.id, outgoing: true)) }
                            }
                            TransferProgress(item: item, outgoing: true)
                            if item.done != nil {
                                Text(item.details).font(.caption).monospacedDigit().foregroundStyle(.secondary)
                            } else {
                                Text(item.peer + " · Подготовка или ожидание подтверждения")
                                    .font(.caption).foregroundStyle(.secondary)
                            }
                        }
                    }
                }
            }
            if !model.inbox.results.isEmpty {
                Section("Результаты отправки") {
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
                            Text(result.error ?? "Доставлено")
                                .font(.callout).multilineTextAlignment(.trailing)
                        }.textSelection(.enabled)
                    }
                    Button("Очистить список") { model.inbox.results.removeAll() }
                }
            }
        }.formStyle(.grouped)
    }

    private var composer: some View {
        Section(model.selected.map { "Получатель — " + $0.display } ?? "Выберите получателя") {
            HStack(spacing: 10) {
                Button { model.chooseFiles(folder: false) } label: { Label("Файлы и фото…", systemImage: "doc.badge.plus") }
                Button { model.chooseFiles(folder: true) } label: { Label("Папка…", systemImage: "folder.badge.plus") }
                Button { model.sendClipboardImage() } label: { Label("Фото из буфера…", systemImage: "photo") }
            }.buttonStyle(.bordered).disabled(model.selected == nil)
            VStack(spacing: 10) {
                HStack {
                    Picker("Содержимое", selection: $model.asLink) {
                        Text("Текст").tag(false)
                        Text("Ссылка").tag(true)
                    }.pickerStyle(.segmented).labelsHidden().frame(maxWidth: 200)
                    Spacer()
                    Button {
                        if let value = NSPasteboard.general.string(forType: .string) {
                            model.draft = value
                            editing = true
                        }
                    } label: {
                        Label("Вставить из буфера", systemImage: "doc.on.clipboard")
                    }.buttonStyle(.borderless)
                }
                draftEditor
            }.padding(.vertical, 4)
            HStack(spacing: 10) {
                Text("\(model.draft.utf8.count) / \(model.asLink ? 16384 : 65536) Б")
                    .font(.caption).monospacedDigit().foregroundStyle(.secondary)
                    .accessibilityLabel("Размер черновика")
                    .accessibilityValue("\(model.draft.utf8.count) из \(model.asLink ? 16384 : 65536) байт")
                Spacer()
                Menu("Отправить вместе…") {
                    Button("С файлами или фото…") { model.chooseFiles(folder: false, includeDraft: true) }
                    Button("С папкой…") { model.chooseFiles(folder: true, includeDraft: true) }
                }
                .fixedSize()
                .disabled(model.selected == nil || model.draftPart == nil)
                .help("Включить черновик и выбранные файлы в один запрос")
                Button {
                    guard let peer = model.selected, let part = model.draftPart else { return }
                    model.send(Command(model.asLink ? "send" : "text", id: peer.id, fp: peer.fp, value: part.value))
                } label: {
                    Label("Отправить", systemImage: "paperplane.fill")
                }.keyboardShortcut(.return, modifiers: .command)
                    .buttonStyle(.borderedProminent)
                    .controlSize(.large).help("Отправить черновик (⌘↩)")
                    .disabled(model.selected == nil || model.draftPart == nil)
            }
            if !model.draft.isEmpty && model.draftPart == nil {
                Text(model.asLink ? "Проверьте адрес. Максимальная длина ссылки — 16 КиБ."
                                  : "Текст должен занимать до 64 КиБ в UTF-8 и не содержать нулевых символов.")
                    .font(.caption).foregroundStyle(.orange)
            }
            if model.asLink {
                Text("Поддерживаются HTTP(S), tg, discord, spotify, zoommtg и steam с адресом после //.")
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
                    Text(model.asLink ? "https://example.org" : "Напишите сообщение…")
                        .foregroundStyle(.secondary).padding(.leading, 14).padding(.top, 8)
                        .allowsHitTesting(false).accessibilityHidden(true)
                }
            }
            .accessibilityLabel(model.asLink ? "Ссылка" : "Текст")
    }
}

struct PairPane: View {
    @ObservedObject var model: Model
    var body: some View {
        Form {
            Section("Этот Mac") {
                HStack(spacing: 18) {
                    if let image = model.qr {
                        Image(nsImage: image).interpolation(.none).resizable()
                            .frame(width: 180, height: 180).accessibilityLabel("QR-код этого Mac")
                    }
                    VStack(alignment: .leading, spacing: 10) {
                        Text(model.node).font(.headline).textSelection(.enabled)
                        Text(model.fp).font(.callout.monospaced()).textSelection(.enabled)
                        Button { model.copy(model.fp) } label: {
                            Label("Скопировать отпечаток", systemImage: "doc.on.doc")
                        }.disabled(model.fp.isEmpty)
                    }
                }
            }
            Section("Другое устройство") {
                Button { model.chooseQR() } label: {
                    Label("Выбрать изображение QR-кода…", systemImage: "qrcode.viewfinder")
                }
                HStack {
                    TextField("Код", text: $model.pairCode, prompt: Text("tailshare://pair?…"))
                    Button("Прочитать") { model.send(Command("decode", value: model.pairCode)) }
                        .disabled(!model.pairCode.hasPrefix("tailshare://pair?"))
                }
                TextField("ID", text: $model.partner)
                TextField("SHA-256", text: $model.fingerprint)
                Button { model.pin() } label: {
                    Label("Проверить и добавить…", systemImage: "checkmark.shield")
                }.buttonStyle(.borderedProminent)
                    .disabled(model.partner.isEmpty || model.fingerprint.isEmpty)
            }
            Section("Доверенные устройства") {
                ForEach(model.peers.filter { $0.trusted }) { peer in
                    HStack {
                        Text(peer.id).textSelection(.enabled)
                        Spacer()
                        Button("Отозвать доверие…", role: .destructive) {
                            if model.confirm("Отозвать доверие?", peer.id, "Отозвать") {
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
            Section("Частная сеть") {
                LabeledContent {
                    Button(model.route.isEmpty && model.connected ? "Переподключить…" : "Подключить…") {
                        model.changeNetwork("")
                    }
                } label: {
                    if model.route.isEmpty && model.connected {
                        Label("Tailscale подключён", systemImage: "checkmark.circle.fill")
                    } else {
                        Label("Установленный Tailscale", systemImage: "network")
                    }
                }
            }
            Section("Локальная сеть") {
                Text("Выберите адрес этого Mac. Для LAN используется отдельный отпечаток. Включайте обнаружение только в знакомой сети.")
                    .foregroundStyle(.secondary)
                ForEach(model.ips, id: \.self) { ip in
                    LabeledContent(ip) {
                        Button(ip == model.route && model.connected ? "Переподключить…" : "Включить LAN…") {
                            model.changeNetwork(ip)
                        }
                    }
                }
                if model.ips.isEmpty { Text("Нет доступных частных адресов IPv4.").foregroundStyle(.secondary) }
                Button("Обновить адреса") { model.send(Command("interfaces")) }
            }
            Section("Лимиты профиля") {
                TextField("Входящие, МиБ", text: $model.quotaMiB)
                TextField("Отправка, КиБ/с", text: $model.rateKiB)
                Text("Скорость общая для исходящих файлов. Укажите 0, чтобы снять ограничение.")
                    .font(.caption).foregroundStyle(.secondary)
                Button("Применить лимиты…") { model.applyLimits() }.buttonStyle(.borderedProminent)
            }.disabled(!model.connected)
        }.formStyle(.grouped)
    }
}

struct InboxPane: View {
    @ObservedObject var model: Model
    var body: some View {
        Form {
            if model.inbox.pending.isEmpty && model.inbox.history.isEmpty {
                VStack(spacing: 12) {
                    Image(systemName: "tray").font(.system(size: 36)).foregroundStyle(.secondary)
                    Text("Входящих пока нет").font(.title3.bold())
                    Text("Перед каждой передачей вы сможете подтвердить приём или отказаться.")
                        .foregroundStyle(.secondary).multilineTextAlignment(.center)
                }.frame(maxWidth: .infinity).padding(32)
            }
            if !model.inbox.pending.isEmpty {
                Section("Запросы и передача") {
                    ForEach(model.inbox.pending) { item in
                        VStack(alignment: .leading, spacing: 10) {
                            metadata(item)
                            if item.accepted {
                                TransferProgress(item: item, outgoing: false)
                                Button("Прервать") { model.send(Command("cancel", id: item.id)) }
                            } else {
                                HStack {
                                    Button("Отклонить", role: .destructive) {
                                        model.send(Command("reject", id: item.id))
                                    }
                                    Spacer()
                                    Button {
                                        model.send(Command("accept", id: item.id))
                                    } label: {
                                        Label("Принять", systemImage: "tray.and.arrow.down")
                                    }.buttonStyle(.borderedProminent).controlSize(.large)
                                }
                            }
                        }
                    }
                }
            }
            if !model.inbox.history.isEmpty {
                Section("Получено в этом сеансе") {
                    ForEach(model.inbox.history) { item in
                        VStack(alignment: .leading, spacing: 10) {
                            metadata(item)
                            if item.isFile {
                                Button(item.kind == "batch" ? "В новую папку…" : "Сохранить копию…") { model.save(item) }
                            } else if let value = item.value {
                                Text(verbatim: value).textSelection(.enabled)
                                HStack {
                                    Button("Скопировать") { model.copy(value) }
                                    if item.kind == "link", linkURL(value) != nil {
                                        Button("Открыть…") { model.openLink(value) }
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
