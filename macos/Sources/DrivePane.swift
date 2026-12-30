import SwiftUI

struct DrivePane: View {
    @ObservedObject var model: Model
    @State private var device = ""
    @State private var query = ""

    private var drive: Drive { model.drive }
    private var paired: [Peer] { model.peers.filter { $0.usable && !$0.id.isEmpty } }
    private var peer: Peer? { paired.first { $0.id == device } }

    var body: some View {
        Form {
            if let share = drive.share {
                Section(L("Read-only for one hour", "Чтение на один час")) {
                    Text(verbatim: share.id ?? "")
                    Text(verbatim: share.value ?? "").textSelection(.enabled)
                    Button(L("Stop sharing", "Закрыть доступ")) { model.driveSend(Command("drive-stop")) }
                }
            }
            if let mount = drive.mount {
                Section(L("Finder · read-only for one hour", "Finder · чтение на один час")) {
                    Text(verbatim: mount.id ?? "")
                    HStack {
                        Button(drive.revealedURL == nil ? L("Show secret address", "Показать секретный адрес")
                                                       : L("Hide address", "Скрыть адрес")) {
                            model.drive.revealFinder(drive.revealedURL == nil)
                        }
                        Button(L("Stop Finder access", "Закрыть доступ для Finder")) {
                            model.driveSend(Command("drive-unmount"))
                        }
                    }.disabled(drive.stopping)
                    if let url = drive.revealedURL {
                        Text(verbatim: url).font(.body.monospaced()).textSelection(.enabled).privacySensitive()
                        Text(L("In Finder press ⌘K and enter this address. Keep it private.",
                               "В Finder нажмите ⌘K и введите адрес. Никому его не передавайте."))
                    }
                }
            }
            Section("Drive") {
                controls.disabled(!model.connected || drive.pending != nil)
                if let pending = drive.pending {
                    HStack {
                        ProgressView().controlSize(.small)
                        Text(L("Working…", "Выполняется…"))
                        if !["drive-share", "drive-clear", "drive-remove", "drive-mount"].contains(pending.cmd) {
                            Button(L("Cancel", "Отменить")) { model.driveSend(Command("drive-cancel")) }
                        }
                    }
                }
                if let status = drive.status { Text(verbatim: status.text).textSelection(.enabled) }
            }
            if let source = drive.source, drive.local || peer.map({ Drive.matches(source, $0) }) == true {
                listing(source).disabled(drive.pending != nil)
            }
        }
        .formStyle(.grouped)
        .onDisappear { model.drive.revealFinder(false) }
        .onAppear { device = drive.source?.id ?? model.selected?.id ?? "" }
        .onChange(of: model.peers.filter { $0.usable }.map(\.id)) { ids in
            if !ids.contains(device) { device = "" }
        }
    }

    @ViewBuilder private var controls: some View {
        Picker(L("Device", "Устройство"), selection: $device) {
            Text(L("Choose a paired device", "Выберите сопряжённое устройство")).tag("")
            ForEach(paired) { item in
                Text(verbatim: item.display + " · " + item.id).tag(item.id)
            }
        }
        if let peer {
            HStack {
                Button(L("Browse files", "Запросить список")) {
                    query = ""
                    model.driveSend(Command("drive-list", id: peer.id, fp: peer.fp))
                }.buttonStyle(.borderedProminent)
                if drive.mount == nil {
                    Button(L("Finder access…", "Доступ для Finder…")) { model.mountFinder(peer) }
                }
                if drive.share == nil {
                    Button(L("Share folder…", "Поделиться папкой…")) { model.shareFolder(with: peer) }
                }
            }
        }
        HStack {
            Button(L("Pinned files", "Закреплённые")) {
                query = ""
                model.driveSend(Command("drive-pins"))
            }
            Button(L("Clear cache…", "Очистить кеш…")) { model.clearDrive() }
        }
    }

    private func listing(_ source: Command) -> some View {
        let rows = drive.files.filter { query.isEmpty || $0.name.localizedCaseInsensitiveContains(query) }
        return Section(drive.local ? L("Pinned files", "Закреплённые") : L("Files", "Файлы")) {
            HStack {
                TextField(L("Search by name or path", "Поиск по имени или пути"), text: $query)
                Button(L("Refresh", "Обновить")) { model.driveSend(source) }
            }
            if let bytes = drive.thumbnail {
                Text(verbatim: drive.previewName ?? "").font(.headline)
                if let image = NSImage(data: bytes) {
                    Image(nsImage: image).resizable().scaledToFit().frame(maxWidth: 320, maxHeight: 200)
                } else {
                    Text(L("Invalid thumbnail", "Некорректная миниатюра"))
                }
            }
            if let preview = drive.preview {
                Text(verbatim: drive.previewName ?? "").font(.headline)
                ScrollView {
                    Text(verbatim: preview).font(.body.monospaced()).textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }.frame(maxHeight: 160)
            }
            if rows.isEmpty {
                Text(L("No files found", "Файлы не найдены")).foregroundStyle(.secondary)
            } else {
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 12) {
                        ForEach(rows.indices, id: \.self) { index in fileRow(rows[index]) }
                    }
                }.frame(height: 240)
            }
        }
    }

    @ViewBuilder private func fileRow(_ file: FileItem) -> some View {
        VStack(alignment: .leading) {
            HStack {
                Image(systemName: file.dir == true ? "folder" : "doc")
                Text(verbatim: file.name).lineLimit(2).help(file.name)
                Spacer()
                if file.dir != true { Text(byteLabel(file.size ?? 0)).foregroundStyle(.secondary) }
            }
            if file.dir != true && !file.id.isEmpty {
                HStack {
                    Button(L("Save as…", "Сохранить как…")) { model.saveDrive(file) }
                    Menu(L("Preview", "Просмотр")) {
                        Button(L("Text preview", "Просмотр текста")) {
                            if let cmd = drive.request("drive-preview", file: file) { model.driveSend(cmd) }
                        }
                        Button(L("PNG or JPEG · up to 16 MiB, 16 MP", "PNG или JPEG · до 16 МиБ, 16 Мп")) {
                            if let cmd = drive.request("drive-thumbnail", file: file) { model.driveSend(cmd) }
                        }.disabled((file.size ?? 0) > 16 << 20)
                    }.fixedSize()
                    if drive.local {
                        Button(L("Remove copy…", "Удалить копию…"), role: .destructive) { model.removePin(file) }
                    } else {
                        Button(L("Pin offline", "Закрепить")) {
                            if let cmd = drive.request("drive-pin", file: file) { model.driveSend(cmd) }
                        }.disabled(!model.pinEnabled)
                            .help(L("Requires disk cache in Network", "Нужен кеш на диске в разделе «Сеть»"))
                    }
                }
            }
        }
    }
}
