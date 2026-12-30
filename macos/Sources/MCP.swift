import SwiftUI
import AppKit

struct MCPSettings: View {
    @ObservedObject var model: Model

    var body: some View {
        Section(L("Local MCP access", "Локальный доступ MCP")) {
            LabeledContent(model.mcp.enabled ? L("This session", "До конца сеанса") : L("Off", "Выключен")) {
                if !model.mcp.config.isEmpty {
                    Button(L("Copy JSON", "Копировать JSON")) { model.copy(model.mcp.config) }
                }
                Button(model.mcp.enabled ? L("Disable", "Отключить") : L("Enable…", "Включить…")) {
                    model.toggleMCP()
                }
            }
            .disabled(!model.connected || (!model.mcp.enabled && model.mcp.session == nil))
            Text(L("MCP shares transfer and queue counts. Select extra permissions before enabling. Lists are available immediately. Each action needs confirmation.",
                   "MCP открывает счётчики передач и очереди. Выберите дополнительные права перед включением. Списки доступны сразу. Каждое действие требует подтверждения."))
                .font(.caption).foregroundStyle(.secondary)
            ForEach(MCPGrant.allCases, id: \.self) { grant in
                Toggle(isOn: Binding(get: { model.mcp.grants.contains(grant) },
                                     set: { model.mcp.select(grant, $0) })) {
                    Text(grant.description).fixedSize(horizontal: false, vertical: true)
                }
                .disabled(model.mcp.enabled || !model.connected)
            }
            Text(L("Install tailshare-mcp separately and set its full path in the JSON. Keep the configuration private.",
                   "Установите tailshare-mcp отдельно и укажите полный путь к программе в JSON. Не публикуйте конфигурацию."))
                .font(.caption).foregroundStyle(.secondary)
            if let failure = model.mcp.failure {
                Text(failure.text).font(.caption).foregroundStyle(.red)
            }
        }
    }
}

struct MCPReviewSheet: View {
    @ObservedObject var model: Model
    let review: MCPReview
    @State private var file: String?
    @State private var picker: NSOpenPanel?

    private func chooseFile() {
        guard picker == nil, model.mcp.pending == review else { return }
        let panel = NSOpenPanel()
        panel.title = L("Select one file for this transfer", "Выберите один файл для отправки")
        panel.canChooseDirectories = false
        panel.canChooseFiles = true
        panel.resolvesAliases = false
        panel.allowsMultipleSelection = false
        picker = panel
        panel.begin { response in
            picker = nil
            guard model.mcp.pending == review else { return }
            if response == .OK, let url = panel.url, url.isFileURL {
                file = url.path
            } else {
                model.decideMCP(review, allow: false)
            }
        }
    }

    private func field(_ title: String, _ detail: String) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(title).font(.caption).foregroundStyle(.secondary)
            Text(verbatim: detail)
                .font(.system(.body, design: .monospaced))
                .textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Label("MCP · " + review.action.title, systemImage: "lock.shield").font(.title2.bold())
            Text(L("Check the device and request before allowing this action once.",
                   "Проверьте устройство и данные запроса перед разовым разрешением."))
            ScrollView {
                VStack(alignment: .leading, spacing: 14) {
                    field(L("Device", "Устройство"), review.peer)
                    field("SHA-256", review.fingerprint)
                    if !review.content.isEmpty {
                        field(L("Request details", "Данные запроса"), review.content)
                    }
                    if let file { field(L("Selected file", "Выбранный файл"), file) }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(12)
            }
            .background(.quaternary, in: RoundedRectangle(cornerRadius: 8))
            HStack {
                Button(L("Deny", "Запретить")) { model.decideMCP(review, allow: false) }
                    .keyboardShortcut(.cancelAction)
                Spacer()
                if review.action == .file {
                    Button(L("Choose file…", "Выбрать файл…")) { chooseFile() }
                }
                Button(review.action.title) { model.decideMCP(review, allow: true, file: file) }
                    .disabled(review.action == .file && file == nil)
            }
            .disabled(picker != nil || model.mcp.pending != review)
        }
        .padding(24)
        .frame(width: 520, height: 410)
        .onDisappear { picker?.cancel(nil) }
    }
}
