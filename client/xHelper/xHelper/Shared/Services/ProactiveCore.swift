import Foundation

// 主动任务（proactive）客户端纯逻辑：grant-only 判定 / 通知分组与脱敏 / pending-tap 队列 / 轮询状态机。
// 与 App 共享同一份源文件，同时镜像进 SwiftPM target `ProactiveCore`（swift test 覆盖）。

struct ProactiveMCPGrant: Codable, Equatable {
    var server: String
    var tools: [String]
}

struct ProactiveGrant: Codable, Equatable {
    var version: Int = 1
    var server: [String: [String]] = [:]
    var mcp: [ProactiveMCPGrant] = []
    var client: [String: [String]] = [:]

    enum CodingKeys: String, CodingKey { case version, server, mcp, client }

    init(version: Int = 1, server: [String: [String]] = [:], mcp: [ProactiveMCPGrant] = [], client: [String: [String]] = [:]) {
        self.version = version
        self.server = server
        self.mcp = mcp
        self.client = client
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        version = (try? c.decode(Int.self, forKey: .version)) ?? 1
        server = (try? c.decode([String: [String]].self, forKey: .server)) ?? [:]
        mcp = (try? c.decode([ProactiveMCPGrant].self, forKey: .mcp)) ?? []
        client = (try? c.decode([String: [String]].self, forKey: .client)) ?? [:]
    }
}

/// grant-only 判定（与 Go `tool.ProactiveGrantAllowsCall` 同一 fixture 判定一致）。
enum ProactiveGrantCore {
    static let baseTools: Set<String> = ["datetime", "calculator", "raw_content"]

    static let defaultAllowedServerFuncs: [String: Set<String>] = [
        "document": ["get_document", "list_documents", "query_documents", "create_document", "update_document", "list_annotations"],
        "html": ["create", "list", "get", "patch"],
        "web": ["search", "fetch"],
        "image": ["list_images", "search_images"],
        "unified_search": ["semantic_search", "keyword_search"],
        "message_search": ["search_by_time", "count_messages", "get_by_ids", "search_by_range"],
        "get_summary": ["get_summary", "query_by_time"],
        "profile": ["get"],
        "event": ["list", "get", "search"],
        "bookkeeping": ["query_bills", "get_bill_by_id", "get_monthly_stats", "get_category_stats", "get_category_options", "get_owner_options"],
    ]

    static let clientAllowlist: [String: Set<String>] = [
        "fs": ["glob", "grep", "read", "write", "edit"],
        "browser": [
            "agent_browser_open", "agent_browser_close", "agent_browser_close_tab", "agent_browser_list_tabs",
            "agent_browser_switch_tab", "agent_browser_read", "agent_browser_snapshot", "agent_browser_get_text",
            "agent_browser_get_value", "agent_browser_get_url", "agent_browser_get_title", "agent_browser_click",
            "agent_browser_click_text", "agent_browser_fill", "agent_browser_type", "agent_browser_press",
            "agent_browser_select", "agent_browser_check", "agent_browser_uncheck", "agent_browser_scroll",
            "agent_browser_wait_for_load", "agent_browser_wait_for_selector", "agent_browser_go_back",
            "agent_browser_go_forward", "agent_browser_get_media_sources", "agent_browser_download",
        ],
    ]

    static let mcpMetaTools: Set<String> = ["list_tools", "search_tools", "describe_tool", "result_read_more"]

    static func splitFlatName(_ flatName: String) -> (tool: String, function: String)? {
        guard let range = flatName.range(of: "__") else { return nil }
        let tool = String(flatName[..<range.lowerBound])
        let fn = String(flatName[range.upperBound...])
        guard !tool.isEmpty, !fn.isEmpty else { return nil }
        return (tool, fn)
    }

    static func allows(tool: String, function: String, arguments: [String: Any], grant: ProactiveGrant) -> Bool {
        if baseTools.contains(tool) { return true }
        if tool == "mcp" {
            guard !grant.mcp.isEmpty else { return false }
            if mcpMetaTools.contains(function) { return true }
            guard function == "call_tool" else { return false }
            guard let server = arguments["server"] as? String, !server.isEmpty,
                  let toolName = arguments["tool"] as? String, !toolName.isEmpty else { return false }
            return grant.mcp.contains { $0.server == server && $0.tools.contains(toolName) }
        }
        if let allow = clientAllowlist[tool] {
            guard allow.contains(function) else { return false }
            return grant.client[tool]?.contains(function) ?? false
        }
        guard defaultAllowedServerFuncs[tool]?.contains(function) == true else { return false }
        return grant.server[tool]?.contains(function) ?? false
    }

    static func allows(flatName: String, arguments: [String: Any], grant: ProactiveGrant) -> Bool {
        guard let (tool, fn) = splitFlatName(flatName) else { return false }
        return allows(tool: tool, function: fn, arguments: arguments, grant: grant)
    }

    /// 客户端执行层判定：允许 or 结构化 permission_denied 原因（永不咨询聊天信任/确认条）。
    static func decide(flatName: String, arguments: [String: Any], grant: ProactiveGrant) -> (allowed: Bool, reason: String?) {
        if allows(flatName: flatName, arguments: arguments, grant: grant) { return (true, nil) }
        if let (tool, fn) = splitFlatName(flatName), baseTools.contains(tool) { return (true, nil) }
        return (false, "permission_denied: \(flatName) 不在本次任务授权清单内")
    }
}

// MARK: - Delivery / notification

struct ProactiveDeliveryItem: Codable, Equatable, Identifiable {
    let id: String
    let kind: String?
    let title: String
    let body: String
    let taskName: String
    let runID: String?
    let createdAt: String?
    let expiresAt: String?

    enum CodingKeys: String, CodingKey {
        case id, kind, title, body
        case taskName = "task_name"
        case runID = "run_id"
        case createdAt = "created_at"
        case expiresAt = "expires_at"
    }

    /// 应用内通知卡标题：投递自带 title 才显示，不造聚合标题。
    var inAppDisplayTitle: String {
        title.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    /// 应用内通知卡正文：摘要级脱敏 + 折叠空白，最多 180 字。
    var inAppPreviewBody: String {
        ProactiveNotificationPlanner.sanitize(body, maxRunes: 180)
    }
}

/// 主动任务通知授权状态（NotificationManager 从 UNUserNotificationCenter 映射，纯逻辑可测）。
enum ProactiveNotifyAuthState: Equatable {
    case notDetermined
    case authorized
    case denied
}

/// 应用内通知卡选择器：每张卡一个投递（一个任务），跳过本次进程已展示过的 id。
/// 折叠态最多叠 3 层由展示层负责；这里一次最多收 50 条，展开时可看到本批全部。
enum ProactiveInAppCardPlanner {
    static let maxBatchCards = 50
    static let maxBodyRunes = 180

    static func newCards(items: [ProactiveDeliveryItem], shownIDs: Set<String>, limit: Int = maxBatchCards) -> [ProactiveDeliveryItem] {
        guard limit > 0 else { return [] }
        return Array(items.filter { item in
            let id = item.id.trimmingCharacters(in: .whitespacesAndNewlines)
            return !id.isEmpty && !shownIDs.contains(item.id)
        }.prefix(limit))
    }
}

struct ProactiveNotificationPlan: Equatable {
    let identifier: String
    let title: String
    let body: String
    let deliveryIDs: [String]
    let isMerged: Bool
}

enum ProactiveNotificationPlanner {
    static let maxBodyRunes = 120
    static let maxMergedSummaryRunes = 36

    /// 同一 App 运行内只对「新出现」的 pending 通知；0 条不发、1 条单发、N 条合并一条。
    static func plan(newItems: [ProactiveDeliveryItem], alreadyNotified: Set<String>) -> ProactiveNotificationPlan? {
        let items = newItems.filter { !alreadyNotified.contains($0.id) && !$0.id.isEmpty }
        if items.isEmpty { return nil }
        if items.count == 1 {
            let d = items[0]
            let title = sanitize(d.title.isEmpty ? d.taskName : d.title, maxRunes: 60)
            let body = sanitize(d.body, maxRunes: maxBodyRunes)
            return ProactiveNotificationPlan(
                identifier: "proactive_\(d.id)",
                title: title.isEmpty ? "主动任务" : title,
                body: body,
                deliveryIDs: [d.id],
                isMerged: false)
        }
        let shown = items.prefix(3).map { d -> String in
            let name = sanitize(d.taskName.isEmpty ? d.title : d.taskName, maxRunes: 24)
            let summary = sanitize(d.body, maxRunes: maxMergedSummaryRunes)
            return "\(name)：\(summary)"
        }
        var lines = Array(shown)
        if items.count > 3 { lines.append("还有 \(items.count - 3) 条") }
        let ids = items.map(\.id)
        return ProactiveNotificationPlan(
            identifier: "proactive_batch_\(items.count)_\(ids[0])",
            title: "主动任务有 \(items.count) 条更新",
            body: lines.joined(separator: "\n"),
            deliveryIDs: ids,
            isMerged: true)
    }

    /// 通知正文只放摘要级：折叠空白、脱敏凭据样串、按 rune 截断。
    static func sanitize(_ text: String, maxRunes: Int) -> String {
        var s = text.replacingOccurrences(of: "\r\n", with: " ").replacingOccurrences(of: "\n", with: " ")
        s = s.replacingOccurrences(of: "\t", with: " ")
        s = s.replacingOccurrences(of: " +", with: " ", options: .regularExpression)
        s = s.trimmingCharacters(in: .whitespacesAndNewlines)
        s = redactSecrets(s)
        if s.count > maxRunes {
            s = String(s.prefix(maxRunes)) + "…"
        }
        return s
    }

    private static func redactSecrets(_ s: String) -> String {
        var out = s
        let patterns: [(String, String)] = [
            (#"(?i)\b(bearer)\s+[A-Za-z0-9._\-]+"#, "$1 ***"),
            (#"(?i)\b(api[_-]?key|token|secret|password|authorization)\b\s*[:=]\s*[^\s,;]+"#, "$1=***"),
            (#"\bsk-[A-Za-z0-9_\-]{6,}"#, "sk-***"),
        ]
        for (pattern, replacement) in patterns {
            if let regex = try? NSRegularExpression(pattern: pattern) {
                let range = NSRange(out.startIndex..<out.endIndex, in: out)
                out = regex.stringByReplacingMatches(in: out, options: [], range: range, withTemplate: replacement)
            }
        }
        return out
    }
}

// MARK: - Pending tap queue

struct ProactivePendingTapQueue {
    struct Entry: Equatable {
        var ids: [String]
        var attempts: Int
        var nextAttemptAt: Date?
    }

    enum FailureOutcome: Equatable {
        case dropped
        case retry(after: TimeInterval)
    }

    private(set) var entries: [Entry] = []
    private var queuedIDs = Set<String>()

    var isEmpty: Bool { entries.isEmpty }

    /// 入队（去重：同 id 不重复入队；不依赖登录状态，登录后消费）。
    @discardableResult
    mutating func enqueue(ids: [String]) -> Bool {
        var seen = Set<String>()
        let clean = ids.filter { id in
            let t = id.trimmingCharacters(in: .whitespacesAndNewlines)
            return !t.isEmpty && !queuedIDs.contains(t) && seen.insert(t).inserted
        }
        guard !clean.isEmpty else { return false }
        for id in clean { queuedIDs.insert(id) }
        entries.append(Entry(ids: clean, attempts: 0, nextAttemptAt: nil))
        return true
    }

    /// 当前可消费的下一组（未登录 / 退避中返回 nil）。
    func next(isLoggedIn: Bool, now: Date) -> [String]? {
        guard isLoggedIn, let head = entries.first else { return nil }
        if let at = head.nextAttemptAt, at > now { return nil }
        return head.ids
    }

    mutating func succeed() {
        guard !entries.isEmpty else { return }
        let head = entries.removeFirst()
        for id in head.ids { queuedIDs.remove(id) }
    }

    /// 失败语义：仅 404/410 终态丢弃；网络/5xx 保留并退避重试（open 幂等）。
    @discardableResult
    mutating func fail(statusCode: Int?, now: Date) -> FailureOutcome {
        guard !entries.isEmpty else { return .dropped }
        if statusCode == 404 || statusCode == 410 {
            let head = entries.removeFirst()
            for id in head.ids { queuedIDs.remove(id) }
            return .dropped
        }
        var head = entries.removeFirst()
        head.attempts += 1
        let delay = min(60.0, pow(2.0, Double(head.attempts - 1)))
        head.nextAttemptAt = now.addingTimeInterval(delay)
        entries.insert(head, at: 0)
        return .retry(after: delay)
    }
}

// MARK: - Error policy (纯逻辑：401 停服务，其余瞬时错误下一轮重试)

enum ProactiveErrorPolicy {
    static func shouldStop(statusCode: Int) -> Bool { statusCode == 401 }
}

// MARK: - Tap coordinator (App 用单例；纯逻辑在 queue 里)

@MainActor
final class ProactiveTapCoordinator {
    static let shared = ProactiveTapCoordinator()
    private var queue = ProactivePendingTapQueue()

    func enqueue(_ ids: [String]) { queue.enqueue(ids: ids) }
    func nextIDs(isLoggedIn: Bool, now: Date = Date()) -> [String]? { queue.next(isLoggedIn: isLoggedIn, now: now) }
    func succeed() { queue.succeed() }
    func fail(statusCode: Int?, now: Date = Date()) { queue.fail(statusCode: statusCode, now: now) }
    var pendingGroups: Int { queue.entries.count }
}

// MARK: - Poll state machine

struct ProactivePollState {
    enum Phase: Equatable {
        case stopped
        case idle
        case executing(runID: String)
    }

    private(set) var phase: Phase = .stopped
    private(set) var isLoggedIn = false
    private(set) var lastPollAt: Date?
    let pollInterval: TimeInterval

    init(pollInterval: TimeInterval = 30) {
        self.pollInterval = pollInterval
    }

    mutating func setLoggedIn(_ loggedIn: Bool) {
        isLoggedIn = loggedIn
        if loggedIn {
            if phase == .stopped { phase = .idle }
            lastPollAt = nil
        } else {
            phase = .stopped
            lastPollAt = nil
        }
    }

    mutating func onUnauthorized() {
        isLoggedIn = false
        phase = .stopped
        lastPollAt = nil
    }

    /// 是否应发起本轮 poll：已登录、无执行中流、距上次 poll ≥ interval。
    mutating func beginPoll(now: Date) -> Bool {
        guard isLoggedIn, phase == .idle else { return false }
        if let last = lastPollAt, now.timeIntervalSince(last) < pollInterval { return false }
        lastPollAt = now
        return true
    }

    /// 开始执行一个 run：同一时刻只有一条 execute 流；poll 与执行不重叠。
    mutating func beginExecute(runID: String) -> Bool {
        guard isLoggedIn, phase == .idle else { return false }
        phase = .executing(runID: runID)
        return true
    }

    mutating func finishExecute(now: Date) {
        if isLoggedIn {
            phase = .idle
            lastPollAt = now // 执行完至少等一个 poll 间隔
        } else {
            phase = .stopped
        }
    }

    /// 瞬时错误（5xx/超时/断网）：不永久停；下一轮（间隔后）继续。
    mutating func handleTransientError(now: Date) {
        guard isLoggedIn else { return }
        if phase != .idle { phase = .idle }
        lastPollAt = now
    }
}

// MARK: - Server tool confirm (tool_confirm SSE) model

struct ServerToolConfirmSection: Codable, Equatable {
    let heading: String
    let lines: [String]
}

struct ServerToolConfirm: Codable, Equatable, Identifiable {
    let confirmID: String
    let tool: String
    let function: String
    let title: String
    let sections: [ServerToolConfirmSection]
    let deadlineAt: String?

    var id: String { confirmID }

    enum CodingKeys: String, CodingKey {
        case confirmID = "confirm_id"
        case tool, function, title, sections
        case deadlineAt = "deadline_at"
    }

    init(confirmID: String, tool: String, function: String, title: String, sections: [ServerToolConfirmSection], deadlineAt: String? = nil) {
        self.confirmID = confirmID
        self.tool = tool
        self.function = function
        self.title = title
        self.sections = sections
        self.deadlineAt = deadlineAt
    }
}


// MARK: - API response models (proactive endpoints)

struct ProactivePendingDeliveriesResponse: Codable, Equatable {
    let items: [ProactiveDeliveryItem]
}

struct ProactivePendingRunInfo: Codable, Equatable {
    let runID: String
    let taskName: String
    let scheduledFor: String
    let attemptNext: Int

    enum CodingKeys: String, CodingKey {
        case runID = "run_id"
        case taskName = "task_name"
        case scheduledFor = "scheduled_for"
        case attemptNext = "attempt_next"
    }
}

struct ProactivePendingRunResponse: Codable, Equatable {
    let run: ProactivePendingRunInfo?
}

struct ProactiveOpenResponse: Codable, Equatable {
    let conversationID: String

    enum CodingKeys: String, CodingKey {
        case conversationID = "conversation_id"
    }
}

struct ProactiveHello: Codable, Equatable {
    let runID: String
    let taskName: String?
    let attempt: Int?
    let deadlineAt: String?
    let grant: ProactiveGrant?
    let origin: String?

    enum CodingKeys: String, CodingKey {
        case runID = "run_id"
        case taskName = "task_name"
        case attempt
        case deadlineAt = "deadline_at"
        case grant
        case origin
    }
}

// MARK: - Reflection（主动发现）

struct ProactiveReflectionConfig: Codable, Equatable {
    var enabled: Bool = false
    var activeSeconds: Int = 1800
    var idleResetSeconds: Int = 180

    enum CodingKeys: String, CodingKey {
        case enabled
        case activeSeconds = "active_seconds"
        case idleResetSeconds = "idle_reset_seconds"
    }

    init(enabled: Bool = false, activeSeconds: Int = 1800, idleResetSeconds: Int = 180) {
        self.enabled = enabled
        self.activeSeconds = activeSeconds
        self.idleResetSeconds = idleResetSeconds
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        enabled = (try? c.decode(Bool.self, forKey: .enabled)) ?? false
        activeSeconds = (try? c.decode(Int.self, forKey: .activeSeconds)) ?? 1800
        idleResetSeconds = (try? c.decode(Int.self, forKey: .idleResetSeconds)) ?? 180
    }
}

struct ProactiveReflectionEligibleResponse: Codable, Equatable {
    let accepted: Bool
    let reason: String?
    let nextEligibleAtRaw: String?

    enum CodingKeys: String, CodingKey {
        case accepted
        case reason
        case nextEligibleAtRaw = "next_eligible_at"
    }

    init(accepted: Bool, reason: String? = nil, nextEligibleAt: String? = nil) {
        self.accepted = accepted
        self.reason = reason
        self.nextEligibleAtRaw = nextEligibleAt
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        accepted = (try? c.decode(Bool.self, forKey: .accepted)) ?? false
        reason = try? c.decodeIfPresent(String.self, forKey: .reason)
        nextEligibleAtRaw = try? c.decodeIfPresent(String.self, forKey: .nextEligibleAtRaw)
    }
}

enum ProactiveReflectionDateParser {
    static func parse(_ raw: String?) -> Date? {
        guard let raw = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty else { return nil }
        let frac = ISO8601DateFormatter()
        frac.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let d = frac.date(from: raw) { return d }
        let plain = ISO8601DateFormatter()
        plain.formatOptions = [.withInternetDateTime]
        return plain.date(from: raw)
    }
}

/// 客户端纯逻辑：连续活跃计时（delta 由采样循环传入，内部封顶 60s）。
final class ProactiveReflectionTracker {
    private(set) var config: ProactiveReflectionConfig
    private(set) var accumulatedSeconds: Int = 0
    private(set) var nextEligibleAt: Date?

    static let maxDeltaSeconds = 60

    init(config: ProactiveReflectionConfig = ProactiveReflectionConfig()) {
        self.config = config
    }

    func updateConfig(_ newConfig: ProactiveReflectionConfig) {
        let wasEnabled = config.enabled
        config = newConfig
        if !newConfig.enabled {
            accumulatedSeconds = 0
            nextEligibleAt = nil
        } else if !wasEnabled {
            accumulatedSeconds = 0
        }
    }

    /// 返回 true 表示达到上报条件（内部已清零累计）；调用方随后应以 markReported 处理响应。
    @discardableResult
    func observe(now: Date, isSystemActive: Bool, idleSeconds: Double, deltaSeconds: Int) -> Bool {
        guard config.enabled else {
            accumulatedSeconds = 0
            return false
        }
        guard isSystemActive, idleSeconds.isFinite, idleSeconds >= 0,
              idleSeconds <= Double(config.idleResetSeconds) else {
            accumulatedSeconds = 0
            return false
        }
        let delta = max(0, min(deltaSeconds, Self.maxDeltaSeconds))
        if let next = nextEligibleAt, now < next {
            accumulatedSeconds = min(accumulatedSeconds + delta, max(config.activeSeconds, 1))
            return false
        }
        accumulatedSeconds += delta
        if accumulatedSeconds >= config.activeSeconds {
            accumulatedSeconds = 0
            return true
        }
        return false
    }

    func markReported(now: Date, response: ProactiveReflectionEligibleResponse) {
        accumulatedSeconds = 0
        if !response.accepted && response.reason == "disabled" {
            config.enabled = false
            nextEligibleAt = nil
            return
        }
        if let date = ProactiveReflectionDateParser.parse(response.nextEligibleAtRaw) {
            nextEligibleAt = date
        } else if response.accepted {
            nextEligibleAt = nil
        }
    }
}

enum ProactiveOwnerPolicy {
    static let reflectionPrefix = "reflection:"
    static let proactivePrefix = "proactive:"

    static func owner(runID: String, origin: String?) -> String {
        let prefix = origin == "reflection" ? reflectionPrefix : proactivePrefix
        return prefix + runID
    }

    static func isReflection(_ owner: String?) -> Bool {
        guard let owner else { return false }
        return owner.hasPrefix(reflectionPrefix)
    }
}
