import SwiftUI
#if os(macOS)
import AppKit
#endif

/// 右栏首页（常驻的「首页」tab 内容）：问候行 + 入口卡。
///
/// 设计见 `docs/design/right-sidebar-home/`，tab 化见 `docs/design/right-sidebar-unified-tabs/`。
/// 所有入口都不再"切面板"，而是打开/激活对应 tab。
struct SidebarHomeView: View {
    @ObservedObject var manager: RightSidebarManager
    @ObservedObject var homeVM: SidebarHomeViewModel
    /// 图片卡复用图片库的 256px 缩略图缓存，不另建一套加载器
    @ObservedObject var imageVM: ImageViewModel
    /// tab 内容只建一次，token/baseURL 实时取（本地后端重启会换 token）
    @ObservedObject var deviceManager: DeviceManager

    private var baseURL: String { deviceManager.baseURL }

    private var token: String { deviceManager.token ?? "" }

    #if os(macOS)
    @ObservedObject private var bookVM = BookViewModel.shared
    #endif
    @ObservedObject private var historyStore = HistoryStore.shared
    @ObservedObject private var proactivePending = ProactivePendingCenter.shared

    // MARK: - 首页（问候行 + 入口卡）

    private func homeColumns(_ count: Int) -> [GridItem] {
        Array(repeating: GridItem(.flexible(), spacing: 12), count: count)
    }

    var body: some View {
        GeometryReader { geo in
            let contentWidth = max(0, min(geo.size.width - 52, SidebarHomeFormat.homeContentMaxWidth))
            let metrics = SidebarHomeFormat.homeMetrics(contentWidth: contentWidth)
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    greeting
                    LazyVGrid(columns: homeColumns(metrics.columns), spacing: 12) {
                        // 顺序与顶栏 ⌘1–N 导航组同源（`SidebarQuickEntry.all`）
                        ForEach(SidebarQuickEntry.all) { entry in
                            switch entry {
                            case .browser:
                                browserCard(metrics: metrics)
                            case .panel(let panel):
                                entryCard(panel, metrics: metrics)
                            }
                        }
                    }
                    .padding(.top, 16)

                    Spacer(minLength: 0)
                }
                .padding(.top, 18)
                .padding(.bottom, 96) // 60pt「更多」钮 + 16 底距 + 20 缓冲，最后一张卡能滚到按钮上方
                .frame(width: contentWidth)
                .frame(maxWidth: .infinity, minHeight: geo.size.height, alignment: .top)
            }
            .overlay(alignment: .bottomTrailing) {
                #if os(macOS)
                HomeMoreMenu(manager: manager, deviceManager: deviceManager)
                    .padding(.trailing, 18)
                    .padding(.bottom, 16)
                #endif
            }
        }
        .task {
            await homeVM.refresh(baseURL: baseURL, token: token)
            #if os(macOS)
            await bookVM.load()
            #endif
        }
        // 图片卡只要最近 3 张的缩略图；复用图片库的缓存。按刷新代次触发：
        // 聊完天回源后补拉新图，网络抖动失败的图也能在下次回源时重试（loadThumb 自己去重）。
        .task(id: homeVM.refreshGeneration) {
            for item in homeVM.recentImages.prefix(3) {
                imageVM.loadThumb(item.id)
            }
        }
    }

    private var greeting: some View {
        TimelineView(.everyMinute) { context in
            HomeGreetingView(
                now: context.date,
                pendingReminders: homeVM.stats.pendingReminders,
                monthSpend: homeVM.stats.monthSpend,
                proactivePendingCount: proactivePending.pendingItems.count
            ) {
                if proactivePending.pendingItems.isEmpty {
                    manager.openPanel(.reminders)
                } else {
                    // 只重新弹出卡片列表，不跳会话；点卡片正文才走 open 链路
                    proactivePending.showPendingCards()
                }
            }
        }
    }

    /// 打开着的网页标签（排除工具页与灵阅产物）
    private var webTabs: [RightSidebarTab] {
        manager.tabs.filter { $0.kind == .web }
    }

    private func browserCard(metrics: HomeCardMetrics) -> some View {
        let count = webTabs.count
        let rows: [HomeEntryCard.InfoRow]
        if webTabs.isEmpty {
            rows = historyRows
        } else {
            rows = webTabs.prefix(3).map { tab in
                HomeEntryCard.InfoRow(
                    id: "tab:" + tab.id,
                    title: tab.title,
                    detail: nil,
                    icon: tab.host.map { HomeEntryCard.InfoIcon.favicon(host: $0) }
                        ?? .monogram(SidebarHomeFormat.monogram(tab.title))
                ) {
                    manager.activateTab(id: tab.id)
                }
            }
        }
        return HomeEntryCard(
            asset: "sidebar_browser",
            title: "浏览器",
            identifier: "home.card.浏览器",
            primary: count == 0 ? "未打开" : "\(count) 个标签",
            secondary: nil,
            tint: XHColor.accentSecondary,
            layout: metrics.layout,
            width: metrics.cardWidth,
            height: metrics.cardHeight,
            infoRows: rows
        ) {
            BrowserToolProvider.shared.openBlankTab(incognito: BrowserToolProvider.shared.preferredNewTabIncognito)
        }
    }

    private var historyRows: [HomeEntryCard.InfoRow] {
        #if os(macOS)
        historyStore.entries.prefix(3).map { entry in
            HomeEntryCard.InfoRow(
                id: "history:" + entry.id.uuidString,
                title: entry.title,
                detail: SidebarHomeFormat.relativeTime(entry.visitedAt),
                icon: entry.host.isEmpty
                    ? .monogram(SidebarHomeFormat.monogram(entry.title))
                    : .favicon(host: entry.host)
            ) {
                guard let url = URL(string: entry.url),
                      let scheme = url.scheme?.lowercased(),
                      scheme == "http" || scheme == "https"
                else {
                    LogBuffer.shared.warning("sidebar home: 无效历史 URL：\(entry.url.prefix(120))")
                    ToastCenter.shared.show("链接无效，无法打开")
                    return
                }
                BrowserToolProvider.shared.openURL(url, incognito: BrowserToolProvider.shared.preferredNewTabIncognito)
            }
        }
        #else
        []
        #endif
    }

    private func entryCard(_ panel: BrowsePanel, metrics: HomeCardMetrics) -> some View {
        let s = homeVM.stats
        let card: (asset: String, primary: String, secondary: String?) = {
            switch panel {
            case .bills:
                return ("sidebar_bills",
                        s.monthSpend.map { "本月 " + SidebarHomeFormat.money($0) } ?? "—",
                        s.monthBillCount.map { "\($0) 笔" })
            #if os(macOS)
            case .books:
                let reading = bookVM.books.first { $0.progress != nil }
                return ("sidebar_books",
                        bookVM.books.isEmpty ? "—" : "\(bookVM.books.count) 本",
                        reading.map { "最近在读《\($0.title)》" } ?? "暂无在读")
            #endif
            case .reminders:
                let overdue = homeVM.reminders.filter { SidebarHomeFormat.isOverdue($0.deadline) }.count
                let next = homeVM.reminders.first { !SidebarHomeFormat.isOverdue($0.deadline) }
                let secondary = next.flatMap { SidebarHomeFormat.dueText($0.deadline) }
                    .map { "下一条 \($0)" }
                    ?? (overdue > 0 ? "\(overdue) 条已过期" : nil)
                return ("sidebar_reminder",
                        s.pendingReminders.map { "\($0) 条备忘" } ?? "—",
                        secondary)
            case .artifacts:
                return ("sidebar_artifact",
                        s.artifacts.map { "\($0) 页" } ?? "—",
                        s.artifactsCreatedText.map { "最近 \($0)" })
            case .documents:
                return ("sidebar_document",
                        s.documents.map { "\($0) 篇" } ?? "—",
                        s.documentsUpdatedText.map { "最近编辑 \($0)" })
            case .images:
                return ("sidebar_images",
                        s.images.map { "\($0) 张" } ?? "—",
                        s.imagesCreatedText.map { "最近添加 \($0)" })
            case .events:
                // 首页不再展示事件（2026-12-05）；保留兜底，避免以后误加回 homePanels 时静默空白
                return ("sidebar_events", "—", nil)
            case .people:
                // 人物也不在首页网格；显式兜底避免以后误加回 homePanels 时静默空白
                return ("sidebar_person", "—", nil)
            case .memories, .agents, .dashboard:
                return ("sidebar_document", "", nil)
            }
        }()
        let rows = infoRows(for: panel)
        return HomeEntryCard(
            asset: card.asset,
            title: panel.rawValue,
            identifier: "home.card.\(panel.rawValue)",
            primary: card.primary,
            secondary: card.secondary,
            tint: tint(for: panel),
            layout: metrics.layout,
            width: metrics.cardWidth,
            height: metrics.cardHeight,
            infoRows: rows
        ) {
            manager.openPanel(panel)
        }
    }

    /// 信息档的三条最近对象（复用 SidebarHomeViewModel 的取数，不额外请求）
    private func infoRows(for panel: BrowsePanel) -> [HomeEntryCard.InfoRow] {
        let openPanel: () -> Void = { manager.openPanel(panel) }
        switch panel {
        #if os(macOS)
        case .books:
            return bookVM.books.prefix(3).map { book in
                let detail: String
                if let progress = book.progress,
                   book.effectiveSections.count > book.chapterCount,
                   let section = book.section(at: progress.sectionIndex ?? 0),
                   !section.title.trimmingCharacters(in: .whitespaces).isEmpty {
                    detail = section.title
                } else if let progress = book.progress, book.hasChapterNavigation {
                    detail = "第 \(progress.chapterIndex + 1)/\(book.chapterCount) 章"
                } else {
                    detail = book.progress == nil ? "未读" : "已读 \(Int((book.progressFraction * 100).rounded()))%"
                }
                return HomeEntryCard.InfoRow(
                    id: "book:" + book.id,
                    title: book.title,
                    detail: detail,
                    icon: .monogram(SidebarHomeFormat.monogram(book.title)),
                    action: { manager.openBookTab(book) }
                )
            }
        #endif
        case .bills:
            return homeVM.recentBills.prefix(3).map { bill in
                HomeEntryCard.InfoRow(
                    id: "bill:" + bill.id,
                    title: bill.item,
                    detail: SidebarHomeFormat.money(bill.amount),
                    icon: SidebarHomeFormat.billIcon(category1: bill.category1)
                        .map { HomeEntryCard.InfoIcon.symbol($0) }
                        ?? .monogram(SidebarHomeFormat.monogram(bill.item)),
                    action: openPanel
                )
            }
        case .reminders:
            return homeVM.reminders.prefix(3).map { reminder -> HomeEntryCard.InfoRow in
                let overdue = SidebarHomeFormat.isOverdue(reminder.deadline)
                return HomeEntryCard.InfoRow(
                    id: "reminder:" + reminder.id,
                    title: reminder.content,
                    detail: SidebarHomeFormat.dueRelative(reminder.deadline),
                    icon: overdue ? .warning("exclamationmark.circle") : .symbol("checkmark.circle"),
                    action: openPanel
                )
            }
        case .artifacts:
            return homeVM.recentArtifacts.prefix(3).map { artifact in
                HomeEntryCard.InfoRow(
                    id: "artifact:" + artifact.id,
                    title: artifact.title,
                    detail: LocalArtifactTime.parse(artifact.createdAt).map { SidebarHomeFormat.relativeTime($0) },
                    icon: .monogram(SidebarHomeFormat.monogram(artifact.title)),
                    action: { ArtifactOpenCoordinator.shared.open(id: artifact.id, title: artifact.title) }
                )
            }
        case .documents:
            return homeVM.recentDocuments.prefix(3).map { doc in
                HomeEntryCard.InfoRow(
                    id: "document:" + doc.id,
                    title: doc.title,
                    detail: LocalArtifactTime.parse(doc.updatedAt).map { SidebarHomeFormat.relativeTime($0) },
                    icon: .monogram(SidebarHomeFormat.monogram(doc.title)),
                    action: { DocumentSelectionCoordinator.shared.openDocument(id: doc.id) }
                )
            }
        case .images:
            return homeVM.recentImages.prefix(3).map { item in
                HomeEntryCard.InfoRow(
                    id: "image:" + item.id,
                    title: SidebarHomeFormat.imageTitle(description: item.description, source: item.source),
                    detail: LocalArtifactTime.parse(item.createdAt).map { SidebarHomeFormat.relativeTime($0) },
                    icon: thumbnailIcon(for: item),
                    action: { previewImage(item) }
                )
            }
        case .events, .memories, .people, .agents, .dashboard:
            return []
        }
    }

    private func thumbnailIcon(for item: ImageAssetSummary) -> HomeEntryCard.InfoIcon {
        if let thumb = imageVM.thumbs[item.id] {
            return .thumbnail(Image(platformImage: thumb))
        }
        return .symbol("photo")
    }

    /// 点图片行直接看大图；点插画带/文字区才进图片面板。
    private func previewImage(_ item: ImageAssetSummary) {
        AttachmentImageLoader.shared.load(id: item.id, baseURL: baseURL, token: token)
        LightboxCenter.shared.present {
            ImagePreviewOverlay(item: item, baseURL: baseURL, token: token) {
                LightboxCenter.shared.dismiss()
            }
        }
    }

    private func tint(for panel: BrowsePanel) -> Color {
        switch panel {
        case .bills:     return XHColor.assistantText
        #if os(macOS)
        case .books:     return XHColor.appAccent
        #endif
        case .reminders, .memories, .artifacts, .documents, .events, .people, .images, .agents, .dashboard:
            return XHColor.appAccent
        }
    }
}

#if os(macOS)
/// 首页右下角「更多」：设置页收敛后，记忆 / 事件 / 智能体 / 看板 / 备忘 /
/// 归档 / 画像 / 诊断 / 快捷键仍要可达。面板走 `RightSidebarManager.openPanel`，
/// 其余是主窗 sheet（沿用设置页原来的尺寸/关闭按钮约定）。
struct HomeMoreMenu: View {
    @ObservedObject var manager: RightSidebarManager
    @ObservedObject var deviceManager: DeviceManager
    @State private var activeSheet: MoreSheet?

    private enum MoreSheet: String, Identifiable {
        case archived, diagnostics, shortcuts, profile, mcp, commandAuth

        var id: String { rawValue }

        var size: CGSize {
            switch self {
            case .archived: return CGSize(width: 540, height: 560)
            case .diagnostics: return CGSize(width: 560, height: 640)
            case .shortcuts: return CGSize(width: 560, height: 640)
            case .profile: return CGSize(width: 640, height: 640)
            case .mcp: return CGSize(width: 620, height: 640)
            case .commandAuth: return CGSize(width: 620, height: 640)
            }
        }
    }

    private var apiClient: APIClient {
        APIClient(baseURL: deviceManager.baseURL, token: deviceManager.token ?? "")
    }

    var body: some View {
        ZStack {
            // macOS 的 Menu 只把 label 当图标渲染，会剥掉材质和容器；外观画在下面这层，
            // Menu 用透明 label + 60pt 外框只负责点击与弹出。
            HomeMoreButtonLabel()
                .allowsHitTesting(false)

            Menu {
                Section("内容") {
                    Button { manager.openPanel(.memories) } label: {
                        Label("记忆", systemImage: BrowsePanel.memories.icon)
                    }
                    Button { manager.openPanel(.events) } label: {
                        Label("事件", systemImage: BrowsePanel.events.icon)
                    }
                    Button { manager.openPanel(.people) } label: {
                        Label("人物", systemImage: BrowsePanel.people.icon)
                    }
                    Button { manager.openPanel(.agents) } label: {
                        Label("智能体", systemImage: BrowsePanel.agents.icon)
                    }
                    Button { manager.openPanel(.dashboard) } label: {
                        Label("监控看板", systemImage: BrowsePanel.dashboard.icon)
                    }
                }
                Section("查看") {
                    Button { manager.openPanel(.reminders) } label: {
                        Label("备忘", systemImage: BrowsePanel.reminders.icon)
                    }
                    Button { present(.archived) } label: {
                        Label("已归档会话", systemImage: "archivebox")
                    }
                }
                Section("工具") {
                    Button {
                        // 菜单项点完 Menu 会先收起来；等本轮事件结束再开 sheet，避免被 dismissal 吃掉。
                        Task { @MainActor in
                            NotificationCenter.default.post(name: .xhanShowHelp, object: nil)
                        }
                    } label: {
                        Label("帮助", systemImage: "questionmark.circle")
                    }
                    Button { present(.profile) } label: {
                        Label("我的画像", systemImage: "person.text.rectangle")
                    }
                    Button { present(.mcp) } label: {
                        Label("MCP 服务", systemImage: "puzzlepiece.extension")
                    }
                    Button { present(.commandAuth) } label: {
                        Label("本地命令授权", systemImage: "terminal")
                    }
                    Button { present(.diagnostics) } label: {
                        Label("诊断日志", systemImage: "exclamationmark.bubble")
                    }
                    Button { present(.shortcuts) } label: {
                        Label("快捷键", systemImage: "keyboard")
                    }
                }
            } label: {
                // Menu 的 label 会被当图标渲染，命中区跟着实际画出来的像素走；
                // 用几乎透明的实心矩形占满 60×60，整块按钮才可点（Color.clear 没有命中区）。
                Rectangle()
                    .fill(Color.white.opacity(0.001))
                    .frame(width: 60, height: 60)
                    .contentShape(Rectangle())
            }
            .menuStyle(.button)
            .buttonStyle(.plain)
            .menuIndicator(.hidden)
            .fixedSize()
            .frame(width: 60, height: 60)
            .contentShape(Rectangle())
            .help("更多功能")
            .accessibilityLabel("更多功能")
            .accessibilityIdentifier("home.more")
        }
        .sheet(item: $activeSheet) { item in
            sheetView(item)
                .toolbar {
                    ToolbarItem(placement: .cancellationAction) {
                        Button("关闭") { activeSheet = nil }
                    }
                }
                .frame(
                    minWidth: item.size.width,
                    maxWidth: item.size.width,
                    minHeight: item.size.height,
                    maxHeight: item.size.height
                )
        }
    }

    private func present(_ sheet: MoreSheet) {
        // 菜单项点完 Menu 会先收起来；等本轮事件结束再挂 sheet，避免被菜单的 dismissal 吃掉。
        Task { @MainActor in activeSheet = sheet }
    }

    @ViewBuilder
    private func sheetView(_ sheet: MoreSheet) -> some View {
        switch sheet {
        case .archived:
            ArchivedConversationListView(apiClient: apiClient)
        case .diagnostics:
            LogDiagnosticView()
        case .shortcuts:
            ShortcutGuideView()
        case .profile:
            ProfileSettingsView(apiClient: apiClient)
        case .mcp:
            MCPSettingsSheet()
        case .commandAuth:
            CommandAuthorizationView()
        }
    }
}

/// 首页右下角「更多」的按钮面：60pt 白霜圆角方钮 + 三颗主题绿点。
/// 浅色靠白提亮把 material 从底图里拉出来，深色只留很薄一层白霜（与卡片同一套面）。
private struct HomeMoreButtonLabel: View {
    @Environment(\.colorScheme) private var colorScheme

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: 16, style: .continuous)
        let frost = colorScheme == .dark
            ? [Color.white.opacity(0.12), Color.white.opacity(0.04)]
            : [Color.white.opacity(0.42), Color.white.opacity(0.10)]

        ZStack {
            shape
                .fill(.regularMaterial)
                .overlay { shape.fill(LinearGradient(colors: frost, startPoint: .top, endPoint: .bottom)) }
                .overlay { shape.strokeBorder(Color.primary.opacity(0.14), lineWidth: 0.5) }
                .shadow(
                    color: colorScheme == .dark ? .white.opacity(0.07) : .black.opacity(0.12),
                    radius: 9,
                    y: 3
                )

            HStack(spacing: 4.5) {
                ForEach(0..<3, id: \.self) { _ in
                    Circle()
                        .fill(XHColor.appAccent)
                        .frame(width: 6.5, height: 6.5)
                }
            }
        }
        .frame(width: 60, height: 60)
        .contentShape(shape)
    }
}
#endif
