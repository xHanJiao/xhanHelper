import Foundation
import Combine

/// 主动任务投递的应用内待查看中心（仅未来/系统通知之外的兜底出口）。
/// 由 `ProactiveClientService` 每轮 pending-deliveries 刷新；待查看列表驱动右栏首页入口，
/// 新投递映射成通用 `InAppNotice` 交给 `InAppNoticeCenter` 展示。
@MainActor
final class ProactivePendingCenter: ObservableObject {
    static let shared = ProactivePendingCenter()

    /// 服务端当前 pending 的全部投递（驱动右栏首页「待查看 N」）。
    @Published private(set) var pendingItems: [ProactiveDeliveryItem] = []

    private var shownIDs: Set<String> = []
    private var activeNoticeIDs: Set<String> = []
    private var dismissingIDs: Set<String> = []
    private var dismissHandler: (([String]) async throws -> Void)?

    private init() {}

    /// 登录/停服时注入当前凭据下的 dismiss 调用；nil 时手动关闭只做本地降级。
    func configureDismiss(_ handler: (([String]) async throws -> Void)?) {
        dismissHandler = handler
    }

    /// 用服务端最新 pending 列表刷新；只对新出现的投递弹卡（每进程每个投递只弹一次，重启可再弹）。
    func updatePending(_ items: [ProactiveDeliveryItem]) {
        let visible = items.filter { !dismissingIDs.contains($0.id) }
        pendingItems = visible
        let currentIDs = Set(visible.map(\.id))
        shownIDs.formIntersection(currentIDs)
        let stale = activeNoticeIDs.subtracting(currentIDs)
        if !stale.isEmpty {
            activeNoticeIDs.subtract(stale)
            InAppNoticeCenter.shared.remove(ids: Array(stale))
        }
        let newCards = ProactiveInAppCardPlanner.newCards(items: visible, shownIDs: shownIDs)
        guard !newCards.isEmpty else { return }
        for item in newCards {
            shownIDs.insert(item.id)
        }
        let notices = newCards.map(makeNotice)
        activeNoticeIDs.formUnion(newCards.map(\.id))
        InAppNoticeCenter.shared.enqueue(notices)
        LogBuffer.shared.info("[Proactive] in-app cards shown count=\(notices.count) pending=\(visible.count)")
    }

    /// 首页「待查看 N」点击：不打开会话，只用当前 pending 重新弹出卡片列表（多条直接展开）。
    func showPendingCards() {
        let items = pendingItems
        guard !items.isEmpty else { return }
        let notices = items.map(makeNotice)
        InAppNoticeCenter.shared.reset()
        activeNoticeIDs = Set(items.map(\.id))
        shownIDs.formUnion(items.map(\.id))
        InAppNoticeCenter.shared.enqueue(notices)
        if notices.count > 1 {
            InAppNoticeCenter.shared.expand()
        }
        LogBuffer.shared.info("[Proactive] in-app cards reshown count=\(notices.count)")
    }

    /// 投递已打开（或已不存在）：立刻从待查看/通知卡移除；下一次轮询服务端也会确认。
    func markOpened(ids: [String]) {
        let set = Set(ids)
        guard !set.isEmpty else { return }
        pendingItems.removeAll { set.contains($0.id) }
        activeNoticeIDs.subtract(set)
        dismissingIDs.subtract(set)
        InAppNoticeCenter.shared.remove(ids: Array(set))
    }

    /// 卡片 X：立刻从待查看计数/列表移除，并持久化到服务端；失败记日志，下一轮 poll 对齐。
    private func dismissPending(id: String) {
        guard let index = pendingItems.firstIndex(where: { $0.id == id }) else { return }
        let removed = pendingItems.remove(at: index)
        dismissingIDs.insert(id)
        activeNoticeIDs.remove(id)
        InAppNoticeCenter.shared.remove(ids: [id])
        guard let handler = dismissHandler else {
            dismissingIDs.remove(id)
            pendingItems.insert(removed, at: min(index, pendingItems.count))
            LogBuffer.shared.warning("[Proactive] dismiss delivery skipped: service not configured id=\(id)")
            return
        }
        Task { @MainActor [weak self] in
            do {
                try await handler([id])
                self?.dismissingIDs.remove(id)
                LogBuffer.shared.info("[Proactive] delivery dismissed id=\(id)")
            } catch {
                let ns = error as NSError
                let status = ns.domain == "APIClient" ? ns.code : -1
                LogBuffer.shared.warning("[Proactive] dismiss delivery failed id=\(id) status=\(status): \(ns.localizedDescription)")
                guard let self else { return }
                self.dismissingIDs.remove(id)
                if !self.pendingItems.contains(where: { $0.id == id }) {
                    self.pendingItems.insert(removed, at: min(index, self.pendingItems.count))
                }
            }
        }
    }

    func reset() {
        pendingItems = []
        shownIDs.removeAll()
        dismissingIDs.removeAll()
        dismissHandler = nil
        if !activeNoticeIDs.isEmpty {
            InAppNoticeCenter.shared.remove(ids: Array(activeNoticeIDs))
            activeNoticeIDs.removeAll()
        }
    }

    private func makeNotice(for item: ProactiveDeliveryItem) -> InAppNotice {
        InAppNotice(
            id: item.id,
            title: item.inAppDisplayTitle,
            body: item.inAppPreviewBody,
            onOpen: {
                NotificationCenter.default.post(
                    name: .proactiveDeliveryTapped,
                    object: nil,
                    userInfo: ["proactive_delivery_ids": [item.id]]
                )
            },
            onManualDismiss: { [weak self] in
                self?.dismissPending(id: item.id)
            }
        )
    }
}
