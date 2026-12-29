import Combine
import Foundation

@MainActor
class PersonViewModel: ObservableObject {
    @Published var people: [AppPerson] = []
    @Published var isLoading = false
    @Published var isLoadingMore = false
    /// 只承载列表错误：PageContainer 会据此整页换成错误态，分页/详情失败不能写这里。
    @Published var errorMessage: String?

    @Published var detail: AppPersonDetail?
    @Published var isLoadingDetail = false
    @Published var detailErrorMessage: String?
    @Published var isLoadingMoreFacts = false
    @Published var factsMoreError: String?

    /// 聊天人物卡点击后写入要打开的人物 id，由人物列表页消费。
    @Published var pendingOpenPerson: String?

    private let apiClient: APIClient
    private var total = 0
    private var listRequestToken = 0
    private var loadMoreToken = 0
    private var detailRequestToken = 0

    init(apiClient: APIClient) {
        self.apiClient = apiClient
    }

    func load() async {
        listRequestToken += 1
        let token = listRequestToken
        loadMoreToken += 1
        isLoadingMore = false
        isLoading = true
        errorMessage = nil
        defer {
            if token == listRequestToken { isLoading = false }
        }
        do {
            let resp = try await apiClient.listPersons()
            guard token == listRequestToken, !Task.isCancelled else { return }
            people = resp.items
            total = resp.total
        } catch {
            guard token == listRequestToken, !Task.isCancelled else { return }
            LogBuffer.shared.error("PersonViewModel.load: \(error)")
            errorMessage = error.localizedDescription
        }
    }

    func loadMore() async {
        guard !isLoading, people.count < total, !isLoadingMore else { return }
        let listToken = listRequestToken
        loadMoreToken += 1
        let token = loadMoreToken
        isLoadingMore = true
        defer {
            if token == loadMoreToken { isLoadingMore = false }
        }
        do {
            // 用当前条数当 offset：失败不推进，避免下次跳过一整页。
            let resp = try await apiClient.listPersons(offset: people.count)
            guard token == loadMoreToken, listToken == listRequestToken, !Task.isCancelled else { return }
            let existing = Set(people.map(\.id))
            people.append(contentsOf: resp.items.filter { !existing.contains($0.id) })
            total = resp.total
        } catch {
            guard token == loadMoreToken, listToken == listRequestToken, !Task.isCancelled else { return }
            LogBuffer.shared.error("PersonViewModel.loadMore: \(error)")
        }
    }

    /// 换人拉详情：清空全部详情/事实状态后拉第一页 facts。
    func loadDetail(id: String) async {
        detailRequestToken += 1
        let token = detailRequestToken
        detail = nil
        detailErrorMessage = nil
        factsMoreError = nil
        isLoadingMoreFacts = false
        isLoadingDetail = true
        defer {
            if token == detailRequestToken { isLoadingDetail = false }
        }
        do {
            let loaded = try await apiClient.getPerson(id: id)
            guard token == detailRequestToken, !Task.isCancelled else { return }
            detail = loaded
        } catch {
            guard token == detailRequestToken, !Task.isCancelled else { return }
            LogBuffer.shared.error("PersonViewModel.loadDetail: \(error)")
            detailErrorMessage = error.localizedDescription
        }
    }

    /// 追加更多事实：只对同一个人生效，防双击；失败不重置已加载内容。
    func loadMoreFacts(id: String) async {
        guard let current = detail, current.id == id, !isLoadingMoreFacts,
              current.factTotal > current.facts.count else { return }
        let token = detailRequestToken
        isLoadingMoreFacts = true
        factsMoreError = nil
        defer {
            if token == detailRequestToken { isLoadingMoreFacts = false }
        }
        do {
            let page = try await apiClient.getPerson(id: id, factsOffset: current.facts.count)
            guard token == detailRequestToken, let latest = detail,
                  latest.id == id, !Task.isCancelled else { return }
            let existing = Set(latest.facts.map(\.id))
            var merged = latest
            merged.facts.append(contentsOf: page.facts.filter { !existing.contains($0.id) })
            merged.factTotal = page.factTotal
            detail = merged
        } catch {
            guard token == detailRequestToken, !Task.isCancelled else { return }
            LogBuffer.shared.error("PersonViewModel.loadMoreFacts: \(error)")
            factsMoreError = error.localizedDescription
        }
    }
}
