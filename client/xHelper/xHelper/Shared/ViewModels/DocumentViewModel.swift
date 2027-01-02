import Combine
import Foundation
import SwiftUI

enum DocumentBrowseMode: Hashable {
    case list
    case cloud
    /// 回收站：已软删的文档，7 天内可恢复
    case trash
}

/// 文档列表/词云的读者层级开关：仅成品（默认）/ 仅底稿 / 全部。单按钮点击循环。
/// 开关状态**不持久化**——下次进面板回默认，否则默认值形同虚设。
enum DocumentAudienceView: String, CaseIterable, Hashable {
    case finished
    /// `internal` 是 Swift 关键字，case 名用 drafts，rawValue 仍是后端的 "internal"。
    case drafts = "internal"
    case all

    var label: String {
        switch self {
        case .finished: return "成品"
        case .drafts: return "底稿"
        case .all: return "全部"
        }
    }

    /// 循环序：成品 → 底稿 → 全部 → 成品。
    var next: DocumentAudienceView {
        switch self {
        case .finished: return .drafts
        case .drafts: return .all
        case .all: return .finished
        }
    }
}

/// 文档检索目标字段（输入框内多选；至少保留一个）。
/// tag 走精确边界匹配，title/content 走子串匹配（与后端 fields 参数一一对应）。
enum DocumentSearchField: String, CaseIterable, Hashable {
    case title
    case tag
    case content

    var label: String { rawValue }
}

@MainActor
class DocumentViewModel: ObservableObject {
    @Published var documents: [Document] = []
    @Published var tags: [CloudTag] = []
    /// 回收站列表（.trash 模式）。
    @Published var trashDocuments: [Document] = []
    @Published var isLoading = false
    @Published var isLoadingMore = false
    @Published var isTrashLoading = false
    @Published var isLoadingMoreTrash = false
    @Published var errorMessage: String?
    @Published var keyword = ""
    /// 检索目标字段，默认标题+正文（等价于历史行为）。
    @Published var searchFields: Set<DocumentSearchField> = [.title, .content]
    /// 列表模式的后端交集筛选标签（空=不过滤）。
    @Published var activeTags: [String] = []
    /// 读者层级视图：默认只看成品。不持久化（下次进面板回默认）。
    @Published var audienceView: DocumentAudienceView = .finished
    /// 当前档命中的总数（三态按钮显示当前档数量用）。
    @Published var listTotal: Int?

    /// 三态按钮标题：当前档 + 数量（数量未知时只显示档名）。
    var audienceLabel: String {
        guard let n = listTotal else { return audienceView.label }
        return "\(audienceView.label) · \(n)"
    }
    @Published var mode: DocumentBrowseMode = .list
    @Published var minTagCount = 1
    /// 词云本地高亮的搜索词（纯 UI 状态，不参与后端检索）。
    @Published var cloudQuery = ""
    /// 词云 ⌘ 多选的标签集合（纯 UI 状态）。
    @Published var selectedTags: Set<String> = []
    /// 标签共现邻接表：tag → (邻标签 → 共现次数)，来自 /documents/tags 的 edges。
    @Published var cooccurrence: [String: [String: Int]] = [:]
    /// 当前多选交集命中的文档数（服务端 limit=0 只出 total）。
    @Published var resultCount: Int?
    @Published var openDocument: Document?
    /// 列表模式多选下载：进入选择态 + 已勾选文档 id（纯 UI 状态）。
    @Published var isSelectingDocuments = false
    @Published var selectedDocumentIDs: Set<String> = []

    let apiClient: APIClient
    private var offset = 0
    private var hasMore = true
    /// 列表代际：`load()` 自增；`loadMore` / 失败回调发现代际变了就丢弃
    /// （同灵阅，防旧关键词的翻页/错误拼进新一次筛选）。
    private var generation = 0
    private var trashOffset = 0
    private var trashHasMore = true
    /// 最近一次成功拉列表/回收站的时间：面板入口 30s 内重进不再打接口。
    /// 页头刷新走 `loadCurrentMode(force: true)`，筛选/搜索/翻页直走 `load()`，都不受影响。
    private var loadedAt: Date?
    private static let cacheTTL: TimeInterval = 30
    private var countTask: Task<Void, Never>?
    private var refreshGate = DocumentRefreshGate()
    private var noticeGate = DocumentNoticeGate()

    init(apiClient: APIClient) {
        self.apiClient = apiClient
    }

    func search(_ kw: String) async {
        keyword = kw
        await load()
    }

    /// 单击标签：按该标签筛选 → 切列表（清掉词云多选）。
    func selectTag(_ tag: String) async {
        clearSelection()
        activeTags = [tag]
        mode = .list
        await load()
    }

    /// ⌘ 点击标签：切换多选（留在词云），并刷新交集篇数。
    func toggleSelect(_ tag: String) {
        if selectedTags.contains(tag) {
            selectedTags.remove(tag)
        } else {
            selectedTags.insert(tag)
        }
        scheduleResultCount()
    }

    /// 清空词云多选（不动列表筛选）。
    func clearSelection() {
        countTask?.cancel()
        selectedTags.removeAll()
        resultCount = nil
    }

    // MARK: - 列表多选下载

    /// 进入多选下载态（清空上次勾选）。
    func enterDocumentSelection() {
        selectedDocumentIDs.removeAll()
        isSelectingDocuments = true
    }

    /// 退出多选下载态并清空勾选。
    func exitDocumentSelection() {
        isSelectingDocuments = false
        selectedDocumentIDs.removeAll()
    }

    /// 勾选 / 取消勾选一篇文档。
    func toggleDocumentSelection(_ id: String) {
        if selectedDocumentIDs.contains(id) {
            selectedDocumentIDs.remove(id)
        } else {
            selectedDocumentIDs.insert(id)
        }
    }

    /// 查看多选交集：切列表模式按所选标签交集筛选。
    func filterBySelection() async {
        guard !selectedTags.isEmpty else { return }
        activeTags = selectedTags.sorted()
        mode = .list
        await load()
    }

    /// 清除列表标签筛选：回词云并清空多选。
    func clearFilter() async {
        clearSelection()
        activeTags = []
        mode = .cloud
        await load()
    }

    /// 直接共现邻居（1 跳）**交集**：与**全部**已选标签都同篇出现过的标签，剔除已选项。
    /// 与筛选的「越选越少」一致——每个候选再选下去都还能继续收敛。
    /// ponytail: 邻接交集是成对共现的近似（两两共现 ≠ 同篇全共现），作候选提示够用，真实篇数以服务端交集查询为准。
    func neighbors(of selected: Set<String>) -> Set<String> {
        guard let first = selected.first else { return [] }
        var out = Set((cooccurrence[first] ?? [:]).keys)
        for tag in selected.dropFirst() {
            out.formIntersection((cooccurrence[tag] ?? [:]).keys)
        }
        out.subtract(selected)
        return out
    }

    private func scheduleResultCount() {
        countTask?.cancel()
        guard !selectedTags.isEmpty else {
            resultCount = nil
            return
        }
        let tags = selectedTags.sorted()
        countTask = Task { [weak self] in
            guard let self else { return }
            do {
                let n = try await self.apiClient.documentCount(tags: tags, audience: self.audienceView.rawValue)
                if !Task.isCancelled { self.resultCount = n }
            } catch {
                LogBuffer.shared.error("DocumentViewModel.resultCount: \(error)")
                if !Task.isCancelled { self.resultCount = nil }
            }
        }
    }

    private func buildGraph(_ edges: [TagEdge]) {
        var adj: [String: [String: Int]] = [:]
        for e in edges {
            adj[e.a, default: [:]][e.b] = e.count
            adj[e.b, default: [:]][e.a] = e.count
        }
        cooccurrence = adj
    }

    /// 缓存还新鲜（30s 内成功拉过、且没有错误态）：面板入口直接放行、连闸门都不用等。
    var isFresh: Bool {
        guard errorMessage == nil, let loadedAt else { return false }
        return Date().timeIntervalSince(loadedAt) < Self.cacheTTL
    }

    /// 聊天可能刚写过文档：让下次进面板不吃 30s 缓存。正开着的面板不重拉（会重置分页/筛选）。
    func invalidateCache() { loadedAt = nil }

    /// 按当前模式加载（进入面板 / 刷新时用）。`force = false` 时 30s 内重进吃上一次的结果；
    /// 页头刷新必须传 `true`（用户点刷新就是要求回源）。
    func loadCurrentMode(force: Bool = false) async {
        if !force, isFresh { return }
        if mode == .trash {
            await loadTrash()
        } else {
            await load()
        }
    }

    func loadTrash() async {
        isTrashLoading = true
        errorMessage = nil
        trashOffset = 0
        trashHasMore = true
        do {
            let resp = try await apiClient.listTrashDocuments()
            trashDocuments = resp.documents
            trashHasMore = resp.documents.count >= 24
        } catch {
            LogBuffer.shared.error("DocumentViewModel.loadTrash: \(error)")
            errorMessage = error.localizedDescription
        }
        isTrashLoading = false
        if errorMessage == nil, !Task.isCancelled { loadedAt = Date() }
    }

    func loadMoreTrash() async {
        guard trashHasMore, !isLoadingMoreTrash else { return }
        isLoadingMoreTrash = true
        trashOffset += 24
        do {
            let resp = try await apiClient.listTrashDocuments(offset: trashOffset)
            trashDocuments.append(contentsOf: resp.documents)
            trashHasMore = resp.documents.count >= 24
        } catch {
            LogBuffer.shared.error("DocumentViewModel.loadMoreTrash: \(error)")
            errorMessage = error.localizedDescription
        }
        isLoadingMoreTrash = false
    }

    /// 从回收站恢复：成功后就地移出回收站列表。
    func restore(_ doc: Document) async {
        do {
            try await apiClient.restoreDocument(id: doc.id)
        } catch {
            LogBuffer.shared.error("DocumentViewModel.restore: \(error)")
            ToastCenter.shared.show("恢复失败：\(error.localizedDescription)")
            return
        }
        trashDocuments.removeAll { $0.id == doc.id }
        ToastCenter.shared.show("已恢复")
    }

    /// 全部恢复回收站文档。
    func restoreAll() async {
        do {
            try await apiClient.restoreAllTrashDocuments()
        } catch {
            LogBuffer.shared.error("DocumentViewModel.restoreAll: \(error)")
            ToastCenter.shared.show("全部恢复失败：\(error.localizedDescription)")
            return
        }
        trashDocuments.removeAll()
        ToastCenter.shared.show("已全部恢复")
    }

    /// 永久删除回收站全部文档（不可恢复）。
    func purgeAll() async {
        do {
            try await apiClient.purgeAllTrashDocuments()
        } catch {
            LogBuffer.shared.error("DocumentViewModel.purgeAll: \(error)")
            ToastCenter.shared.show("清空失败：\(error.localizedDescription)")
            return
        }
        trashDocuments.removeAll()
        ToastCenter.shared.show("回收站已清空")
    }

    func load() async {
        generation += 1
        let gen = generation
        isLoading = true
        errorMessage = nil
        offset = 0
        hasMore = true
        do {
            let resp = try await apiClient.listDocuments(
                tags: activeTags,
                keyword: keyword.isEmpty ? nil : keyword,
                fields: searchFields,
                audience: audienceView.rawValue
            )
            // 更晚的一次 load 已经接管：旧响应作废（也不动 isLoading，归最新那次收尾）
            guard gen == generation else { return }
            documents = resp.documents
            listTotal = resp.total
            hasMore = resp.documents.count >= 24
            let tagResp = try await apiClient.listDocumentTags(audience: audienceView.rawValue)
            guard gen == generation else { return }
            tags = tagResp.tags
            buildGraph(tagResp.edges)
            minTagCount = min(minTagCount, max(1, tags.first?.count ?? 1))
        } catch {
            // 旧一次请求的失败不能污染新一次列表
            guard gen == generation else { return }
            LogBuffer.shared.error("DocumentViewModel.load: \(error)")
            errorMessage = error.localizedDescription
        }
        guard gen == generation else { return }
        isLoading = false
        // 被取消的那次不算成功，别给它打 30s 缓存戳（否则重进面板拿到的还是空列表）
        if errorMessage == nil, !Task.isCancelled { loadedAt = Date() }
    }

    /// 详情正文刷新结果：只做请求与 token 判定，不直接 toast、不改 `openDocument`。
    enum DocumentRefreshOutcome {
        case updated(Document)
        case deleted
        case failed(message: String)
        case superseded
    }

    /// 按 id 拉一次最新正文；同 id 后发起者胜出，旧响应一律 `.superseded`。
    /// 提示与写回由调用方在守卫/可见性检查后处理（`presentRefreshNotice` / `DocumentReloadGuard`）。
    func refreshDocument(id: String) async -> DocumentRefreshOutcome {
        let token = refreshGate.begin(id: id)
        do {
            let doc = try await apiClient.getDocument(id: id)
            guard refreshGate.resolve(token: token, rawOutcome: .success) == .updated else {
                return .superseded
            }
            return .updated(doc)
        } catch {
            let raw: DocumentRefreshRawOutcome = (error as NSError).code == 404 ? .notFound : .failure
            switch refreshGate.resolve(token: token, rawOutcome: raw) {
            case .deleted:
                LogBuffer.shared.error("DocumentViewModel.refreshDocument(\(id)): \(error)")
                return .deleted
            case .failed:
                LogBuffer.shared.error("DocumentViewModel.refreshDocument(\(id)): \(error)")
                return .failed(message: error.localizedDescription)
            case .updated, .superseded:
                return .superseded
            }
        }
    }

    /// 同一 id 同一 kind 只提示一次（`.deleted` / `.failed`）；调用方负责只在通过守卫/可见时调用。
    func presentRefreshNotice(id: String, kind: DocumentRefreshNoticeKind, message: String) {
        guard noticeGate.shouldNotify(id: id, kind: kind) else { return }
        switch kind {
        case .deleted:
            ToastCenter.shared.show("文档不存在或已删除")
        case .failed:
            ToastCenter.shared.show("刷新失败：\(message)")
        }
    }

    /// `.updated` 成功后重置该 id 的提示记录。
    func clearRefreshNotice(id: String) {
        noticeGate.clear(id: id)
    }

    /// 刷新当前打开的详情文档（轮末 / 回前台 / 划线发现过旧）。
    /// 取消全局单飞：多条通知同刻到达时靠 token「后发起者胜出」，不吞别的文档的刷新。
    func reloadOpenDocument() async {
        guard let id = openDocument?.id else { return }
        let outcome = await refreshDocument(id: id)
        guard DocumentReloadGuard.shouldApply(requestedID: id, currentID: openDocument?.id) else { return }
        switch outcome {
        case .updated(let fresh):
            openDocument = fresh
            clearRefreshNotice(id: id)
        case .deleted:
            presentRefreshNotice(id: id, kind: .deleted, message: "")
            openDocument = nil
            if DocumentSelectionCoordinator.shared.selectedDocument?.id == id {
                DocumentSelectionCoordinator.shared.deselect()
            }
        case .failed(let message):
            presentRefreshNotice(id: id, kind: .failed, message: message)
        case .superseded:
            break
        }
    }

    /// 删除文档：软删（后端移入回收站，7 天内可恢复）。列表就地移除、不重置分页与滚动。
    /// ponytail: 标签词云计数不就地扣减，下次 load() 时刷新。
    func delete(_ doc: Document) async {
        do {
            try await apiClient.deleteDocument(id: doc.id)
        } catch {
            guard (error as NSError).code == 404 else {
                LogBuffer.shared.error("DocumentViewModel.delete: \(error)")
                ToastCenter.shared.show("删除失败：\(error.localizedDescription)")
                return
            }
        }
        documents.removeAll { $0.id == doc.id }
        selectedDocumentIDs.remove(doc.id)
        if openDocument?.id == doc.id { openDocument = nil }
        ToastCenter.shared.show("已移入回收站")
    }

    /// 批量删除所选文档：循环单篇接口（个人规模够用，量大再上批量端点）。
    /// 404 视为已删；非 404 失败的服务端没删掉，留在列表里（别假装成功）。
    /// 全成功弹一次「已移入回收站 N 篇」，否则「已移入回收站 x/N 篇，其余失败」。
    func deleteSelected() async {
        let ids = selectedDocumentIDs
        guard !ids.isEmpty else { return }
        var deleted = Set<String>()
        for id in ids {
            do {
                try await apiClient.deleteDocument(id: id)
                deleted.insert(id)
            } catch {
                if (error as NSError).code == 404 {
                    deleted.insert(id) // 已不存在 = 删成功
                } else {
                    LogBuffer.shared.error("DocumentViewModel.deleteSelected(\(id)): \(error)")
                }
            }
        }
        documents.removeAll { deleted.contains($0.id) }
        if let openID = openDocument?.id, deleted.contains(openID) { openDocument = nil }
        selectedDocumentIDs.removeAll()
        isSelectingDocuments = false
        ToastCenter.shared.show(deleted.count == ids.count
            ? "已移入回收站 \(deleted.count) 篇"
            : "已移入回收站 \(deleted.count)/\(ids.count) 篇，其余失败")
    }

    func loadMore() async {
        guard hasMore, !isLoadingMore else { return }
        isLoadingMore = true
        defer { isLoadingMore = false }
        let gen = generation
        offset += 24
        do {
            let resp = try await apiClient.listDocuments(
                tags: activeTags,
                keyword: keyword.isEmpty ? nil : keyword,
                fields: searchFields,
                audience: audienceView.rawValue,
                offset: offset
            )
            // 翻页期间换了关键词/标签：旧筛选的第二页属于上一份列表，丢掉
            guard gen == generation else { return }
            documents.append(contentsOf: resp.documents)
            hasMore = resp.documents.count >= 24
        } catch {
            guard gen == generation else { return }
            LogBuffer.shared.error("DocumentViewModel.loadMore: \(error)")
            errorMessage = error.localizedDescription
        }
    }
}
