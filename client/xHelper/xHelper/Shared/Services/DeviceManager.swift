import Combine
import Foundation
import Security

@MainActor
class DeviceManager: ObservableObject {
    @Published var token: String?
    @Published var userId: String?
    @Published var username: String?
    @Published var isAdmin = false
    @Published var isLoggedIn = false
    /// 被动失效（401）标记：登录页据此提示；手动退出不置位。
    @Published var sessionExpired = false
    @Published var isVerifying = false
    @Published var defaultConversation: ConversationData?
    @Published var knownUsernames: [String] = []

    #if os(macOS)
    /// 本地模式：后端已 ready 但载入默认会话失败时的错误（供启动门展示 + 重试）。
    @Published var localBootstrapError: String?
    /// 防止 `.task` 与 `.onChange` 两条路径并发重入 `onLocalBackendReady()`。
    private var isLoadingLocalBootstrap = false
    #endif

    private static let legacyTokenKey = "xhan_user_token"
    private let tokenStore: CloudTokenStore
    /// 上次启动/读取时钥匙串读失败（非 denied）且没拿到 token：回前台时重试。
    private var tokenLoadRetryable = false
    private let userIdKey = "xhan_user_id"
    private let usernameKey = "xhan_username"
    private let isAdminKey = "xhan_is_admin"
    private let knownUsernamesKey = "xhan_known_usernames"
    private let deviceIDKey = "xhan_device_id"
    private let maxKnownUsernames = 10
    private let defaultConvKey = "xhan_default_conversation_id"
    private var refreshTimer: Timer?
    private let refreshInterval: TimeInterval = 3600
    /// 回前台校验节流：被踢后不必等到下一次整点续期。
    private var lastForegroundCheck = Date.distantPast
    private var authCancellable: AnyCancellable?
    /// 会话失效前由 ContentView 注入：抓取当前未发内容（前台校验等非 SSE 路径）。
    var onSessionExpiring: (() -> Void)?

    #if DEBUG
    static let defaultBaseURL = "http://localhost:8080"
    #else
    static let defaultBaseURL = "https://helper.xhanx.cn"
    #endif

    var baseURL: String {
        #if os(macOS)
        // 本地模式：连 app 自拉起的内嵌后端。
        if LocalBackendManager.isActive {
            return LocalBackendManager.shared.baseURL
        }
        // 2026-12-06：正常构建不再读 xhan_server_url（服务地址已从设置删除）。
        // 仅 DEBUG UI 测试实例保留逃生口，用于连外部 dev server（XHAN_UITEST_DEV_SERVER）。
        #if DEBUG
        if LocalPaths.instanceSlug != nil, let override = LocalPaths.serverURLOverride {
            return override
        }
        #endif
        return Self.defaultBaseURL
        #elseif DEBUG
        return LocalPaths.serverURLOverride ?? Self.defaultBaseURL
        #else
        return Self.defaultBaseURL
        #endif
    }

    /// 网页链接（分享页等前端页面）的源地址。
    /// 本地开发：前端跑在 5173（Vite）、后端 8080，两者不同源，分享链接必须指向前端；
    /// 线上：前端与 API 同源（helper.xhanx.cn）。
    #if DEBUG
    static let defaultWebBaseURL = "http://localhost:5173"
    #else
    static let defaultWebBaseURL = "https://helper.xhanx.cn"
    #endif

    static var webBaseURL: String {
        #if os(macOS)
        if let override = LocalPaths.webURLOverride {
            return override
        }
        // 逃生口（服务地址指向远端/自定义后端）时前端不在本地端口上——回退默认
        // （Debug=Vite 5173 / Release=helper.xhanx.cn）。不能跟着本地端口走，否则
        // 分享页 / 浏览·调试面板会指到没人监听的 127.0.0.1，白屏且无提示。
        if !LocalBackendManager.isActive {
            return Self.defaultWebBaseURL
        }
        // 本地模式：前端由内嵌 Go 托管，与 API 同源。
        return LocalBackendManager.shared.baseURL
        #elseif DEBUG
        return LocalPaths.webURLOverride ?? Self.defaultWebBaseURL
        #else
        return Self.defaultWebBaseURL
        #endif
    }

    init() {
        self.tokenStore = Self.makeTokenStore()
        // 活动埋点已下线：首启清掉旧版遗留的本地队列目录（只删 dataRoot/activity）。
        if let error = LocalPaths.removeRetiredActivityQueue(under: LocalPaths.dataRoot) {
            LogBuffer.shared.warning("清理旧活动埋点队列失败：\(error)")
        }
        observeAuthFailures()
        #if os(macOS)
        if LocalBackendManager.isActive {
            // 本地模式：无登录流程，token 由 app 生成、与后端共享；等后端 ready 再载默认会话。
            self.token = LocalBackendManager.shared.token
            self.userId = nil
            self.username = nil
            self.knownUsernames = []
            self.isLoggedIn = false
            LogBuffer.shared.info("app launched in local backend mode")
            return
        }
        #endif
        #if os(macOS)
        // 非本地模式的启动日志：便于确认当前连的是哪个后端（Debug=localhost:8080 / Release=云端）。
        LogBuffer.shared.info("app launched in server mode (server=\(baseURL))")
        #endif
        let tokenOutcome = tokenStore.loadOutcome()
        self.token = tokenOutcome.token
        self.tokenLoadRetryable = tokenOutcome.retryable
        self.userId = UserDefaults.standard.string(forKey: userIdKey)
        self.username = UserDefaults.standard.string(forKey: usernameKey)
        self.isAdmin = UserDefaults.standard.bool(forKey: isAdminKey)
        self.knownUsernames = UserDefaults.standard.stringArray(forKey: knownUsernamesKey) ?? []
        if let current = self.username, !self.knownUsernames.contains(current) {
            self.knownUsernames.insert(current, at: 0)
        }
        self.isLoggedIn = token != nil
        LogBuffer.shared.info("app launched, hasToken=\(self.isLoggedIn ? "yes" : "no")")
        if self.isLoggedIn {
            self.isVerifying = true
            Task { await verifyToken() }
        }
    }

    /// 云端 token 存储：Keychain 为准，旧 UserDefaults 值自动迁移；测试实例走 UserDefaults。
    private static func makeTokenStore() -> CloudTokenStore {
        let defaults = UserDefaults.standard
        let key = Self.legacyTokenKey
        let warn: (String) -> Void = { message in
            Task { @MainActor in LogBuffer.shared.warning(message) }
        }
        // 测试实例不碰钥匙串：dev_auth.py 每轮往 UserDefaults 注入新 token，
        // 上一轮留在钥匙串的旧 token 会打架（同 LocalSecretsStore 的测试实例口径）。
        if LocalPaths.instanceSlug != nil {
            return CloudTokenStore.legacyOnly(
                readLegacy: { defaults.string(forKey: key) },
                writeLegacy: { defaults.set($0, forKey: key) },
                deleteLegacy: { defaults.removeObject(forKey: key) },
                logWarning: warn
            )
        }
        return CloudTokenStore.keychain(
            readKeychain: {
                switch LocalKeychain.read(LocalKeychain.cloudTokenAccount) {
                case .found(let token): return .found(token)
                case .notFound: return .notFound
                case .denied: return .denied
                case .failed(let status): return .failed(status)
                }
            },
            writeKeychain: { LocalKeychain.set($0, for: LocalKeychain.cloudTokenAccount, logFailure: false) },
            deleteKeychain: {
                let status = LocalKeychain.delete(LocalKeychain.cloudTokenAccount, logFailure: false)
                return CloudTokenStore.normalizedDeleteStatus(status, itemNotFoundStatus: errSecItemNotFound)
            },
            readLegacy: { defaults.string(forKey: key) },
            writeLegacy: { defaults.set($0, forKey: key) },
            deleteLegacy: { defaults.removeObject(forKey: key) },
            logWarning: warn
        )
    }

    // MARK: 设备标识 / 会话失效

    /// 设备标识：首次生成后持久化，服务端据此「同设备重登替换旧 token」。
    var deviceID: String {
        if let id = UserDefaults.standard.string(forKey: deviceIDKey), !id.isEmpty {
            return id
        }
        let id = UUID().uuidString
        UserDefaults.standard.set(id, forKey: deviceIDKey)
        return id
    }

    private func observeAuthFailures() {
        authCancellable = NotificationCenter.default.publisher(for: .authUnauthorized)
            .receive(on: DispatchQueue.main)
            .sink { [weak self] note in
                let notified = note.userInfo?["token"] as? String
                Task { @MainActor [weak self] in
                    guard let self else { return }
                    // 只认当前 token：后台旧 token 快照不能把刚登录的会话踢掉
                    guard let notified, let current = self.token, notified == current else { return }
                    LogBuffer.shared.error("session invalidated by server (401), logging out")
                    self.onSessionExpiring?()
                    self.sessionExpired = true
                    self.clearAuthState()
                }
            }
    }

    /// 回前台补一次续期校验（节流 5 分钟）。本地模式无登录概念，直接返回。
    /// 上次启动读钥匙串瞬时失败（锁着 / 交互不允许）时先重试恢复 token，避免晾在登录页直到重启。
    func verifySessionOnForeground() async {
        #if os(macOS)
        if LocalBackendManager.isActive { return }
        #endif
        if token == nil {
            guard tokenLoadRetryable else { return }
            guard Date().timeIntervalSince(lastForegroundCheck) >= 300 else { return }
            lastForegroundCheck = Date()
            let outcome = tokenStore.loadOutcome()
            tokenLoadRetryable = outcome.retryable
            guard let restored = outcome.token else { return }
            token = restored
            isLoggedIn = true
            isVerifying = true
            await verifyToken()
            return
        }
        guard Date().timeIntervalSince(lastForegroundCheck) >= 300 else { return }
        lastForegroundCheck = Date()
        await performTokenRefresh()
    }

    private func verifyToken() async {
        await performTokenRefresh()
        // 续期自己吃到 401 时已经把会话清干净了（见 performTokenRefresh 的 401 分支）：
        // 再往下必是一个 401 请求，会重复打一次「失败」并把状态说错（明明已登出，日志却写「保留登录」）
        guard token != nil else {
            isVerifying = false
            return
        }
        do {
            try await getDefaultConversationInfo()
            LogBuffer.shared.info("verifyToken: ok")
            startTokenRefresh()
        } catch let error as NSError where error.code == 401 {
            LogBuffer.shared.error("verifyToken rejected (401), logging out")
            onSessionExpiring?()
            sessionExpired = true
            clearAuthState()
        } catch {
            // 连不上 / 超时 / 5xx ≠ 会话失效：保留登录，只报错。否则后端没起一次就把 token 删了，
            // 下次启动直接是未登录，双 ⌘ 语音等常驻能力全跟着失效（docs/bugs/068）
            LogBuffer.shared.error("verifyToken failed (保留登录): \(error)")
            // 会话还在，3600s 续期定时器必须照常起（do 分支只在成功时才走到）
            startTokenRefresh()
        }
        isVerifying = false
    }

    #if os(macOS)
    /// 本地后端就绪后调用：接管本地 token 并加载默认会话（本地没有登录流程）。
    /// 幂等：`.task` 与 `.onChange` 都可能触发，已在跑 / 已登录就直接返回。
    func onLocalBackendReady() async {
        guard LocalBackendManager.isActive else { return }
        guard !isLoggedIn, !isLoadingLocalBootstrap else { return }
        isLoadingLocalBootstrap = true
        localBootstrapError = nil
        token = LocalBackendManager.shared.token
        isVerifying = true
        defer {
            isVerifying = false
            isLoadingLocalBootstrap = false
        }
        do {
            try await getDefaultConversationInfo()
            isAdmin = true
            UserDefaults.standard.set(true, forKey: isAdminKey)
            isLoggedIn = true
            LogBuffer.shared.info("local backend ready: default conversation loaded")
        } catch {
            // 不静默：暴露给启动门展示错误态 + 重试，别让 UI 永久停在 spinner。
            localBootstrapError = "本地服务已就绪，但载入会话失败：\(error.localizedDescription)"
            LogBuffer.shared.error("local: 加载默认会话失败: \(error)")
        }
    }
    #endif

    @discardableResult
    private func clearAuthState() -> Task<Void, Never> {
        stopTokenRefresh()
        Task { @MainActor in await XHWebViewAuth.clearAuthCookies() }
        tokenStore.clear()
        tokenLoadRetryable = false
        UserDefaults.standard.removeObject(forKey: userIdKey)
        UserDefaults.standard.removeObject(forKey: usernameKey)
        UserDefaults.standard.removeObject(forKey: defaultConvKey)
        UserDefaults.standard.removeObject(forKey: isAdminKey)
        token = nil
        userId = nil
        username = nil
        isAdmin = false
        isLoggedIn = false
        defaultConversation = nil
        #if os(macOS)
        // 登出 / 401 / 会话失效共用入口：停掉所有用户 MCP 进程（幂等）。
        // logout() 会 await 该 Task；后台 401 路径 fire-and-forget 不阻塞。
        return Task { await MCPManager.shared.shutdown(closeExternal: false) }
        #else
        return Task {}
        #endif
    }

    func logout() async {
        #if os(macOS)
        if LocalBackendManager.isActive {
            // 本地模式没有登出概念；访问门由 Touch ID 管（2B-4）。仍走同一清理入口停 MCP 进程。
            await MCPManager.shared.shutdown(closeExternal: false)
            return
        }
        #endif
        sessionExpired = false
        if let t = token {
            do {
                let req = try APIRequest.makeRequest(
                    baseURL: baseURL, token: t, path: "/api/auth/logout", method: "POST")
                _ = try await APIRequest.send(req)
            } catch {
                // 登出是尽力而为：清本地态优先，失败只记录
                LogBuffer.shared.warning("logout request failed: \(error.localizedDescription)")
            }
        }
        let shutdownTask = clearAuthState()
        await shutdownTask.value
    }

    func login(username: String, password: String) async throws {
        let body = ["username": username, "password": password, "device_id": deviceID]
        let data = try JSONEncoder().encode(body)
        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: nil, path: "/api/auth/login", method: "POST",
            body: data, headers: ["Content-Type": "application/json"])
        let (respData, resp) = try await APIRequest.send(req)
        guard resp.statusCode == 200 else {
            let msg = APIRequest.apiErrorMessage(from: respData, status: resp.statusCode)
            throw NSError(domain: "Auth", code: 401, userInfo: [NSLocalizedDescriptionKey: msg])
        }
        isVerifying = true
        defer { isVerifying = false }
        try saveAuthResponse(respData, username: username)
        LogBuffer.shared.info("login: token saved, user=\(username)")
        startTokenRefresh()
        try await getDefaultConversationInfo()
        LogBuffer.shared.debug("login: default conv loaded, id=\(self.defaultConversation?.id ?? "nil")")
    }

    func register(username: String, password: String) async throws {
        let body = ["username": username, "password": password, "device_id": deviceID]
        let data = try JSONEncoder().encode(body)
        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: nil, path: "/api/auth/register", method: "POST",
            body: data, headers: ["Content-Type": "application/json"])
        let (respData, resp) = try await APIRequest.send(req)
        guard resp.statusCode == 200 else {
            let msg = APIRequest.apiErrorMessage(from: respData, status: resp.statusCode)
            throw NSError(domain: "Auth", code: 409, userInfo: [NSLocalizedDescriptionKey: msg])
        }
        isVerifying = true
        defer { isVerifying = false }
        try saveAuthResponse(respData, username: username)
        LogBuffer.shared.info("register: token saved, user=\(username)")
        startTokenRefresh()
        try await getDefaultConversationInfo()
        LogBuffer.shared.debug("register: default conv loaded, id=\(self.defaultConversation?.id ?? "nil")")
    }

    private func saveAuthResponse(_ data: Data, username: String) throws {
        let wrapper = try JSONDecoder().decode(APIResponse<AuthResponse>.self, from: data)
        if wrapper.status == "error" || wrapper.errorCode != 0 {
            let msg = wrapper.errMsg.isEmpty ? "unknown error" : wrapper.errMsg
            throw NSError(domain: "Auth", code: wrapper.errorCode, userInfo: [NSLocalizedDescriptionKey: msg])
        }
        guard let result = wrapper.data else {
            throw NSError(domain: "Auth", code: 500, userInfo: [NSLocalizedDescriptionKey: "empty response"])
        }
        self.token = result.token
        self.userId = result.userId
        self.username = username
        let admin = result.isAdmin ?? false
        self.isAdmin = admin
        UserDefaults.standard.set(admin, forKey: isAdminKey)
        self.isLoggedIn = true
        self.sessionExpired = false
        tokenStore.save(result.token)
        tokenLoadRetryable = false
        UserDefaults.standard.set(result.userId, forKey: userIdKey)
        UserDefaults.standard.set(username, forKey: usernameKey)
        rememberUsername(username)
    }

    private func rememberUsername(_ name: String) {
        guard !name.isEmpty else { return }
        var list = knownUsernames.filter { $0 != name }
        list.insert(name, at: 0)
        if list.count > maxKnownUsernames {
            list = Array(list.prefix(maxKnownUsernames))
        }
        knownUsernames = list
        UserDefaults.standard.set(list, forKey: knownUsernamesKey)
    }
    
    private func getDefaultConversationInfo() async throws {
        guard let token = token else {
            throw URLError(.userAuthenticationRequired)
        }
        let req = try APIRequest.makeRequest(
            baseURL: baseURL, token: token, path: "/api/conversations/default")
        let (respData, resp) = try await APIRequest.send(req)
        let statusCode = resp.statusCode
        guard statusCode == 200 else {
            let body = String(data: respData, encoding: .utf8) ?? ""
            LogBuffer.shared.error("getDefaultConversationInfo failed: status=\(statusCode), body=\(body.prefix(200))")
            let msg = APIRequest.apiErrorMessage(from: respData, status: statusCode)
            // 带上状态码：401 才是「会话失效」，其余（0 = 没连上、5xx）不能当成掉登录
            throw NSError(domain: "xhanHelper.http", code: statusCode,
                          userInfo: [NSLocalizedDescriptionKey: msg])
        }
        
        let conversation = try saveDefaultConversationInfo(respData)
        self.defaultConversation = conversation
        UserDefaults.standard.set(conversation.id, forKey: defaultConvKey)
    }
    
    private func saveDefaultConversationInfo(_ respData: Data) throws -> ConversationData {
        let response = try JSONDecoder().decode(APIResponse<ConversationData>.self, from: respData)
        guard let data = response.data else {
            throw URLError(.cannotParseResponse)
        }
        return data
    }

    // MARK: Token Refresh

    private func startTokenRefresh() {
        stopTokenRefresh()
        refreshTimer = Timer.scheduledTimer(withTimeInterval: refreshInterval, repeats: true) { [weak self] _ in
            guard let self else { return }
            Task { await self.performTokenRefresh() }
        }
    }

    private func stopTokenRefresh() {
        refreshTimer?.invalidate()
        refreshTimer = nil
    }

    private func performTokenRefresh() async {
        guard let token = token else { return }
        let api = APIClient(baseURL: baseURL, token: token)
        do {
            if let flag = try await api.refreshToken() {
                isAdmin = flag
                UserDefaults.standard.set(flag, forKey: isAdminKey)
            }
            LogBuffer.shared.info("token refreshed ok")
        } catch let error as NSError where error.code == 401 {
            LogBuffer.shared.error("token refresh rejected (401), logging out")
            onSessionExpiring?()
            sessionExpired = true
            clearAuthState()
        } catch {
            LogBuffer.shared.error("token refresh failed: \(error)")
        }
    }
}


struct AuthResponse: Codable {
    let token: String
    let userId: String
    let isAdmin: Bool?

    enum CodingKeys: String, CodingKey {
        case token
        case userId = "user_id"
        case isAdmin = "is_admin"
    }
}

private struct APIResponse<T: Decodable>: Decodable {
    let status: String
    let errorCode: Int
    let errMsg: String
    let data: T?
}

struct ConversationData: Codable {
    let agentId: String?
    let agentName: String?
    let createdAt: String
    let id: String
    let isDefault: Bool
    let title: String
    let updatedAt: String
    let mode: String?

    enum CodingKeys: String, CodingKey {
        case agentId = "agent_id"
        case agentName = "agent_name"
        case createdAt = "created_at"
        case id
        case isDefault = "is_default"
        case title
        case updatedAt = "updated_at"
        case mode
    }
}
