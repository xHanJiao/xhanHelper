import Foundation
import Combine
#if os(macOS)
import AppKit
import CoreGraphics
#endif

#if os(macOS)
/// 主动任务客户端通道（仅 macOS）：30s 轮询投递/待执行 run；单条 execute 流串行执行；
/// grant-only 调用本机 MCP/browser/fs 并回传 tool-result；401/登出立即停止。
@MainActor
final class ProactiveClientService: ObservableObject {
    static let shared = ProactiveClientService()

    private(set) var isRunning = false
    private var baseURL = ""
    private var token = ""
    private var pollTask: Task<Void, Never>?
    private var state = ProactivePollState(pollInterval: 30)
    private let pollInterval: TimeInterval = 30

    // —— 主动发现（reflection）：独立于 tick/executeRun 的 30s 活跃采样 ——
    private var reflectionTask: Task<Void, Never>?
    private var reflectionConfig = ProactiveReflectionConfig()
    private var reflectionTracker = ProactiveReflectionTracker()
    private var reflectionConfigLoaded = false
    private var reflectionConfigLoading = false
    private var reflectionConfigReloadPending = false
    private var lastReflectionConfigAttempt: Date?
    private var reflectionDistributedObservers: [NSObjectProtocol] = []
    private var reflectionWorkspaceObservers: [NSObjectProtocol] = []
    private var reflectionLocked = false
    private var reflectionSleeping = false
    private var reflectionPendingReport = false
    private var reflectionReportInFlight = false
    private var reflectionRetryAt: Date?
    private let reflectionSampleInterval: TimeInterval = 30

    private init() {}

    /// 登录后启动（同一 baseURL/token 重复调用幂等）；登出/401/退出调用 stop()。
    func start(baseURL: String, token: String) {
        guard !baseURL.isEmpty, !token.isEmpty else { return }
        if isRunning && self.baseURL == baseURL && self.token == token { return }
        stop()
        self.baseURL = baseURL
        self.token = token
        state.setLoggedIn(true)
        isRunning = true
        let dismissBaseURL = baseURL
        let dismissToken = token
        ProactivePendingCenter.shared.configureDismiss { ids in
            let api = APIClient(baseURL: dismissBaseURL, token: dismissToken)
            try await api.proactiveDismissDeliveries(ids: ids)
        }
        LogBuffer.shared.info("[Proactive] client service started")
        pollTask = Task { [weak self] in
            while !Task.isCancelled {
                await self?.tick()
                if Task.isCancelled { break }
                try? await Task.sleep(for: .seconds(self?.pollInterval ?? 30))
            }
        }
        startReflectionSampling()
    }

    func stop() {
        pollTask?.cancel()
        pollTask = nil
        stopReflectionSampling()
        ProactivePendingCenter.shared.reset()
        if isRunning {
            LogBuffer.shared.info("[Proactive] client service stopped")
        }
        isRunning = false
        state.setLoggedIn(false)
        baseURL = ""
        token = ""
    }

    // MARK: - Reflection config / activity sampling

    /// 设置页 PUT 成功后调用：立即拉取新配置并更新/清零 tracker（无需重启）。
    func refreshReflectionConfig() {
        guard isRunning else { return }
        Task { [weak self] in await self?.loadReflectionConfig(force: true) }
    }

    private func startReflectionSampling() {
        reflectionConfig = ProactiveReflectionConfig()
        reflectionTracker = ProactiveReflectionTracker(config: reflectionConfig)
        reflectionConfigLoaded = false
        reflectionConfigLoading = false
        reflectionConfigReloadPending = false
        lastReflectionConfigAttempt = nil
        reflectionLocked = false
        reflectionSleeping = false
        reflectionPendingReport = false
        reflectionReportInFlight = false
        reflectionRetryAt = nil
        registerReflectionObservers()
        reflectionTask = Task { [weak self] in await self?.reflectionLoop() }
    }

    private func stopReflectionSampling() {
        reflectionTask?.cancel()
        reflectionTask = nil
        for token in reflectionDistributedObservers {
            DistributedNotificationCenter.default().removeObserver(token)
        }
        for token in reflectionWorkspaceObservers {
            NSWorkspace.shared.notificationCenter.removeObserver(token)
        }
        reflectionDistributedObservers.removeAll()
        reflectionWorkspaceObservers.removeAll()
        reflectionConfig = ProactiveReflectionConfig()
        reflectionTracker = ProactiveReflectionTracker(config: reflectionConfig)
        reflectionConfigLoaded = false
        reflectionConfigLoading = false
        reflectionConfigReloadPending = false
        lastReflectionConfigAttempt = nil
        reflectionLocked = false
        reflectionSleeping = false
        reflectionPendingReport = false
        reflectionReportInFlight = false
        reflectionRetryAt = nil
    }

    private func registerReflectionObservers() {
        let dc = DistributedNotificationCenter.default()
        for (name, locked) in [("com.apple.screenIsLocked", true), ("com.apple.screenIsUnlocked", false)] {
            let token = dc.addObserver(forName: Notification.Name(name), object: nil, queue: .main) { [weak self] _ in
                Task { @MainActor [weak self] in self?.handleReflectionLockState(locked: locked) }
            }
            reflectionDistributedObservers.append(token)
        }
        let wc = NSWorkspace.shared.notificationCenter
        let sleepToken = wc.addObserver(forName: NSWorkspace.willSleepNotification, object: nil, queue: .main) { [weak self] _ in
            Task { @MainActor [weak self] in self?.handleReflectionSleepState(sleeping: true) }
        }
        let wakeToken = wc.addObserver(forName: NSWorkspace.didWakeNotification, object: nil, queue: .main) { [weak self] _ in
            Task { @MainActor [weak self] in self?.handleReflectionSleepState(sleeping: false) }
        }
        reflectionWorkspaceObservers.append(contentsOf: [sleepToken, wakeToken])
    }

    private func handleReflectionLockState(locked: Bool) {
        reflectionLocked = locked
        if locked { resetReflectionActivity() }
    }

    private func handleReflectionSleepState(sleeping: Bool) {
        reflectionSleeping = sleeping
        if sleeping { resetReflectionActivity() }
    }

    private func resetReflectionActivity() {
        _ = reflectionTracker.observe(now: Date(), isSystemActive: false, idleSeconds: .infinity, deltaSeconds: 0)
    }

    private func loadReflectionConfig(force: Bool) async {
        guard isRunning else { return }
        if reflectionConfigLoading {
            if force { reflectionConfigReloadPending = true }
            return
        }
        let now = Date()
        if !force, let last = lastReflectionConfigAttempt, now.timeIntervalSince(last) < 60 { return }
        lastReflectionConfigAttempt = now
        reflectionConfigLoading = true
        defer {
            reflectionConfigLoading = false
            if reflectionConfigReloadPending && isRunning {
                reflectionConfigReloadPending = false
                Task { [weak self] in await self?.loadReflectionConfig(force: true) }
            }
        }
        let url = baseURL
        let tok = token
        let api = APIClient(baseURL: url, token: tok)
        do {
            let cfg = try await api.proactiveGetReflection()
            guard isRunning, baseURL == url else { return }
            reflectionConfig = cfg
            reflectionConfigLoaded = true
            reflectionTracker.updateConfig(cfg)
            if !cfg.enabled {
                reflectionPendingReport = false
                reflectionRetryAt = nil
            }
            LogBuffer.shared.info("[Proactive] reflection config loaded enabled=\(cfg.enabled)")
        } catch {
            guard isRunning, baseURL == url else { return }
            let ns = error as NSError
            if ns.code == 404 {
                reflectionConfig = ProactiveReflectionConfig(enabled: false, activeSeconds: reflectionConfig.activeSeconds, idleResetSeconds: reflectionConfig.idleResetSeconds)
                reflectionConfigLoaded = true
                reflectionTracker.updateConfig(reflectionConfig)
                LogBuffer.shared.warning("[Proactive] reflection unsupported by server (404), disabled")
            } else if ProactiveErrorPolicy.shouldStop(statusCode: ns.code) {
                LogBuffer.shared.error("[Proactive] reflection config unauthorized (401), stopping")
                state.onUnauthorized()
                stop()
            } else {
                LogBuffer.shared.warning("[Proactive] reflection config load failed: \(ns.localizedDescription)")
            }
        }
    }

    private func reflectionLoop() async {
        var lastSampleAt: Date?
        while !Task.isCancelled {
            let now = Date()
            if !reflectionConfigLoaded && !reflectionConfigLoading { await loadReflectionConfig(force: false) }
            if reflectionConfigLoaded && reflectionConfig.enabled {
                let systemActive = !reflectionLocked && !reflectionSleeping
                let idle: Double
                if !systemActive {
                    idle = .infinity
                } else if let anyInput = CGEventType(rawValue: UInt32.max) {
                    let v = CGEventSource.secondsSinceLastEventType(.combinedSessionState, eventType: anyInput)
                    idle = (v.isFinite && v >= 0) ? v : .infinity
                } else {
                    idle = .infinity
                }
                let delta: Int
                if let last = lastSampleAt {
                    delta = Int(min(max(now.timeIntervalSince(last), 0), 60))
                } else {
                    delta = 0
                }
                lastSampleAt = now
                let shouldReport = reflectionTracker.observe(now: now, isSystemActive: systemActive, idleSeconds: idle, deltaSeconds: delta)
                if shouldReport {
                    reflectionPendingReport = true
                    reflectionRetryAt = nil
                }
                if reflectionPendingReport && !reflectionReportInFlight {
                    let retryOK = reflectionRetryAt.map { now >= $0 } ?? true
                    if retryOK {
                        reflectionReportInFlight = true
                        let api = APIClient(baseURL: baseURL, token: token)
                        Task { [weak self] in
                            var response: ProactiveReflectionEligibleResponse?
                            var reportError: Error?
                            do { response = try await api.proactiveReflectionEligible() } catch { reportError = error }
                            self?.finishReflectionEligible(response: response, error: reportError)
                        }
                    }
                }
            } else {
                lastSampleAt = now
            }
            if Task.isCancelled { break }
            try? await Task.sleep(for: .seconds(reflectionSampleInterval))
        }
    }

    private func finishReflectionEligible(response: ProactiveReflectionEligibleResponse?, error: Error?) {
        reflectionReportInFlight = false
        guard isRunning else { return }
        if let response {
            reflectionTracker.markReported(now: Date(), response: response)
            reflectionConfig = reflectionTracker.config
            reflectionPendingReport = false
            reflectionRetryAt = nil
            LogBuffer.shared.info("[Proactive] reflection eligible accepted=\(response.accepted) reason=\(response.reason ?? "-")")
            return
        }
        if let error {
            let ns = error as NSError
            if ProactiveErrorPolicy.shouldStop(statusCode: ns.code) {
                LogBuffer.shared.error("[Proactive] reflection eligible unauthorized (401), stopping")
                reflectionPendingReport = false
                state.onUnauthorized()
                stop()
            } else {
                LogBuffer.shared.warning("[Proactive] reflection eligible transient error: \(ns.localizedDescription)")
                reflectionRetryAt = Date().addingTimeInterval(60)
            }
        }
    }

    /// 单轮：先 pending-deliveries（通知），再 pending-run（最多一条 execute）。轮询与执行不重叠。
    private func tick() async {
        guard state.beginPoll(now: Date()) else { return }
        let polledToken = token
        let api = APIClient(baseURL: baseURL, token: polledToken)
        do {
            let items = try await api.proactivePendingDeliveries()
            guard isRunning, !Task.isCancelled, token == polledToken else { return }
            ProactivePendingCenter.shared.updatePending(items)
            await NotificationManager.shared.syncProactiveDeliveries(items: items)
            guard isRunning, !Task.isCancelled, token == polledToken else { return }
        } catch {
            if handleAPIError(error, context: "pending-deliveries") { return }
        }
        do {
            let run = try await api.proactivePendingRun()
            guard isRunning, !Task.isCancelled, token == polledToken else { return }
            if let run = run,
               state.beginExecute(runID: run.runID) {
                await executeRun(runID: run.runID)
                state.finishExecute(now: Date())
            }
        } catch {
            _ = handleAPIError(error, context: "pending-run")
        }
    }

    /// 处理 API 错误：401 → 取消会话并停服务；瞬时错误只记日志（下一轮继续）。返回是否已停止。
    @discardableResult
    private func handleAPIError(_ error: Error, context: String) -> Bool {
        let ns = error as NSError
        if ProactiveErrorPolicy.shouldStop(statusCode: ns.code) {
            LogBuffer.shared.error("[Proactive] \(context): unauthorized (401), stopping")
            state.onUnauthorized()
            stop()
            return true
        }
        LogBuffer.shared.warning("[Proactive] \(context) transient error: \(ns.localizedDescription)")
        state.handleTransientError(now: Date())
        return false
    }

    /// POST-SSE `/api/proactive/runs/:id/execute`：hello → client_tool_call* → done。
    private func executeRun(runID: String) async {
        let clientTools = await ChatViewModel.collectClientTools() ?? []
        guard let bodyData = try? JSONSerialization.data(withJSONObject: ["client_tools": clientTools]),
              let req = try? APIRequest.makeRequest(
                baseURL: baseURL, token: token,
                path: "/api/proactive/runs/\(runID)/execute", method: "POST",
                body: bodyData, headers: [
                    "Content-Type": "application/json",
                    "Accept": "text/event-stream",
                    APIClient.proactiveClientCapabilitiesHeader: APIClient.proactiveReflectionCapability,
                ]) else {
            LogBuffer.shared.error("[Proactive] execute: failed to build request run=\(runID)")
            return
        }
        let config = URLSessionConfiguration.default
        config.timeoutIntervalForRequest = 300
        let session = URLSession(configuration: config)
        defer { session.invalidateAndCancel() }
        let api = APIClient(baseURL: baseURL, token: token)
        var owner = ProactiveOwnerPolicy.owner(runID: runID, origin: nil)
        var grant: ProactiveGrant?
        var conversationID: String?
        var sawHello = false
        do {
            let (bytes, response) = try await session.bytes(for: req)
            guard let http = response as? HTTPURLResponse else {
                LogBuffer.shared.warning("[Proactive] execute: missing HTTP response run=\(runID)")
                return
            }
            if ProactiveErrorPolicy.shouldStop(statusCode: http.statusCode) {
                state.onUnauthorized()
                NotificationCenter.default.post(name: .authUnauthorized, object: nil, userInfo: ["token": token])
                stop()
                return
            }
            if http.statusCode == 404 || http.statusCode == 409 || http.statusCode == 410 {
                LogBuffer.shared.info("[Proactive] execute ignored HTTP \(http.statusCode) run=\(runID)")
                return
            }
            guard (200...299).contains(http.statusCode) else {
                LogBuffer.shared.warning("[Proactive] execute HTTP \(http.statusCode) run=\(runID)")
                return
            }
            var parser = ProactiveSSEParser()
            for try await line in bytes.lines {
                if Task.isCancelled { break }
                guard let evt = parser.feed(line) else { continue }
                switch evt.event {
                case "hello":
                    if let d = evt.data.data(using: .utf8),
                       let hello = try? JSONDecoder().decode(ProactiveHello.self, from: d) {
                        sawHello = true
                        grant = hello.grant
                        owner = ProactiveOwnerPolicy.owner(runID: hello.runID, origin: hello.origin)
                        LogBuffer.shared.info("[Proactive] execute hello run=\(hello.runID) attempt=\(hello.attempt ?? 0) origin=\(hello.origin ?? "user")")
                    }
                case "client_tool_call":
                    if let d = evt.data.data(using: .utf8),
                       let obj = try? JSONSerialization.jsonObject(with: d) as? [String: Any] {
                        if let cid = obj["conversation_id"] as? String, !cid.isEmpty { conversationID = cid }
                        let effectiveOwner = (obj["owner"] as? String).flatMap { $0.isEmpty ? nil : $0 } ?? owner
                        await handleClientToolCall(obj, grant: grant ?? ProactiveGrant(), owner: effectiveOwner, api: api)
                    } else {
                        LogBuffer.shared.warning("[Proactive] execute bad client_tool_call payload run=\(runID)")
                    }
                case "done":
                    LogBuffer.shared.info("[Proactive] execute done run=\(runID)")
                default:
                    break
                }
            }
        } catch {
            if Task.isCancelled {
                LogBuffer.shared.info("[Proactive] execute cancelled run=\(runID)")
            } else {
                LogBuffer.shared.warning("[Proactive] execute stream error run=\(runID): \(error.localizedDescription)")
            }
        }
        await ClientToolExecutor.shared.closeOwnedTabs(owner: owner, conversationID: conversationID)
        LogBuffer.shared.info("[Proactive] execute finished run=\(runID) hello=\(sawHello)")
    }

    private func handleClientToolCall(_ obj: [String: Any], grant: ProactiveGrant, owner: String, api: APIClient) async {
        guard let callID = obj["call_id"] as? String, !callID.isEmpty,
              let toolName = obj["tool_name"] as? String, !toolName.isEmpty else {
            LogBuffer.shared.warning("[Proactive] client_tool_call missing call_id/tool_name")
            return
        }
        let arguments = (obj["arguments"] as? [String: Any]) ?? [:]
        let budgetBytes = (obj["result_budget_bytes"] as? NSNumber)?.intValue
        let timeoutSecs = (obj["timeout_secs"] as? NSNumber)?.doubleValue
        let conversationID = obj["conversation_id"] as? String
        let result = await ClientToolExecutor.shared.executeProactive(
            flatName: toolName, arguments: arguments, grant: grant, owner: owner,
            conversationID: conversationID, budgetBytes: budgetBytes, timeoutSecs: timeoutSecs)
        do {
            if let err = result.serverError {
                try await api.submitToolResult(callId: callID, resultJSON: result.serverResult, error: err)
            } else if let data = result.serverResult {
                try await api.submitToolResult(callId: callID, resultJSON: data)
            } else {
                try await api.submitToolResult(callId: callID, resultJSON: Data("{}".utf8))
            }
            LogBuffer.shared.info("[Proactive] client tool result submitted: \(toolName) call_id=\(callID)")
        } catch {
            let ns = error as NSError
            if ProactiveErrorPolicy.shouldStop(statusCode: ns.code) {
                state.onUnauthorized()
                stop()
            } else {
                LogBuffer.shared.warning("[Proactive] submit tool result failed: \(toolName) \(ns.localizedDescription)")
            }
        }
    }
}

/// 极简 SSE 解析（execute 流：hello / client_tool_call / done + 注释心跳）。
struct ProactiveSSEParser {
    private var event = ""
    private var dataLines: [String] = []

    mutating func feed(_ rawLine: String) -> (event: String, data: String)? {
        let line = rawLine.hasSuffix("\r") ? String(rawLine.dropLast()) : rawLine
        if line.isEmpty { return flush() }
        if line.hasPrefix(":") {
            // 注释/心跳行：若上一帧缺空行分隔，先把它交出去
            return flush()
        }
        if line.hasPrefix("event:") {
            // 防御：空行被吞时，新 event 行也视为上一帧结束
            let prev = flush()
            event = String(line.dropFirst("event:".count)).trimmingCharacters(in: .whitespaces)
            return prev
        } else if line.hasPrefix("data:") {
            var d = String(line.dropFirst("data:".count))
            if d.hasPrefix(" ") { d.removeFirst() }
            dataLines.append(d)
        }
        return nil
    }

    mutating func flush() -> (event: String, data: String)? {
        guard !dataLines.isEmpty || !event.isEmpty else { return nil }
        let e = event.isEmpty ? "message" : event
        let d = dataLines.joined(separator: "\n")
        event = ""
        dataLines.removeAll(keepingCapacity: true)
        return (e, d)
    }
}
#endif
