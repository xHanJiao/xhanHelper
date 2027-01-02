#if DEBUG && os(macOS)
import AppKit
import Foundation
import Network

/// 测试桥读取右栏面板状态的只读入口。面板 view model 由 ContentView 私有持有，
/// 这里用 weak registry 暴露，避免让产品代码知道测试桥。
@MainActor
final class PanelStateRegistry {
    static let shared = PanelStateRegistry()
    private init() {}

    weak var bills: BillViewModel?
    weak var memories: MemoryViewModel?
    weak var artifacts: ArtifactViewModel?
    weak var documents: DocumentViewModel?
    weak var images: ImageViewModel?

    func attach(
        bills: BillViewModel,
        memories: MemoryViewModel,
        artifacts: ArtifactViewModel,
        documents: DocumentViewModel,
        images: ImageViewModel
    ) {
        self.bills = bills
        self.memories = memories
        self.artifacts = artifacts
        self.documents = documents
        self.images = images
    }
}

/// Debug-only 本地测试桥（P0b）：只绑 127.0.0.1、只读/操作测试实例的浏览器状态。
///
/// 开启条件：`--test-bridge` + 测试实例（`XHAN_UITEST_SLUG`，由 `TestInstance` 注入）。
/// 端口由内核分配（0），token 与端口写到 `<dataRoot>/test-bridge.json`（0600），
/// 空闲 30 分钟自动停止并删文件。不做任意 JS eval、不写 prod 库、不碰用户 Keychain。
///
/// 协议：`GET /health`、`GET /capabilities`、`POST /command`（Bearer token）。
/// 命令清单以 `commandNames` 为准（含只读探针 `artifact_identity` 等）。
@MainActor
final class XHTestBridge {
    static let shared = XHTestBridge()
    static let protocolVersion = 1
    static let infoFileName = "test-bridge.json"
    static let idleTimeout: TimeInterval = 30 * 60

    private var listener: NWListener?
    private var token = ""
    private var infoURL: URL?
    private var idleTimer: DispatchSourceTimer?
    private let queue = DispatchQueue(label: "cn.xhan.xhanHelper.testbridge")
    private var lastActivity = Date()
    private let startedAt = Date()
    private static var boundAddress: String?

    private init() {}

    /// App 启动时调用；不是测试实例或没带 `--test-bridge` 就什么都不做。
    func startIfRequested() {
        guard ProcessInfo.processInfo.arguments.contains("--test-bridge") else { return }
        guard let slug = LocalPaths.instanceSlug else {
            LogBuffer.shared.warning("[TestBridge] --test-bridge 只在测试实例生效（缺 XHAN_UITEST_SLUG）")
            return
        }
        start(slug: slug)
    }

    private func start(slug: String) {
        guard listener == nil else { return }
        token = UUID().uuidString.replacingOccurrences(of: "-", with: "")
            + UUID().uuidString.replacingOccurrences(of: "-", with: "")
        do {
            // 必须显式绑回环：`NWListener(using: .tcp)` 默认监听 *:port（全接口）。
            let parameters = NWParameters.tcp
            parameters.requiredLocalEndpoint = .hostPort(host: "127.0.0.1", port: .any)
            let listener = try NWListener(using: parameters)
            listener.newConnectionHandler = { [weak self] connection in
                Task { @MainActor in self?.accept(connection) }
            }
            listener.stateUpdateHandler = { [weak self] state in
                Task { @MainActor in
                    guard let self else { return }
                    switch state {
                    case .ready:
                        guard let port = self.listener?.port?.rawValue else { return }
                        Self.boundAddress = "127.0.0.1:\(port)"
                        self.writeInfo(port: port, slug: slug)
                    case .failed(let error):
                        LogBuffer.shared.error("[TestBridge] listener 失败：\(error.localizedDescription)")
                        self.stop(reason: "listener failed")
                    default:
                        break
                    }
                }
            }
            self.listener = listener
            listener.start(queue: queue)
            startIdleTimer()
            LogBuffer.shared.info("[TestBridge] 已启动（等待端口分配）slug=\(slug)")
        } catch {
            LogBuffer.shared.error("[TestBridge] 无法启动：\(error.localizedDescription)")
        }
    }

    private func stop(reason: String) {
        guard listener != nil else { return }
        listener?.cancel()
        listener = nil
        idleTimer?.cancel()
        idleTimer = nil
        if let infoURL {
            // 同 slug 双开时（旧实例还没退干净）别删别人的清单：只删属于本进程的那份。
            var ours = false
            if let data = try? Data(contentsOf: infoURL),
               let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
               let pid = object["pid"] as? Int {
                ours = pid == Int(ProcessInfo.processInfo.processIdentifier)
            }
            if ours { try? FileManager.default.removeItem(at: infoURL) }
        }
        infoURL = nil
        LogBuffer.shared.info("[TestBridge] 已停止：\(reason)")
    }

    private func writeInfo(port: UInt16, slug: String) {
        let dir = LocalPaths.dataRoot
        let url = dir.appendingPathComponent(Self.infoFileName)
        let info: [String: Any] = [
            "protocol": Self.protocolVersion,
            "port": Int(port),
            "token": token,
            "pid": ProcessInfo.processInfo.processIdentifier,
            "slug": slug,
            "started_at": Self.isoString(startedAt),
        ]
        do {
            try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
            let data = try JSONSerialization.data(withJSONObject: info, options: [.prettyPrinted, .sortedKeys])
            // 上次被 SIGKILL 时清单会残留（createFile 遇到已存在会直接 false）：先删再建。
            try? FileManager.default.removeItem(at: url)
            // 创建时就带 0600，避免"先 0644 再 chmod"的窗口。
            guard FileManager.default.createFile(atPath: url.path, contents: data,
                                                 attributes: [.posixPermissions: 0o600]) else {
                throw CocoaError(.fileWriteUnknown)
            }
            infoURL = url
            LogBuffer.shared.info("[TestBridge] 端口 \(port)，清单 \(url.path)")
        } catch {
            LogBuffer.shared.error("[TestBridge] 写清单失败：\(error.localizedDescription)")
            stop(reason: "info write failed")
        }
    }

    /// App 退出时清掉清单，避免下轮启动读到指向旧进程的端口。
    func shutdown() {
        stop(reason: "app terminate")
    }

    private func startIdleTimer() {
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + 60, repeating: 60)
        timer.setEventHandler { [weak self] in
            Task { @MainActor in
                guard let self, Date().timeIntervalSince(self.lastActivity) > Self.idleTimeout else { return }
                self.stop(reason: "idle")
            }
        }
        timer.resume()
        idleTimer = timer
    }

    // MARK: - HTTP

    private func accept(_ connection: NWConnection) {
        connection.start(queue: queue)
        receive(connection, buffer: Data())
    }

    private func receive(_ connection: NWConnection, buffer: Data) {
        connection.receive(minimumIncompleteLength: 1, maximumLength: 64 * 1024) { [weak self] data, _, isComplete, error in
            Task { @MainActor in
                guard let self else { connection.cancel(); return }
                var next = buffer
                if let data { next.append(data) }
                if next.count > 1_048_576 {
                    self.respond(connection, status: 413, payload: ["ok": false, "error": "request too large"])
                    return
                }
                if let request = Self.parseRequest(next) {
                    self.route(request, connection)
                } else if isComplete || error != nil {
                    connection.cancel()
                } else {
                    self.receive(connection, buffer: next)
                }
            }
        }
    }

    private func route(_ request: Request, _ connection: NWConnection) {
        lastActivity = Date()
        guard request.path == "/health" || request.headers["authorization"] == "Bearer \(token)" else {
            respond(connection, status: 401, payload: ["ok": false, "error": "unauthorized"])
            return
        }
        switch (request.method, request.path) {
        case ("GET", "/health"):
            respond(connection, status: 200, payload: ["ok": true, "protocol": Self.protocolVersion])
        case ("GET", "/capabilities"):
            respond(connection, status: 200, payload: [
                "ok": true,
                "protocol": Self.protocolVersion,
                "commands": Self.commandNames,
            ])
        case ("POST", "/command"):
            let json = try? JSONSerialization.jsonObject(with: request.body)
            guard let object = json as? [String: Any],
                  let command = object["command"] as? String, !command.isEmpty else {
                respond(connection, status: 400, payload: ["ok": false, "error": "body 需要 {command, args}"])
                return
            }
            let args = object["args"] as? [String: Any] ?? [:]
            Task { @MainActor in
                let (status, payload) = await self.execute(command, args: args)
                self.respond(connection, status: status, payload: payload)
            }
        default:
            respond(connection, status: 404, payload: ["ok": false, "error": "unknown endpoint"])
        }
    }

    private func respond(_ connection: NWConnection, status: Int, payload: [String: Any]) {
        let body = (try? JSONSerialization.data(withJSONObject: payload, options: [.sortedKeys])) ?? Data("{}".utf8)
        let reason = Self.reason(for: status)
        let head = "HTTP/1.1 \(status) \(reason)\r\nContent-Type: application/json; charset=utf-8\r\nContent-Length: \(body.count)\r\nConnection: close\r\n\r\n"
        var data = Data(head.utf8)
        data.append(body)
        connection.send(content: data, completion: .contentProcessed { _ in connection.cancel() })
    }

    // MARK: - Commands

    private static let commandNames = [
        "state", "browser_data", "open_url", "open_file", "clear_data", "set_engine", "browser_tool",
        "select_tab", "reset_engine_preferences", "close_all_tabs", "refresh_active_panel",
        "refresh_home", "refresh_conversations", "reload_conversation",
        "open_file_panel", "resize_window", "set_sidebar_open", "set_sidebar_width",
        "set_pip", "set_draft_attachments", "set_composer_overlays", "show_launch_tip",
        "simulate_launch",
        "set_panel_search", "set_font_scale", "set_draft_text",
        "simulate_client_tool_call", "simulate_tool_confirm", "logs", "quit",
        "artifact_identity",
    ]

    private func execute(_ command: String, args: [String: Any]) async -> (Int, [String: Any]) {
        let provider = BrowserToolProvider.shared
        switch command {
        case "state":
            return (200, ["ok": true, "result": state()])

        case "browser_data":
            // 只读快照：断言收藏/历史/下载的落库结果，不提供写入口。
            let bookmarks = BookmarkStore.shared.bookmarks.map { b in
                ["id": b.id.uuidString, "title": b.title, "url": b.url,
                 "host": b.host, "is_folder": b.isFolder]
            }
            let history = HistoryStore.shared.entries.prefix(100).map { e in
                ["id": e.id.uuidString, "title": e.title, "url": e.url, "host": e.host]
            }
            let downloads = DownloadHistoryStore.shared.records.prefix(100).map { r in
                ["id": r.id.uuidString, "filename": r.filename, "state": r.state.rawValue]
            }
            return (200, ["ok": true, "result": [
                "bookmarks": bookmarks,
                "history": history,
                "downloads": downloads,
                "bookmarks_bar_visible": BookmarksBarState.shared.isVisible,
            ]])

        case "refresh_active_panel":
            guard let panel = provider.rightSidebar?.activePanel else {
                return (409, ["ok": false, "error": "右栏没有活动面板"])
            }
            NotificationCenter.default.post(
                name: .sidebarPanelAction,
                object: SidebarPanelActionEvent(panel: panel, action: .refresh)
            )
            return (200, ["ok": true, "result": ["panel": panel.rawValue]])

        case "refresh_home":
            // 测试用：等价一轮对话结束，让首页六路数据与面板缓存回源。
            NotificationCenter.default.post(name: .chatTurnEnded, object: nil)
            return (200, ["ok": true, "result": ["refreshed": true]])

        case "artifact_identity":
            // 只读探针：最近一次灵阅 show() 的 spec.viewIdentity（tab 不存在/无记录返回 404）。
            guard let id = args["artifact_id"] as? String, !id.isEmpty else {
                return (400, ["ok": false, "error": "缺 artifact_id"])
            }
            guard let identity = ArtifactOpenCoordinator.shared.identity(for: id) else {
                return (404, ["ok": false, "error": "没有灵阅 identity：\(id)"])
            }
            return (200, ["ok": true, "result": ["artifact_id": id, "identity": identity]])

        case "refresh_conversations":
            // 测试用：数据工厂直写测试库 / API 改名后，让顶栏下拉重载列表。
            NotificationCenter.default.post(name: .conversationListNeedsRefresh, object: nil)
            return (200, ["ok": true, "result": ["refreshed": true]])

        case "reload_conversation":
            // 测试用：等价 scene 激活刷新，让当前会话从服务端 + 本地卡片存储重新加载。
            guard let tab = ChatTabManager.current?.currentTab,
                  let cid = tab.conversationId, !cid.isEmpty,
                  !tab.viewModel.isTurnActive else {
                return (409, ["ok": false, "error": "当前没有已落库且空闲的会话"])
            }
            await tab.viewModel.loadConversation(
                id: cid, title: tab.title, mode: tab.viewModel.mode,
                preserveTransientState: true
            )
            return (200, ["ok": true, "result": ["reloaded": cid]])

        case "browser_tool":
            // Debug-only：测试 owner 直接调用生产 BrowserToolProvider.execute(...)，不经 LLM；
            // 不绕过执行层用户标签授权（无授权写用户标签仍由生产逻辑拒绝）。
            guard let tool = args["tool"] as? String, !tool.isEmpty else {
                return (400, ["ok": false, "error": "缺 tool"])
            }
            let toolArgs = args["arguments"] as? [String: Any] ?? [:]
            // owner 传 null 走 owner == nil 路径（如 agent close 跳过无痕）；不传沿用测试 owner
            let owner: String?
            if args.keys.contains("owner") {
                if args["owner"] is NSNull {
                    owner = nil
                } else if let text = args["owner"] as? String, !text.isEmpty {
                    owner = text
                } else {
                    return (400, ["ok": false, "error": "owner 必须是字符串或 null"])
                }
            } else {
                owner = "main:uitest-browser-tool"
            }
            let conversationId = args["conversationId"] as? String ?? "uitest-browser-tool"
            let ctx = ExecuteContext(budgetBytes: nil, deadlineSecs: nil, owner: owner,
                                     conversationId: conversationId)
            do {
                let result = try await provider.execute(tool: tool, arguments: toolArgs, context: ctx)
                var payload: [String: Any] = [
                    "tool": tool,
                    "serverError": result.serverError ?? NSNull(),
                    "clientAction": result.clientAction?.type ?? NSNull(),
                    "hasResult": result.serverResult != nil,
                ]
                if let data = result.serverResult {
                    do {
                        payload["serverResult"] = try JSONSerialization.jsonObject(with: data)
                    } catch {
                        LogBuffer.shared.error("[TestBridge] browser_tool \(tool) 结果不是合法 JSON：\(error.localizedDescription)")
                        return (500, ["ok": false, "error": "browser_tool 结果不是合法 JSON：\(error.localizedDescription)"])
                    }
                } else {
                    payload["serverResult"] = NSNull()
                }
                return (200, ["ok": true, "result": payload])
            } catch {
                LogBuffer.shared.error("[TestBridge] browser_tool \(tool) 异常：\(error.localizedDescription)")
                return (500, ["ok": false, "error": "browser_tool 异常：\(error.localizedDescription)"])
            }

        case "open_url":
            guard let raw = args["url"] as? String, let url = URL(string: raw),
                  let scheme = url.scheme?.lowercased(), scheme == "http" || scheme == "https" else {
                return (400, ["ok": false, "error": "url 必须是 http(s)"])
            }
            guard provider.rightSidebar != nil else {
                return (409, ["ok": false, "error": "UI 未就绪（等待后端/登录）"])
            }
            let engine = Self.engine(from: args["engine"])
            let id = provider.testBridgeOpenURL(url, engine: engine)
            let actual = provider.testBridgeEngine(ofTab: id) ?? engine ?? BrowserEngineRouter.defaultEngine
            return (200, ["ok": true, "result": ["tab_id": id ?? "", "engine": actual.rawValue]])

        case "open_file":
            guard let raw = args["path"] as? String, !raw.isEmpty else {
                return (400, ["ok": false, "error": "缺 path"])
            }
            let url = URL(fileURLWithPath: NSString(string: raw).expandingTildeInPath).standardizedFileURL
            var isDir: ObjCBool = false
            guard FileManager.default.fileExists(atPath: url.path, isDirectory: &isDir), !isDir.boolValue else {
                return (404, ["ok": false, "error": "文件不存在：\(url.path)"])
            }
            guard provider.rightSidebar != nil else {
                return (409, ["ok": false, "error": "UI 未就绪（等待后端/登录）"])
            }
            let id = provider.testBridgeOpenURL(url, engine: .compat)
            let actual = provider.testBridgeEngine(ofTab: id) ?? .compat
            return (200, ["ok": true, "result": ["tab_id": id ?? "", "engine": actual.rawValue]])

        case "clear_data":
            await withCheckedContinuation { (done: CheckedContinuation<Void, Never>) in
                BrowserToolProvider.clearBrowsingDataNow { done.resume() }
            }
            return (200, ["ok": true, "result": ["cleared": true]])

        case "open_file_panel":
            // 文件面板是 app-modal（runModal），不能在桥的队列里同步等。延迟一点再上主线程，
            // 让 200 响应先写回客户端；否则 runModal 可能先阻塞主线程，调用方白等 60s。
            guard provider.rightSidebar != nil else {
                return (409, ["ok": false, "error": "UI 未就绪（等待后端/登录）"])
            }
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.3) {
                BrowserToolProvider.openLocalFilePanel()
            }
            return (200, ["ok": true, "result": ["opened": true]])

        case "set_engine":
            guard let engine = Self.engine(from: args["engine"]) else {
                return (400, ["ok": false, "error": "engine 必须是 cef 或 compat"])
            }
            let tabId = args["tab_id"] as? String
            guard let url = provider.testBridgeURL(ofTab: tabId) ?? provider.testBridgeURL(ofTab: provider.testBridgeActiveTabId) else {
                return (409, ["ok": false, "error": "当前标签没有 URL"])
            }
            EnginePreferenceStore.setEngine(engine, for: url.host)
            let id = provider.testBridgeOpenURL(url, engine: engine)
            let actual = provider.testBridgeEngine(ofTab: id) ?? engine
            return (200, ["ok": true, "result": ["tab_id": id ?? "", "engine": actual.rawValue, "url": url.absoluteString]])

        case "select_tab":
            guard let id = args["tab_id"] as? String, !id.isEmpty else {
                return (400, ["ok": false, "error": "缺 tab_id"])
            }
            guard provider.testBridgeTabs().contains(where: { ($0["id"] as? String) == id }) else {
                return (404, ["ok": false, "error": "tab 不存在：\(id)"])
            }
            // agent tab 不在 sidebar.tabs 里；selectTab 会把它翻牌成用户 tab（与点击一致）。
            if let sidebar = provider.rightSidebar,
               sidebar.tabs.contains(where: { $0.id == id }) {
                sidebar.activateTab(id: id)
            } else {
                provider.selectTab(id)
            }
            return (200, ["ok": true, "result": ["tab_id": id]])

        case "reset_engine_preferences":
            EnginePreferenceStore.reset()
            EngineHintGate.reset()
            return (200, ["ok": true, "result": ["reset": true]])

        case "close_all_tabs":
            guard let sidebar = provider.rightSidebar else {
                return (409, ["ok": false, "error": "UI 未就绪（等待后端/登录）"])
            }
            // 有下载时 closeAllUserTabs 会弹确认 sheet；测试桥无人点，completion 永远不来。
            guard !provider.testBridgeHasActiveDownloads else {
                return (409, ["ok": false, "error": "有下载进行中；测试桥不支持清 tab 确认"])
            }
            // 走 RightSidebarManager 的全量语义：网页 + 面板/文档/书 + 回首页，
            // 不再只清网页标签（否则 panel tab 会残留）。
            await withCheckedContinuation { (done: CheckedContinuation<Void, Never>) in
                sidebar.closeAllTabs { done.resume() }
            }
            return (200, ["ok": true, "result": ["closed": true]])

        case "resize_window":
            guard let width = Self.number(args["width"]), let height = Self.number(args["height"]),
                  (400...4000).contains(width), (300...4000).contains(height) else {
                return (400, ["ok": false, "error": "width/height 超出范围"])
            }
            guard let window = Self.mainWindow() else {
                return (409, ["ok": false, "error": "没有主窗口"])
            }
            // 测试命令也守窗口底线：程序化 setContentSize 本身会绕过 contentMinSize，
            // 让它造出用户交互到不了的状态（014 的 PiP 溢出就是这样假红的）。
            let minSize = window.contentMinSize
            let target = NSSize(
                width: max(width, Double(minSize.width)),
                height: max(height, Double(minSize.height))
            )
            let top = window.frame.maxY
            window.setContentSize(target)
            window.setFrameOrigin(NSPoint(x: window.frame.minX, y: top - window.frame.height))
            return (200, ["ok": true, "result": Self.frameJSON(window)])

        case "set_sidebar_width":
            guard let width = Self.number(args["width"]),
                  (Double(Layout.rightSidebarMinWidth)...1200).contains(width) else {
                return (400, ["ok": false, "error": "width 超出范围"])
            }
            guard let sidebar = provider.rightSidebar, sidebar.isOpen else {
                return (409, ["ok": false, "error": "右栏未打开"])
            }
            sidebar.width = width
            return (200, ["ok": true, "result": state()])

        case "set_sidebar_open":
            guard let open = args["open"] as? Bool else {
                return (400, ["ok": false, "error": "open 必须是 Bool"])
            }
            guard let sidebar = provider.rightSidebar else {
                return (409, ["ok": false, "error": "UI 未就绪"])
            }
            sidebar.isOpen = open
            return (200, ["ok": true, "result": state()])

        case "set_pip":
            guard let enabled = args["enabled"] as? Bool else {
                return (400, ["ok": false, "error": "enabled 必须是 Bool"])
            }
            guard let sidebar = provider.rightSidebar, sidebar.isOpen else {
                return (409, ["ok": false, "error": "右栏未打开"])
            }
            sidebar.isPipChat = enabled
            return (200, ["ok": true, "result": state()])

        case "set_draft_attachments":
            guard let enabled = args["enabled"] as? Bool else {
                return (400, ["ok": false, "error": "enabled 必须是 Bool"])
            }
            guard let manager = ChatTabManager.current, let vm = manager.currentTab?.viewModel else {
                return (409, ["ok": false, "error": "没有当前聊天 tab"])
            }
            if enabled {
                let image = Self.testAttachmentImage()
                vm.draftAttachments = [
                    DraftAttachment(
                        data: Data(), image: image, filename: "layout-uploaded.png",
                        imageId: "layout-test", uploadState: .uploaded
                    ),
                    DraftAttachment(
                        data: Data(), image: image, filename: "layout-uploading.png",
                        uploadState: .uploading
                    ),
                ]
            } else {
                vm.draftAttachments = []
            }
            return (200, ["ok": true, "result": state()])

        case "set_composer_overlays":
            guard let enabled = args["enabled"] as? Bool else {
                return (400, ["ok": false, "error": "enabled 必须是 Bool"])
            }
            let expanded = args["expanded"] as? Bool ?? false
            guard let manager = ChatTabManager.current, let vm = manager.currentTab?.viewModel else {
                return (409, ["ok": false, "error": "没有当前聊天 tab"])
            }
            if enabled {
                vm.planGoal = "布局样例：底部浮层"
                vm.planTodo = [PlanStep(content: "检查便签 / 子任务 / 输入栏顺序", status: "in_progress")]
                vm.planState = .active
                vm.planDismissed = false
                vm.subagentSessions = [
                    SubagentSession(
                        convID: "layout-test",
                        description: "布局样例子任务",
                        state: "started",
                        round: 1,
                        latestAction: "检查底部浮层"
                    )
                ]
                vm.subagentPanelExpanded = expanded
            } else {
                vm.planGoal = ""
                vm.planTodo = []
                vm.planState = .none
                vm.planDismissed = false
                vm.subagentSessions = []
                vm.subagentPanelExpanded = false
            }
            return (200, ["ok": true, "result": state()])

        case "show_launch_tip":
            // 测试实例不自动弹小贴士；按需唤起一条，供 UI 门验证静态展示与关闭。
            if let enabled = args["enabled"] as? Bool {
                LaunchTipsStore.shared.isEnabled = enabled
            }
            let requested = Self.number(args["index"]).flatMap { $0.isFinite ? Int($0) : nil }
            LaunchTipsStore.shared.presentForTesting(index: requested)
            return (200, ["ok": true, "result": launchTipsState()])

        case "simulate_launch":
            // 按真实启动时序重放（引导优先、否则约 1 秒后小贴士）；测试实例平时不自动弹。
            if (args["reset_coach_seen"] as? Bool) == true {
                UserDefaults.standard.set(false, forKey: LocalPaths.scoped("xhan_onboarding_coach_seen"))
            }
            // 已展示条目跨启动持久化；全量回归重跑时要先清空才能再出满全部条目。
            if (args["reset_shown"] as? Bool) == true {
                LaunchTipsStore.shared.resetShownForTesting()
            }
            NotificationCenter.default.post(name: .xhanSimulateLaunch, object: nil)
            return (200, ["ok": true, "result": launchTipsState()])

        case "set_panel_search":
            guard let panel = args["panel"] as? String, let keyword = args["keyword"] as? String else {
                return (400, ["ok": false, "error": "panel/keyword 必须是 String"])
            }
            let registry = PanelStateRegistry.shared
            switch panel {
            case "文档":
                guard let vm = registry.documents else {
                    return (409, ["ok": false, "error": "文档面板未就绪"])
                }
                await vm.search(keyword)
            case "账单":
                guard let vm = registry.bills else {
                    return (409, ["ok": false, "error": "账单面板未就绪"])
                }
                await vm.search(keyword)
            case "灵阅":
                guard let vm = registry.artifacts else {
                    return (409, ["ok": false, "error": "灵阅面板未就绪"])
                }
                await vm.search(keyword)
            default:
                return (400, ["ok": false, "error": "panel 必须是 文档/账单/灵阅"])
            }
            return (200, ["ok": true, "result": state()])

        case "set_font_scale":
            guard let scale = Self.number(args["scale"]),
                  scale.isFinite,
                  scale >= FontSizeManager.minScale, scale <= FontSizeManager.maxScale else {
                return (400, ["ok": false, "error": "scale 超出范围（0.7–1.5）"])
            }
            FontSizeManager.shared.scale = scale
            return (200, ["ok": true, "result": state()])

        case "simulate_client_tool_call":
            // 测试用：直接喂一条 client_tool_call 给当前聊天 VM（确定性驱动确认条，不依赖真实 LLM）。
            guard let manager = ChatTabManager.current, let vm = manager.currentTab?.viewModel else {
                return (409, ["ok": false, "error": "没有当前聊天 tab"])
            }
            guard let toolName = args["tool_name"] as? String, !toolName.isEmpty else {
                return (400, ["ok": false, "error": "缺 tool_name"])
            }
            let callID = (args["call_id"] as? String) ?? UUID().uuidString
            var payload: [String: Any] = [
                "call_id": callID,
                "tool_name": toolName,
                "arguments": args["arguments"] as? [String: Any] ?? [:],
            ]
            if let budget = args["result_budget_bytes"] { payload["result_budget_bytes"] = budget }
            if let timeout = args["timeout_secs"] { payload["timeout_secs"] = timeout }
            do {
                let data = try JSONSerialization.data(withJSONObject: payload, options: [.sortedKeys])
                guard let text = String(data: data, encoding: .utf8) else {
                    return (500, ["ok": false, "error": "client_tool_call 编码失败"])
                }
                vm.handleClientToolCall(text)
                return (200, ["ok": true, "result": ["call_id": callID, "tool_name": toolName]])
            } catch {
                return (500, ["ok": false, "error": "client_tool_call 编码失败：\(error.localizedDescription)"])
            }

        case "simulate_tool_confirm":
            // 测试用：直接喂一条 tool_confirm 给当前聊天 VM（确定性驱动服务端确认条）。
            guard let manager = ChatTabManager.current, let vm = manager.currentTab?.viewModel else {
                return (409, ["ok": false, "error": "没有当前聊天 tab"])
            }
            guard let confirmID = args["confirm_id"] as? String, !confirmID.isEmpty else {
                return (400, ["ok": false, "error": "缺 confirm_id"])
            }
            let formatter = ISO8601DateFormatter()
            formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
            var payload: [String: Any] = [
                "confirm_id": confirmID,
                "tool": args["tool"] as? String ?? "proactive",
                "function": args["function"] as? String ?? "create_task",
                "title": args["title"] as? String ?? "创建主动任务「测试」",
                "sections": args["sections"] ?? [["heading": "何时运行", "lines": ["每天 09:00（Asia/Shanghai）"]]],
                "deadline_at": args["deadline_at"] as? String ?? formatter.string(from: Date().addingTimeInterval(120)),
            ]
            if let raw = args["sections"] { payload["sections"] = raw }
            do {
                let data = try JSONSerialization.data(withJSONObject: payload, options: [.sortedKeys])
                guard let text = String(data: data, encoding: .utf8) else {
                    return (500, ["ok": false, "error": "tool_confirm 编码失败"])
                }
                vm.handleServerToolConfirm(text)
                return (200, ["ok": true, "result": ["confirm_id": confirmID]])
            } catch {
                return (500, ["ok": false, "error": "tool_confirm 编码失败：\(error.localizedDescription)"])
            }

        case "set_draft_text":
            guard let text = args["text"] as? String else {
                return (400, ["ok": false, "error": "text 必须是 String"])
            }
            guard let manager = ChatTabManager.current, let vm = manager.currentTab?.viewModel else {
                return (409, ["ok": false, "error": "没有当前聊天 tab"])
            }
            vm.draftText = text
            return (200, ["ok": true, "result": state()])

        case "logs":
            let rawLimit = Self.number(args["limit"]) ?? 100
            let limit = rawLimit.isFinite ? Int(min(max(rawLimit, 1), 500)) : 100
            let entries = LogBuffer.shared.entries.suffix(limit).map { entry -> [String: Any] in
                [
                    "time": Self.isoString(entry.timestamp),
                    "level": entry.level.rawValue,
                    "message": entry.message,
                ]
            }
            return (200, ["ok": true, "result": ["entries": entries]])

        case "quit":
            // 测试实例的确定性收尾：正常 NSApp.terminate 会走「退出确认 + MCP shutdown」，
            // 没有外部资源时也可能卡在异步链路里；这里先把后端停干净再硬退。
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.3) {
                XHTestBridge.shared.shutdown()
                LocalBackendManager.shared.stopBlocking()
                exit(0)
            }
            return (200, ["ok": true, "result": ["quitting": true]])

        default:
            return (400, ["ok": false, "error": "未知命令：\(command)"])
        }
    }

    private func state() -> [String: Any] {
        let provider = BrowserToolProvider.shared
        var out: [String: Any] = [
            "protocol": Self.protocolVersion,
            "pid": ProcessInfo.processInfo.processIdentifier,
            "bundle_id": Bundle.main.bundleIdentifier ?? "",
            "test_instance": LocalPaths.instanceSlug ?? "",
            "backend_port": LocalPaths.backendPort,
            "cdp_port": LocalPaths.cdpPort ?? 0,
            "cdp_enabled": ProcessInfo.processInfo.arguments.contains("--test-cdp"),
            "bridge_bound": Self.boundAddress ?? "",
            "frontmost": NSWorkspace.shared.frontmostApplication?.bundleIdentifier ?? "",
            "mouse": ["x": Double(NSEvent.mouseLocation.x), "y": Double(NSEvent.mouseLocation.y)],
            "ui_ready": provider.rightSidebar != nil,
            "default_engine": BrowserEngineRouter.defaultEngine.rawValue,
            "appearance": UserDefaults.standard.string(forKey: "color_scheme") ?? "system",
            "font_scale": FontSizeManager.shared.scale,
            "modal": NSApp.modalWindow.map { String(describing: type(of: $0)) } ?? "",
            "launch_tips": launchTipsState(),
            "screen_width": Double(NSScreen.main?.frame.width ?? 0),
            "screen_height": Double(NSScreen.main?.frame.height ?? 0),
            "browser": [
                "active_tab_id": provider.testBridgeActiveTabId ?? "",
                "tabs": provider.testBridgeTabs(),
                "can_restore_tab": provider.hasRestorableTab,
                "incognito_wk_store": provider.incognitoWKStore != nil,
            ],
            // 布局探针：子视图的 frame（根视图坐标，左上原点）。按键名见 LayoutProbe.Key。
            "layout": LayoutProbe.shared.snapshot(),
            // 测试侧不要抄常量；这里的值和 LayoutConstants.swift 同源。
            "layout_constants": [
                "middle_min_width": Double(Layout.middleMinWidth),
                "right_sidebar_min_width": Double(Layout.rightSidebarMinWidth),
                "single_column_floor": Double(Layout.minWindowContentWidth),
                "two_column_floor": Double(Layout.rightSidebarOpenMinContentWidth),
                "degrade_margin": Double(Layout.topBarDegradeMargin),
            ],
        ]
        if let window = Self.mainWindow() {
            out["window"] = Self.frameJSON(window)
        }
        if let manager = ChatTabManager.current {
            let vm = manager.currentTab?.viewModel
            out["chat"] = [
                "mode": vm?.chatMode.rawValue ?? "",
                "conversation_id": vm?.conversationId ?? "",
                "streaming": vm?.isStreaming ?? false,
                "turn_active": vm?.isTurnActive ?? false,
                "tab_count": manager.tabs.count,
                "tab_ids": manager.tabs.map(\.id),
                "current_tab_id": manager.currentTabID ?? "",
                "ephemeral": vm?.isEphemeral ?? false,
                "full_trust": ToolTrustStore.shared.fullTrust,
                "draft_text": vm?.draftText ?? "",
                "draft_attachments": vm?.draftAttachments.count ?? 0,
                "plan": [
                    "state": vm.map { String(describing: $0.planState) } ?? "",
                    "goal": vm?.planGoal ?? "",
                    "todo_count": vm?.planTodo.count ?? 0,
                    "modal": vm?.isPlanModalVisible ?? false,
                    "minimized": vm?.isPlanMinimized ?? false,
                    "dismissed": vm?.planDismissed ?? false,
                    "expanded": vm?.planExpanded ?? false,
                ],
            ]
        }
        if let sidebar = provider.rightSidebar {
            out["sidebar"] = [
                "open": sidebar.isOpen,
                "pip": sidebar.isPipChat,
                "width": Double(sidebar.width),
                "active_tab_id": sidebar.activeTabId ?? "",
                "tabs": sidebar.tabs.map { tab -> [String: Any] in
                    [
                        "id": tab.id,
                        "kind": Self.kindName(tab.kind),
                        "title": tab.title,
                        "host": tab.host ?? "",
                        "engine": tab.engine.rawValue,
                        "agent": tab.isAgentTab,
                        "incognito": tab.isIncognito,
                    ]
                },
                "split": [
                    "ids": sidebar.splitTabIds,
                    "left_active": sidebar.leftActiveTabId ?? "",
                    "right_active": sidebar.rightActiveTabId ?? "",
                    "width": Double(sidebar.splitPaneWidth),
                ],
            ]
        }
        let registry = PanelStateRegistry.shared
        var panels: [String: Any] = [:]
        if let vm = registry.documents {
            panels["documents"] = [
                "keyword": vm.keyword,
                "mode": String(describing: vm.mode),
                "audience": vm.audienceView.rawValue,
                "search_fields": vm.searchFields.map(\.rawValue).sorted(),
                "active_tags": vm.activeTags.sorted(),
                "selecting": vm.isSelectingDocuments,
                "selected_count": vm.selectedDocumentIDs.count,
            ]
        }
        if let vm = registry.bills {
            panels["bills"] = [
                "keyword": vm.keyword,
                "categorys": vm.filterCategoryList.sorted(),
                "start_date": vm.filterStartDate,
                "end_date": vm.filterEndDate,
                "owner": vm.filterOwner,
            ]
        }
        if let vm = registry.artifacts {
            panels["artifacts"] = [
                "keyword": vm.keyword,
                "mode": String(describing: vm.mode),
                "active_tags": vm.activeTags.sorted(),
                "selected_tags": vm.selectedTags.sorted(),
                "min_tag_count": vm.minTagCount,
                "selecting": vm.isSelecting,
                "selected_count": vm.selectedIDs.count,
            ]
        }
        if let vm = registry.images {
            panels["images"] = [
                "filter": vm.filter.rawValue,
                "selecting": vm.isSelecting,
                "selected_count": vm.selectedIDs.count,
            ]
        }
        if let vm = registry.memories {
            panels["memories"] = [
                "cloud_mode": vm.showCloudMode,
                "min_topic_count": vm.minTopicCount,
                "active_topic": vm.activeTopic ?? "",
                "edit_mode": vm.isEditMode,
                "selected_count": vm.selectedIDs.count,
            ]
        }
        if !panels.isEmpty {
            out["panels"] = panels
        }
        return out
    }

    // MARK: - Helpers

    private func launchTipsState() -> [String: Any] {
        let store = LaunchTipsStore.shared
        return [
            "enabled": store.isEnabled,
            "presented": store.isPresented,
            "index": store.index,
            "tip_id": store.tip.id,
            "total": store.catalog.tips.count,
            "shown": store.shownIDsForTesting,
        ]
    }

    private static func mainWindow() -> NSWindow? {
        if let window = AppDelegate.primaryWindow { return window }
        return NSApp.windows.first { $0.isVisible && !($0 is NSPanel) && $0.contentView != nil }
    }

    private static func frameJSON(_ window: NSWindow) -> [String: Any] {
        let content = window.contentRect(forFrameRect: window.frame)
        return [
            "x": Double(window.frame.minX),
            "y": Double(window.frame.minY),
            "width": Double(window.frame.width),
            "height": Double(window.frame.height),
            "content_width": Double(window.contentView?.frame.width ?? 0),
            "content_height": Double(window.contentView?.frame.height ?? 0),
            // SwiftUI 的根坐标空间（左上原点）与屏幕坐标换算用：content_rect 是屏幕坐标。
            "content_rect": [
                "x": Double(content.minX),
                "y": Double(content.minY),
                "width": Double(content.width),
                "height": Double(content.height),
            ],
            // 032/033 的守卫：AppKit 实际 contentMinSize 与唯一来源 store 的值。
            "content_min_width": Double(window.contentMinSize.width),
            "min_width": Double(WindowMinWidthStore.shared.width),
        ]
    }

    private static func testAttachmentImage() -> NSImage {
        NSImage(size: NSSize(width: 56, height: 56), flipped: false) { rect in
            NSColor.systemGreen.withAlphaComponent(0.55).setFill()
            rect.fill()
            return true
        }
    }

    private static func engine(from raw: Any?) -> BrowserEngine? {
        guard let raw = raw as? String, !raw.isEmpty else { return nil }
        return BrowserEngine(rawValue: raw.lowercased())
    }

    private static func number(_ raw: Any?) -> Double? {
        if let n = raw as? NSNumber { return n.doubleValue }
        if let s = raw as? String { return Double(s) }
        return nil
    }

    private static func kindName(_ kind: RightSidebarTabKind) -> String {
        switch kind {
        case .home: return "home"
        case .panel: return "panel"
        case .document: return "document"
        case .book: return "book"
        case .artifact: return "artifact"
        case .web: return "web"
        case .tool: return "tool"
        }
    }

    private static func isoString(_ date: Date) -> String {
        ISO8601DateFormatter().string(from: date)
    }

    private static func reason(for status: Int) -> String {
        switch status {
        case 200: return "OK"
        case 400: return "Bad Request"
        case 401: return "Unauthorized"
        case 404: return "Not Found"
        case 405: return "Method Not Allowed"
        case 409: return "Conflict"
        case 413: return "Payload Too Large"
        default: return "Error"
        }
    }

    private struct Request {
        let method: String
        let path: String
        let headers: [String: String]
        let body: Data
    }

    /// 只解析一个完整请求；不完整返回 nil，由调用方继续收。
    private static func parseRequest(_ data: Data) -> Request? {
        guard let headEnd = data.range(of: Data("\r\n\r\n".utf8)) else { return nil }
        let head = String(decoding: data[..<headEnd.lowerBound], as: UTF8.self)
        var lines = head.components(separatedBy: "\r\n")
        guard let requestLine = lines.first else { return nil }
        let parts = requestLine.split(separator: " ")
        guard parts.count >= 2 else { return nil }
        let method = String(parts[0]).uppercased()
        let path = String(parts[1]).split(separator: "?").first.map(String.init) ?? "/"
        var headers: [String: String] = [:]
        for line in lines.dropFirst() {
            guard let colon = line.firstIndex(of: ":") else { continue }
            headers[line[..<colon].lowercased()] = line[line.index(after: colon)...]
                .trimmingCharacters(in: .whitespaces)
        }
        let length = max(0, Int(headers["content-length"] ?? "0") ?? 0)
        guard data.count - headEnd.upperBound >= length else { return nil }
        lines.removeAll()
        let body = data.subdata(in: headEnd.upperBound..<(headEnd.upperBound + length))
        return Request(method: method, path: path, headers: headers, body: body)
    }
}
#endif
