import SwiftUI
import AppKit
import Darwin

@main
@MainActor
struct TailShareApp: App {
    @NSApplicationDelegateAdaptor(FinderDelegate.self) private var finder
    @StateObject private var model = FinderDelegate.model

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
            }
        }
    }
}

struct MainPane: View {
    @ObservedObject var model: Model

    var body: some View {
        NavigationSplitView {
            List(selection: $model.page) {
                ForEach(Page.allCases, id: \.self) { page in
                    Label(page.rawValue, systemImage: page.icon)
                        .badge(page == .inbox ? model.inbox.pending.count : 0)
                        .tag(page)
                }
            }
            .listStyle(.sidebar)
            .navigationTitle("TailShare")
            .navigationSplitViewColumnWidth(min: 168, ideal: 200)
            .safeAreaInset(edge: .bottom) {
                HStack {
                    Circle().fill(model.connected ? Color.green : Color.secondary).frame(width: 8, height: 8)
                    Text(model.route.isEmpty ? "Tailscale" : "LAN · " + model.route)
                        .lineLimit(1).font(.callout)
                    Spacer()
                }.padding(16)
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
                    Text(model.note).lineLimit(2).font(.callout).textSelection(.enabled)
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
                Button { model.send(Command("cancel")) } label: {
                    Label("Прервать отправку", systemImage: "stop.circle")
                }.disabled(model.inbox.outgoing.isEmpty).help("Прервать все отправки")
            }
        }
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

struct SendPane: View {
    @ObservedObject var model: Model
    var body: some View {
        Form {
            Section("Устройство") {
                if model.peers.isEmpty {
                    Text("Для обмена добавьте устройство по QR-коду или выберите другую сеть.")
                        .foregroundStyle(.secondary)
                    Button("Добавить устройство…") { model.page = model.connected ? .pair : .network }
                } else {
                    ForEach(model.peers) { peer in
                        HStack(spacing: 12) {
                            Image(systemName: peer.usable ? "desktopcomputer" : "lock")
                                .font(.title2).foregroundStyle(Color.accentColor)
                            VStack(alignment: .leading) {
                                Text(peer.display).lineLimit(1)
                                Text(peer.id).font(.caption.monospaced()).foregroundStyle(.secondary).textSelection(.enabled)
                            }
                            Spacer()
                            if peer.online { Circle().fill(Color.green).frame(width: 7, height: 7).help("В сети") }
                            if peer.id == model.recipient {
                                Image(systemName: "checkmark.circle.fill").foregroundStyle(Color.accentColor)
                            } else {
                                Button(peer.usable ? "Выбрать" : "Сопрячь…") { model.choosePeer(peer) }
                            }
                        }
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
                            .font(.title2).foregroundStyle(Color.accentColor)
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
            HStack {
                Button { model.chooseFiles(folder: false) } label: { Label("Файлы и фото…", systemImage: "doc.badge.plus") }
                Button { model.chooseFiles(folder: true) } label: { Label("Папка…", systemImage: "folder.badge.plus") }
                Button { model.sendClipboardImage() } label: { Label("Фото из буфера…", systemImage: "photo") }
            }.disabled(model.selected == nil)
            Picker("Содержимое", selection: $model.asLink) {
                Text("Текст").tag(false)
                Text("Ссылка").tag(true)
            }.pickerStyle(.segmented).labelsHidden().frame(maxWidth: 230)
            TextEditor(text: $model.draft).font(.body).frame(minHeight: 100)
                .accessibilityLabel("Текст или веб-ссылка")
            HStack {
                Button("Вставить из буфера") {
                    if let value = NSPasteboard.general.string(forType: .string) { model.draft = value }
                }
                Spacer()
                Menu("Отправить вместе…") {
                    Button("С файлами или фото…") { model.chooseFiles(folder: false, includeDraft: true) }
                    Button("С папкой…") { model.chooseFiles(folder: true, includeDraft: true) }
                }
                .fixedSize()
                .disabled(model.selected == nil || model.draftPart == nil)
                .help("Включить черновик и выбранные файлы в один запрос")
                Button("Отправить") {
                    guard let peer = model.selected, let part = model.draftPart else { return }
                    model.send(Command(model.asLink ? "send" : "text", id: peer.id, fp: peer.fp, value: part.value))
                }.keyboardShortcut(.return, modifiers: .command)
                    .buttonStyle(.borderedProminent)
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
                        Button("Скопировать отпечаток") { model.copy(model.fp) }
                    }
                }
            }
            Section("Другое устройство") {
                Button("Выбрать изображение QR-кода…") { model.chooseQR() }
                HStack {
                    TextField("Код", text: $model.pairCode, prompt: Text("tailshare://pair?…"))
                    Button("Прочитать") { model.send(Command("decode", value: model.pairCode)) }
                        .disabled(!model.pairCode.hasPrefix("tailshare://pair?"))
                }
                TextField("ID", text: $model.partner)
                TextField("SHA-256", text: $model.fingerprint)
                Button("Проверить и добавить…") { model.pin() }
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
                LabeledContent("Установленный Tailscale") {
                    Button(model.route.isEmpty && model.connected ? "Переподключить…" : "Подключить…") {
                        model.changeNetwork("")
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
                Button("Применить…") { model.applyLimits() }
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
                                    Button("Принять") {
                                        model.send(Command("accept", id: item.id))
                                    }.buttonStyle(.borderedProminent)
                                    Button("Отклонить", role: .destructive) {
                                        model.send(Command("reject", id: item.id))
                                    }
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
