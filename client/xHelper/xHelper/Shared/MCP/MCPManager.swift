#if os(macOS)
import Foundation

/// 进程内配置代次（线程安全）：供 store 在落盘前同步校验缓存是否仍属于当前配置。
nonisolated final class MCPRevisionTracker: @unchecked Sendable {
    private let lock = NSLock()
    private var counter: UInt64 = 0
    private var revisions: [String: UInt64] = [:]

    func bump(_ name: String) {
        lock.withLock {
            counter &+= 1
            revisions[name] = counter
        }
    }

    func current(_ name: String) -> UInt64 {
        lock.withLock { revisions[name] ?? 0 }
    }

    func isCurrent(_ name: String, _ revision: UInt64) -> Bool {
        current(name) == revision
    }
}

nonisolated enum MCPProbeOutcome: Sendable, Equatable {
    case success(toolCount: Int)
    case failure(String)
}

nonisolated enum MCPServiceState: String, Sendable, Equatable {
    case ready
    case idle
    case starting
    case error
    case disabled
}

nonisolated struct MCPSnapshotTool: Sendable, Equatable {
    let name: String
    let description: String
}

nonisolated struct MCPServiceSnapshot: Sendable, Equatable {
    let name: String
    let enabled: Bool
    let trusted: Bool
    let description: String
    let command: String
    let args: [String]
    let env: [String: String]
    let toolAllowlist: Set<String>?
    let state: MCPServiceState
    let toolCount: Int
    let tools: [MCPSnapshotTool]
    let schemasOmitted: Bool
    let hasCache: Bool
    let lastError: String?
    let stderrTail: [String]
    let invalidLines: Int
    let consecutiveFailures: Int
    let cooldownUntil: Date?
}

// MCPManager — 多 MCP server 生命周期管理（actor 保证串行）。
// 懒启动 / 单飞 / 失败冷却 / 空闲回收 / LRU 抢占（maxConcurrent=3）/ 超时杀实例 /
// schema 缓存持久化；用户只管理配置，进程全自动。
actor MCPManager {
    nonisolated static let shared = MCPManager()

    nonisolated static let readMoreToolName = "result_read_more"
    nonisolated static let fallbackResultBudgetBytes = 20000
    nonisolated static let paginationTriggerBytes = 200_000
    nonisolated static let maxPaginationPages = 300

    private let config: MCPManagerConfig
    private let now: @Sendable () -> Date
    private let sleep: @Sendable (TimeInterval) async throws -> Void
    private let maxConcurrent: Int
    private let cooldownSecs: TimeInterval
    private let idleTimeoutSecs: TimeInterval
    private let startTimeout: TimeInterval
    private let killGrace: TimeInterval
    private let reaperInterval: TimeInterval

    private var store: MCPConfigStore?
    private var entries: [MCPServerEntry] = []
    private var entriesByName: [String: MCPServerEntry] = [:]
    private var servers: [String: MCPServer] = [:] // 只存 starting / ready
    private var startingAttempts: [String: StartAttempt] = [:]
    private var catalogs: [String: MCPCatalogCache] = [:]
    private var lastErrors: [String: String] = [:]
    private var consecutiveFailures: [String: Int] = [:]
    private var cooldownUntil: [String: Date] = [:]
    private var lastStderrTails: [String: [String]] = [:]
    private var lastInvalidLines: [String: Int] = [:]
    private var index = MCPToolIndex()
    private var reaperTask: Task<Void, Never>?
    private var paged: PagedResult?
    private let revisions = MCPRevisionTracker()

    private struct StartAttempt {
        let token: UUID
        let task: Task<MCPServer, Error>
    }

    private struct PagedResult {
        let token: String
        let pages: [String]
    }

    init(
        config: MCPManagerConfig = .default,
        now: @escaping @Sendable () -> Date = { Date() },
        sleep: @escaping @Sendable (TimeInterval) async throws -> Void = { seconds in
            let ns = UInt64(max(0, seconds) * 1_000_000_000)
            try await Task.sleep(nanoseconds: ns)
        },
        maxConcurrent: Int? = nil,
        cooldownSecs: TimeInterval = MCPDefaults.cooldownSecs,
        idleTimeoutSecs: TimeInterval? = nil,
        startTimeout: TimeInterval = MCPDefaults.startTimeout,
        killGrace: TimeInterval = MCPDefaults.killGrace,
        reaperInterval: TimeInterval = MCPDefaults.reaperInterval
    ) {
        self.config = config
        self.now = now
        self.sleep = sleep
        self.maxConcurrent = max(1, maxConcurrent ?? config.maxConcurrent)
        self.cooldownSecs = cooldownSecs
        self.idleTimeoutSecs = idleTimeoutSecs ?? MCPDefaults.idleTimeoutSecs
        self.startTimeout = startTimeout
        self.killGrace = killGrace
        self.reaperInterval = reaperInterval
        let initial = config.servers.map { sc in
            MCPServerEntry(
                name: sc.name,
                command: sc.command,
                args: sc.args,
                env: sc.env ?? [:],
                description: sc.description,
                enabled: true,
                trusted: false,
                toolAllowlist: sc.toolAllowlist
            )
        }
        self.entries = initial
        self.entriesByName = Dictionary(uniqueKeysWithValues: initial.map { ($0.name, $0) })
    }

    // MARK: - 启动装配

    /// 读 store 初始快照（entries + 缓存）；不启动任何进程（不预热）。
    func configure(store: MCPConfigStore) async {
        self.store = store
        let loaded = await store.load()
        let caches = await store.loadCaches()
        let names = Set(loaded.map(\.name))
        catalogs = caches.filter { names.contains($0.key) }
        applyEntries(loaded)
        rebuildIndex()
        await updateTrustMirror()
    }

    private func applyEntries(_ newEntries: [MCPServerEntry]) {
        let oldNames = Set(entries.map(\.name))
        var seen = Set<String>()
        var list: [MCPServerEntry] = []
        for e in newEntries where !seen.contains(e.name) {
            seen.insert(e.name)
            list.append(e)
        }
        entries = list
        entriesByName = Dictionary(uniqueKeysWithValues: list.map { ($0.name, $0) })
        for name in oldNames.union(seen) { bumpRevision(name) }
    }

    private func bumpRevision(_ name: String) {
        revisions.bump(name)
    }

    private func currentRevision(_ name: String) -> UInt64 {
        revisions.current(name)
    }

    private func isCurrentRevision(_ name: String, _ revision: UInt64) -> Bool {
        revisions.isCurrent(name, revision)
    }

    private func updateTrustMirror() async {
        let snap = Dictionary(uniqueKeysWithValues: entries.map { ($0.name, $0.trusted) })
        let sequence = MCPTrustMirrorSequencer.next()
        await MainActor.run { MCPTrustMirror.apply(snap, sequence: sequence) }
    }

    private func updateTrustMirrorDetached() {
        let snap = Dictionary(uniqueKeysWithValues: entries.map { ($0.name, $0.trusted) })
        let sequence = MCPTrustMirrorSequencer.next()
        Task { @MainActor in MCPTrustMirror.apply(snap, sequence: sequence) }
    }

    // MARK: - 查询快照

    func snapshots() -> [MCPServiceSnapshot] {
        entries.sorted { $0.name < $1.name }.map { entry in
            let cache = catalogs[entry.name]
            let visible = cache.map { visibleTools($0.tools, allowlist: entry.toolAllowlist) } ?? []
            let allTools = cache?.tools.sorted { $0.name < $1.name } ?? []
            let running = servers[entry.name]
            let state: MCPServiceState
            if !entry.enabled {
                state = .disabled
            } else if let running {
                switch running.state {
                case .ready: state = .ready
                case .starting: state = .starting
                case .error: state = .error
                case .stopped: state = .idle
                }
            } else if lastErrors[entry.name] != nil {
                state = .error
            } else {
                state = .idle
            }
            return MCPServiceSnapshot(
                name: entry.name,
                enabled: entry.enabled,
                trusted: entry.trusted,
                description: entry.description,
                command: entry.command,
                args: entry.args,
                env: entry.env,
                toolAllowlist: entry.toolAllowlist,
                state: state,
                toolCount: visible.count,
                tools: allTools.map { MCPSnapshotTool(name: $0.name, description: $0.description) },
                schemasOmitted: cache?.schemasOmitted ?? false,
                hasCache: cache != nil,
                lastError: lastErrors[entry.name] ?? running?.lastError,
                stderrTail: running?.stderrTail ?? lastStderrTails[entry.name] ?? [],
                invalidLines: running?.invalidLines ?? lastInvalidLines[entry.name] ?? 0,
                consecutiveFailures: consecutiveFailures[entry.name] ?? 0,
                cooldownUntil: cooldownUntil[entry.name]
            )
        }
    }

    func hasEnabledServices() -> Bool {
        entries.contains { $0.enabled }
    }

    /// 主动任务紧凑 MCP 目录：仅 enabled && state==ready && 有缓存 tools 的服务；
    /// 只发服务名 + 工具名/一行描述（不含 env/密钥/命令）。
    func proactiveCatalogPayload() -> [[String: Any]] {
        let snaps = snapshots().filter { $0.enabled && $0.state == .ready && !$0.tools.isEmpty && $0.hasCache }
        return snaps.prefix(20).map { snap in
            let tools: [[String: Any]] = snap.tools.prefix(100).map { t in
                var item: [String: Any] = ["name": t.name]
                if !t.description.isEmpty {
                    item["description"] = String(t.description.prefix(200))
                }
                return item
            }
            return ["server": snap.name, "tools": tools]
        }
    }

    func currentEntries() -> [MCPServerEntry] { entries }

    private func visibleTools(_ tools: [MCPToolDef], allowlist: Set<String>?) -> [MCPToolDef] {
        let filtered: [MCPToolDef]
        if let allowlist {
            filtered = tools.filter { allowlist.contains($0.name) }
        } else {
            filtered = tools
        }
        return filtered.sorted { $0.name < $1.name }
    }

    private func enabledServerNames() -> [String] {
        entries.filter { $0.enabled }.map(\.name).sorted()
    }

    private func makeServiceViews() -> [MCPServiceView] {
        entries.filter { $0.enabled }.map { entry in
            let cache = catalogs[entry.name]
            let tools = cache.map { visibleTools($0.tools, allowlist: entry.toolAllowlist) } ?? []
            return MCPServiceView(name: entry.name, description: entry.description,
                                  hasCache: cache != nil, tools: tools)
        }
    }

    private func rebuildIndex() {
        var tools: [MCPIndexTool] = []
        for entry in entries where entry.enabled {
            guard let cache = catalogs[entry.name] else { continue }
            for t in visibleTools(cache.tools, allowlist: entry.toolAllowlist) {
                tools.append(MCPIndexTool(server: entry.name, name: t.name, description: t.description))
            }
        }
        index.rebuild(tools: tools)
    }

    // MARK: - 配置变更（reload / 启停 / 移除）

    /// 配置写入成功后调用：停止移除/停用/改配置的旧实例，缓存与索引同步；新增/编辑的启用服务自动独立探测。
    /// 返回本次探测结果（key = 服务名，仅被探测的服务）。
    @discardableResult
    func reload(entries newEntries: [MCPServerEntry]) async -> [String: MCPProbeOutcome] {
        var seen = Set<String>()
        var deduped: [MCPServerEntry] = []
        for e in newEntries where !seen.contains(e.name) {
            seen.insert(e.name)
            deduped.append(e)
        }
        let newByName = Dictionary(uniqueKeysWithValues: deduped.map { ($0.name, $0) })
        let oldEntries = entries
        let oldByName = entriesByName
        var outcomes: [String: MCPProbeOutcome] = [:]
        var toProbe: [String] = []
        var cacheDeletes: [String] = []

        // 1) 移除的服务
        for old in oldEntries where newByName[old.name] == nil {
            bumpRevision(old.name)
            stopInstance(named: old.name, error: MCPError(message: "MCP 服务 \(old.name) 已被移除", kind: .removed))
            lastErrors.removeValue(forKey: old.name)
            consecutiveFailures.removeValue(forKey: old.name)
            cooldownUntil.removeValue(forKey: old.name)
            lastStderrTails.removeValue(forKey: old.name)
            lastInvalidLines.removeValue(forKey: old.name)
            catalogs.removeValue(forKey: old.name)
            cacheDeletes.append(old.name)
        }

        // 2) 更新配置快照（先更新，探测面对新配置）
        entries = deduped
        entriesByName = newByName

        for entry in deduped {
            guard let old = oldByName[entry.name] else {
                // 新增
                bumpRevision(entry.name)
                if entry.enabled { toProbe.append(entry.name) }
                continue
            }
            let runtimeChanged = !old.sameRuntimeConfig(as: entry)
            if runtimeChanged || old.enabled != entry.enabled {
                bumpRevision(entry.name)
            }
            if old.enabled && !entry.enabled {
                // 停用：停进程、清冷却/失败、保留缓存（配置改了则缓存作废）
                stopInstance(named: entry.name, error: MCPError(message: "MCP 服务 \(entry.name) 已停用", kind: .disabled))
                lastErrors.removeValue(forKey: entry.name)
                consecutiveFailures.removeValue(forKey: entry.name)
                cooldownUntil.removeValue(forKey: entry.name)
                if runtimeChanged {
                    catalogs.removeValue(forKey: entry.name)
                    cacheDeletes.append(entry.name)
                }
            } else if !old.enabled && entry.enabled {
                // 重新启用：不自动启动；清冷却/失败
                lastErrors.removeValue(forKey: entry.name)
                consecutiveFailures.removeValue(forKey: entry.name)
                cooldownUntil.removeValue(forKey: entry.name)
                if runtimeChanged {
                    catalogs.removeValue(forKey: entry.name)
                    cacheDeletes.append(entry.name)
                }
            } else if entry.enabled {
                // 启用且保持启用
                if runtimeChanged {
                    stopInstance(named: entry.name, error: MCPError(message: "MCP 服务 \(entry.name) 配置已变更", kind: .configurationChanged))
                    lastErrors.removeValue(forKey: entry.name)
                    consecutiveFailures.removeValue(forKey: entry.name)
                    cooldownUntil.removeValue(forKey: entry.name)
                    catalogs.removeValue(forKey: entry.name)
                    cacheDeletes.append(entry.name)
                    toProbe.append(entry.name)
                }
            } else if runtimeChanged {
                // 保持停用但配置改了
                catalogs.removeValue(forKey: entry.name)
                cacheDeletes.append(entry.name)
            }
        }

        rebuildIndex()
        await updateTrustMirror()
        if let store {
            for name in cacheDeletes {
                await store.deleteCache(name: name)
            }
        }
        for name in toProbe {
            outcomes[name] = await probe(name)
        }
        stopReaperIfIdle()
        return outcomes
    }

    /// 运行时启停（不落盘；持久化由 store.setEnabled → reload 完成）。清冷却与失败计数。
    @discardableResult
    func setEnabled(_ name: String, _ enabled: Bool) -> Bool {
        guard let old = entriesByName[name] else { return false }
        guard old.enabled != enabled else { return true }
        let updated = MCPServerEntry(
            name: old.name, command: old.command, args: old.args, env: old.env,
            description: old.description, enabled: enabled, trusted: old.trusted,
            toolAllowlist: old.toolAllowlist
        )
        if let idx = entries.firstIndex(where: { $0.name == name }) {
            entries[idx] = updated
        }
        entriesByName[name] = updated
        bumpRevision(name)
        if !enabled {
            stopInstance(named: name, error: MCPError(message: "MCP 服务 \(name) 已停用", kind: .disabled))
        }
        lastErrors.removeValue(forKey: name)
        consecutiveFailures.removeValue(forKey: name)
        cooldownUntil.removeValue(forKey: name)
        rebuildIndex()
        updateTrustMirrorDetached()
        stopReaperIfIdle()
        return true
    }

    /// 移除服务（运行时 + 缓存清理；配置持久化由调用方先/后落盘，或直接走 store.remove → reload）。
    @discardableResult
    func remove(_ name: String) async -> Bool {
        guard entriesByName[name] != nil else { return false }
        let remaining = entries.filter { $0.name != name }
        _ = await reload(entries: remaining)
        return true
    }

    /// 「重新检测」：清冷却/失败计数 → 停旧实例 → 独立临时实例探测（失败不计失败/不冷却）。
    func redetect(_ name: String) async -> MCPProbeOutcome {
        guard let entry = entriesByName[name] else {
            return .failure("未找到 MCP 服务 \(name)")
        }
        guard entry.enabled else {
            return .failure("服务已停用")
        }
        bumpRevision(name)
        stopInstance(named: name, error: MCPError(message: "MCP 服务 \(name) 正在重新检测", kind: .generic))
        lastErrors.removeValue(forKey: name)
        consecutiveFailures.removeValue(forKey: name)
        cooldownUntil.removeValue(forKey: name)
        stopReaperIfIdle()
        return await probe(name)
    }

    private func stopInstance(named name: String, error: MCPError) {
        if let attempt = startingAttempts[name] {
            attempt.task.cancel()
            startingAttempts.removeValue(forKey: name)
        }
        if let s = servers[name] {
            captureDiagnostics(name: name, server: s)
            servers.removeValue(forKey: name)
            s.stop(error: error)
        }
        stopReaperIfIdle()
    }

    private func captureDiagnostics(name: String, server: MCPServer) {
        let diag = server.diagnostics()
        if !diag.stderrTail.isEmpty { lastStderrTails[name] = diag.stderrTail }
        if diag.invalidLines > 0 { lastInvalidLines[name] = diag.invalidLines }
    }

    // MARK: - 独立探测（不占并发槽 / 不参与 LRU / 失败不计冷却）

    private func probe(_ name: String) async -> MCPProbeOutcome {
        guard let entry = entriesByName[name] else {
            return .failure("未找到 MCP 服务 \(name)")
        }
        guard entry.enabled else {
            return .failure("服务已停用")
        }
        let revision = currentRevision(name)
        let runtime = entry.toRuntimeConfig(idleTimeoutSecs: idleTimeoutSecs)
        let temp = MCPServer(config: runtime, startTimeout: startTimeout, killGrace: killGrace, now: now)
        do {
            try await temp.start()
        } catch {
            let reason = (error as? MCPError)?.message ?? error.localizedDescription
            temp.stop(error: MCPError(message: reason, kind: .generic))
            guard isCurrentRevision(name, revision), entriesByName[name]?.enabled == true else {
                return .failure("配置在探测期间已变更，结果已丢弃")
            }
            lastErrors[name] = reason
            return .failure(reason)
        }
        let tools = temp.toolsCache
        temp.stop()
        guard isCurrentRevision(name, revision), let current = entriesByName[name], current.enabled else {
            return .failure("配置在探测期间已变更，结果已丢弃")
        }
        let cache = await persistCatalog(name: name, tools: tools, revision: revision)
        guard isCurrentRevision(name, revision), let current = entriesByName[name], current.enabled else {
            return .failure("配置在探测期间已变更，结果已丢弃")
        }
        catalogs[name] = cache
        lastErrors.removeValue(forKey: name)
        consecutiveFailures.removeValue(forKey: name)
        cooldownUntil.removeValue(forKey: name)
        rebuildIndex()
        let visibleCount = visibleTools(cache.tools, allowlist: current.toolAllowlist).count
        return .success(toolCount: visibleCount)
    }

    private func persistCatalog(name: String, tools: [MCPToolDef], revision: UInt64) async -> MCPCatalogCache {
        guard let store else {
            return MCPCatalogCache(name: name, tools: tools, schemasOmitted: false)
        }
        let tracker = revisions
        let isCurrent: @Sendable () -> Bool = { tracker.isCurrent(name, revision) }
        do {
            return try await store.saveCache(name: name, tools: tools, isCurrent: isCurrent)
        } catch {
            MCPLog.error("[MCP] 写 schema 缓存失败 \(name): \(error.localizedDescription)")
            return MCPCatalogCache(name: name, tools: tools, schemasOmitted: false)
        }
    }

    // MARK: - 生命周期（懒启动 / 单飞 / 冷却 / LRU）

    private func ensureRunning(_ name: String) async throws -> MCPServer {
        guard let entry = entriesByName[name] else {
            throw MCPError(message: "未配置的 MCP 服务：\(name)", kind: .removed)
        }
        guard entry.enabled else {
            throw MCPError(message: "MCP 服务 \(name) 已停用", kind: .disabled)
        }
        if let attempt = startingAttempts[name] {
            return try await attempt.task.value
        }
        if let existing = servers[name] {
            if existing.state == .ready {
                return existing
            }
            if existing.state == .starting {
                // 理论上 startingAttempts 已有条目；兜底复位避免卡死
                existing.stop(error: MCPError(message: "服务 \(name) 启动状态异常，已重置", kind: .generic))
                servers.removeValue(forKey: name)
            } else {
                existing.stop()
                servers.removeValue(forKey: name)
            }
        }
        if let until = cooldownUntil[name], now() < until {
            let reason = lastErrors[name] ?? "未知原因"
            let remain = max(1, Int(until.timeIntervalSince(now()).rounded(.up)))
            throw MCPError(message: "MCP 服务 \(name) 处于冷却期（还需约 \(remain)s）；上次失败原因：\(reason)", kind: .cooldown)
        }

        // 并发上限：只淘汰 ready && inFlight==0 的最久未用实例
        while servers.count >= maxConcurrent {
            guard let victim = findLRUVictim() else {
                throw MCPError(message: "MCP 并发已满（\(maxConcurrent) 个都在执行中），请稍后重试", kind: .generic)
            }
            MCPLog.info("[MCP] LRU evict \(victim.config.name)")
            servers.removeValue(forKey: victim.config.name)
            victim.stop(error: MCPError(message: "MCP 服务 \(victim.config.name) 被 LRU 回收", kind: .notRunning))
        }

        let runtime = entry.toRuntimeConfig(idleTimeoutSecs: idleTimeoutSecs)
        let revision = currentRevision(name)
        let server = MCPServer(config: runtime, startTimeout: startTimeout, killGrace: killGrace, now: now)
        server.onUnexpectedExit = { [weak self, weak server] reason in
            guard let self, let server else { return }
            Task { await self.handleUnexpectedExit(name: name, server: server, reason: reason) }
        }
        servers[name] = server
        let token = UUID()
        let task = Task<MCPServer, Error> { [weak self] in
            guard let self else {
                throw MCPError(message: "MCPManager 已释放", kind: .generic)
            }
            do {
                try await server.start()
                await self.didStartServer(name: name, server: server, token: token, revision: revision)
                return server
            } catch {
                await self.didFailStartServer(name: name, server: server, token: token, error: error)
                throw error
            }
        }
        startingAttempts[name] = StartAttempt(token: token, task: task)
        return try await task.value
    }

    private func didStartServer(name: String, server: MCPServer, token: UUID, revision: UInt64) async {
        let current = startingAttempts[name]?.token == token
        if current {
            startingAttempts.removeValue(forKey: name)
        }
        guard current, isCurrentRevision(name, revision), servers[name] === server, entriesByName[name]?.enabled == true else {
            // 已过期/被移除/被停用：清掉这个实例
            if servers[name] === server {
                servers.removeValue(forKey: name)
            }
            server.stop(error: MCPError(message: "MCP 服务 \(name) 已失效", kind: .notRunning))
            stopReaperIfIdle()
            return
        }
        let cache = await persistCatalog(name: name, tools: server.toolsCache, revision: revision)
        guard isCurrentRevision(name, revision), entriesByName[name] != nil, servers[name] === server else {
            if entriesByName[name] == nil, let store {
                await store.deleteCache(name: name)
            }
            stopReaperIfIdle()
            return
        }
        catalogs[name] = cache
        lastErrors.removeValue(forKey: name)
        consecutiveFailures.removeValue(forKey: name)
        cooldownUntil.removeValue(forKey: name)
        lastStderrTails.removeValue(forKey: name)
        lastInvalidLines.removeValue(forKey: name)
        rebuildIndex()
        startReaperIfNeeded()
    }

    private func didFailStartServer(name: String, server: MCPServer, token: UUID, error: Error) async {
        let current = startingAttempts[name]?.token == token
        if current {
            startingAttempts.removeValue(forKey: name)
        }
        if servers[name] === server {
            captureDiagnostics(name: name, server: server)
            servers.removeValue(forKey: name)
        }
        let reason = (error as? MCPError)?.message ?? error.localizedDescription
        server.stop(error: MCPError(message: reason, kind: .generic))
        guard current, let entry = entriesByName[name], entry.enabled else {
            stopReaperIfIdle()
            return
        }
        if let mcpError = error as? MCPError {
            switch mcpError.kind {
            case .removed, .configurationChanged, .disabled:
                stopReaperIfIdle()
                return
            default:
                break
            }
        }
        consecutiveFailures[name, default: 0] += 1
        lastErrors[name] = reason
        if consecutiveFailures[name, default: 0] >= 2 {
            cooldownUntil[name] = now().addingTimeInterval(cooldownSecs)
        }
        stopReaperIfIdle()
    }

    private func handleUnexpectedExit(name: String, server: MCPServer, reason: String) {
        guard servers[name] === server else { return }
        captureDiagnostics(name: name, server: server)
        servers.removeValue(forKey: name)
        if startingAttempts[name] == nil {
            lastErrors[name] = reason
        }
        stopReaperIfIdle()
    }

    private func findLRUVictim() -> MCPServer? {
        var oldest: MCPServer?
        for (_, s) in servers {
            guard s.state == .ready, s.inFlight == 0 else { continue }
            if oldest == nil || s.lastUsedAt < oldest!.lastUsedAt {
                oldest = s
            }
        }
        return oldest
    }

    // MARK: - 元工具：list / search / describe / call / result_read_more

    func listTools(server: String? = nil, cursor: String? = nil) -> String {
        MCPMetaTools.listTools(services: makeServiceViews(), server: server, cursor: cursor)
    }

    func searchTools(query: String, server: String? = nil, limit: Int = MCPMetaTools.searchLimitDefault) -> String {
        MCPMetaTools.searchTools(index: index, services: makeServiceViews(), query: query, server: server, limit: limit)
    }

    /// 缓存缺 schema 时经 `ensureCatalog` 现场拉取（可懒启动）；其它情况只读缓存，不启进程。
    func describeTool(server: String, tool: String) async -> String {
        guard let entry = entriesByName[server] else {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.unknownServer,
                                          message: "未知的 MCP 服务：\(server)",
                                          availableServers: enabledServerNames())
        }
        guard entry.enabled else {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.serverDisabled,
                                          message: "MCP 服务 \(server) 已停用，请在客户端面板启用后再查看")
        }
        if let allowlist = entry.toolAllowlist, !allowlist.contains(tool) {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.toolNotAvailable,
                                          message: "工具 \(tool) 不在服务 \(server) 的允许列表内；可用 list_tools 查看允许的工具")
        }
        let cache = catalogs[server]
        if let cache, !cache.schemasOmitted {
            guard let t = cache.tools.first(where: { $0.name == tool }) else {
                return MCPMetaTools.errorJSON(code: MCPErrorCode.toolNotAvailable,
                                              message: "服务 \(server) 没有工具 \(tool)；\(MCPMetaTools.unknownToolHint)")
            }
            return MCPMetaTools.describeTool(server: server, tool: tool, schema: t.inputSchema)
        }
        // 缓存缺失 / >1MB 降级（仅名字+描述）→ ensureCatalog live 拉取
        let fresh = await ensureCatalog(server: server)
        if let errorJSON = fresh.errorJSON {
            return errorJSON
        }
        guard let t = fresh.tools?.first(where: { $0.name == tool }) else {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.toolNotAvailable,
                                          message: "服务 \(server) 没有工具 \(tool)；\(MCPMetaTools.unknownToolHint)")
        }
        return MCPMetaTools.describeTool(server: server, tool: tool, schema: t.inputSchema)
    }

    private func ensureCatalog(server: String) async -> (tools: [MCPToolDef]?, errorJSON: String?) {
        guard let entry = entriesByName[server] else {
            return (nil, MCPMetaTools.errorJSON(code: MCPErrorCode.unknownServer, message: "未知的 MCP 服务：\(server)", availableServers: enabledServerNames()))
        }
        guard entry.enabled else {
            return (nil, MCPMetaTools.errorJSON(code: MCPErrorCode.serverDisabled, message: "MCP 服务 \(server) 已停用"))
        }
        let revision = currentRevision(server)
        if let until = cooldownUntil[server], now() < until {
            let reason = lastErrors[server] ?? "未知原因"
            return (nil, MCPMetaTools.errorJSON(code: MCPErrorCode.serverCooldown,
                                               message: "MCP 服务 \(server) 处于冷却期；上次失败原因：\(reason)"))
        }
        do {
            let running = try await ensureRunning(server)
            let tools = running.toolsCache
            guard isCurrentRevision(server, revision), entriesByName[server]?.enabled == true else {
                return (nil, staleCatalogError(server: server))
            }
            let cache = await persistCatalog(name: server, tools: tools, revision: revision)
            guard isCurrentRevision(server, revision), entriesByName[server]?.enabled == true else {
                return (nil, staleCatalogError(server: server))
            }
            catalogs[server] = cache
            rebuildIndex()
            return (tools, nil)
        } catch let err as MCPError {
            switch err.kind {
            case .cooldown:
                return (nil, MCPMetaTools.errorJSON(code: MCPErrorCode.serverCooldown, message: err.message))
            case .disabled:
                return (nil, MCPMetaTools.errorJSON(code: MCPErrorCode.serverDisabled, message: err.message))
            case .removed:
                return (nil, MCPMetaTools.errorJSON(code: MCPErrorCode.unknownServer, message: err.message, availableServers: enabledServerNames()))
            default:
                return (nil, MCPMetaTools.errorJSON(code: MCPErrorCode.serverUnavailable, message: err.message))
            }
        } catch {
            return (nil, MCPMetaTools.errorJSON(code: MCPErrorCode.serverUnavailable, message: error.localizedDescription))
        }
    }

    private func staleCatalogError(server: String) -> String {
        guard let entry = entriesByName[server] else {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.unknownServer,
                                          message: "未知的 MCP 服务：\(server)",
                                          availableServers: enabledServerNames())
        }
        if !entry.enabled {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.serverDisabled,
                                          message: "MCP 服务 \(server) 已停用")
        }
        return MCPMetaTools.errorJSON(code: MCPErrorCode.configurationChanged,
                                      message: "MCP 服务 \(server) 配置已变更，请重试")
    }

    /// call_tool：校验 enabled/allowlist → 无缓存先 ensureCatalog → ensureRunning → tools/call
    /// → slim + 分页（>200KB 触发/20KB 页）。所有错误以正常 JSON 文本返回（不抛到 transport）。
    func callTool(
        server: String,
        tool: String,
        arguments: [String: Any],
        budgetBytes: Int = MCPManager.fallbackResultBudgetBytes,
        deadlineSecs: TimeInterval = MCPDefaults.defaultDeadlineSecs
    ) async -> String {
        let budget = max(4, budgetBytes > 0 ? budgetBytes : Self.fallbackResultBudgetBytes)
        guard let entry = entriesByName[server] else {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.unknownServer,
                                          message: "未知的 MCP 服务：\(server)",
                                          availableServers: enabledServerNames())
        }
        guard entry.enabled else {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.serverDisabled,
                                          message: "MCP 服务 \(server) 已停用，请在客户端面板启用后再调用")
        }
        if let allowlist = entry.toolAllowlist, !allowlist.contains(tool) {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.toolNotAvailable,
                                          message: "工具 \(tool) 不在服务 \(server) 的允许列表内；可用 list_tools 查看允许的工具")
        }
        if catalogs[server] == nil {
            let fresh = await ensureCatalog(server: server)
            if let errorJSON = fresh.errorJSON {
                return errorJSON
            }
        }
        let visibleNames = Set((catalogs[server].map { visibleTools($0.tools, allowlist: entry.toolAllowlist) } ?? []).map(\.name))
        guard visibleNames.contains(tool) else {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.toolNotAvailable,
                                          message: "服务 \(server) 没有工具 \(tool)；\(MCPMetaTools.unknownToolHint)")
        }

        let revision = currentRevision(server)
        let running: MCPServer
        do {
            running = try await ensureRunning(server)
            guard isCurrentRevision(server, revision), servers[server] === running else {
                return staleCatalogError(server: server)
            }
        } catch let err as MCPError {
            return mapStartError(server: server, err: err)
        } catch {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.serverUnavailable,
                                          message: "启动 MCP 服务 \(server) 失败：\(error.localizedDescription)")
        }

        let timeout = max(0.1, min(deadlineSecs, MCPDefaults.callTimeoutCap))
        do {
            let data = try await running.callTool(name: tool, args: arguments, timeoutSecs: timeout)
            let slimmed = slimResult(data, entry: entry)
            return paginateIfNeeded(slimmed, budgetBytes: budget)
        } catch let err as MCPError {
            switch err.kind {
            case .timeout:
                captureDiagnostics(name: server, server: running)
                if servers[server] === running {
                    servers.removeValue(forKey: server)
                }
                running.stop(error: MCPError(message: "调用 \(server).\(tool) 超时", kind: .timeout))
                stopReaperIfIdle()
                return MCPMetaTools.errorJSON(
                    code: MCPErrorCode.callTimeout,
                    message: "调用 \(server).\(tool) 超时（\(MCPServer.formatSeconds(timeout))），已终止该 MCP 服务进程；下次调用会自动重启"
                )
            case .removed:
                return MCPMetaTools.errorJSON(code: MCPErrorCode.serverRemoved,
                                              message: "MCP 服务 \(server) 已被移除，调用已取消")
            case .configurationChanged:
                return MCPMetaTools.errorJSON(code: MCPErrorCode.configurationChanged,
                                              message: "MCP 服务 \(server) 配置已变更，调用已取消")
            case .disabled:
                return MCPMetaTools.errorJSON(code: MCPErrorCode.serverDisabled,
                                              message: "MCP 服务 \(server) 已停用，调用已取消")
            case .cooldown:
                return MCPMetaTools.errorJSON(code: MCPErrorCode.serverCooldown, message: err.message)
            case .exited, .notRunning:
                return MCPMetaTools.errorJSON(
                    code: MCPErrorCode.serverUnavailable,
                    message: "MCP 服务 \(server) 进程已退出（\(err.message)）；下次调用会自动重启"
                )
            case .generic:
                return MCPMetaTools.errorJSON(code: MCPErrorCode.callFailed, message: err.message)
            }
        } catch {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.callFailed, message: error.localizedDescription)
        }
    }

    private func mapStartError(server: String, err: MCPError) -> String {
        switch err.kind {
        case .cooldown:
            return MCPMetaTools.errorJSON(code: MCPErrorCode.serverCooldown, message: err.message)
        case .disabled:
            return MCPMetaTools.errorJSON(code: MCPErrorCode.serverDisabled, message: err.message)
        case .removed:
            return MCPMetaTools.errorJSON(code: MCPErrorCode.unknownServer, message: err.message,
                                          availableServers: enabledServerNames())
        default:
            return MCPMetaTools.errorJSON(code: MCPErrorCode.serverUnavailable,
                                          message: "启动 MCP 服务 \(server) 失败：\(err.message)")
        }
    }

    /// result_read_more（namespace `mcp` 单槽分页缓存；token 绑定）。
    func readMore(arguments: [String: Any]) -> String {
        guard let pageToken = arguments["page_token"] as? String, !pageToken.isEmpty else {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.invalidArguments, message: "缺少必填参数 page_token")
        }
        guard let cursor = MCPMetaTools.intArg(arguments, "cursor") else {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.invalidArguments, message: "缺少或非法参数 cursor（需为整数）")
        }
        guard let p = paged, p.token == pageToken else {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.invalidArguments,
                                          message: "分页缓存已失效（token 不匹配或被新工具结果覆盖），请重新执行原工具")
        }
        let total = p.pages.count
        guard cursor >= 1, cursor <= total else {
            return MCPMetaTools.errorJSON(code: MCPErrorCode.invalidArguments,
                                          message: "cursor 越界：有效范围 1-\(total)")
        }
        return MCPMetaTools.encodeJSON([
            "chunk": "\(cursor)/\(total)",
            "has_more": cursor < total,
            "content": p.pages[cursor - 1],
        ])
    }

    // MARK: - 结果瘦身 / 分页

    private func slimResult(_ data: Data, entry: MCPServerEntry) -> Data {
        let noise = entry.toRuntimeConfig().resultNoiseKeys
        guard !noise.isEmpty,
              let obj = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] else {
            return data
        }
        let slimmed = Self.stripKeys(obj, keys: Set(noise))
        return (try? JSONSerialization.data(withJSONObject: slimmed, options: [.sortedKeys])) ?? data
    }

    private static func stripKeys(_ value: Any, keys: Set<String>) -> Any {
        if let dict = value as? [String: Any] {
            var out: [String: Any] = [:]
            for (k, v) in dict where !keys.contains(k) {
                out[k] = stripKeys(v, keys: keys)
            }
            return out
        }
        if let arr = value as? [Any] {
            return arr.map { stripKeys($0, keys: keys) }
        }
        return value
    }

    private func paginateIfNeeded(_ data: Data, budgetBytes: Int) -> String {
        guard data.count > Self.paginationTriggerBytes else {
            return String(decoding: data, as: UTF8.self)
        }
        let text = String(decoding: data, as: UTF8.self)
        guard !text.isEmpty else { return String(decoding: data, as: UTF8.self) }

        let token = Self.randomPageToken()
        let pages = Self.chunkPages(text: text, budgetBytes: budgetBytes)
        let total = pages.count
        let firstObj: [String: Any] = [
            "truncated": true,
            "total_bytes": text.utf8.count,
            "chunk": "1/\(total)",
            "page_token": token,
            "note": "结果过大已分页（每页≤\(budgetBytes)字节）\(total > 1 ? "续读调 \(Self.readMoreToolName)(cursor=2, page_token=\"\(token)\")" : "")。",
            "content": pages[0],
        ]
        paged = PagedResult(token: token, pages: pages)
        MCPLog.info("[MCP] result paginated: \(data.count) bytes → \(total) pages (budget=\(budgetBytes))")
        return MCPMetaTools.encodeJSON(firstObj)
    }

    private static func chunkPages(text: String, budgetBytes: Int) -> [String] {
        let contentBudget = max(4, budgetBytes * 80 / 100)
        var pages: [String] = []
        var remaining = text[...]
        var pageNum = 0
        while !remaining.isEmpty {
            pageNum += 1
            if pageNum > maxPaginationPages {
                MCPLog.error("[MCP] pagination capped at \(maxPaginationPages) pages, remaining text dropped")
                break
            }
            let chunk = extractUTF8Chunk(from: remaining, maxBytes: contentBudget)
            pages.append(String(chunk))
            let consumed = chunk.utf8.count
            if consumed >= remaining.utf8.count { break }
            let idx = remaining.utf8.index(remaining.utf8.startIndex, offsetBy: consumed)
            remaining = remaining.suffix(from: idx)
        }
        return pages.isEmpty ? [""] : pages
    }

    private static func extractUTF8Chunk(from s: Substring, maxBytes: Int) -> Substring {
        let utf8 = s.utf8
        if utf8.count <= maxBytes { return s }
        var byteCount = 0
        var endIdx = s.startIndex
        for ch in s {
            let next = byteCount + ch.utf8.count
            if next > maxBytes { break }
            byteCount = next
            endIdx = s.index(after: endIdx)
        }
        // 保证至少前进一个完整字符，避免空页死循环。
        return endIdx == s.startIndex ? s.prefix(1) : s[..<endIdx]
    }

    private static func randomPageToken() -> String {
        String(UInt32.random(in: 0..<UInt32.max), radix: 36)
    }

    // MARK: - 空闲回收（可注入 sleep / idleTimeoutSecs；reapIdle 直接测试调用）

    private func startReaperIfNeeded() {
        guard reaperTask == nil else { return }
        reaperTask = Task { [weak self] in
            guard let self else { return }
            await self.runReaperLoop()
        }
    }

    private func runReaperLoop() async {
        let interval = reaperInterval
        let sleepFn = sleep
        while !Task.isCancelled {
            do {
                try await sleepFn(interval)
            } catch {
                break
            }
            if Task.isCancelled { break }
            reapIdle()
            if servers.isEmpty { break }
        }
        reaperTask = nil
        if !servers.isEmpty && !Task.isCancelled {
            startReaperIfNeeded()
        }
    }

    func reapIdle() {
        let current = now()
        var stoppedAny = false
        for (name, s) in servers {
            guard s.state == .ready, s.inFlight == 0 else { continue }
            let timeout = s.config.idleTimeoutSecs
            if current.timeIntervalSince(s.lastUsedAt) >= timeout {
                MCPLog.info("[MCP] idle reap \(name)")
                servers.removeValue(forKey: name)
                s.stop(error: MCPError(message: "MCP 服务 \(name) 空闲回收", kind: .notRunning))
                stoppedAny = true
            }
        }
        if stoppedAny {
            stopReaperIfIdle()
        }
    }

    private func stopReaperIfIdle() {
        if servers.isEmpty {
            reaperTask?.cancel()
            reaperTask = nil
        }
    }

    // MARK: - 退出 / 登出

    nonisolated func activeExternalResources() -> [String] { [] }

    /// 停止所有 MCP 进程（幂等）。closeExternal 保留签名（用户 MCP 无外部资源清理）。
    /// 等待进程退出（最多 killGrace + 1s），让 SIGTERM→SIGKILL 兜底在 App 真正退出前完成。
    func shutdown(closeExternal: Bool = false) async {
        _ = closeExternal
        reaperTask?.cancel()
        reaperTask = nil
        for (_, attempt) in startingAttempts {
            attempt.task.cancel()
        }
        startingAttempts.removeAll()
        var pids: [Int32] = []
        for s in servers.values {
            if let pid = s.pid { pids.append(pid) }
        }
        for (_, s) in servers {
            s.stop(error: MCPError(message: "客户端退出，MCP 服务已停止", kind: .notRunning))
        }
        servers.removeAll()
        paged = nil

        let deadline = Date().addingTimeInterval(killGrace + 1.0)
        while !pids.isEmpty, Date() < deadline {
            let alive = pids.contains { pid in
                if kill(pid, 0) == 0 { return true }
                return errno == EPERM
            }
            if !alive { break }
            try? await Task.sleep(nanoseconds: 20_000_000)
        }
    }
}
#endif
