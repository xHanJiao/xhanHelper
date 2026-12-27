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

    private init() {}

    /// 用服务端最新 pending 列表刷新；只对新出现的投递弹卡（每进程每个投递只弹一次，重启可再弹）。
    func updatePending(_ items: [ProactiveDeliveryItem]) {
        pendingItems = items
        let currentIDs = Set(items.map(\.id))
        shownIDs.formIntersection(currentIDs)
        let stale = activeNoticeIDs.subtracting(currentIDs)
        if !stale.isEmpty {
            activeNoticeIDs.subtract(stale)
            InAppNoticeCenter.shared.remove(ids: Array(stale))
        }
        let newCards = ProactiveInAppCardPlanner.newCards(items: items, shownIDs: shownIDs)
        guard !newCards.isEmpty else { return }
        for item in newCards {
            shownIDs.insert(item.id)
        }
        let notices = newCards.map { item in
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
                }
            )
        }
        activeNoticeIDs.formUnion(newCards.map(\.id))
        InAppNoticeCenter.shared.enqueue(notices)
        LogBuffer.shared.info("[Proactive] in-app cards shown count=\(notices.count) pending=\(items.count)")
    }

    /// 投递已打开（或已不存在）：立刻从待查看/通知卡移除；下一次轮询服务端也会确认。
    func markOpened(ids: [String]) {
        let set = Set(ids)
        guard !set.isEmpty else { return }
        pendingItems.removeAll { set.contains($0.id) }
        activeNoticeIDs.subtract(set)
        InAppNoticeCenter.shared.remove(ids: Array(set))
    }

    func reset() {
        pendingItems = []
        shownIDs.removeAll()
        if !activeNoticeIDs.isEmpty {
            InAppNoticeCenter.shared.remove(ids: Array(activeNoticeIDs))
            activeNoticeIDs.removeAll()
        }
    }
}
