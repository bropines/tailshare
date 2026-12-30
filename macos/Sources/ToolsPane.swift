import SwiftUI
import AppKit

struct ToolsPane: View {
    @ObservedObject var model: Model
    @State private var followOutput = true

    private var tools: Tools { model.tools }
    private var groups: [String] {
        var seen = Set<String>()
        return tools.catalog.map(\.group).filter { seen.insert($0).inserted }
    }

    var body: some View {
        Form {
            Section(L("Operation", "Операция")) {
                if tools.catalog.isEmpty {
                    Text(L("No tools available for this connection.", "В этом подключении нет доступных инструментов."))
                } else {
                    Picker(L("Tool", "Инструмент"), selection: Binding(
                        get: { tools.chosen }, set: { model.tools.select($0) })) {
                        Text(L("Choose an operation", "Выберите операцию")).tag("")
                        ForEach(groups, id: \.self) { group in
                            let entries = tools.catalog.filter { $0.group == group }
                            Section(L(group, entries.first?.groupRu ?? group)) {
                                ForEach(entries) { spec in Text(verbatim: spec.name).tag(spec.id) }
                            }
                        }
                    }.disabled(tools.running != nil)
                }
                if let spec = tools.selected {
                    Text(verbatim: spec.explanation).foregroundStyle(.secondary)
                    if spec.exclusive == true {
                        Label(spec.warning, systemImage: "exclamationmark.triangle")
                            .foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true)
                    }
                }
            }
            if let spec = tools.selected {
                if !spec.inputs.isEmpty {
                    Section(L("Parameters", "Параметры")) {
                        ForEach(spec.inputs) { field in editor(field) }
                    }.disabled(tools.running != nil)
                }
                Section {
                    HStack {
                        if tools.running != nil {
                            ProgressView().controlSize(.small)
                            Button(L("Stop", "Остановить"), role: .destructive) {
                                model.cancelTool()
                            }.disabled(tools.stopping)
                        } else {
                            Button(L("Run", "Запустить")) { model.runTool() }
                                .buttonStyle(.borderedProminent).disabled(model.toolRequest == nil)
                            Button(L("Reset", "Сбросить")) { model.tools.select(spec.id) }
                        }
                        Spacer()
                        if let status = tools.status { Text(verbatim: status.text) }
                    }
                }
                if let data = tools.guestQR, let image = NSImage(data: data) {
                    Section(L("One-time guest download", "Разовое скачивание")) {
                        HStack(spacing: 16) {
                            QRView(image: image, label: L("Private guest QR code", "Секретный гостевой QR-код"))
                            Text(L("Show only to your guest. Compare the full SHA-256 fingerprint below before accepting the certificate. Never install it.",
                                   "Покажите код только гостю. Перед подтверждением сертификата сверьте весь отпечаток SHA-256 ниже. Не устанавливайте сертификат."))
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }.privacySensitive()
                }
                if !tools.output.isEmpty {
                    Section(L("Output · last 128 KiB", "Результат · последние 128 КиБ")) {
                        outputView.privacySensitive()
                        HStack {
                            Toggle(L("Follow output", "Прокручивать к концу"), isOn: $followOutput)
                                .toggleStyle(.checkbox)
                            Spacer()
                            Button(L("Clear output", "Очистить результат")) { model.tools.clearOutput() }
                        }
                    }
                }
            }
        }.formStyle(.grouped)
    }

    private var outputView: some View {
        ScrollViewReader { reader in
            ScrollView(.vertical, showsIndicators: true) {
                VStack(alignment: .leading, spacing: 0) {
                    Text(verbatim: tools.output).font(.body.monospaced()).textSelection(.enabled)
                        .lineLimit(nil).fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    Color.clear.frame(height: 1).id("end")
                }
            }
            .onAppear { if followOutput { reader.scrollTo("end", anchor: .bottom) } }
            .onChange(of: tools.output) { _ in
                if followOutput { reader.scrollTo("end", anchor: .bottom) }
            }
            .onChange(of: followOutput) { enabled in
                if enabled { reader.scrollTo("end", anchor: .bottom) }
            }
        }.frame(height: 190)
    }

    @ViewBuilder private func editor(_ field: ToolField) -> some View {
        let value = Binding<String>(
            get: { model.tools.values[field.key] ?? "" },
            set: { model.tools.values[field.key] = $0 })
        let title = field.title + (field.optional == true ? L(" (optional)", " (необязательно)") : "")
        switch field.type {
        case "peer":
            Picker(title, selection: value) {
                Text(L("Choose a device", "Выберите устройство")).tag("")
                ForEach(model.peers.filter { $0.usable && !$0.id.isEmpty }) { peer in
                    Text(verbatim: peer.display + " · " + peer.id + (peer.online ? "" : L(" · offline", " · не в сети"))).tag(peer.id)
                }
            }
        case "bool":
            Toggle(title, isOn: Binding(get: { value.wrappedValue == "true" },
                                        set: { value.wrappedValue = $0 ? "true" : "false" }))
                .disabled(field.key == "quic" && !model.allowsQUIC)
        case "folder", "file":
            LabeledContent(title) {
                Text(verbatim: value.wrappedValue).lineLimit(2).truncationMode(.middle).help(value.wrappedValue)
                Button(L("Choose…", "Выбрать…")) { model.pickToolPath(field) }
                if field.optional == true && !value.wrappedValue.isEmpty {
                    Button(L("Clear", "Очистить")) { value.wrappedValue = "" }
                }
            }
        case "ip", "text", "number":
            TextField(title, text: value)
            if field.type == "ip" {
                Text(L("Private IPv4 address", "Частный IPv4-адрес")).font(.caption).foregroundStyle(.secondary)
            }
            if !value.wrappedValue.isEmpty && tools.selected?.accepts(field, value.wrappedValue) == false {
                Text(L("Check this value", "Проверьте значение")).foregroundStyle(.orange)
            }
        default:
            Text(L("Unsupported field", "Неподдерживаемое поле"))
        }
    }
}
