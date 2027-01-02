import Foundation

/// 右栏详情 tab 激活回源的纯逻辑（无 SwiftUI / APIClient 依赖）。
/// 视图与 coordinator 只管 IO 与装配；判定边界在这里，由 `Tests/RightSidebarRefreshCoreTests` 钉住。

// MARK: - 可见性

/// 统一「这个 tab 现在是否显示」：单栏看激活项，分屏看左右两窗格的显示项。
enum RightSidebarDisplay {
    static func isDisplayed(
        tabID: String,
        isSplit: Bool,
        activeTabID: String?,
        leftDisplayID: String?,
        rightDisplayID: String?
    ) -> Bool {
        if isSplit {
            return leftDisplayID == tabID || rightDisplayID == tabID
        }
        return activeTabID == tabID
    }
}

// MARK: - 文档刷新 token

struct DocumentRefreshToken: Equatable {
    let id: String
    let seq: Int
}

enum DocumentRefreshRawOutcome: Equatable {
    case success
    case notFound
    case failure
}

/// 纯枚举裁决，不带 `Document` 载荷（VM 层按 verdict 装配返回给调用方的 outcome）。
enum DocumentRefreshVerdict: Equatable {
    case updated
    case deleted
    case failed
    case superseded
}

/// 同 id 多次刷新按 token 裁决：最后发起的请求胜出，旧响应一律 `.superseded`。
struct DocumentRefreshGate {
    private var seq = 0
    private var latestByID: [String: Int] = [:]

    mutating func begin(id: String) -> DocumentRefreshToken {
        seq += 1
        latestByID[id] = seq
        return DocumentRefreshToken(id: id, seq: seq)
    }

    func isLatest(_ token: DocumentRefreshToken) -> Bool {
        latestByID[token.id] == token.seq
    }

    func resolve(token: DocumentRefreshToken, rawOutcome: DocumentRefreshRawOutcome) -> DocumentRefreshVerdict {
        guard isLatest(token) else { return .superseded }
        switch rawOutcome {
        case .success: return .updated
        case .notFound: return .deleted
        case .failure: return .failed
        }
    }
}

// MARK: - 文档写回守卫

enum DocumentReloadGuard {
    /// 只有当前 `openDocument` 仍是发起时那一篇才允许写回（防旧响应误写 / 旧 404 误清）。
    static func shouldApply(requestedID: String, currentID: String?) -> Bool {
        currentID == requestedID
    }
}

// MARK: - 文档提示去重

enum DocumentRefreshNoticeKind: Hashable {
    case deleted
    case failed
}

struct DocumentNoticeGate {
    private struct Key: Hashable {
        let id: String
        let kind: DocumentRefreshNoticeKind
    }

    private var notified: Set<Key> = []

    /// 同 id 同 kind 只返回一次 true（反复切走切回也只提示一次）。
    mutating func shouldNotify(id: String, kind: DocumentRefreshNoticeKind) -> Bool {
        let key = Key(id: id, kind: kind)
        guard !notified.contains(key) else { return false }
        notified.insert(key)
        return true
    }

    /// `.updated` 成功后重置该 id 的提示记录（下次失败还能再提示）。
    mutating func clear(id: String) {
        notified = notified.filter { $0.id != id }
    }
}

// MARK: - 灵阅 per-id 重载合并

/// 每 id 同时在飞最多一个 run；epoch 独立单调递增、`cancel` 不回拨也不清计数。
struct ReloadCoalescer<ID: Hashable> {
    struct Token: Equatable {
        let id: ID
        let epoch: Int
    }

    private var epochCounter = 0
    private var active: [ID: Int] = [:]
    private var pending: Set<ID> = []

    /// 无在飞则发新 token；在飞时按 `rerunIfBusy` 决定是否记 pending，返回 nil。
    mutating func request(_ id: ID, rerunIfBusy: Bool) -> Token? {
        if active[id] != nil {
            if rerunIfBusy { pending.insert(id) }
            return nil
        }
        epochCounter += 1
        active[id] = epochCounter
        return Token(id: id, epoch: epochCounter)
    }

    func isActive(_ token: Token) -> Bool {
        active[token.id] == token.epoch
    }

    /// token 仍 active 时：有 pending 消费并返回 true（同一 run 续跑），否则清 active 返回 false。
    /// token 已失效（被 cancel / 顶替）直接返回 false 且不改状态。
    mutating func finish(_ token: Token) -> Bool {
        guard active[token.id] == token.epoch else { return false }
        if pending.remove(token.id) != nil { return true }
        active.removeValue(forKey: token.id)
        return false
    }

    /// 按 id 取消（关 tab / 终止）：清 active + pending，使旧 token 失效；epochCounter 不动。
    mutating func cancel(_ id: ID) {
        active.removeValue(forKey: id)
        pending.remove(id)
    }

    /// 按 token 取消（loop 内 404 / tab 消失）：仅当 token 仍 active 才清，防旧 loop 误删新 run。
    @discardableResult
    mutating func cancel(_ token: Token) -> Bool {
        guard active[token.id] == token.epoch else { return false }
        active.removeValue(forKey: token.id)
        pending.remove(token.id)
        return true
    }
}

/// 灵阅入口：决定首轮 mode；所有续跑轮恒 `.reload`。
enum ArtifactReloadMode: Equatable {
    case initial
    case reload
}

enum ArtifactReloadEntry: Equatable {
    case open
    case event
    case activation
}

enum ArtifactReloadModeRule {
    static func mode(entry: ArtifactReloadEntry, round: Int) -> ArtifactReloadMode {
        if round == 0, entry == .open { return .initial }
        return .reload
    }
}

/// 仅打开 / 事件带标题时写入；每轮 `take` 取走并清掉，激活回源不写（不改 tab 标题）。
struct ReloadTitleStore<ID: Hashable> {
    private var titles: [ID: String] = [:]

    mutating func set(_ id: ID, title: String) {
        titles[id] = title
    }

    mutating func take(_ id: ID) -> String? {
        titles.removeValue(forKey: id)
    }

    mutating func clear(_ id: ID) {
        titles.removeValue(forKey: id)
    }
}

/// `explicitTitle == nil`（激活回源）时回落到当前 tab 标题，且不调用 `updateTabTitle`。
func displayTitle(explicit: String?, tabTitle: String) -> String {
    explicit ?? tabTitle
}
