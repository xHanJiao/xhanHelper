#if os(macOS)
import SwiftUI
import Combine

// MARK: - 展示数据（由 MCPSettingsModel 从 MCPManager 快照映射；视图不直接驱动进程）

enum MCPRuntimeState: Equatable {
    case ready
    case idle
    case starting
    case error
}

struct MCPToolItem: Identifiable, Equatable {
    let name: String
    let desc: String

    var id: String { name }
}

struct MCPEnvEntry: Identifiable, Equatable {
    let id: UUID
    var key: String
    var value: String

    init(id: UUID = UUID(), key: String, value: String) {
        self.id = id
        self.key = key
        self.value = value
    }
}

struct MCPServiceRowData: Identifiable, Equatable {
    let name: String
    var enabled: Bool
    var trusted: Bool = false
    var descriptionText: String = ""
    var command: String
    var args: [String] = []
    var env: [MCPEnvEntry] = []
    var state: MCPRuntimeState = .idle
    var toolCount: Int = 0
    var tools: [MCPToolItem] = []
    /// nil = 不过滤（全选）；否则只暴露集合内工具。
    var toolAllowlist: Set<String>? = nil
    var lastError: String? = nil
    var stderrTail: [String] = []

    var id: String { name }
}

struct MCPBannerData: Equatable {
    enum Kind: Equatable {
        case error
        case warning
        case info
    }

    let kind: Kind
    let title: String
    let detail: String?
    let actionTitle: String?
}

enum MCPProbeResult: Equatable {
    case success(toolCount: Int)
    case failure(String)
    case skipped(String)
}

// MARK: - MCP 服务面板（sheet 620×640）

struct MCPSettingsView: View {
    let services: [MCPServiceRowData]
    var banner: MCPBannerData?
    var readOnly: Bool

    var onSetEnabled: (String, Bool) -> Void
    var onRedetect: (String) -> Void
    var onEdit: (String) -> Void
    var onRemove: (String) -> Void
    var onAdd: () -> Void
    var onImportJSON: () -> Void
    var onRecoverBackup: () -> Void

    @State private var expanded: Set<String>
    @State private var revealedEnv: Set<String>
    @State private var filterText: String
    @State private var pendingRemoval: MCPServiceRowData?

    init(
        services: [MCPServiceRowData],
        banner: MCPBannerData? = nil,
        readOnly: Bool = false,
        initialFilterText: String = "",
        initiallyExpanded: Set<String> = [],
        initiallyRevealedEnv: Set<String> = [],
        onSetEnabled: @escaping (String, Bool) -> Void = { _, _ in },
        onRedetect: @escaping (String) -> Void = { _ in },
        onEdit: @escaping (String) -> Void = { _ in },
        onRemove: @escaping (String) -> Void = { _ in },
        onAdd: @escaping () -> Void = {},
        onImportJSON: @escaping () -> Void = {},
        onRecoverBackup: @escaping () -> Void = {}
    ) {
        self.services = services
        self.banner = banner
        self.readOnly = readOnly
        self.onSetEnabled = onSetEnabled
        self.onRedetect = onRedetect
        self.onEdit = onEdit
        self.onRemove = onRemove
        self.onAdd = onAdd
        self.onImportJSON = onImportJSON
        self.onRecoverBackup = onRecoverBackup
        _expanded = State(initialValue: initiallyExpanded)
        _revealedEnv = State(initialValue: initiallyRevealedEnv)
        _filterText = State(initialValue: initialFilterText)
    }

    private var sortedServices: [MCPServiceRowData] {
        services.sorted { $0.name < $1.name }
    }

    private var filteredServices: [MCPServiceRowData] {
        let query = filterText.trimmingCharacters(in: .whitespacesAndNewlines)
        guard services.count > 8, !query.isEmpty else { return sortedServices }
        return sortedServices.filter {
            $0.name.localizedCaseInsensitiveContains(query)
                || $0.command.localizedCaseInsensitiveContains(query)
        }
    }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 16) {
                if let banner {
                    bannerView(banner)
                }
                serviceCard
            }
            .padding(16)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .navigationTitle("MCP 服务")
        .tint(Color("appAccent"))
        .alert(
            "移除 MCP 服务 `\(pendingRemoval?.name ?? "")`？",
            isPresented: Binding(
                get: { pendingRemoval != nil },
                set: { if !$0 { pendingRemoval = nil } }
            )
        ) {
            Button("移除", role: .destructive) {
                if let name = pendingRemoval?.name { onRemove(name) }
                pendingRemoval = nil
            }
            Button("取消", role: .cancel) { pendingRemoval = nil }
        } message: {
            Text("agent 将无法再调用它的工具，本机配置与缓存（含环境变量）会一并删除。")
        }
    }

    // MARK: 卡片

    private var serviceCard: some View {
        SettingsCard(icon: "puzzlepiece.extension", title: "MCP 服务", hint: "仅本机 · 仅 Mac") {
            if services.count > 8 {
                filterBar
                Divider().opacity(0.6).padding(.leading, 14)
            }
            if services.isEmpty {
                emptyState
            } else {
                let rows = filteredServices
                if rows.isEmpty {
                    Text("没有匹配的服务")
                        .font(.system(size: 12))
                        .foregroundStyle(.secondary)
                        .frame(maxWidth: .infinity, alignment: .center)
                        .padding(.vertical, 24)
                } else {
                    ForEach(Array(rows.enumerated()), id: \.element.id) { index, service in
                        if index > 0 {
                            Divider().opacity(0.6).padding(.leading, 14)
                        }
                        serviceRow(service)
                    }
                }
                Divider().opacity(0.6).padding(.leading, 14)
                addRow
            }
        }
    }

    private var filterBar: some View {
        HStack(spacing: 6) {
            Image(systemName: "magnifyingglass")
                .font(.system(size: 11))
                .foregroundStyle(.tertiary)
            TextField("筛选（名称 / 命令）", text: $filterText)
                .textFieldStyle(.plain)
                .font(.system(size: 12))
            if !filterText.isEmpty {
                Button {
                    filterText = ""
                } label: {
                    Image(systemName: "xmark.circle.fill")
                        .font(.system(size: 11))
                        .foregroundStyle(.tertiary)
                }
                .buttonStyle(.plain)
                .help("清空筛选")
            }
        }
        .padding(.horizontal, 8)
        .padding(.vertical, 5)
        .background(.quaternary.opacity(0.35), in: RoundedRectangle(cornerRadius: 6, style: .continuous))
        .padding(.horizontal, 14)
        .padding(.vertical, 8)
    }

    private var emptyState: some View {
        VStack(spacing: 12) {
            Image(systemName: "puzzlepiece.extension")
                .font(.system(size: 28))
                .foregroundStyle(.tertiary)
            Text("还没有 MCP 服务。添加后，agent 可以在任务里调用本机工具。")
                .font(.system(size: 13))
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .fixedSize(horizontal: false, vertical: true)
            HStack(spacing: 10) {
                Button {
                    onAdd()
                } label: {
                    Label("添加 MCP", systemImage: "plus")
                }
                .buttonStyle(.borderedProminent)
                .tint(Color("appAccent"))
                .disabled(readOnly)

                Button("粘贴 JSON 配置") { onImportJSON() }
                    .disabled(readOnly)
            }
        }
        .frame(maxWidth: .infinity)
        .padding(.vertical, 28)
        .padding(.horizontal, 16)
    }

    private var addRow: some View {
        HStack(spacing: 10) {
            Button {
                onAdd()
            } label: {
                Label("添加 MCP", systemImage: "plus")
            }
            .buttonStyle(.bordered)
            .disabled(readOnly)

            Spacer(minLength: 0)

            if readOnly {
                Text("只读模式")
                    .font(.system(size: 11))
                    .foregroundStyle(.tertiary)
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 8)
    }

    // MARK: 服务行

    private func serviceRow(_ service: MCPServiceRowData) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 8) {
                Button {
                    toggleExpanded(service.name)
                } label: {
                    HStack(spacing: 8) {
                        Image(systemName: expanded.contains(service.name) ? "chevron.down" : "chevron.right")
                            .font(.system(size: 9, weight: .semibold))
                            .foregroundStyle(.tertiary)
                            .frame(width: 10)
                        Circle()
                            .fill(statusColor(for: service))
                            .frame(width: 8, height: 8)
                        VStack(alignment: .leading, spacing: 2) {
                            HStack(alignment: .firstTextBaseline, spacing: 6) {
                                Text(service.name)
                                    .font(.system(size: 13, weight: .medium, design: .monospaced))
                                    .foregroundStyle(service.enabled ? Color.primary : Color.secondary)
                                if !service.descriptionText.isEmpty {
                                    Text(service.descriptionText)
                                        .font(.system(size: 11))
                                        .foregroundStyle(.tertiary)
                                        .lineLimit(1)
                                }
                            }
                            Text(subtitle(for: service))
                                .font(.system(size: 11))
                                .foregroundStyle(isError(service) ? Color.red : Color.secondary)
                                .lineLimit(1)
                                .truncationMode(.tail)
                                .help(subtitle(for: service))
                        }
                        Spacer(minLength: 6)
                    }
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .accessibilityLabel("\(service.name)，\(stateLabel(for: service))")
                .accessibilityHint(expanded.contains(service.name) ? "收起详情" : "展开详情")

                Toggle("启用", isOn: Binding(
                    get: { service.enabled },
                    set: { onSetEnabled(service.name, $0) }
                ))
                .toggleStyle(.switch)
                .controlSize(.small)
                .fixedSize()
                .disabled(readOnly)

                serviceMenu(service)
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 8)

            if expanded.contains(service.name) {
                MCPExpandedDetails(service: service, revealedEnv: $revealedEnv)
                    .padding(.leading, 46)
                    .padding(.trailing, 14)
                    .padding(.bottom, 10)
            }
        }
    }

    private func serviceMenu(_ service: MCPServiceRowData) -> some View {
        Menu {
            Button("重新检测") { onRedetect(service.name) }
                .disabled(!service.enabled || readOnly)
            Button("查看工具") { toggleExpanded(service.name) }
            Divider()
            Button("编辑…") { onEdit(service.name) }
                .disabled(readOnly)
            Divider()
            Button("移除…", role: .destructive) { pendingRemoval = service }
                .disabled(readOnly)
        } label: {
            Image(systemName: "ellipsis")
                .font(.system(size: 13, weight: .semibold))
                .foregroundStyle(.secondary)
                .frame(width: 22, height: 22)
                .contentShape(Rectangle())
        }
        .menuStyle(.borderlessButton)
        .menuIndicator(.hidden)
        .fixedSize()
        .help("更多操作")
        .disabled(readOnly)
    }

    private func toggleExpanded(_ name: String) {
        if expanded.contains(name) {
            expanded.remove(name)
        } else {
            expanded.insert(name)
        }
    }

    private func isError(_ service: MCPServiceRowData) -> Bool {
        service.enabled && service.state == .error
    }

    private func statusColor(for service: MCPServiceRowData) -> Color {
        guard service.enabled else { return Color.gray.opacity(0.55) }
        switch service.state {
        case .ready: return .green
        case .idle: return Color.blue.opacity(0.6)
        case .starting: return .orange
        case .error: return .red
        }
    }

    private func stateLabel(for service: MCPServiceRowData) -> String {
        guard service.enabled else { return "已停用" }
        switch service.state {
        case .ready: return "就绪"
        case .idle: return "空闲"
        case .starting: return "启动中"
        case .error: return "不可用"
        }
    }

    private func subtitle(for service: MCPServiceRowData) -> String {
        guard service.enabled else { return "已停用" }
        switch service.state {
        case .ready:
            return "\(service.toolCount) 个工具 · 就绪"
        case .idle:
            return "空闲 · 用到时自动启动"
        case .starting:
            return "启动中…"
        case .error:
            let reason = service.lastError?.isEmpty == false ? service.lastError! : "启动失败"
            return "不可用：\(reason)"
        }
    }

    // MARK: 横幅

    private func bannerView(_ banner: MCPBannerData) -> some View {
        let icon: String
        let tint: Color
        switch banner.kind {
        case .error:
            icon = "xmark.octagon.fill"
            tint = .red
        case .warning:
            icon = "exclamationmark.triangle.fill"
            tint = .orange
        case .info:
            icon = "arrow.counterclockwise.circle.fill"
            tint = Color("appAccent")
        }
        return HStack(alignment: .top, spacing: 10) {
            Image(systemName: icon)
                .font(.system(size: 13, weight: .semibold))
                .foregroundStyle(tint)
            VStack(alignment: .leading, spacing: 2) {
                Text(banner.title)
                    .font(.system(size: 12, weight: .medium))
                if let detail = banner.detail, !detail.isEmpty {
                    Text(detail)
                        .font(.system(size: 11))
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            Spacer(minLength: 8)
            if let actionTitle = banner.actionTitle, !actionTitle.isEmpty {
                Button(actionTitle) { onRecoverBackup() }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                    .disabled(readOnly)
            }
        }
        .padding(12)
        .background(tint.opacity(0.10), in: RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(tint.opacity(0.28), lineWidth: 0.5)
        )
    }
}

// MARK: - 展开详情

private struct MCPExpandedDetails: View {
    let service: MCPServiceRowData
    @Binding var revealedEnv: Set<String>

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            detailRow("命令") {
                Text(service.command)
                    .font(.system(size: 11, design: .monospaced))
                    .textSelection(.enabled)
                    .lineLimit(2)
                    .help(service.command)
            }

            if !service.args.isEmpty {
                detailRow("参数") {
                    VStack(alignment: .leading, spacing: 2) {
                        ForEach(Array(service.args.enumerated()), id: \.offset) { _, arg in
                            Text(arg)
                                .font(.system(size: 11, design: .monospaced))
                                .textSelection(.enabled)
                                .lineLimit(2)
                                .help(arg)
                        }
                    }
                }
            }

            if !service.env.isEmpty {
                detailRow("环境变量") {
                    VStack(alignment: .leading, spacing: 4) {
                        ForEach(service.env) { entry in
                            envRow(entry)
                        }
                    }
                }
            }

            detailRow("工具") {
                if service.tools.isEmpty {
                    Text("尚未缓存工具列表")
                        .font(.system(size: 11))
                        .foregroundStyle(.tertiary)
                } else {
                    LazyVGrid(
                        columns: [GridItem(.adaptive(minimum: 170), alignment: .leading)],
                        alignment: .leading,
                        spacing: 4
                    ) {
                        ForEach(service.tools) { tool in
                            let allowed = service.toolAllowlist?.contains(tool.name) ?? true
                            HStack(spacing: 5) {
                                Image(systemName: allowed ? "checkmark.circle.fill" : "minus.circle")
                                    .font(.system(size: 10))
                                    .foregroundStyle(allowed ? Color("appAccent") : Color.secondary)
                                Text(tool.name)
                                    .font(.system(size: 11, design: .monospaced))
                                    .foregroundStyle(allowed ? Color.primary : Color.secondary)
                                    .lineLimit(1)
                                    .truncationMode(.tail)
                                if !allowed {
                                    Text("未启用")
                                        .font(.system(size: 10))
                                        .foregroundStyle(.tertiary)
                                }
                            }
                            .help(tool.desc.isEmpty ? tool.name : "\(tool.name) — \(tool.desc)")
                        }
                    }
                }
            }

            detailRow("错误详情") {
                VStack(alignment: .leading, spacing: 5) {
                    if let lastError = service.lastError, !lastError.isEmpty {
                        Text(lastError)
                            .font(.system(size: 11, design: .monospaced))
                            .foregroundStyle(.red)
                            .textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    if service.stderrTail.isEmpty {
                        Text("无")
                            .font(.system(size: 11))
                            .foregroundStyle(.tertiary)
                    } else {
                        ScrollView {
                            VStack(alignment: .leading, spacing: 2) {
                                ForEach(Array(service.stderrTail.enumerated()), id: \.offset) { _, line in
                                    Text(line)
                                        .font(.system(size: 10.5, design: .monospaced))
                                        .textSelection(.enabled)
                                        .frame(maxWidth: .infinity, alignment: .leading)
                                }
                            }
                            .padding(6)
                        }
                        .frame(height: min(CGFloat(service.stderrTail.count) * 14 + 14, 96))
                        .background(.primary.opacity(0.04), in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                        .overlay(
                            RoundedRectangle(cornerRadius: 6, style: .continuous)
                                .strokeBorder(.primary.opacity(0.08), lineWidth: 0.5)
                        )
                    }
                }
            }
        }
        .padding(10)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(.primary.opacity(0.04), in: RoundedRectangle(cornerRadius: 8, style: .continuous))
    }

    private func detailRow<Content: View>(_ label: String, @ViewBuilder content: () -> Content) -> some View {
        HStack(alignment: .top, spacing: 8) {
            Text(label)
                .font(.system(size: 11))
                .foregroundStyle(.secondary)
                .frame(width: 52, alignment: .leading)
            content()
                .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func envRow(_ entry: MCPEnvEntry) -> some View {
        let envKey = "\(service.name)::\(entry.key)"
        let isRevealed = revealedEnv.contains(envKey)
        return HStack(spacing: 6) {
            Text(entry.key)
                .font(.system(size: 11, design: .monospaced))
                .foregroundStyle(.secondary)
            Text(isRevealed ? entry.value : String(repeating: "•", count: 8))
                .font(.system(size: 11, design: .monospaced))
                .textSelection(.enabled)
                .lineLimit(1)
                .truncationMode(.middle)
                .help(isRevealed ? entry.value : "已打码")
            Spacer(minLength: 0)
            Button {
                if isRevealed {
                    revealedEnv.remove(envKey)
                } else {
                    revealedEnv.insert(envKey)
                }
            } label: {
                Image(systemName: isRevealed ? "eye.slash" : "eye")
                    .font(.system(size: 11))
                    .foregroundStyle(.secondary)
            }
            .buttonStyle(.plain)
            .help(isRevealed ? "隐藏明文" : "显示明文")
            .accessibilityLabel(isRevealed ? "隐藏 \(entry.key)" : "显示 \(entry.key)")
        }
    }
}

// MARK: - 添加 / 编辑表单（sheet 内 sheet，520×480）

/// 表单保存时回传的草稿（由 MCPSettingsModel 校验并落盘）。
struct MCPFormDraft {
    let name: String
    let command: String
    let argsText: String
    let env: [MCPEnvEntry]
    let summary: String
    let trusted: Bool
    let allowedTools: Set<String>
    let allToolNames: Set<String>
}

struct MCPServerFormView: View {
    enum Mode: Equatable {
        case add
        case edit

        var title: String {
            self == .add ? "添加 MCP" : "编辑 MCP"
        }
    }

    struct Seed: Equatable {
        var name: String = ""
        var command: String = ""
        var argsText: String = ""
        var env: [MCPEnvEntry] = []
        var summary: String = ""
        var trusted: Bool = false
        var tools: [MCPToolItem] = []
        /// nil = 默认全选。
        var toolAllowlist: Set<String>? = nil
    }

    let mode: Mode
    private let tools: [MCPToolItem]
    var nameError: String?
    var commandError: String?
    var envError: String?
    var validationMessage: String?
    var busy: Bool
    var result: MCPProbeResult?
    var onCancel: () -> Void
    var onSave: (MCPFormDraft) -> Void
    var onImportJSON: (() -> Void)?

    @State private var name: String
    @State private var command: String
    @State private var argsText: String
    @State private var env: [MCPEnvEntry]
    @State private var summary: String
    @State private var trusted: Bool
    @State private var allowedTools: Set<String>
    @State private var showAdvanced: Bool
    @State private var revealedEnv: Set<UUID> = []

    init(
        mode: Mode,
        seed: Seed = Seed(),
        nameError: String? = nil,
        commandError: String? = nil,
        envError: String? = nil,
        validationMessage: String? = nil,
        busy: Bool = false,
        result: MCPProbeResult? = nil,
        advancedExpanded: Bool = false,
        onCancel: @escaping () -> Void = {},
        onSave: @escaping (MCPFormDraft) -> Void = { _ in },
        onImportJSON: (() -> Void)? = nil
    ) {
        self.mode = mode
        self.tools = seed.tools
        self.nameError = nameError
        self.commandError = commandError
        self.envError = envError
        self.validationMessage = validationMessage
        self.busy = busy
        self.result = result
        self.onCancel = onCancel
        self.onSave = onSave
        self.onImportJSON = onImportJSON
        _name = State(initialValue: seed.name)
        _command = State(initialValue: seed.command)
        _argsText = State(initialValue: seed.argsText)
        _env = State(initialValue: seed.env)
        _summary = State(initialValue: seed.summary)
        _trusted = State(initialValue: seed.trusted)
        _allowedTools = State(initialValue: seed.toolAllowlist ?? Set(seed.tools.map(\.name)))
        _showAdvanced = State(initialValue: advancedExpanded)
    }

    private var formDivider: some View {
        Divider().opacity(0.6).padding(.leading, 14)
    }

    private var fieldLabel: Font {
        .system(size: 11, weight: .medium)
    }

    var body: some View {
        VStack(spacing: 0) {
            ScrollView {
                VStack(alignment: .leading, spacing: 16) {
                    if mode == .add, onImportJSON != nil {
                        HStack {
                            Spacer()
                            Button {
                                onImportJSON?()
                            } label: {
                                Label("粘贴 JSON 配置", systemImage: "doc.on.clipboard")
                                    .font(.system(size: 12))
                            }
                            .buttonStyle(.borderless)
                        }
                    }

                    SettingsCard(
                        icon: "puzzlepiece.extension",
                        title: "服务",
                        hint: mode == .add ? "新建本机服务" : "编辑本机服务"
                    ) {
                        nameRow
                        formDivider
                        commandRow
                        formDivider
                        argsRow
                        formDivider
                        summaryRow
                    }

                    SettingsCard(icon: "key", title: "环境变量", hint: "明文 · 仅本机") {
                        envRows
                        if let envError {
                            Label(envError, systemImage: "exclamationmark.circle.fill")
                                .font(.system(size: 11))
                                .foregroundStyle(.red)
                                .fixedSize(horizontal: false, vertical: true)
                                .padding(.horizontal, 14)
                                .padding(.bottom, 8)
                        }
                    }

                    SettingsCard(icon: "checkmark.shield", title: "信任与工具", hint: nil) {
                        trustRow
                        formDivider
                        advancedRow
                    }

                    plaintextNotice
                }
                .padding(16)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            Divider()
            footer
        }
        .navigationTitle(mode.title)
        .tint(Color("appAccent"))
        .onChange(of: toolNamesKey) { _, _ in
            // 新增服务首次检测成功后才拿到工具列表：默认全选
            let all = Set(tools.map(\.name))
            if allowedTools.isEmpty, !all.isEmpty {
                allowedTools = all
            }
        }
    }

    private var toolNamesKey: String {
        tools.map(\.name).joined(separator: ",")
    }

    private var nameRow: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("名称").font(fieldLabel)
            if mode == .edit {
                HStack(spacing: 6) {
                    Text(name)
                        .font(.system(size: 12, design: .monospaced))
                    Spacer(minLength: 0)
                    Text("创建后不可修改")
                        .font(.system(size: 11))
                        .foregroundStyle(.tertiary)
                }
                .padding(.horizontal, 7)
                .padding(.vertical, 5)
                .background(.quaternary.opacity(0.25), in: RoundedRectangle(cornerRadius: 6, style: .continuous))
            } else {
                TextField("例如：filesystem", text: $name)
                    .textFieldStyle(.roundedBorder)
                    .font(.system(size: 12, design: .monospaced))
                if let nameError {
                    Label(nameError, systemImage: "exclamationmark.circle.fill")
                        .font(.system(size: 11))
                        .foregroundStyle(.red)
                        .fixedSize(horizontal: false, vertical: true)
                } else {
                    Text("字母、数字、- 和 _，最长 32 字符；创建后不可修改")
                        .font(.system(size: 11))
                        .foregroundStyle(.tertiary)
                }
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 8)
    }

    private var commandRow: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("命令").font(fieldLabel)
            TextField("可执行文件或命令，如 npx", text: $command)
                .textFieldStyle(.roundedBorder)
                .font(.system(size: 12, design: .monospaced))
            if let commandError {
                Label(commandError, systemImage: "exclamationmark.circle.fill")
                    .font(.system(size: 11))
                    .foregroundStyle(.red)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 8)
    }

    private var argsRow: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 6) {
                Text("参数").font(fieldLabel)
                Text("每行一个，忽略空行")
                    .font(.system(size: 11))
                    .foregroundStyle(.tertiary)
            }
            ZStack(alignment: .topLeading) {
                if argsText.isEmpty {
                    Text("例如：\n-y\n@modelcontextprotocol/server-filesystem")
                        .font(.system(size: 12, design: .monospaced))
                        .foregroundStyle(.tertiary)
                        .padding(.top, 7)
                        .padding(.leading, 7)
                        .allowsHitTesting(false)
                }
                TextEditor(text: $argsText)
                    .font(.system(size: 12, design: .monospaced))
                    .scrollContentBackground(.hidden)
                    .padding(3)
            }
            .frame(height: 68)
            .background(.quaternary.opacity(0.25), in: RoundedRectangle(cornerRadius: 6, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 6, style: .continuous)
                    .strokeBorder(.primary.opacity(0.14), lineWidth: 0.5)
            )
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 8)
    }

    private var summaryRow: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("说明").font(fieldLabel)
            HStack(spacing: 6) {
                TextField("例如：本地知识库", text: $summary)
                    .textFieldStyle(.roundedBorder)
                    .font(.system(size: 12))
                Text("\(summary.count)/40")
                    .font(.system(size: 11))
                    .monospacedDigit()
                    .foregroundStyle(summary.count > 40 ? Color.red : Color.secondary)
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 8)
    }

    @ViewBuilder
    private var envRows: some View {
        if env.isEmpty {
            Text("未设置环境变量")
                .font(.system(size: 12))
                .foregroundStyle(.tertiary)
                .padding(.horizontal, 14)
                .padding(.vertical, 10)
        } else {
            ForEach(Array(env.enumerated()), id: \.element.id) { index, entry in
                if index > 0 {
                    formDivider
                }
                HStack(spacing: 6) {
                    TextField("键", text: envBinding(entry.id, \.key))
                        .textFieldStyle(.roundedBorder)
                        .font(.system(size: 11, design: .monospaced))
                        .frame(width: 150)
                    Group {
                        if revealedEnv.contains(entry.id) {
                            TextField("值", text: envBinding(entry.id, \.value))
                        } else {
                            SecureField("值", text: envBinding(entry.id, \.value))
                        }
                    }
                    .textFieldStyle(.roundedBorder)
                    .font(.system(size: 11, design: .monospaced))
                    Button {
                        if revealedEnv.contains(entry.id) {
                            revealedEnv.remove(entry.id)
                        } else {
                            revealedEnv.insert(entry.id)
                        }
                    } label: {
                        Image(systemName: revealedEnv.contains(entry.id) ? "eye.slash" : "eye")
                            .font(.system(size: 11))
                            .foregroundStyle(.secondary)
                    }
                    .buttonStyle(.plain)
                    .help(revealedEnv.contains(entry.id) ? "隐藏明文" : "显示明文")
                    Button {
                        env.removeAll { $0.id == entry.id }
                    } label: {
                        Image(systemName: "minus.circle")
                            .font(.system(size: 11))
                            .foregroundStyle(.secondary)
                    }
                    .buttonStyle(.plain)
                    .help("删除变量")
                }
                .padding(.horizontal, 14)
                .padding(.vertical, 6)
            }
        }
        formDivider
        Button {
            env.append(MCPEnvEntry(key: "", value: ""))
        } label: {
            Label("添加变量", systemImage: "plus")
                .font(.system(size: 12))
        }
        .buttonStyle(.borderless)
        .padding(.horizontal, 14)
        .padding(.vertical, 7)
    }

    private func envBinding(_ id: UUID, _ keyPath: WritableKeyPath<MCPEnvEntry, String>) -> Binding<String> {
        Binding(
            get: { env.first(where: { $0.id == id })?[keyPath: keyPath] ?? "" },
            set: { newValue in
                guard let index = env.firstIndex(where: { $0.id == id }) else { return }
                env[index][keyPath: keyPath] = newValue
            }
        )
    }

    private var trustRow: some View {
        VStack(alignment: .leading, spacing: 4) {
            Toggle("信任此服务，调用时不再确认", isOn: $trusted)
                .toggleStyle(.switch)
                .font(.system(size: 13))
            Text("开启后 agent 调用该服务的工具将直接执行，不再弹确认条")
                .font(.system(size: 11))
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 8)
    }

    private var advancedRow: some View {
        DisclosureGroup(isExpanded: $showAdvanced) {
            VStack(alignment: .leading, spacing: 5) {
                if tools.isEmpty {
                    Text("保存检测后可选择")
                        .font(.system(size: 11))
                        .foregroundStyle(.tertiary)
                } else {
                    ForEach(tools) { tool in
                        Toggle(isOn: toolBinding(tool.name)) {
                            HStack(spacing: 6) {
                                Text(tool.name)
                                    .font(.system(size: 11, design: .monospaced))
                                if !tool.desc.isEmpty {
                                    Text(tool.desc)
                                        .font(.system(size: 11))
                                        .foregroundStyle(.secondary)
                                        .lineLimit(1)
                                }
                            }
                        }
                        .toggleStyle(.checkbox)
                    }
                    Text("默认全选；取消勾选的工具不会暴露给 agent")
                        .font(.system(size: 11))
                        .foregroundStyle(.tertiary)
                }
            }
            .padding(.top, 6)
            .frame(maxWidth: .infinity, alignment: .leading)
        } label: {
            HStack(spacing: 6) {
                Text("高级 · 工具白名单")
                    .font(.system(size: 13))
                Spacer(minLength: 8)
                if !tools.isEmpty {
                    Text("\(allowedTools.count)/\(tools.count)")
                        .font(.system(size: 11))
                        .monospacedDigit()
                        .foregroundStyle(.secondary)
                }
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 8)
    }

    private func toolBinding(_ name: String) -> Binding<Bool> {
        Binding(
            get: { allowedTools.contains(name) },
            set: { on in
                if on {
                    allowedTools.insert(name)
                } else {
                    allowedTools.remove(name)
                }
            }
        )
    }

    private var plaintextNotice: some View {
        HStack(alignment: .top, spacing: 6) {
            Image(systemName: "exclamationmark.triangle")
                .font(.system(size: 11))
                .foregroundStyle(.secondary)
            Text("命令、参数与环境变量都以明文保存在本机配置文件（权限 0600，不加密）并会在面板展示；长期密钥请勿写在参数里（环境变量同样明文，仅限本机，请知悉）")
                .font(.system(size: 11))
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(.horizontal, 4)
    }

    private var footer: some View {
        HStack(spacing: 10) {
            resultView
            Spacer(minLength: 8)
            Button("取消") { onCancel() }
                .keyboardShortcut(.cancelAction)
            Button {
                onSave(draft())
            } label: {
                HStack(spacing: 6) {
                    if busy {
                        ProgressView().controlSize(.small)
                    }
                    Text("保存并检测")
                }
            }
            .buttonStyle(.borderedProminent)
            .tint(Color("appAccent"))
            .disabled(busy)
            .keyboardShortcut(.defaultAction)
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 10)
    }

    private func draft() -> MCPFormDraft {
        MCPFormDraft(
            name: name,
            command: command,
            argsText: argsText,
            env: env,
            summary: summary,
            trusted: trusted,
            allowedTools: allowedTools,
            allToolNames: Set(tools.map(\.name))
        )
    }

    @ViewBuilder
    private var resultView: some View {
        if let validationMessage {
            Label(validationMessage, systemImage: "exclamationmark.circle.fill")
                .font(.system(size: 12))
                .foregroundStyle(.red)
                .lineLimit(2)
                .help(validationMessage)
        } else if let result {
            switch result {
            case .success(let count):
                Label("可用 · \(count) 个工具", systemImage: "checkmark.circle.fill")
                    .font(.system(size: 12))
                    .foregroundStyle(.green)
            case .failure(let reason):
                Label("不可用：\(reason)", systemImage: "xmark.octagon.fill")
                    .font(.system(size: 12))
                    .foregroundStyle(.red)
                    .lineLimit(1)
                    .truncationMode(.tail)
                    .help(reason)
            case .skipped(let note):
                Label(note, systemImage: "minus.circle")
                    .font(.system(size: 12))
                    .foregroundStyle(.secondary)
            }
        } else if busy {
            HStack(spacing: 6) {
                Text("正在保存并检测…")
                    .font(.system(size: 12))
                    .foregroundStyle(.secondary)
            }
        }
    }
}

// MARK: - 粘贴 JSON 导入

struct MCPImportCandidate: Identifiable, Equatable {
    enum Status: Equatable {
        case importable
        case exists
        case invalid(String)
    }

    let name: String
    let commandPreview: String
    let status: Status

    var id: String { name }
}

struct MCPImportView: View {
    var onCancel: () -> Void
    var onParse: (String) -> [MCPImportCandidate]
    var onImport: (Set<String>) -> Void

    @State private var jsonText: String
    @State private var candidates: [MCPImportCandidate]
    @State private var selected: Set<String>
    @State private var parsed: Bool

    init(
        initialText: String = "",
        initialCandidates: [MCPImportCandidate] = [],
        onCancel: @escaping () -> Void = {},
        onParse: @escaping (String) -> [MCPImportCandidate] = { _ in [] },
        onImport: @escaping (Set<String>) -> Void = { _ in }
    ) {
        self.onCancel = onCancel
        self.onParse = onParse
        self.onImport = onImport
        _jsonText = State(initialValue: initialText)
        _candidates = State(initialValue: initialCandidates)
        let importable = Set(initialCandidates.compactMap { candidate -> String? in
            if case .importable = candidate.status { return candidate.name }
            return nil
        })
        _selected = State(initialValue: importable)
        _parsed = State(initialValue: !initialCandidates.isEmpty)
    }

    var body: some View {
        VStack(spacing: 0) {
            ScrollView {
                VStack(alignment: .leading, spacing: 16) {
                    SettingsCard(icon: "doc.on.clipboard", title: "粘贴 JSON", hint: "支持 mcpServers 片段") {
                        VStack(alignment: .leading, spacing: 8) {
                            Text("粘贴 { \"mcpServers\": { ... } } 或其内部的服务器对象；已有同名服务会标为「已存在」。")
                                .font(.system(size: 11))
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                            ZStack(alignment: .topLeading) {
                                if jsonText.isEmpty {
                                    Text("{\n  \"mcpServers\": {}\n}")
                                        .font(.system(size: 11, design: .monospaced))
                                        .foregroundStyle(.tertiary)
                                        .padding(.top, 7)
                                        .padding(.leading, 7)
                                        .allowsHitTesting(false)
                                }
                                TextEditor(text: $jsonText)
                                    .font(.system(size: 11, design: .monospaced))
                                    .scrollContentBackground(.hidden)
                                    .padding(3)
                            }
                            .frame(height: 128)
                            .background(.quaternary.opacity(0.25), in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                            .overlay(
                                RoundedRectangle(cornerRadius: 6, style: .continuous)
                                    .strokeBorder(.primary.opacity(0.14), lineWidth: 0.5)
                            )
                            HStack {
                                Spacer()
                                Button("解析") { parse() }
                                    .buttonStyle(.bordered)
                            }
                        }
                        .padding(14)
                    }

                    if parsed {
                        previewCard
                    }
                }
                .padding(16)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            Divider()
            footer
        }
        .navigationTitle("粘贴 JSON 配置")
        .tint(Color("appAccent"))
    }

    private var importableCount: Int {
        candidates.filter {
            if case .importable = $0.status { return true }
            return false
        }.count
    }

    private var previewCard: some View {
        SettingsCard(icon: "list.bullet.rectangle", title: "预览", hint: "\(importableCount) 个可导入") {
            if candidates.isEmpty {
                Text("没有解析到服务")
                    .font(.system(size: 12))
                    .foregroundStyle(.tertiary)
                    .frame(maxWidth: .infinity, alignment: .center)
                    .padding(.vertical, 20)
            } else {
                ForEach(Array(candidates.enumerated()), id: \.element.id) { index, candidate in
                    if index > 0 {
                        Divider().opacity(0.6).padding(.leading, 14)
                    }
                    candidateRow(candidate)
                }
            }
        }
    }

    private func candidateRow(_ candidate: MCPImportCandidate) -> some View {
        HStack(alignment: .top, spacing: 8) {
            statusControl(candidate)
                .frame(width: 16, alignment: .center)
            VStack(alignment: .leading, spacing: 2) {
                HStack(spacing: 6) {
                    Text(candidate.name)
                        .font(.system(size: 12, weight: .medium, design: .monospaced))
                    statusTag(candidate.status)
                }
                Text(candidate.commandPreview)
                    .font(.system(size: 11, design: .monospaced))
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .truncationMode(.middle)
                    .help(candidate.commandPreview)
                if case .invalid(let reason) = candidate.status {
                    Text(reason)
                        .font(.system(size: 11))
                        .foregroundStyle(.red)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            Spacer(minLength: 0)
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 7)
    }

    @ViewBuilder
    private func statusControl(_ candidate: MCPImportCandidate) -> some View {
        switch candidate.status {
        case .importable:
            Toggle("", isOn: Binding(
                get: { selected.contains(candidate.name) },
                set: { on in
                    if on {
                        selected.insert(candidate.name)
                    } else {
                        selected.remove(candidate.name)
                    }
                }
            ))
            .labelsHidden()
            .toggleStyle(.checkbox)
            .controlSize(.small)
            .padding(.top, 1)
        case .exists:
            Image(systemName: "minus.circle")
                .font(.system(size: 12))
                .foregroundStyle(.tertiary)
                .help("已存在同名服务，不会重复导入")
        case .invalid:
            Image(systemName: "exclamationmark.triangle.fill")
                .font(.system(size: 12))
                .foregroundStyle(.orange)
                .help("格式错误")
        }
    }

    @ViewBuilder
    private func statusTag(_ status: MCPImportCandidate.Status) -> some View {
        switch status {
        case .importable:
            Text("可导入")
                .font(.system(size: 10.5, weight: .medium))
                .foregroundStyle(Color("appAccent"))
        case .exists:
            Text("已存在")
                .font(.system(size: 10.5))
                .foregroundStyle(.secondary)
        case .invalid:
            Text("格式错误")
                .font(.system(size: 10.5, weight: .medium))
                .foregroundStyle(.orange)
        }
    }

    private func parse() {
        let parsedCandidates = onParse(jsonText)
        candidates = parsedCandidates
        selected = Set(parsedCandidates.compactMap { candidate -> String? in
            if case .importable = candidate.status { return candidate.name }
            return nil
        })
        parsed = true
    }

    private var footer: some View {
        HStack(spacing: 10) {
            if !candidates.isEmpty {
                Text("已选 \(selected.count) 个")
                    .font(.system(size: 11))
                    .foregroundStyle(.secondary)
            }
            Spacer(minLength: 8)
            Button("取消") { onCancel() }
                .keyboardShortcut(.cancelAction)
            Button("导入 \(selected.count) 个") {
                onImport(selected)
            }
            .buttonStyle(.borderedProminent)
            .tint(Color("appAccent"))
            .disabled(selected.isEmpty)
            .keyboardShortcut(.defaultAction)
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 10)
    }
}
// MARK: - App 运行时共享 store

extension MCPConfigStore {
    /// ~/Library/Application Support/<ToolsDataRoot.name>/mcp/
    static let appStore = MCPConfigStore(rootDirectory: appStoreRootDirectory)

    static var appStoreRootDirectory: URL {
        let base = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
            ?? URL(fileURLWithPath: NSHomeDirectory()).appendingPathComponent("Library/Application Support", isDirectory: true)
        return base
            .appendingPathComponent(ToolsDataRoot.name, isDirectory: true)
            .appendingPathComponent("mcp", isDirectory: true)
    }
}

// MARK: - 面板 / 表单 / 导入 数据模型

enum MCPFormSaveOutcome {
    case nameError(String)
    case fieldError(String)
    case saved(result: MCPProbeResult, tools: [MCPToolItem])
    case failed(String)
}

@MainActor
final class MCPSettingsModel: ObservableObject {
    @Published private(set) var services: [MCPServiceRowData] = []
    @Published private(set) var banner: MCPBannerData?
    @Published private(set) var readOnly = false

    private let store: MCPConfigStore
    private let manager: MCPManager
    private var entries: [MCPServerEntry] = []
    private var snapshots: [MCPServiceSnapshot] = []
    private var status: MCPLoadStatus = .empty
    private var transientBanner: MCPBannerData?

    init(store: MCPConfigStore = .appStore, manager: MCPManager = .shared) {
        self.store = store
        self.manager = manager
    }

    func load() async {
        status = await store.loadStatus()
        entries = await store.currentEntries()
        await refresh()
    }

    func refresh() async {
        snapshots = await manager.snapshots()
        status = await store.loadStatus()
        entries = await store.currentEntries()
        readOnly = status.readOnly
        services = makeRows()
        banner = transientBanner ?? makeBanner()
    }

    private func makeRows() -> [MCPServiceRowData] {
        snapshots.map { snap in
            let envEntries = snap.env.keys.sorted().map { MCPEnvEntry(key: $0, value: snap.env[$0] ?? "") }
            let runtime: MCPRuntimeState
            if !snap.enabled {
                runtime = .idle
            } else {
                switch snap.state {
                case .ready: runtime = .ready
                case .idle: runtime = .idle
                case .starting: runtime = .starting
                case .error: runtime = .error
                case .disabled: runtime = .idle
                }
            }
            return MCPServiceRowData(
                name: snap.name,
                enabled: snap.enabled,
                trusted: snap.trusted,
                descriptionText: snap.description,
                command: snap.command,
                args: snap.args,
                env: envEntries,
                state: runtime,
                toolCount: snap.toolCount,
                tools: snap.tools.map { MCPToolItem(name: $0.name, desc: MCPMetaTools.itemDescription($0.description)) },
                toolAllowlist: snap.toolAllowlist,
                lastError: snap.lastError,
                stderrTail: snap.stderrTail
            )
        }
    }

    private func makeBanner() -> MCPBannerData? {
        if let loadError = status.loadError {
            let detail = loadError + (status.hasBackup ? "可用 .bak 恢复上一份可用配置。" : "没有可用的 .bak 备份。")
            return MCPBannerData(kind: .error, title: "配置读取失败", detail: detail,
                                 actionTitle: status.hasBackup ? "用 .bak 恢复" : nil)
        }
        if status.readOnly {
            return MCPBannerData(kind: .warning, title: "配置由更高版本写入（version \(status.version)）",
                                 detail: "当前版本仅可查看；请升级 App 后再编辑。", actionTitle: nil)
        }
        if !status.invalidEntries.isEmpty {
            let shown = status.invalidEntries.prefix(3).map { "\($0.name)：\($0.reason)" }.joined(separator: "；")
            let more = status.invalidEntries.count > 3 ? " 等 \(status.invalidEntries.count) 条" : ""
            return MCPBannerData(kind: .warning, title: "已跳过 \(status.invalidEntries.count) 条非法配置",
                                 detail: "\(shown)\(more)。已跳过，本次保存会移除这些条目。", actionTitle: nil)
        }
        return nil
    }

    func setEnabled(_ name: String, _ enabled: Bool) async {
        guard !readOnly else { return }
        do {
            let updated = try await store.setEnabled(name, enabled)
            _ = await manager.reload(entries: updated)
            transientBanner = nil
            await refresh()
        } catch {
            MCPLog.error("[MCPSettingsModel] 切换启用失败 \(name): \(error.localizedDescription)")
            transientBanner = MCPBannerData(kind: .error, title: "保存失败", detail: MCPConfigStore.describe(error), actionTitle: nil)
            await refresh()
        }
    }

    @discardableResult
    func redetect(_ name: String) async -> MCPProbeResult {
        let outcome = await manager.redetect(name)
        transientBanner = nil
        await refresh()
        switch outcome {
        case .success(let count): return .success(toolCount: count)
        case .failure(let reason): return .failure(reason)
        }
    }

    func remove(_ name: String) async {
        guard !readOnly else { return }
        do {
            let updated = try await store.remove(name)
            _ = await manager.reload(entries: updated)
            transientBanner = nil
            await refresh()
        } catch {
            MCPLog.error("[MCPSettingsModel] 移除失败 \(name): \(error.localizedDescription)")
            transientBanner = MCPBannerData(kind: .error, title: "移除失败", detail: MCPConfigStore.describe(error), actionTitle: nil)
            await refresh()
        }
    }

    func recoverBackup() async {
        do {
            let updated = try await store.recoverFromBackup()
            _ = await manager.reload(entries: updated)
            transientBanner = nil
            await refresh()
        } catch {
            MCPLog.error("[MCPSettingsModel] .bak 恢复失败: \(error.localizedDescription)")
            transientBanner = nil
            await refresh()
            transientBanner = MCPBannerData(kind: .error, title: "恢复失败", detail: MCPConfigStore.describe(error),
                                            actionTitle: status.hasBackup ? "用 .bak 恢复" : nil)
            banner = transientBanner
        }
    }

    // MARK: 表单

    func formSeed(for name: String) -> MCPServerFormView.Seed {
        guard let snap = snapshots.first(where: { $0.name == name }) else {
            let entry = entries.first(where: { $0.name == name })
            return MCPServerFormView.Seed(name: name, command: entry?.command ?? "")
        }
        return MCPServerFormView.Seed(
            name: snap.name,
            command: snap.command,
            argsText: snap.args.joined(separator: "\n"),
            env: snap.env.keys.sorted().map { MCPEnvEntry(key: $0, value: snap.env[$0] ?? "") },
            summary: snap.description,
            trusted: snap.trusted,
            tools: snap.tools.map { MCPToolItem(name: $0.name, desc: MCPMetaTools.itemDescription($0.description)) },
            toolAllowlist: snap.toolAllowlist
        )
    }

    func save(mode: MCPServerFormView.Mode, originalName: String?, draft: MCPFormDraft) async -> MCPFormSaveOutcome {
        if readOnly {
            return .failed(MCPConfigStoreError.readOnlyVersion(status.version).errorDescription ?? "只读")
        }
        let name = mode == .add
            ? draft.name.trimmingCharacters(in: .whitespacesAndNewlines)
            : (originalName ?? draft.name.trimmingCharacters(in: .whitespacesAndNewlines))
        let existing = Set(entries.map(\.name))
        if let err = MCPConfigValidation.validateName(name, existing: existing, allowSelf: mode == .edit, selfName: originalName) {
            return .nameError(err)
        }
        let command = draft.command.trimmingCharacters(in: .whitespacesAndNewlines)
        if let err = MCPConfigValidation.validateCommand(command) {
            return .fieldError(err)
        }
        var env: [String: String] = [:]
        for item in draft.env {
            let key = item.key.trimmingCharacters(in: .whitespacesAndNewlines)
            if key.isEmpty {
                if item.value.isEmpty { continue }
                return .fieldError("环境变量：键不能为空")
            }
            if env[key] != nil {
                return .fieldError("环境变量键重复：\(key)")
            }
            env[key] = item.value
        }
        let args = draft.argsText
            .split(whereSeparator: { $0 == "\n" || $0 == "\r" })
            .map { String($0).trimmingCharacters(in: .whitespaces) }
            .filter { !$0.isEmpty }
        let description = MCPConfigValidation.normalizeDescription(draft.summary)

        let allTools = draft.allToolNames
        let allowlist: Set<String>?
        if allTools.isEmpty {
            allowlist = nil
        } else if draft.allowedTools.isEmpty {
            return .fieldError("工具白名单至少保留一个工具（全部允许请全选）")
        } else if draft.allowedTools == allTools {
            allowlist = nil
        } else {
            allowlist = draft.allowedTools
        }

        let oldEnabled = entries.first(where: { $0.name == name })?.enabled ?? true
        let entry = MCPServerEntry(
            name: name,
            command: command,
            args: args,
            env: env,
            description: description,
            enabled: oldEnabled,
            trusted: draft.trusted,
            toolAllowlist: allowlist
        )
        do {
            let updated: [MCPServerEntry]
            if mode == .edit, let originalName {
                updated = try await store.upsert(entry, originalName: originalName)
            } else {
                updated = try await store.upsert(entry)
            }
            let outcomes = await manager.reload(entries: updated)
            let outcome = outcomes[name]
            transientBanner = nil
            await refresh()
            let result: MCPProbeResult
            switch outcome {
            case .success(let count)?:
                result = .success(toolCount: count)
            case .failure(let reason)?:
                result = .failure(reason)
            case nil:
                let snap = snapshots.first(where: { $0.name == name })
                if let lastError = snap?.lastError, snap?.state == .error {
                    result = .failure(lastError)
                } else if snap?.enabled == false {
                    result = .skipped("已停用，保存未检测")
                } else {
                    result = .success(toolCount: snap?.toolCount ?? 0)
                }
            }
            let tools = (snapshots.first(where: { $0.name == name })?.tools ?? []).map {
                MCPToolItem(name: $0.name, desc: MCPMetaTools.itemDescription($0.description))
            }
            return .saved(result: result, tools: tools)
        } catch {
            MCPLog.error("[MCPSettingsModel] 保存失败 \(name): \(error.localizedDescription)")
            await refresh()
            return .failed(MCPConfigStore.describe(error))
        }
    }

    // MARK: 导入

    func parseImport(_ text: String) -> (candidates: [MCPImportCandidate], drafts: [MCPImportDraft]) {
        let drafts = MCPConfigStore.parseImport(text, existingNames: Set(entries.map(\.name)))
        let candidates = drafts.map { draft -> MCPImportCandidate in
            let status: MCPImportCandidate.Status
            if let error = draft.error {
                status = .invalid(error)
            } else if draft.alreadyExists {
                status = .exists
            } else {
                status = .importable
            }
            return MCPImportCandidate(name: draft.name, commandPreview: draft.commandPreview, status: status)
        }
        return (candidates, drafts)
    }

    @discardableResult
    func importEntries(_ drafts: [MCPImportDraft]) async -> Int {
        guard !readOnly else { return 0 }
        let entriesToAdd = drafts.compactMap { $0.alreadyExists ? nil : $0.entry }
        guard !entriesToAdd.isEmpty else { return 0 }
        do {
            let added = try await store.importEntries(entriesToAdd)
            guard !added.isEmpty else { return 0 }
            let updated = await store.currentEntries()
            _ = await manager.reload(entries: updated)
            transientBanner = nil
            await refresh()
            return added.count
        } catch {
            MCPLog.error("[MCPSettingsModel] 导入失败: \(error.localizedDescription)")
            transientBanner = MCPBannerData(kind: .error, title: "导入失败", detail: MCPConfigStore.describe(error), actionTitle: nil)
            await refresh()
            return 0
        }
    }
}

// MARK: - 面板容器（列表 + 表单/导入 子 sheet）

struct MCPSettingsSheet: View {
    @StateObject private var model = MCPSettingsModel()
    @State private var formRoute: FormRoute?
    @State private var importPresented = false

    private enum FormRoute: Identifiable {
        case add(UUID)
        case edit(String)

        var id: String {
            switch self {
            case .add(let id): return "add-\(id.uuidString)"
            case .edit(let name): return "edit-\(name)"
            }
        }
    }

    var body: some View {
        MCPSettingsView(
            services: model.services,
            banner: model.banner,
            readOnly: model.readOnly,
            onSetEnabled: { name, on in Task { await model.setEnabled(name, on) } },
            onRedetect: { name in Task { _ = await model.redetect(name) } },
            onEdit: { name in formRoute = .edit(name) },
            onRemove: { name in Task { await model.remove(name) } },
            onAdd: { formRoute = .add(UUID()) },
            onImportJSON: { importPresented = true },
            onRecoverBackup: { Task { await model.recoverBackup() } }
        )
        .task {
            await model.load()
            while !Task.isCancelled {
                do {
                    try await Task.sleep(nanoseconds: 2_000_000_000)
                } catch {
                    break
                }
                if Task.isCancelled { break }
                await model.refresh()
            }
        }
        .sheet(item: $formRoute) { route in
            switch route {
            case .add:
                MCPServerFormSheet(model: model, mode: .add, originalName: nil,
                                   initialSeed: MCPServerFormView.Seed())
            case .edit(let name):
                MCPServerFormSheet(model: model, mode: .edit, originalName: name,
                                   initialSeed: model.formSeed(for: name))
            }
        }
        .sheet(isPresented: $importPresented) {
            MCPImportSheet(model: model)
        }
    }
}

struct MCPServerFormSheet: View {
    let model: MCPSettingsModel
    @Environment(\.dismiss) private var dismiss
    @State private var mode: MCPServerFormView.Mode
    @State private var originalName: String?
    @State private var seed: MCPServerFormView.Seed
    @State private var busy = false
    @State private var result: MCPProbeResult?
    @State private var nameError: String?
    @State private var commandError: String?
    @State private var envError: String?
    @State private var validationMessage: String?

    init(model: MCPSettingsModel, mode: MCPServerFormView.Mode, originalName: String?,
         initialSeed: MCPServerFormView.Seed) {
        self.model = model
        self.originalName = originalName
        _mode = State(initialValue: mode)
        _seed = State(initialValue: initialSeed)
    }

    var body: some View {
        MCPServerFormView(
            mode: mode,
            seed: seed,
            nameError: nameError,
            commandError: commandError,
            envError: envError,
            validationMessage: validationMessage,
            busy: busy,
            result: result,
            onCancel: { dismiss() },
            onSave: { draft in save(draft) },
            onImportJSON: nil
        )
        .frame(width: 520, height: 480)
    }

    private func save(_ draft: MCPFormDraft) {
        guard !busy else { return }
        busy = true
        nameError = nil
        commandError = nil
        envError = nil
        validationMessage = nil
        result = nil
        let saveMode = mode
        let saveOriginal = originalName
        Task {
            let outcome = await model.save(mode: saveMode, originalName: saveOriginal, draft: draft)
            switch outcome {
            case .nameError(let msg):
                nameError = msg
            case .fieldError(let msg):
                if msg.hasPrefix("环境变量") {
                    envError = msg
                } else if msg.contains("命令") {
                    commandError = msg
                } else {
                    validationMessage = msg
                }
            case .saved(let probeResult, let tools):
                result = probeResult
                seed.tools = tools
                if saveMode == .add {
                    mode = .edit
                    originalName = draft.name.trimmingCharacters(in: .whitespacesAndNewlines)
                }
            case .failed(let msg):
                validationMessage = msg
            }
            busy = false
        }
    }
}

struct MCPImportSheet: View {
    let model: MCPSettingsModel
    @Environment(\.dismiss) private var dismiss
    @State private var drafts: [MCPImportDraft] = []

    var body: some View {
        MCPImportView(
            initialText: "",
            initialCandidates: [],
            onCancel: { dismiss() },
            onParse: { text in
                let parsed = model.parseImport(text)
                drafts = parsed.drafts
                return parsed.candidates
            },
            onImport: { selected in
                let chosen = drafts.filter { selected.contains($0.name) }
                dismiss()
                Task { _ = await model.importEntries(chosen) }
            }
        )
        .frame(width: 520, height: 560)
    }
}
#endif
