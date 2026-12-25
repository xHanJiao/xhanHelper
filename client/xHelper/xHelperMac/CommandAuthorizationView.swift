#if os(macOS)
import SwiftUI
import AppKit

/// 「本地命令授权」sheet（右栏首页 更多 → 工具 → 本地命令授权）。
/// 展示/增删改本机授权表（`Application Support/<ToolsDataRoot>/shell/commands.json`）。
struct CommandAuthorizationView: View {
    let store: CommandAuthorizationStore

    @State private var entries: [CommandAuthorizationEntry] = []
    @State private var statuses: [String: CommandAuthorizationEntryStatus] = [:]
    @State private var loadError: String?
    @State private var editorRoute: EditorRoute?
    @State private var pendingRemoval: CommandAuthorizationEntry?

    init(store: CommandAuthorizationStore = .shared) {
        self.store = store
    }

    private enum EditorRoute: Identifiable {
        case add
        case edit(CommandAuthorizationEntry)

        var id: String {
            switch self {
            case .add: return "add"
            case .edit(let entry): return entry.path
            }
        }
    }

    var body: some View {
        CommandAuthorizationContent(
            entries: entries,
            statuses: statuses,
            loadError: loadError,
            onAdd: { editorRoute = .add },
            onEdit: { editorRoute = .edit($0) },
            onUpdateAuthorization: updateAuthorization,
            onRemove: { pendingRemoval = $0 }
        )
        .navigationTitle("本地命令授权")
        .tint(Color("appAccent"))
        .onAppear(perform: refresh)
        .sheet(item: $editorRoute) { route in
            switch route {
            case .add:
                CommandAuthorizationEditorSheet(store: store, existing: nil, onSaved: refresh)
            case .edit(let entry):
                CommandAuthorizationEditorSheet(store: store, existing: entry, onSaved: refresh)
            }
        }
        .alert(
            "移除命令授权 `\(pendingRemoval?.name ?? "")`？",
            isPresented: Binding(
                get: { pendingRemoval != nil },
                set: { if !$0 { pendingRemoval = nil } }
            )
        ) {
            Button("确认移除", role: .destructive) {
                if let entry = pendingRemoval, store.remove(path: entry.path) {
                    ToastCenter.shared.show("已移除授权：\(entry.name)")
                    refresh()
                } else if pendingRemoval != nil {
                    ToastCenter.shared.show("移除失败，请重试")
                }
                pendingRemoval = nil
            }
            Button("取消", role: .cancel) { pendingRemoval = nil }
        } message: {
            Text("移除后该命令将不再免确认，需要时请重新添加。")
        }
    }

    private func refresh() {
        store.load()
        let snapshot = store.snapshot().sorted { $0.name.localizedCaseInsensitiveCompare($1.name) == .orderedAscending }
        entries = snapshot
        loadError = store.loadError
        var map: [String: CommandAuthorizationEntryStatus] = [:]
        for entry in snapshot {
            map[entry.path] = store.status(for: entry)
        }
        statuses = map
    }

    private func updateAuthorization(_ entry: CommandAuthorizationEntry) {
        do {
            let updated = try store.updateAuthorization(path: entry.path)
            ToastCenter.shared.show("已更新授权：\(updated.name)")
            refresh()
        } catch {
            let reason = (error as? LocalizedError)?.errorDescription ?? error.localizedDescription
            ToastCenter.shared.show(reason)
        }
    }
}

// MARK: - 纯展示层（便于预览各状态）

private struct CommandAuthorizationContent: View {
    let entries: [CommandAuthorizationEntry]
    let statuses: [String: CommandAuthorizationEntryStatus]
    let loadError: String?
    let onAdd: () -> Void
    let onEdit: (CommandAuthorizationEntry) -> Void
    let onUpdateAuthorization: (CommandAuthorizationEntry) -> Void
    let onRemove: (CommandAuthorizationEntry) -> Void

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 16) {
                if let loadError {
                    HStack(spacing: 6) {
                        Image(systemName: "exclamationmark.triangle.fill")
                        Text(loadError)
                            .fixedSize(horizontal: false, vertical: true)
                        Spacer(minLength: 0)
                    }
                    .font(.system(size: 12))
                    .foregroundStyle(.orange)
                    .padding(10)
                    .background(.orange.opacity(0.12), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                }
                SettingsCard(icon: "terminal", title: "本地命令授权", hint: "仅本机 · 仅 Mac") {
                    VStack(alignment: .leading, spacing: 10) {
                        Text("已授权命令会免确认执行；解释器、包管理器、网络工具等无需在此添加——每次执行都会弹确认。")
                            .font(.system(size: 12))
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                        if !entries.isEmpty {
                            HStack {
                                Spacer()
                                Button(action: onAdd) {
                                    Label("添加命令", systemImage: "plus")
                                }
                                .controlSize(.small)
                            }
                        }
                    }
                    .padding(.horizontal, 14)
                    .padding(.vertical, 10)

                    Divider().opacity(0.6)

                    if entries.isEmpty {
                        emptyState
                    } else {
                        ForEach(entries) { entry in
                            row(entry)
                            if entry.id != entries.last?.id {
                                Divider().opacity(0.4).padding(.leading, 14)
                            }
                        }
                    }
                }
                Text(verbatim: "授权表仅保存本机，不上传服务器；本地备份不包含此配置，恢复时保留当前授权。")
                    .font(.system(size: 11))
                    .foregroundStyle(.tertiary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .padding(16)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private var emptyState: some View {
        VStack(spacing: 8) {
            Image(systemName: "terminal")
                .font(.system(size: 22))
                .foregroundStyle(.secondary)
            Text("还没有授权任何本地命令")
                .font(.system(size: 13))
            Text("常用脚本 / CLI 添加后会记录 SHA-256，执行时免确认自动运行。")
                .font(.system(size: 12))
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .fixedSize(horizontal: false, vertical: true)
            Button("添加命令", action: onAdd)
                .controlSize(.small)
        }
        .frame(maxWidth: .infinity)
        .padding(.vertical, 24)
        .padding(.horizontal, 16)
    }

    private func row(_ entry: CommandAuthorizationEntry) -> some View {
        let status = statuses[entry.path] ?? .valid
        return VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 8) {
                Circle()
                    .fill(statusColor(status))
                    .frame(width: 7, height: 7)
                Text(entry.name)
                    .font(.system(size: 13, weight: .semibold))
                Text(status.displayText)
                    .font(.system(size: 11))
                    .foregroundStyle(status == .valid ? Color.secondary : Color.orange)
                    .lineLimit(1)
                Spacer(minLength: 0)
                Button("编辑说明") { onEdit(entry) }
                    .controlSize(.mini)
                Button("更新授权") { onUpdateAuthorization(entry) }
                    .controlSize(.mini)
                Button("移除") { onRemove(entry) }
                    .controlSize(.mini)
                    .foregroundColor(.red)
            }
            Text(verbatim: entry.path)
                .font(.system(size: 11, design: .monospaced))
                .foregroundStyle(.secondary)
                .textSelection(.enabled)
                .lineLimit(2)
                .fixedSize(horizontal: false, vertical: true)
            if !entry.usage.isEmpty {
                Text(verbatim: entry.usage)
                    .font(.system(size: 12))
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 8)
        .accessibilityElement(children: .contain)
    }

    private func statusColor(_ status: CommandAuthorizationEntryStatus) -> Color {
        switch status {
        case .valid: return Color("appAccent")
        case .changed, .missing: return .orange
        case .permissionUnsafe: return .red
        }
    }
}

// MARK: - 添加 / 编辑说明 sheet

struct CommandAuthorizationEditorSheet: View {
    let store: CommandAuthorizationStore
    let existing: CommandAuthorizationEntry?
    let onSaved: () -> Void

    @Environment(\.dismiss) private var dismiss
    @State private var path: String
    @State private var name: String
    @State private var usage: String
    @State private var errorText: String?

    init(store: CommandAuthorizationStore, existing: CommandAuthorizationEntry?, onSaved: @escaping () -> Void) {
        self.store = store
        self.existing = existing
        self.onSaved = onSaved
        _path = State(initialValue: existing?.path ?? "")
        _name = State(initialValue: existing?.name ?? "")
        _usage = State(initialValue: existing?.usage ?? "")
    }

    private var isEdit: Bool { existing != nil }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(isEdit ? "编辑命令说明" : "添加本地命令")
                .font(.headline)
            if let existing {
                Text(verbatim: "路径：\(existing.path)")
                    .font(.system(size: 12, design: .monospaced))
                    .foregroundStyle(.secondary)
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
            } else {
                Text("填写可执行文件的绝对路径；保存时会校验文件类型/属主/权限并记录 SHA-256。")
                    .font(.system(size: 12))
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                HStack(spacing: 8) {
                    TextField("/绝对路径/到/可执行文件", text: $path)
                        .textFieldStyle(.roundedBorder)
                        .font(.system(size: 12, design: .monospaced))
                        .accessibilityIdentifier("commandAuth.path")
                    Button("选择文件…", action: chooseFile)
                        .controlSize(.small)
                }
                .onChange(of: path) { _, newValue in
                    if name.isEmpty {
                        let base = (newValue.trimmingCharacters(in: .whitespacesAndNewlines) as NSString).lastPathComponent
                        if !base.isEmpty { name = base }
                    }
                }
            }
            TextField("显示名称（可选，≤50 字）", text: $name)
                .textFieldStyle(.roundedBorder)
                .accessibilityIdentifier("commandAuth.name")
            TextField("用法说明（可选，≤500 字，展示给模型参考）", text: $usage, axis: .vertical)
                .lineLimit(2...4)
                .textFieldStyle(.roundedBorder)
                .accessibilityIdentifier("commandAuth.usage")
            if let errorText {
                HStack(alignment: .top, spacing: 6) {
                    Image(systemName: "exclamationmark.triangle.fill")
                    Text(errorText)
                        .fixedSize(horizontal: false, vertical: true)
                }
                .font(.system(size: 12))
                .foregroundStyle(.orange)
            }
            HStack {
                Spacer()
                Button("取消") { dismiss() }
                    .keyboardShortcut(.cancelAction)
                    .accessibilityIdentifier("commandAuth.cancel")
                Button(isEdit ? "保存" : "添加", action: save)
                    .keyboardShortcut(.defaultAction)
                    .buttonStyle(.borderedProminent)
                    .accessibilityIdentifier("commandAuth.save")
            }
        }
        .padding(20)
        .frame(width: 520)
    }

    private func chooseFile() {
        let panel = NSOpenPanel()
        panel.canChooseFiles = true
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = false
        panel.title = "选择可执行文件"
        if panel.runModal() == .OK, let url = panel.url {
            path = url.path
        }
    }

    private func save() {
        do {
            if let existing {
                _ = try store.updateDescription(path: existing.path, name: name, usage: usage)
                ToastCenter.shared.show("已保存命令说明")
            } else {
                let entry = try store.add(path: path, name: name, usage: usage)
                ToastCenter.shared.show("已添加授权：\(entry.name)")
            }
            onSaved()
            dismiss()
        } catch {
            errorText = (error as? LocalizedError)?.errorDescription ?? error.localizedDescription
        }
    }
}

#if DEBUG
private enum CommandAuthorizationPreviewData {
    static func entry(name: String, path: String, usage: String) -> CommandAuthorizationEntry {
        CommandAuthorizationEntry(name: name, path: path, usage: usage,
                                  sha256: String(repeating: "a", count: 64), createdAt: "2026-12-25T00:00:00Z")
    }
    static let sample = entry(name: "vault-extract",
                              path: "/Users/me/knowledge-compiler/.venv/bin/vault-extract",
                              usage: "vault-extract <pdf> --vault <dir>：从本地 PDF 提取到知识库 raw/")
    static let previewStore = CommandAuthorizationStore(
        dataRoot: FileManager.default.temporaryDirectory.appendingPathComponent("xhan-auth-preview", isDirectory: true))
}

#Preview("本地命令授权 · 空态") {
    CommandAuthorizationContent(
        entries: [], statuses: [:], loadError: nil,
        onAdd: {}, onEdit: { _ in }, onUpdateAuthorization: { _ in }, onRemove: { _ in })
        .frame(width: 620, height: 640)
}

#Preview("本地命令授权 · 列表 / 状态") {
    let sample = CommandAuthorizationPreviewData.sample
    CommandAuthorizationContent(
        entries: [sample, CommandAuthorizationPreviewData.entry(name: "broken-tool", path: "/Users/me/bin/broken-tool", usage: "")],
        statuses: [sample.path: .valid, "/Users/me/bin/broken-tool": .changed],
        loadError: nil,
        onAdd: {}, onEdit: { _ in }, onUpdateAuthorization: { _ in }, onRemove: { _ in })
        .frame(width: 620, height: 640)
}

#Preview("本地命令授权 · 添加") {
    CommandAuthorizationEditorSheet(store: CommandAuthorizationPreviewData.previewStore, existing: nil, onSaved: {})
}

#Preview("本地命令授权 · 编辑说明") {
    CommandAuthorizationEditorSheet(store: CommandAuthorizationPreviewData.previewStore,
                                   existing: CommandAuthorizationPreviewData.sample, onSaved: {})
}
#endif

#endif
