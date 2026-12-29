import Combine
import Foundation

extension Notification.Name {
    /// 新会话在后端创建成功（空 tab 转正）后发出，会话列表应刷新置顶
    static let conversationListNeedsRefresh = Notification.Name("conversationListNeedsRefresh")
    /// 单个会话在服务端已消失（如无痕会话被销毁），列表应本地移除该条（保留分页）。
    /// userInfo["id"] = conversationId
    static let conversationRemoved = Notification.Name("conversationRemoved")
    /// 刷新发现一批会话已在服务端消失（无痕销毁），应关闭对应 tab。
    /// userInfo["ids"] = [conversationId]
    static let conversationsGone = Notification.Name("conversationsGone")
    /// 一轮对话结束（含停止/出错）。打开着的文档详情页据此校一次正文 ——
    /// 文档常由 agent 改写，不校就会一直显示旧正文（划线的 quote 也跟着对不上）。
    static let chatTurnEnded = Notification.Name("chatTurnEnded")
}

// MARK: - ChatTab

@MainActor
final class ChatTab: Identifiable, ObservableObject {
    let id: String
    var conversationId: String?
    @Published var title: String
    /// 会话级无痕标记（不依赖分页列表查找：当前会话可能不在已加载页）。
    @Published var isEphemeral: Bool
    let viewModel: ChatViewModel
    var lastAccessedAt: Date

    /// 未产生任何对话的空 tab（conversationId 为空且没有在途轮次）
    var isBlank: Bool { conversationId == nil && !viewModel.isTurnActive }

    init(id: String, conversationId: String?, title: String, viewModel: ChatViewModel, isEphemeral: Bool = false) {
        self.id = id
        self.conversationId = conversationId
        self.title = title
        self.isEphemeral = isEphemeral
        self.viewModel = viewModel
        self.lastAccessedAt = Date()
        if conversationId == nil {
            // 空 tab：置空字符串，发消息时后端创建非默认新会话
            viewModel.conversationId = ""
        }
    }
}

// MARK: - ChatTabManager

@MainActor
final class ChatTabManager: ObservableObject {
    /// Debug 测试桥的入口：单窗口 app 只保留一个 manager（weak，视图销毁后自动 nil）。
    static weak var current: ChatTabManager?
    @Published private(set) var tabs: [ChatTab] = []
    @Published private(set) var currentTabID: String?

    /// 会话历史（< > 导航）：访问顺序的 convID，无重复，最新在末尾
    @Published private(set) var history: [String] = []
    @Published private(set) var historyIndex: Int = -1

    /// 内存中同时保留的会话 tab 上限（空 tab 不占用，全局最多 1 个）
    let maxCachedTabs = 5

    private let makeViewModel: () -> ChatViewModel
    private var cancellables: Set<AnyCancellable> = []

    init(makeViewModel: @escaping () -> ChatViewModel) {
        self.makeViewModel = makeViewModel
        Self.current = self
        // 刷新发现无痕会话已在服务端销毁：关闭其 tab，让消息列表联动
        NotificationCenter.default.publisher(for: .conversationsGone)
            .receive(on: DispatchQueue.main)
            .sink { [weak self] note in
                guard let ids = note.userInfo?["ids"] as? [String] else { return }
                Task { @MainActor in self?.handleConversationsGone(ids) }
            }
            .store(in: &cancellables)
    }

    var currentTab: ChatTab? {
        tabs.first { $0.id == currentTabID }
    }

    var currentConversationId: String? {
        currentTab?.conversationId
    }

    /// 会话失效兜底：优先找准备期（乐观气泡 + 已解析 image id）的 tab，
    /// 否则切过 tab 后 `currentTab` 不是那一轮，未发内容会丢。
    func firstPreparingViewModel() -> ChatViewModel? {
        tabs.first(where: { $0.viewModel.isPreparingTurn })?.viewModel
    }

    var canGoBack: Bool { historyIndex > 0 }
    var canGoForward: Bool { historyIndex >= 0 && historyIndex < history.count - 1 }

    /// 新建聊天：不发消息不在后端创建会话。空 tab 全局最多 1 个，
    /// 重复点击时重置/切换到已有空 tab。
    func newChat() {
        if let tab = currentTab, tab.isBlank {
            resetBlank(tab)
            return
        }
        if let existing = tabs.first(where: { $0.isBlank }) {
            activate(existing)
            resetBlank(existing)
            return
        }
        let vm = makeViewModel()
        wireForkHandler(vm)
        let tab = ChatTab(id: UUID().uuidString, conversationId: nil, title: "新对话", viewModel: vm)
        vm.onEphemeralChanged = { [weak tab] in tab?.isEphemeral = $0 }
        vm.onConversationCreated = { [weak self, weak tab] cid, title in
            self?.handleConversationCreated(cid: cid, title: title, on: tab)
        }
        vm.onConversationGone = { [weak self] cid in
            self?.handleConversationGone(cid)
        }
        vm.onOpenDocument = { id in
            DocumentSelectionCoordinator.shared.openDocument(id: id)
        }
        vm.onOpenArtifact = { id, title in
            ArtifactOpenCoordinator.shared.open(id: id, title: title)
        }
        vm.onOpenBills = {
            SidebarEntryCoordinator.shared.openPanel(.bills)
        }
        vm.onOpenMemory = { id in
            SidebarEntryCoordinator.shared.openMemory(id: id)
        }
        vm.onOpenPerson = { id in
            SidebarEntryCoordinator.shared.openPerson(id: id)
        }
        tabs.append(tab)
        activate(tab)
        resetBlank(tab)
        // 全局语音「新会话」档可以在关窗状态下反复建 tab（没有 UI 去触发 openConversation），
        // 这里必须和 openConversation 一样收口，否则 tab/VM 无界累积
        enforceCacheLimit()
    }

    /// 打开会话：缓存命中则切换恢复；未命中则新建 tab 并加载。切换时会销毁空 tab。
    /// pushHistory=true 表示用户主动切换，写入会话历史（< > 导航）；程序性切换（启动/提醒/回退驱动）传 false。
    /// forkSeed：fork 新会话时在加载成功后预填新 tab 输入框（文字 + 异步取图的已上传附件）。
    func openConversation(id: String, title: String, pushHistory: Bool = false, mode: String? = nil, ephemeral: Bool? = nil, forkSeed: ForkDraftSeed? = nil) async {
        if let existing = tabs.first(where: { $0.conversationId == id }) {
            if let ephemeral { existing.viewModel.seedEphemeral(ephemeral) }
            activate(existing)
            if pushHistory { pushHistoryEntry(id) }
            if let forkSeed {
                await existing.viewModel.applyForkDraftSeed(forkSeed, for: id)
            }
            return
        }
        closeBlankTab()
        let vm = makeViewModel()
        wireForkHandler(vm)
        let tab = ChatTab(id: id, conversationId: id, title: title, viewModel: vm, isEphemeral: ephemeral ?? false)
        vm.onConversationCreated = { [weak self, weak tab] cid, title in
            self?.handleConversationCreated(cid: cid, title: title, on: tab)
        }
        vm.onConversationGone = { [weak self] cid in
            self?.handleConversationGone(cid)
        }
        vm.onOpenDocument = { id in
            DocumentSelectionCoordinator.shared.openDocument(id: id)
        }
        vm.onOpenArtifact = { id, title in
            ArtifactOpenCoordinator.shared.open(id: id, title: title)
        }
        vm.onOpenBills = {
            SidebarEntryCoordinator.shared.openPanel(.bills)
        }
        vm.onOpenMemory = { id in
            SidebarEntryCoordinator.shared.openMemory(id: id)
        }
        vm.onOpenPerson = { id in
            SidebarEntryCoordinator.shared.openPerson(id: id)
        }
        vm.onEphemeralChanged = { [weak tab] in tab?.isEphemeral = $0 }
        tabs.append(tab)
        activate(tab)
        if pushHistory { pushHistoryEntry(id) }
        vm.seedEphemeral(ephemeral ?? false)
        let loaded = await vm.loadConversation(id: id, title: title, mode: mode)
        if loaded, let forkSeed {
            await vm.applyForkDraftSeed(forkSeed, for: id)
        }
        enforceCacheLimit()
    }

    /// 回退到上一个会话（< 按钮）；切换不入历史（防重入）
    func goBackHistory() async {
        guard canGoBack else { return }
        historyIndex -= 1
        await switchToHistoryEntry()
    }

    /// 前进到下一个会话（> 按钮）；切换不入历史（防重入）
    func goForwardHistory() async {
        guard canGoForward else { return }
        historyIndex += 1
        await switchToHistoryEntry()
    }

    /// 关闭指定会话 tab（删除会话后调用）。若关闭的是当前 tab，
    /// 自动切到最近访问的其他 tab，没有则开一个空 tab。
    func close(conversationId: String) {
        guard let idx = tabs.firstIndex(where: { $0.conversationId == conversationId }) else { return }
        let tab = tabs[idx]
        tab.viewModel.stopStreaming()
        tabs.remove(at: idx)
        // 从会话历史清理
        if let hidx = history.firstIndex(of: conversationId) {
            history.remove(at: hidx)
            if historyIndex > hidx { historyIndex -= 1 }
            if history.isEmpty { historyIndex = -1 }
        }
        if currentTabID == tab.id {
            if let next = tabs.sorted(by: { $0.lastAccessedAt > $1.lastAccessedAt }).first {
                activate(next)
            } else {
                currentTabID = nil
                newChat()
            }
        }
    }

    // MARK: - Private

    /// 写入历史：截断前进分支 + 去重（同会话移到栈顶）
    private func pushHistoryEntry(_ id: String) {
        if historyIndex < history.count - 1 {
            history.removeSubrange((historyIndex + 1)..<history.count)
        }
        history.removeAll { $0 == id }
        history.append(id)
        historyIndex = history.count - 1
    }

    /// 切换到历史当前位置对应的会话（不入历史）
    private func switchToHistoryEntry() async {
        guard historyIndex >= 0, historyIndex < history.count else { return }
        let id = history[historyIndex]
        // 软失效自愈：LRU 淘汰的会话会重新加载；删除的会话会被 close 清理不会出现在历史
        await openConversation(id: id, title: currentTab?.title ?? "", pushHistory: false)
    }

    private func activate(_ tab: ChatTab) {
        tab.lastAccessedAt = Date()
        currentTabID = tab.id
    }

    private func resetBlank(_ tab: ChatTab) {
        tab.viewModel.resetForNewChat()
        tab.title = "新对话"
        tab.lastAccessedAt = Date()
    }

    private func closeBlankTab() {
        guard let idx = tabs.firstIndex(where: { $0.isBlank }) else { return }
        let tab = tabs[idx]
        if currentTabID == tab.id {
            currentTabID = nil
        }
        tab.viewModel.stopStreaming()
        tab.viewModel.flushDraft() // 别丢最后 0.4s 的字；空白 tab 的草稿下次开新对话时回填
        tabs.remove(at: idx)
    }

    /// 分叉成功：打开新会话 tab（保留源 tab；列表刷新走通知），加载成功后预填输入框种子。
    private func wireForkHandler(_ vm: ChatViewModel) {
        vm.onForkedConversation = { [weak self] conv, seed in
            Task { @MainActor in
                guard let self else { return }
                await self.openConversation(id: conv.id, title: conv.title, pushHistory: false,
                                            mode: conv.mode, ephemeral: conv.ephemeral == true,
                                            forkSeed: seed)
            }
        }
    }

    private func handleConversationCreated(cid: String, title: String?, on tab: ChatTab?) {
        // 按 VM 找回自己的 tab：切 tab 后 currentTab 已不是新建会话的那个，
        // 按 currentTab 会把新 id 挂到别的空 tab 上。
        guard let tab, tab.conversationId == nil else { return }
        tab.conversationId = cid
        if let t = title, !t.isEmpty {
            tab.title = t
        }
        NotificationCenter.default.post(name: .conversationListNeedsRefresh, object: nil)
    }

    /// 会话在服务端已消失（如无痕会话被销毁）：静默关闭对应 tab（复用 close 的自动切换逻辑）、
    /// 通知会话列表本地移除该条。不弹提示（销毁是预期行为）。
    private func handleConversationGone(_ cid: String) {
        guard !cid.isEmpty else { return }
        LogBuffer.shared.warning("ChatTabManager: conversation gone, closing tab cid=\(cid)")
        close(conversationId: cid)
        NotificationCenter.default.post(name: .conversationRemoved, object: nil, userInfo: ["id": cid])
    }

    /// 批量：刷新发现无痕会话已销毁。只关闭仍开着的 tab（已被 404 路径关掉的静默跳过）。
    private func handleConversationsGone(_ ids: [String]) {
        let open = Set(tabs.compactMap { $0.conversationId })
        let hits = ids.filter { open.contains($0) }
        guard !hits.isEmpty else { return }
        LogBuffer.shared.warning("ChatTabManager: conversations gone, closing tabs: \(hits)")
        for id in hits {
            close(conversationId: id)
        }
    }

    private func enforceCacheLimit() {
        while tabs.count > maxCachedTabs {
            guard let victim = tabs.filter({ !$0.isBlank && !$0.viewModel.isTurnActive })
                .min(by: { $0.lastAccessedAt < $1.lastAccessedAt }),
                let idx = tabs.firstIndex(where: { $0.id == victim.id }),
                victim.id != currentTabID
            else { break }
            victim.viewModel.stopStreaming()
            victim.viewModel.flushDraft() // 淘汰前落盘，重新打开时草稿能回填
            tabs.remove(at: idx)
        }
    }
}
