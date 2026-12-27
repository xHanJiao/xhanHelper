import Foundation
import Combine

/// 应用内通用通知条目：卡面只管展示；点击行为由生产者通过 `onOpen` 注入，
/// 未来提醒/后台任务等通知直接往 `InAppNoticeCenter` 推，不用改卡片视图。
struct InAppNotice: Identifiable {
    let id: String
    let title: String
    let body: String
    let onOpen: () -> Void
    /// 仅用户手动点 X 时触发（自动收起 / reset / remove 不触发）。
    var onManualDismiss: (() -> Void)? = nil
}

/// 点击卡片外部的处理：展开态收回叠卡，叠卡态隐藏卡片（只清本地展示，不算手动 dismiss）。
enum InAppNoticeOutsideClick: Equatable {
    case none
    case collapse
    case hide
}

/// 展开卡片列表的自定义滚动边界计算（视口固定高度，内容纯 VStack）。
enum InAppNoticeScroll {
    static func maxOffset(contentHeight: CGFloat, viewportHeight: CGFloat) -> CGFloat {
        max(0, contentHeight - viewportHeight)
    }

    static func clamp(_ offset: CGFloat, contentHeight: CGFloat, viewportHeight: CGFloat) -> CGFloat {
        min(max(0, offset), maxOffset(contentHeight: contentHeight, viewportHeight: viewportHeight))
    }
}

/// 应用内通知展示中心：纵向叠卡（折叠最多 3 层，点击展开全部）；15s 自动收起不触发 open；
/// 展开后暂停自动消失，8s 无操作自动收回折叠态并重新计时。
@MainActor
final class InAppNoticeCenter: ObservableObject {
    static let shared = InAppNoticeCenter()

    static let autoDismissSeconds: TimeInterval = 15
    static let expandedAutoCollapseSeconds: TimeInterval = 8
    static let maxStackLayers = 3

    @Published private(set) var notices: [InAppNotice] = []
    @Published private(set) var isExpanded = false

    private let dismissDelay: TimeInterval
    private let collapseDelay: TimeInterval
    private var dismissTask: Task<Void, Never>?
    private var collapseTask: Task<Void, Never>?

    init(
        dismissDelay: TimeInterval = InAppNoticeCenter.autoDismissSeconds,
        collapseDelay: TimeInterval = InAppNoticeCenter.expandedAutoCollapseSeconds
    ) {
        self.dismissDelay = dismissDelay
        self.collapseDelay = collapseDelay
    }

    func enqueue(_ items: [InAppNotice]) {
        var seen = Set(notices.map(\.id))
        let fresh = items.filter { !$0.id.isEmpty && seen.insert($0.id).inserted }
        guard !fresh.isEmpty else { return }
        if notices.isEmpty { isExpanded = false }
        notices.append(contentsOf: fresh)
        if isExpanded {
            scheduleCollapse()
        } else {
            scheduleDismiss()
        }
    }

    /// 用户手动点某张卡的 X：从当前展示移除并触发 onManualDismiss（业务侧决定是否持久 dismiss）。
    func dismiss(id: String) {
        guard let index = notices.firstIndex(where: { $0.id == id }) else { return }
        let notice = notices.remove(at: index)
        settleAfterRemoval()
        notice.onManualDismiss?()
    }

    /// 通知已打开/已失效：从展示移除。
    func remove(ids: [String]) {
        let set = Set(ids)
        guard !set.isEmpty else { return }
        notices.removeAll { set.contains($0.id) }
        settleAfterRemoval()
    }

    private func settleAfterRemoval() {
        if notices.isEmpty {
            finish()
        } else if notices.count <= 1, isExpanded {
            isExpanded = false
            cancelCollapse()
            scheduleDismiss()
        } else if isExpanded {
            scheduleCollapse()
        } else {
            scheduleDismiss()
        }
    }

    func expand() {
        guard notices.count > 1, !isExpanded else { return }
        cancelDismiss()
        isExpanded = true
        scheduleCollapse()
    }

    func collapse() {
        guard isExpanded else { return }
        isExpanded = false
        cancelCollapse()
        scheduleDismiss()
    }

    /// 点击卡片区域外：展开时收回叠卡，收起时隐藏卡片；均不触发 onManualDismiss。
    func outsideClickAction(insideDeck: Bool) -> InAppNoticeOutsideClick {
        guard !insideDeck, !notices.isEmpty else { return .none }
        return isExpanded ? .collapse : .hide
    }

    func handleOutsideClick(insideDeck: Bool) {
        switch outsideClickAction(insideDeck: insideDeck) {
        case .none:
            break
        case .collapse:
            collapse()
        case .hide:
            reset()
        }
    }

    /// 用户与卡片互动（如滚动列表）时重置当前自动收起/消失计时。
    func noteUserInteraction() {
        guard !notices.isEmpty else { return }
        if isExpanded {
            scheduleCollapse()
        } else {
            scheduleDismiss()
        }
    }

    func reset() {
        cancelTimers()
        notices = []
        isExpanded = false
    }

    private func finish() {
        cancelTimers()
        isExpanded = false
    }

    private func cancelDismiss() {
        dismissTask?.cancel()
        dismissTask = nil
    }

    private func cancelCollapse() {
        collapseTask?.cancel()
        collapseTask = nil
    }

    private func cancelTimers() {
        cancelDismiss()
        cancelCollapse()
    }

    private func scheduleDismiss() {
        cancelDismiss()
        let delay = dismissDelay
        dismissTask = Task { @MainActor [weak self] in
            do {
                try await Task.sleep(for: .seconds(delay))
            } catch {
                return
            }
            guard !Task.isCancelled else { return }
            self?.reset()
        }
    }

    private func scheduleCollapse() {
        cancelCollapse()
        let delay = collapseDelay
        collapseTask = Task { @MainActor [weak self] in
            do {
                try await Task.sleep(for: .seconds(delay))
            } catch {
                return
            }
            guard !Task.isCancelled else { return }
            self?.collapse()
        }
    }
}
