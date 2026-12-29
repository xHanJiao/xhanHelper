import SwiftUI
import WebKit
import UniformTypeIdentifiers
#if os(macOS)
import AppKit
#endif

/// 右侧栏列表/工具面板类型（tab 化后每个 panel 是一个单例 tab）
enum BrowsePanel: String, Identifiable, CaseIterable {
    case bills = "账单"
    #if os(macOS)
    /// 本地 EPUB 书架（解包走系统 `unzip`，仅 macOS）
    case books = "书架"
    #endif
    case reminders = "备忘"
    case memories = "记忆"
    case artifacts = "灵阅"
    case documents = "文档"
    case images = "图片"
    case events = "事件"
    case people = "人物"
    case dashboard = "监控看版"
    case agents = "智能体"

    var id: String { rawValue }

    var icon: String {
        switch self {
        case .bills:     return "yensign.circle"
        #if os(macOS)
        case .books:     return "books.vertical"
        #endif
        case .reminders: return "checklist"
        case .memories:  return "brain.head.profile"
        case .artifacts: return "doc.richtext"
        case .documents: return "doc.text"
        case .images:    return "photo.on.rectangle.angled"
        case .events:    return "square.stack.3d.up"
        case .people:    return "person.2"
        case .dashboard: return "chart.bar.xaxis"
        case .agents:    return "cpu"
        }
    }

    var help: String {
        switch self {
        case .bills:     return "查看账单记录与统计"
        #if os(macOS)
        case .books:     return "本地 EPUB 书架：导入与阅读"
        #endif
        case .reminders: return "待办提醒（只读，按到期时间排序）"
        case .memories:  return "长期记忆与语义搜索"
        case .artifacts: return "浏览对话中生成的页面、报告与对比图"
        case .documents: return "Markdown 文档与版本"
        case .images:    return "图片库：预览、上传与清理（含生成图）"
        case .events:    return "记忆聚合出的事件"
        case .people:    return "人物卡与关系记忆"
        case .dashboard: return "前端监控看板（成本统计等）"
        case .agents:    return "自定义智能体管理"
        }
    }

    /// 首页展示的入口（浏览器单列在最前，不在此列）。
    /// 记忆 / 智能体 / 监控看板 / 事件从首页移出，改从右栏首页右下角「更多」菜单进入；
    /// 图片占第 6 位（2026-12-05，用户拍板）。见 docs/design/right-sidebar-home/design.md §7。
    static let homePanels: [BrowsePanel] = {
        #if os(macOS)
        return [.bills, .books, .artifacts, .documents, .images]
        #else
        return [.bills, .reminders, .artifacts, .documents, .images]
        #endif
    }()
}

/// 右栏首页入口（浏览器在首）与顶栏 ⌘1–N 导航组**共用这一份顺序**：
/// 改这里，首页卡与顶栏按钮一起变，不再有第二份清单可漂。
/// 打开动作留给消费方（首页卡是"新开标签页"，顶栏是"进入浏览器"，语义本就不同）。
enum SidebarQuickEntry: Identifiable {
    case browser
    case panel(BrowsePanel)

    static let all: [SidebarQuickEntry] = [.browser] + BrowsePanel.homePanels.map(SidebarQuickEntry.panel)

    var id: String {
        switch self {
        case .browser: return "browser"
        case .panel(let panel): return panel.id
        }
    }

    var icon: String {
        switch self {
        case .browser: return "globe"
        case .panel(let panel): return panel.icon
        }
    }

    var title: String {
        switch self {
        case .browser: return "浏览器"
        case .panel(let panel): return panel.rawValue
        }
    }

    var help: String {
        switch self {
        case .browser: return "进入浏览器"
        case .panel(let panel): return panel.help
        }
    }
}

/// 回收站批量操作（页头按钮 → 二次确认）
private enum TrashBulkAction {
    case restoreAll
    case purgeAll
}

/// 通用多选工具条：取消（Esc）/ 分隔线 / 「已选 N <unit>」/ 右侧自定义动作。
private struct SelectionToolbar<Trailing: View>: View {
    let count: Int
    let unit: String
    let emptyText: String
    let cancelHelp: String
    let onCancel: () -> Void
    @ViewBuilder let trailing: () -> Trailing

    var body: some View {
        HStack(spacing: 8) {
            Button(action: onCancel) {
                HStack(spacing: 3) {
                    Image(systemName: "xmark")
                        .font(.system(size: 11, weight: .semibold))
                    Text("取消")
                        .font(.system(size: 12))
                }
                .foregroundColor(.secondary)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .keyboardShortcut(.escape, modifiers: [])
            .help(cancelHelp)
            .accessibilityIdentifier("selection.cancel")

            Divider()
                .frame(height: 14)

            Text(count == 0 ? emptyText : "已选 \(count) \(unit)")
                .font(.system(size: 13, weight: .semibold))

            Spacer()

            trailing()
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
    }
}

/// 一个列表/工具 tab 的内容（原 `BrowsePanelView` 的页面部分）。
/// 页头的返回/标题已随 tab 条一起消失；刷新/多选/导入/导出在顶栏 `tab-actions` 组，
/// 这里只留「模式 + 搜索 + 层级」这类视图内状态（见 docs/design/right-sidebar-unified-tabs §3）。
struct PanelTabView: View {
    let panel: BrowsePanel
    @ObservedObject var billVM: BillViewModel
    @ObservedObject var memoryVM: MemoryViewModel
    @ObservedObject var artifactVM: ArtifactViewModel
    @ObservedObject var documentVM: DocumentViewModel
    @ObservedObject var eventVM: EventViewModel
    @ObservedObject var personVM: PersonViewModel
    @ObservedObject var agentVM: AgentViewModel
    @ObservedObject var imageVM: ImageViewModel
    @ObservedObject var homeVM: SidebarHomeViewModel
    /// tab 内容只建一次，所以 token/baseURL 必须实时从 manager 取（本地后端重启会换 token）
    @ObservedObject var deviceManager: DeviceManager
    /// 卡片点开详情：交给 manager 开独立 tab
    let onOpenDocument: (Document) -> Void
    #if os(macOS)
    let onOpenBook: (BookMeta) -> Void
    #endif

    #if os(macOS)
    @ObservedObject private var bookVM = BookViewModel.shared
    #endif

    @StateObject private var dashboardWebModel = XHWebViewModel()
    @State private var dashboardBust = Int(Date().timeIntervalSince1970)

    /// 文档/灵阅/账单页头搜索图标展开态 + 草稿（同一时刻至多开一个）
    @State private var docSearchOpen = false
    @State private var billSearchOpen = false
    @State private var docSearchDraft = ""
    @State private var billSearchDraft = ""
    @State private var artifactSearchOpen = false
    @State private var artifactSearchDraft = ""

    @State private var isConfirmingBatchDelete = false
    @State private var isConfirmingImageBatchDelete = false
    @State private var isImportingImages = false
    @State private var isConfirmingArtifactBatchDelete = false
    @State private var trashBulkAction: TrashBulkAction?
    @StateObject private var importVM = ImportViewModel()
    @State private var isImportDropTargeted = false
    @State private var lastImportKinds: Set<ImportKind> = []
    /// 本轮聊天结束后本面板可能有新数据（统一 pill；图片在顶部时直接合并，不置它）
    @State private var staleAfterChat = false
    /// 轮末撞上多选/上传/删除：等操作结束再补一次图片增量
    @State private var pendingImageRefresh = false

    /// 影响顶栏 `tab-actions` 状态的信号（列表长度 + 书架导入中）。
    /// 用数组而不是求和：两个列表此消彼长时和值不变，`onChange` 会漏掉。
    private var tabActionTick: [Int] {
        var tick = [documentVM.documents.count, artifactVM.items.count, imageVM.items.count,
                    imageVM.isUploading ? 1 : 0]
        #if os(macOS)
        tick.append(bookVM.isImporting ? 1 : 0)
        #endif
        return tick
    }

    private var baseURL: String { deviceManager.baseURL }

    private var token: String { deviceManager.token ?? "" }

    private var dashboardURL: URL? {
        URL(string: DeviceManager.webBaseURL + "/admin?t=\(dashboardBust)")
    }

    private var dashboardConfig: WKWebViewConfiguration {
        let externalLink = XHWebViewBridge.ScriptMessageHandler { body in
            guard let urlString = (body as? [String: Any])?["url"] as? String,
                  urlString.count <= 4096,
                  let url = URL(string: urlString),
                  let scheme = url.scheme?.lowercased(),
                  scheme == "http" || scheme == "https" else { return }
            #if os(macOS)
            NSWorkspace.shared.open(url)
            #endif
        }
        return XHWebViewBridge.makeConfiguration(
            bridgeObjectName: "XH_BRIDGE",
            dictionary: [
                "baseURL": baseURL,
                "platform": "macOS",
            ],
            messageHandlers: [("externalLink", externalLink)]
        )
    }

    /// 管理页认证走 HttpOnly Cookie（加载前种入），不再把 token 注入页面 JS。
    private var dashboardCookies: [HTTPCookie] {
        XHWebViewAuth.makeAuthCookies(token: token, webBaseURL: DeviceManager.webBaseURL)
    }

    private var dashboardAllowedOrigins: [XHWebViewOrigin] {
        XHWebViewOrigin.frontendOrigins(webBaseURL: DeviceManager.webBaseURL)
    }

    /// 面板挂载闸门：切到本面板后稳定 210ms 才真正建内容，切走就取消。
    /// 210 = 200 + 一帧余量：连点间隔 ≈200ms 时闸门必须严格更长，否则两边同时到点会偶发漏拦。
    /// 快速连点面板时中间面板根本不挂载 → 内容里的 `.task` 不跑、一个请求都不发
    /// （见 docs/design/right-sidebar-unified-tabs/design.md 的 2026-11-18 条目）。
    /// 数据还新鲜（30s 内拉过）的面板直接放行：没有请求要拦，不该白等。
    @State private var isSettled = false

    /// 本面板的列表数据是否还在 30s 缓存期内（只有灵阅/文档/账单有缓存）。
    private var hasFreshData: Bool {
        switch panel {
        case .bills: return billVM.isFresh
        case .artifacts: return artifactVM.isFresh
        case .documents: return documentVM.isFresh
        case .reminders, .memories, .images, .events, .people, .dashboard, .agents: return false
        #if os(macOS)
        case .books: return false
        #endif
        }
    }

    /// 轮末新数据策略：穷举、不留 default（新增 BrowsePanel 时编译器强制表态）。
    private enum ChatFreshnessPolicy {
        /// 图片：顶部/空列表直接增量合并，否则 pill
        case mergeNewest
        /// 有聊天写路径：只出「有更新 · 刷新」pill
        case stalePill
        /// 已有专用信号（提醒走 reminders_changed SSE）
        case managedElsewhere
        /// 聊天不会写（本地书架 / 监控看板）
        case ignore
    }

    private var chatFreshnessPolicy: ChatFreshnessPolicy {
        switch panel {
        case .images: return .mergeNewest
        case .bills, .memories, .artifacts, .documents, .events, .people, .agents: return .stalePill
        case .reminders: return .managedElsewhere
        case .dashboard: return .ignore
        #if os(macOS)
        case .books: return .ignore
        #endif
        }
    }

    /// 多选/编辑/上传/删除中：先不弹 pill，等操作结束（stale 状态留着）。
    private var isBusyForFreshness: Bool {
        switch panel {
        case .images:
            return imageVM.isSelecting || imageVM.isUploading || imageVM.isDeleting
        case .documents:
            return documentVM.isSelectingDocuments
        case .artifacts:
            return artifactVM.isSelecting || artifactVM.isDeleting
        case .memories:
            return memoryVM.isEditMode
        case .agents:
            return agentVM.showCreateSheet || agentVM.editingAgent != nil
        case .bills, .events, .people, .reminders, .dashboard:
            return false
        #if os(macOS)
        case .books:
            return false
        #endif
        }
    }

    var body: some View {
        Group {
            if isSettled {
                panelBody
            } else {
                ProgressView()
                    .controlSize(.small)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .task {
            if hasFreshData {
                isSettled = true
                return
            }
            do {
                try await Task.sleep(for: .milliseconds(210))
            } catch is CancellationError {
                return // 被切走是正常路径：本次挂载作废
            } catch {
                LogBuffer.shared.error("面板挂载闸门等待被中断：\(error)")
                return
            }
            isSettled = true
        }
        // 挂在闸门外面：闸门窗口里点顶栏刷新/多选也不能把事件丢掉（刷新必须回源）
        .onReceive(NotificationCenter.default.publisher(for: .sidebarPanelAction)) { note in
            guard let event = note.object as? SidebarPanelActionEvent, event.panel == panel else { return }
            handle(event.action)
        }
        // 轮末统一新鲜度信号：本视图只挂当前可见面板，隐藏面板重进时靠 `.task` 拉
        .onReceive(NotificationCenter.default.publisher(for: .chatTurnEnded)) { _ in
            handleChatTurnEnded()
        }
        // 轮末正好在多选/上传/删除中：操作结束后补一次图片增量
        .onChange(of: isBusyForFreshness) { _, busy in
            guard !busy, pendingImageRefresh else { return }
            pendingImageRefresh = false
            Task { await imageVM.refreshNewest() }
        }
        // 图片上传：挂在 210ms 挂载闸门外，切面板瞬间点顶栏上传也不会丢。
        .fileImporter(
            isPresented: $isImportingImages,
            allowedContentTypes: [.image],
            allowsMultipleSelection: true
        ) { result in
            switch result {
            case .success(let urls):
                Task { await imageVM.upload(urls: urls) }
            case .failure(let error):
                LogBuffer.shared.error("PanelTabView.fileImporter: \(error)")
            }
        }
        .sheet(isPresented: $importVM.showResult) {
            ImportResultView(viewModel: importVM, onRetry: {
                Task {
                    _ = await importVM.retry(baseURL: baseURL, token: token)
                    await refreshAfterImport(lastImportKinds)
                }
            }, onClose: {
                importVM.showResult = false
            })
        }
        #if os(macOS)
        .onDrop(of: [UTType.fileURL.identifier], isTargeted: $isImportDropTargeted) { providers in
            handleImportDrop(providers)
        }
        #endif
    }

    /// 当前面板的模式行是否有内容。图片/备忘/事件/智能体/监控看板/书架没有模式行控件，
    /// 空行 + 分隔线会和 tab 条下的分隔线叠成两道横线（2026-12-06）。
    private var showsModeRow: Bool {
        #if os(macOS)
        if isArtifactSelectionActive || isDocSelectionActive || isImageSelectionActive { return true }
        #endif
        switch panel {
        case .bills, .documents:
            return true
        #if os(macOS)
        case .artifacts, .memories:
            return true
        #endif
        default:
            return false
        }
    }

    private var panelBody: some View {
        VStack(spacing: 0) {
            if showsModeRow {
                if isArtifactSelectionActive {
                    artifactSelectionHeader
                } else {
                    #if os(macOS)
                    if isDocSelectionActive {
                        docSelectionHeader
                    } else if isImageSelectionActive {
                        imageSelectionHeader
                    } else {
                        contentRow
                    }
                    #else
                    contentRow
                    #endif
                }
                Divider()
            }
            transientSearchPanel
            if importVM.isRunning {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text(importVM.progressText)
                        .font(.system(size: 12))
                        .foregroundColor(.secondary)
                    Spacer()
                }
                .padding(.horizontal, 12)
                .padding(.vertical, 6)
                Divider()
            }
            panelContentWithFreshness
        }
        .onChange(of: artifactVM.mode) { _, _ in
            artifactSearchOpen = false
            artifactSearchDraft = ""
            artifactVM.cloudQuery = ""
            artifactVM.clearSelection()
            artifactVM.exitSelection()
        }
        .onChange(of: documentVM.mode) { old, new in
            docSearchOpen = false
            docSearchDraft = ""
            documentVM.cloudQuery = ""
            documentVM.clearSelection()
            documentVM.exitDocumentSelection()
            if new == .trash {
                Task { await documentVM.loadTrash() }
            } else if old == .trash {
                Task { await documentVM.load() }
            }
        }
        .onChange(of: documentVM.audienceView) { _, _ in
            Task { await documentVM.load() }
        }
        .onChange(of: memoryVM.showCloudMode) { _, show in
            if show {
                Task { await memoryVM.loadTopics() }
            }
        }
        // 顶栏 `tab-actions` 的 enabled/图标是闭包，注册表不观察 VM → 列表长度/导入态变了主动刷一次。
        // 汇成一个 tick：逐个加 onChange 会把 body 的表达式撑到类型检查超时。
        .onChange(of: tabActionTick) { _, _ in TopBarRegistry.shared.refresh() }
        // 关掉 tab 时把跨 tab 的选中状态收干净（原来挂在 browsePanelSelection 变化上）
        .onDisappear {
            docSearchOpen = false
            billSearchOpen = false
            artifactSearchOpen = false
            documentVM.exitDocumentSelection()
            imageVM.exitSelection()
            artifactVM.exitSelection()
        }
        #if os(macOS)
        .confirmationDialog(
            "删除文档",
            isPresented: $isConfirmingBatchDelete,
            titleVisibility: .visible
        ) {
            Button("删除", role: .destructive) {
                Task { await documentVM.deleteSelected() }
            }
            Button("取消", role: .cancel) { }
        } message: {
            Text("确定删除所选 \(documentVM.selectedDocumentIDs.count) 篇？可在回收站找回，7 天后自动清理。")
        }
        #endif
    }

    // MARK: - 模式行（返回/标题已删）

    @ViewBuilder
    private var contentRow: some View {
        HStack(spacing: 8) {
            #if os(macOS)
            if panel == .artifacts {
                Picker("", selection: $artifactVM.mode) {
                    Text("列表").tag(ArtifactBrowseMode.list)
                    Text("词云").tag(ArtifactBrowseMode.cloud)
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .controlSize(.small)
                .frame(width: 120)

                if artifactVM.mode == .cloud {
                    Stepper(value: $artifactVM.minTagCount, in: 1...maxArtifactTagCount) {
                        Text("≥ \(artifactVM.minTagCount) 页")
                            .font(.system(size: 11))
                            .foregroundColor(.secondary)
                    }
                    .controlSize(.small)
                    .fixedSize()
                }
            }
            #endif

            if panel == .documents {
                Picker("", selection: $documentVM.mode) {
                    Text("列表").tag(DocumentBrowseMode.list)
                    Text("词云").tag(DocumentBrowseMode.cloud)
                    Text("回收站").tag(DocumentBrowseMode.trash)
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .controlSize(.small)
                .frame(width: 180)

                if documentVM.mode != .trash {
                    Button {
                        documentVM.audienceView = documentVM.audienceView.next
                    } label: {
                        Text(documentVM.audienceLabel)
                            .font(.system(size: 12, weight: .medium))
                            .frame(minWidth: 64)
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                    .help("点击切换读者层级：成品 / 底稿 / 全部")
                    .accessibilityIdentifier("document.audience")
                }

                if documentVM.mode == .cloud {
                    Stepper(value: $documentVM.minTagCount, in: 1...maxTagCount) {
                        Text("≥ \(documentVM.minTagCount) 篇")
                            .font(.system(size: 11))
                            .foregroundColor(.secondary)
                    }
                    .controlSize(.small)
                    .fixedSize()
                }

                if documentVM.mode == .trash {
                    Button {
                        trashBulkAction = .restoreAll
                    } label: {
                        Image(systemName: "arrow.uturn.backward.circle")
                            .font(.system(size: 12))
                            .foregroundColor(.secondary)
                    }
                    .buttonStyle(.plain)
                    .help("全部恢复")
                    .disabled(documentVM.trashDocuments.isEmpty)

                    Button {
                        trashBulkAction = .purgeAll
                    } label: {
                        Image(systemName: "trash.slash")
                            .font(.system(size: 12))
                            .foregroundColor(.red)
                    }
                    .buttonStyle(.plain)
                    .help("全部删除（不可恢复）")
                    .disabled(documentVM.trashDocuments.isEmpty)
                }
            }

            #if os(macOS)
            if panel == .memories {
                Picker("", selection: $memoryVM.showCloudMode) {
                    Text("列表").tag(false)
                    Text("词云").tag(true)
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .controlSize(.small)
                .frame(width: 120)

                if memoryVM.showCloudMode {
                    Stepper(value: $memoryVM.minTopicCount, in: 1...maxMemoryTopicCount) {
                        Text("≥ \(memoryVM.minTopicCount) 条")
                            .font(.system(size: 11))
                            .foregroundColor(.secondary)
                    }
                    .controlSize(.small)
                    .fixedSize()
                } else {
                    Button {
                        memoryVM.showSourceBadge.toggle()
                    } label: {
                        Image(systemName: memoryVM.showSourceBadge ? "tag" : "tag.slash")
                            .font(.system(size: 12))
                            .foregroundColor(.secondary)
                    }
                    .buttonStyle(.plain)
                    .help(memoryVM.showSourceBadge ? "隐藏来源标签" : "显示来源标签")
                }
            }
            #endif

            Spacer(minLength: 0)

            if panel == .documents && documentVM.mode != .trash {
                headerSearchToggle(
                    active: docSearchActive,
                    help: documentVM.mode == .cloud ? "搜索并高亮标签" : "搜索文档",
                    identifier: "panel.search.toggle"
                ) { toggleDocSearch() }
            } else if panel == .bills {
                headerSearchToggle(
                    active: billSearchOpen || !billVM.keyword.isEmpty,
                    help: "搜索账单",
                    identifier: "panel.search.toggle"
                ) { toggleBillSearch() }
            }
            #if os(macOS)
            if panel == .artifacts {
                headerSearchToggle(
                    active: artifactSearchActive,
                    help: artifactVM.mode == .cloud ? "搜索并高亮标签" : "搜索页面",
                    identifier: "panel.search.toggle"
                ) { toggleArtifactSearch() }
            }
            #endif
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
        #if os(macOS)
        .confirmationDialog(
            trashBulkAction == .purgeAll ? "清空回收站" : "全部恢复",
            isPresented: Binding(
                get: { trashBulkAction != nil },
                set: { if !$0 { trashBulkAction = nil } }
            ),
            titleVisibility: .visible
        ) {
            if trashBulkAction == .purgeAll {
                Button("全部删除", role: .destructive) {
                    Task { await documentVM.purgeAll() }
                }
            } else {
                Button("全部恢复") {
                    Task { await documentVM.restoreAll() }
                }
            }
            Button("取消", role: .cancel) { }
        } message: {
            Text(trashBulkAction == .purgeAll
                 ? "将永久删除回收站中的全部文档，无法恢复。"
                 : "将把回收站中的全部文档恢复到文档列表。")
        }
        #endif
    }

    // MARK: - 搜索

    private func toggleDocSearch() {
        guard !docSearchOpen else { docSearchOpen = false; return }
        billSearchOpen = false
        docSearchDraft = documentVM.mode == .cloud ? documentVM.cloudQuery : documentVM.keyword
        docSearchOpen = true
    }

    private var docSearchActive: Bool {
        guard !docSearchOpen else { return true }
        return documentVM.mode == .cloud ? !documentVM.cloudQuery.isEmpty : !documentVM.keyword.isEmpty
    }

    private var docSearchCaption: String {
        let names = DocumentSearchField.allCases
            .filter { documentVM.searchFields.contains($0) }
            .map(\.label)
        return "按 \(names.joined(separator: " / ")) 检索，点输入框内按钮切换字段"
    }

    private func toggleBillSearch() {
        guard !billSearchOpen else { billSearchOpen = false; return }
        docSearchOpen = false
        billSearchDraft = billVM.keyword
        billSearchOpen = true
    }

    private func toggleArtifactSearch() {
        guard !artifactSearchOpen else { artifactSearchOpen = false; return }
        docSearchOpen = false
        billSearchOpen = false
        artifactSearchDraft = artifactVM.mode == .cloud ? artifactVM.cloudQuery : artifactVM.keyword
        artifactSearchOpen = true
    }

    private var artifactSearchActive: Bool {
        guard !artifactSearchOpen else { return true }
        return artifactVM.mode == .cloud ? !artifactVM.cloudQuery.isEmpty : !artifactVM.keyword.isEmpty
    }

    @ViewBuilder
    private var transientSearchPanel: some View {
        switch panel {
        case .documents where docSearchOpen && documentVM.mode == .cloud:
            TransientSearchPanel(
                placeholder: "搜索标签并高亮",
                caption: "在词云中高亮匹配的标签（纯本地）",
                draft: $docSearchDraft,
                live: true,
                onSearch: { documentVM.cloudQuery = $0 },
                onClear: {
                    docSearchDraft = ""
                    documentVM.cloudQuery = ""
                }
            )
            .padding(.horizontal, 12)
            .padding(.vertical, 8)
        case .documents where docSearchOpen:
            TransientSearchPanel(
                placeholder: "搜索标题/标签/正文",
                caption: docSearchCaption,
                draft: $docSearchDraft,
                fields: $documentVM.searchFields,
                onSearch: { kw in
                    Task { await documentVM.search(kw) }
                    docSearchOpen = false
                },
                onClear: {
                    docSearchDraft = ""
                    Task { await documentVM.search("") }
                    docSearchOpen = false
                }
            )
            .padding(.horizontal, 12)
            .padding(.vertical, 8)
        case .artifacts where artifactSearchOpen && artifactVM.mode == .cloud:
            TransientSearchPanel(
                placeholder: "搜索标签并高亮",
                caption: "在词云中高亮匹配的标签（纯本地）",
                draft: $artifactSearchDraft,
                live: true,
                onSearch: { artifactVM.cloudQuery = $0 },
                onClear: {
                    artifactSearchDraft = ""
                    artifactVM.cloudQuery = ""
                }
            )
            .padding(.horizontal, 12)
            .padding(.vertical, 8)
        case .artifacts where artifactSearchOpen:
            TransientSearchPanel(
                placeholder: "搜索标题或摘要",
                caption: "按标题/摘要检索，与标签筛选叠加生效",
                draft: $artifactSearchDraft,
                onSearch: { kw in
                    Task { await artifactVM.search(kw) }
                    artifactSearchOpen = false
                },
                onClear: {
                    artifactSearchDraft = ""
                    Task { await artifactVM.search("") }
                    artifactSearchOpen = false
                }
            )
            .padding(.horizontal, 12)
            .padding(.vertical, 8)
        case .bills where billSearchOpen:
            TransientSearchPanel(
                placeholder: "搜索项目或备注",
                caption: "按项目/备注检索，与日期/分类筛选叠加生效",
                draft: $billSearchDraft,
                onSearch: { kw in
                    Task { await billVM.search(kw) }
                    billSearchOpen = false
                },
                onClear: {
                    billSearchDraft = ""
                    Task { await billVM.search("") }
                    billSearchOpen = false
                }
            )
            .padding(.horizontal, 12)
            .padding(.vertical, 8)
        default:
            EmptyView()
        }
    }

    // MARK: - 多选态

    private var isArtifactSelectionActive: Bool {
        panel == .artifacts && artifactVM.isSelecting
    }

    #if os(macOS)
    private var isDocSelectionActive: Bool {
        documentVM.isSelectingDocuments && documentVM.mode == .list
    }

    private var isImageSelectionActive: Bool {
        imageVM.isSelecting && panel == .images
    }

    private var imageSelectionHeader: some View {
        SelectionToolbar(
            count: imageVM.selectedIDs.count,
            unit: "张",
            emptyText: "选择图片",
            cancelHelp: "退出多选（Esc）",
            onCancel: { imageVM.exitSelection() }
        ) {
            Button {
                imageVM.selectAll()
            } label: {
                HStack(spacing: 4) {
                    Image(systemName: "checkmark.circle")
                        .font(.system(size: 12))
                    Text("全选")
                        .font(.system(size: 12))
                }
                .foregroundColor(.secondary)
            }
            .buttonStyle(.plain)
            .disabled(imageVM.items.isEmpty)
            .help("全选已加载的图片")
            .accessibilityIdentifier("selection.all")

            Button {
                isConfirmingImageBatchDelete = true
            } label: {
                HStack(spacing: 4) {
                    Image(systemName: "trash")
                        .font(.system(size: 12))
                    Text("删除")
                        .font(.system(size: 12, weight: .semibold))
                }
                .foregroundColor(.red)
            }
            .buttonStyle(.plain)
            .disabled(imageVM.selectedIDs.isEmpty || imageVM.isDeleting)
            .help("删除所选图片")
            .accessibilityIdentifier("selection.delete")
        }
    }

    private var docSelectionHeader: some View {
        SelectionToolbar(
            count: documentVM.selectedDocumentIDs.count,
            unit: "篇",
            emptyText: "选择文档",
            cancelHelp: "退出多选（Esc）",
            onCancel: { documentVM.exitDocumentSelection() }
        ) {
            Button {
                isConfirmingBatchDelete = true
            } label: {
                HStack(spacing: 4) {
                    Image(systemName: "trash")
                        .font(.system(size: 12))
                    Text("删除")
                        .font(.system(size: 12, weight: .semibold))
                }
                .foregroundColor(.red)
            }
            .buttonStyle(.plain)
            .disabled(documentVM.selectedDocumentIDs.isEmpty)
            .help("删除所选文档")
            .accessibilityIdentifier("selection.delete")

            Button {
                downloadSelectedDocuments()
            } label: {
                HStack(spacing: 4) {
                    Image(systemName: "arrow.down.circle")
                        .font(.system(size: 12))
                    Text("下载")
                        .font(.system(size: 12, weight: .semibold))
                }
            }
            .buttonStyle(.borderedProminent)
            .tint(XHColor.appAccent)
            .controlSize(.small)
            .disabled(documentVM.selectedDocumentIDs.isEmpty)
            .help("下载所选文档为 .md")
        }
    }

    private func downloadSelectedDocuments() {
        let docs = documentVM.documents.filter { documentVM.selectedDocumentIDs.contains($0.id) }
        guard !docs.isEmpty else { return }
        let panel = NSOpenPanel()
        panel.title = "选择下载文件夹"
        panel.prompt = "下载"
        panel.canChooseFiles = false
        panel.canChooseDirectories = true
        panel.allowsMultipleSelection = false
        panel.canCreateDirectories = true
        panel.begin { response in
            guard response == .OK, let dir = panel.url else { return }
            Task { @MainActor in
                var written = 0
                for doc in docs {
                    let url = Self.uniqueFileURL(title: doc.title, fallback: doc.id, directory: dir)
                    do {
                        try doc.content.write(to: url, atomically: true, encoding: .utf8)
                        written += 1
                    } catch {
                        LogBuffer.shared.error("document batch download failed (\(doc.title)): \(error.localizedDescription)")
                    }
                }
                ToastCenter.shared.show(written == docs.count
                    ? "已下载 \(written) 篇"
                    : "已下载 \(written)/\(docs.count) 篇，其余失败")
                documentVM.exitDocumentSelection()
            }
        }
    }

    private static func uniqueFileURL(title: String, fallback: String, directory: URL) -> URL {
        let base = (title.isEmpty ? fallback : title)
            .replacingOccurrences(of: "/", with: "-")
            .replacingOccurrences(of: ":", with: "-")
        var candidate = directory.appendingPathComponent(base + ".md")
        var n = 2
        while FileManager.default.fileExists(atPath: candidate.path) {
            candidate = directory.appendingPathComponent("\(base) (\(n)).md")
            n += 1
        }
        return candidate
    }
    #endif

    private var artifactSelectionHeader: some View {
        SelectionToolbar(
            count: artifactVM.selectedIDs.count,
            unit: "页",
            emptyText: "选择页面",
            cancelHelp: "退出多选（Esc）",
            onCancel: { artifactVM.exitSelection() }
        ) {
            Button {
                artifactVM.selectAll()
            } label: {
                HStack(spacing: 4) {
                    Image(systemName: "checkmark.circle")
                        .font(.system(size: 12))
                    Text("全选")
                        .font(.system(size: 12))
                }
                .foregroundColor(.secondary)
            }
            .buttonStyle(.plain)
            .disabled(artifactVM.items.isEmpty)
            .help("全选已加载的页面")
            .accessibilityIdentifier("selection.all")

            Button {
                isConfirmingArtifactBatchDelete = true
            } label: {
                HStack(spacing: 4) {
                    Image(systemName: "trash")
                        .font(.system(size: 12))
                    Text("删除")
                        .font(.system(size: 12, weight: .semibold))
                }
                .foregroundColor(.red)
            }
            .buttonStyle(.plain)
            .disabled(artifactVM.selectedIDs.isEmpty || artifactVM.isDeleting)
            .help("删除所选页面")
            .accessibilityIdentifier("selection.delete")
        }
    }

    private var maxTagCount: Int {
        max(1, documentVM.tags.first?.count ?? 1)
    }

    private var maxArtifactTagCount: Int {
        max(artifactVM.minTagCount, artifactVM.tags.first?.count ?? 1)
    }

    private var maxMemoryTopicCount: Int {
        max(memoryVM.minTopicCount, memoryVM.cloudTopics.first?.count ?? 1)
    }

    private func headerSearchToggle(
        active: Bool,
        help: String,
        identifier: String,
        action: @escaping () -> Void
    ) -> some View {
        Button(action: action) {
            Image(systemName: "magnifyingglass")
                .font(.system(size: 12))
                .foregroundColor(active ? XHColor.appAccent : .secondary)
        }
        .buttonStyle(.plain)
        .help(help)
        .accessibilityIdentifier(identifier)
    }

    // MARK: - 面板内容

    @ViewBuilder
    private var panelContent: some View {
        switch panel {
        case .bills:
            BillPage(viewModel: billVM, baseURL: baseURL, token: token)
        #if os(macOS)
        case .books:
            BookshelfView(viewModel: bookVM, onOpen: onOpenBook)
        #endif
        case .reminders:
            ReminderPageView(
                items: homeVM.reminders,
                isLoading: homeVM.isLoading,
                errorMessage: homeVM.remindersFailed && homeVM.reminders.isEmpty
                    ? "加载失败，点刷新重试" : nil,
                onRetry: { Task { await homeVM.refresh(baseURL: baseURL, token: token, force: true) } }
            )
            .task { await homeVM.refresh(baseURL: baseURL, token: token) }
        case .memories:
            MemoryPage(viewModel: memoryVM)
        case .artifacts:
            ArtifactPage(viewModel: artifactVM)
                .confirmationDialog(
                    "删除页面",
                    isPresented: $isConfirmingArtifactBatchDelete,
                    titleVisibility: .visible
                ) {
                    Button("删除", role: .destructive) {
                        Task { await artifactVM.deleteSelected() }
                    }
                    Button("取消", role: .cancel) { }
                } message: {
                    Text("选中的 \(artifactVM.selectedIDs.count) 页将被删除，不能恢复；已分享的链接会立即失效。")
                }
        case .documents:
            DocumentPage(viewModel: documentVM, onOpen: onOpenDocument)
        case .images:
            ImagePage(viewModel: imageVM, baseURL: baseURL, token: token)
                .confirmationDialog(
                    "删除图片",
                    isPresented: $isConfirmingImageBatchDelete,
                    titleVisibility: .visible
                ) {
                    Button("删除", role: .destructive) {
                        Task { await imageVM.deleteSelected() }
                    }
                    Button("取消", role: .cancel) { }
                } message: {
                    Text(imageBatchDeleteMessage)
                }
        case .events:
            EventPage(viewModel: eventVM)
        case .people:
            PersonPage(viewModel: personVM)
        case .agents:
            AgentPage(viewModel: agentVM)
        case .dashboard:
            if let url = dashboardURL {
                XHWebViewPanel(
                    model: dashboardWebModel,
                    url: url,
                    configuration: dashboardConfig,
                    allowedOrigins: dashboardAllowedOrigins,
                    cookies: dashboardCookies
                )
                // Cookie 只在 makeNSView 种一次：换 token（本地后端重启）得重建 web view
                .id(token)
            } else {
                Text("无法构建监控看板地址")
                    .font(.system(size: 12))
                    .foregroundColor(.secondary)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
    }

    // MARK: - 轮末新鲜度（统一 pill）

    /// 面板内容 + 统一 pill：浮在内容顶部，不占布局、不动滚动位置。
    private var panelContentWithFreshness: some View {
        panelContent
            .overlay(alignment: .top) {
                freshnessPill
                    .padding(.top, 9)
            }
    }

    @ViewBuilder
    private var freshnessPill: some View {
        switch chatFreshnessPolicy {
        case .mergeNewest:
            if imageVM.pendingNewest.count > 0, !isBusyForFreshness {
                FreshnessPill(kind: .newImages(count: imageVM.pendingNewest.count)) {
                    imageVM.applyPendingNewest()
                }
            }
        case .stalePill:
            if staleAfterChat, !isBusyForFreshness {
                FreshnessPill(kind: .stalePanel) {
                    refreshCurrentPanel()
                }
            }
        case .managedElsewhere, .ignore:
            EmptyView()
        }
    }

    private func handleChatTurnEnded() {
        switch chatFreshnessPolicy {
        case .mergeNewest:
            guard !isBusyForFreshness else {
                pendingImageRefresh = true
                return
            }
            Task { await imageVM.refreshNewest() }
        case .stalePill:
            // 多选/编辑中 pill 不渲染，退出后自动出现
            staleAfterChat = true
        case .managedElsewhere, .ignore:
            break
        }
    }

    // MARK: - 顶栏动作

    /// 顶栏刷新 / pill 点击共用的「显式刷新」：全部回源，允许重置分页/滚动。
    private func refreshCurrentPanel() {
        staleAfterChat = false
        pendingImageRefresh = false
        switch panel {
        case .bills: Task { await billVM.load() }
        #if os(macOS)
        case .books: Task { await bookVM.load() }
        #endif
        case .reminders: Task { await homeVM.refresh(baseURL: baseURL, token: token, force: true) }
        case .memories: Task { await memoryVM.load() }
        case .artifacts: Task { await artifactVM.load() }
        case .documents: Task { await documentVM.loadCurrentMode(force: true) }
        case .images: Task { await imageVM.load() }
        case .events: Task { await eventVM.load() }
        case .people: Task { await personVM.load() }
        case .agents: Task { await agentVM.load() }
        case .dashboard: dashboardBust = Int(Date().timeIntervalSince1970)
        }
    }

    private func handle(_ action: SidebarPanelAction) {
        switch action {
        case .refresh:
            refreshCurrentPanel()
        case .multiselect:
            switch panel {
            case .documents: documentVM.enterDocumentSelection()
            case .artifacts: artifactVM.enterSelection()
            case .images: imageVM.enterSelection()
            default: break
            }
        case .upload:
            isImportingImages = true
        case .exportCSV:
            exportCSV()
        case .importBook:
            #if os(macOS)
            bookVM.presentImportPanel()
            #endif
        case .importDocuments:
            #if os(macOS)
            presentImportPanel(kinds: [.document])
            #endif
        case .importArtifacts:
            #if os(macOS)
            presentImportPanel(kinds: [.artifact])
            #endif
        }
    }

    #if os(macOS)
    /// 桌面导入 v1（macOS）：NSOpenPanel 多选 + 面板拖拽；文件按扩展名分流由 ImportPlanner 负责。
    private func presentImportPanel(kinds: Set<ImportKind>) {
        let panel = NSOpenPanel()
        panel.allowsMultipleSelection = true
        panel.canChooseDirectories = false
        panel.canChooseFiles = true
        if kinds == [.document] {
            panel.title = "导入 Markdown"
            panel.allowedContentTypes = [UTType(filenameExtension: "md"), UTType(filenameExtension: "markdown")].compactMap { $0 }
        } else {
            panel.title = "导入 HTML"
            panel.allowedContentTypes = [.html]
        }
        if panel.runModal() == .OK {
            runImport(panel.urls, kinds: kinds)
        }
    }

    private func handleImportDrop(_ providers: [NSItemProvider]) -> Bool {
        let kinds: Set<ImportKind>
        switch panel {
        case .documents: kinds = [.document]
        case .artifacts: kinds = [.artifact]
        default: return false
        }
        Task {
            let urls = await Self.loadDroppedFileURLs(providers)
            guard !urls.isEmpty else { return }
            runImport(urls, kinds: kinds)
        }
        return true
    }

    private static func loadDroppedFileURLs(_ providers: [NSItemProvider]) async -> [URL] {
        var urls: [URL] = []
        for provider in providers {
            guard provider.hasItemConformingToTypeIdentifier(UTType.fileURL.identifier) else { continue }
            let url: URL? = await withCheckedContinuation { cont in
                provider.loadItem(forTypeIdentifier: UTType.fileURL.identifier, options: nil) { item, _ in
                    if let url = item as? URL {
                        cont.resume(returning: url)
                    } else if let data = item as? Data, let str = String(data: data, encoding: .utf8), let u = URL(string: str) {
                        cont.resume(returning: u)
                    } else if let str = item as? String, let u = URL(string: str) {
                        cont.resume(returning: u)
                    } else {
                        cont.resume(returning: nil)
                    }
                }
            }
            if let url { urls.append(url) }
        }
        return urls
    }
    #endif

    private func runImport(_ urls: [URL], kinds: Set<ImportKind>) {
        guard !importVM.isRunning else {
            ToastCenter.shared.show("正在导入，请稍候")
            return
        }
        guard !baseURL.isEmpty, !token.isEmpty else {
            ToastCenter.shared.show("尚未连接服务端")
            return
        }
        lastImportKinds = kinds
        Task {
            guard let result = await importVM.start(urls: urls, allowedKinds: kinds, baseURL: baseURL, token: token) else { return }
            LogBuffer.shared.info("Import: \(result.summaryText)")
            await refreshAfterImport(kinds)
        }
    }

    private func refreshAfterImport(_ kinds: Set<ImportKind>) async {
        if kinds.contains(.document) {
            if documentVM.audienceView != .finished {
                documentVM.audienceView = .finished
            }
            documentVM.invalidateCache()
            await documentVM.load()
        }
        if kinds.contains(.artifact) {
            artifactVM.invalidateCache()
            await artifactVM.load()
        }
    }

    private func exportCSV() {
        #if os(macOS)
        let panel = NSSavePanel()
        panel.allowedContentTypes = [.commaSeparatedText]
        panel.nameFieldStringValue = "bills.csv"
        panel.begin { response in
            guard response == .OK, let url = panel.url else { return }
            Task {
                guard let csv = await billVM.exportCSV(baseURL: baseURL, token: token) else { return }
                do {
                    try csv.write(to: url, atomically: true, encoding: .utf8)
                } catch {
                    LogBuffer.shared.error("exportCSV write: \(error)")
                    ToastCenter.shared.show("保存失败：\(error.localizedDescription)")
                }
            }
        }
        #endif
    }

    private var imageBatchDeleteMessage: String {
        let n = imageVM.selectedIDs.count
        let risky = imageVM.items.contains {
            imageVM.selectedIDs.contains($0.id) && ($0.referenced || $0.source != "chat")
        }
        if risky {
            return "确定删除所选 \(n) 张？其中含已被消息引用、或来自文档/网页/本地等非聊天来源的图，删除后对应位置会显示占位或裂图。"
        }
        return "确定删除所选 \(n) 张？"
    }
}

/// 文档/账单共用的瞬时搜索功能区（页头🔍点开，操作后收起；不构成常驻工具条）。
private struct TransientSearchPanel: View {
    let placeholder: String
    let caption: String?
    @Binding var draft: String
    var live: Bool = false
    var fields: Binding<Set<DocumentSearchField>>? = nil
    let onSearch: (String) -> Void
    let onClear: () -> Void

    private var trimmed: String {
        draft.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 6) {
                if let fields {
                    HStack(spacing: 4) {
                        Image(systemName: "magnifyingglass")
                            .font(.system(size: 12))
                            .foregroundColor(.secondary)

                        TextField(placeholder, text: $draft)
                            .textFieldStyle(.plain)
                            .font(.system(size: 12))
                            .onSubmit(runSearch)
                            .accessibilityIdentifier("panel.search.input")

                        fieldToggles(fields)
                    }
                    .padding(.horizontal, 6)
                    .padding(.vertical, 3)
                    .background(RoundedRectangle(cornerRadius: 6).fill(Color.secondary.opacity(0.08)))
                    .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(Color.secondary.opacity(0.25)))
                } else {
                    Image(systemName: "magnifyingglass")
                        .font(.system(size: 12))
                        .foregroundColor(.secondary)

                    TextField(placeholder, text: $draft)
                        .textFieldStyle(.roundedBorder)
                        .font(.system(size: 12))
                        .onSubmit(runSearch)
                        .accessibilityIdentifier("panel.search.input")
                }

                if !trimmed.isEmpty {
                    Button {
                        onClear()
                    } label: {
                        Image(systemName: "xmark.circle.fill")
                            .font(.system(size: 12))
                            .foregroundColor(.secondary)
                    }
                    .buttonStyle(.plain)
                    .help("清空搜索")
                    .accessibilityIdentifier("panel.search.clear")
                }

                if !live {
                    Button {
                        runSearch()
                    } label: {
                        Text("搜索")
                            .font(.system(size: 11))
                    }
                    .buttonStyle(.borderedProminent)
                    .tint(XHColor.appAccent)
                    .controlSize(.small)
                    .disabled(trimmed.isEmpty)
                    .accessibilityIdentifier("panel.search.submit")
                }
            }

            if let caption {
                Text(caption)
                    .font(.system(size: 10))
                    .foregroundColor(.secondary)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(.ultraThinMaterial, in: RoundedRectangle(cornerRadius: 10))
        .onChange(of: draft) { _, _ in
            if live { onSearch(trimmed) }
        }
    }

    private func fieldToggles(_ fields: Binding<Set<DocumentSearchField>>) -> some View {
        HStack(spacing: 2) {
            ForEach(DocumentSearchField.allCases, id: \.self) { field in
                let on = fields.wrappedValue.contains(field)
                Button {
                    toggle(field, in: fields)
                } label: {
                    Text(field.label)
                        .font(.system(size: 9, weight: .medium))
                        .padding(.horizontal, 5)
                        .padding(.vertical, 1)
                        .background(Capsule().fill(on ? XHColor.appAccent.opacity(0.20) : Color.secondary.opacity(0.10)))
                        .foregroundColor(on ? XHColor.appAccent : Color.secondary)
                }
                .buttonStyle(.plain)
                .help("检索字段：\(field.label)（可多选，至少保留一个）")
            }
        }
        .fixedSize()
    }

    private func toggle(_ field: DocumentSearchField, in fields: Binding<Set<DocumentSearchField>>) {
        var set = fields.wrappedValue
        if set.contains(field) {
            guard set.count > 1 else { return }
            set.remove(field)
        } else {
            set.insert(field)
        }
        fields.wrappedValue = set
    }

    private func runSearch() {
        let kw = trimmed
        guard !kw.isEmpty else { return }
        onSearch(kw)
    }
}
